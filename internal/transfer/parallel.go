package transfer

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/lx969788249/dockhop/internal/crypto"
)

const (
	defaultConnections     = 4
	defaultMinParallelSize = 32 << 20
	parallelBufSize        = 256 << 10
	parallelSaveInterval   = 2 * time.Second
)

// errNoRange 表示服务端不支持 Range 分片（返回了 200 OK），调用方自动平滑退回单连接下载。
var errNoRange = errors.New("服务端不支持分片下载")

// rangeTask 描述一个待下载或进行中的半开字节区间 [Start, End)，Done 是区间内已安全落盘的字节数。
// 同一套结构同时用于内存调度与磁盘断点文件（<path>.state）。
type rangeTask struct {
	Start  int64 `json:"start"`
	Done   int64 `json:"done"`
	End    int64 `json:"end"`
	active bool
}

type rangeState struct {
	Size   int64       `json:"size"`
	Ranges []rangeTask `json:"ranges"`
}

func partPaths(path string) (partPath, statePath string) {
	return path + ".part", path + ".state"
}

func removePartFiles(path string) {
	partPath, statePath := partPaths(path)
	_ = os.Remove(partPath)
	_ = os.Remove(statePath)
}

func initialRanges(size int64, n int) []*rangeTask {
	tasks := make([]*rangeTask, 0, n)
	base := size / int64(n)
	rem := size % int64(n)
	var off int64
	for i := 0; i < n; i++ {
		span := base
		if int64(i) < rem {
			span++
		}
		if span <= 0 {
			continue
		}
		tasks = append(tasks, &rangeTask{Start: off, End: off + span})
		off += span
	}
	return tasks
}

// loadRangeState 校验并加载已有的多路断点状态；状态损坏、与目标大小或 .part 长度不符时返回 false，由调用方从头重建。
func loadRangeState(partPath, statePath string, size int64) ([]*rangeTask, int64, bool) {
	pst, err := os.Stat(partPath)
	if err != nil || pst.IsDir() || pst.Size() != size {
		return nil, 0, false
	}
	raw, err := os.ReadFile(statePath)
	if err != nil {
		return nil, 0, false
	}
	var st rangeState
	if err := json.Unmarshal(raw, &st); err != nil || st.Size != size || len(st.Ranges) == 0 {
		return nil, 0, false
	}
	tasks := make([]*rangeTask, 0, len(st.Ranges))
	var off, done int64
	for _, r := range st.Ranges {
		if r.Start != off || r.End <= r.Start || r.Done < 0 || r.Done > r.End-r.Start {
			return nil, 0, false
		}
		cp := r
		tasks = append(tasks, &cp)
		off = r.End
		done += r.Done
	}
	if off != size {
		return nil, 0, false
	}
	return tasks, done, true
}

func saveRangeState(statePath string, size int64, ranges []rangeTask) error {
	raw, err := json.Marshal(rangeState{Size: size, Ranges: ranges})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(statePath), "."+filepath.Base(statePath)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	_, werr := f.Write(raw)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(tmp)
		return werr
	}
	if serr != nil {
		_ = os.Remove(tmp)
		return serr
	}
	if cerr != nil {
		_ = os.Remove(tmp)
		return cerr
	}
	if err := os.Rename(tmp, statePath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

type rangeScheduler struct {
	mu         sync.Mutex
	saveMu     sync.Mutex // 独立串行化断点落盘，不阻塞调度锁且防止慢盘并发写冲突
	size       int64
	bufSize    int64
	minSteal   int64
	tasks      []*rangeTask
	done       int64
	doneCh     chan struct{}
	doneOnce   bool
	statePath  string
	lastSave   time.Time
	saveSeq    uint64
	writtenSeq uint64
	lastWarn   time.Time
	logf       func(string, ...any)
	progress   func(done, total int64)
}

func newRangeScheduler(size int64, conns int, tasks []*rangeTask, done int64, statePath string, progress func(done, total int64), logf func(string, ...any)) *rangeScheduler {
	bufSize := min(int64(parallelBufSize), max(size/int64(conns*8), 16<<10))
	minSteal := max(bufSize*2, min(int64(4<<20), size/int64(conns*4)))
	s := &rangeScheduler{
		size:      size,
		bufSize:   bufSize,
		minSteal:  minSteal,
		tasks:     splitUnfinished(tasks, conns, minSteal),
		done:      done,
		doneCh:    make(chan struct{}),
		statePath: statePath,
		lastSave:  time.Now(),
		logf:      logf,
		progress:  progress,
	}
	if done >= size {
		s.doneOnce = true
		close(s.doneCh)
	}
	return s
}

// splitUnfinished 在续传启动前，若未完成区间少于 conns，将剩余最大的区间预先对半拆开，
// 避免空闲 worker 刚启动就从正在传输的连接上抢尾段造成无谓断连。
func splitUnfinished(tasks []*rangeTask, conns int, minSteal int64) []*rangeTask {
	unfinished := 0
	for _, t := range tasks {
		if t.Start+t.Done < t.End {
			unfinished++
		}
	}
	for unfinished < conns {
		bestIdx := -1
		var bestRem int64
		for i, t := range tasks {
			if rem := t.End - (t.Start + t.Done); rem >= minSteal && rem > bestRem {
				bestIdx, bestRem = i, rem
			}
		}
		if bestIdx < 0 {
			break
		}
		best := tasks[bestIdx]
		mid := best.Start + best.Done + bestRem/2
		right := &rangeTask{Start: mid, End: best.End}
		best.End = mid
		tasks = append(tasks, nil)
		copy(tasks[bestIdx+2:], tasks[bestIdx+1:])
		tasks[bestIdx+1] = right
		unfinished++
	}
	return tasks
}

func (s *rangeScheduler) claim() *rangeTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tasks {
		if !t.active && t.Start+t.Done < t.End {
			t.active = true
			return t
		}
	}
	return s.stealLocked()
}

// stealLocked 从剩余字节最多的活跃区间里劈出一半交给空闲 worker；
// 劈分点严格满足 mid >= cur + bufSize，确保原 worker 正在读写的缓冲绝不会与新区间重叠。
func (s *rangeScheduler) stealLocked() *rangeTask {
	bestIdx := -1
	var bestRem int64
	for i, t := range s.tasks {
		if !t.active {
			continue
		}
		if rem := t.End - (t.Start + t.Done); rem >= s.minSteal && rem > bestRem {
			bestIdx, bestRem = i, rem
		}
	}
	if bestIdx < 0 {
		return nil
	}
	best := s.tasks[bestIdx]
	mid := best.Start + best.Done + bestRem/2
	stolen := &rangeTask{Start: mid, End: best.End, active: true}
	best.End = mid
	s.tasks = append(s.tasks, nil)
	copy(s.tasks[bestIdx+2:], s.tasks[bestIdx+1:])
	s.tasks[bestIdx+1] = stolen
	return stolen
}

func (s *rangeScheduler) rangeBounds(t *rangeTask) (from, end int64) {
	s.mu.Lock()
	from, end = t.Start+t.Done, t.End
	s.mu.Unlock()
	return from, end
}

func (s *rangeScheduler) advance(t *rangeTask, n int64) {
	var snap []rangeTask
	var seq uint64
	s.mu.Lock()
	t.Done += n
	s.done += n
	if s.done >= s.size && !s.doneOnce {
		s.doneOnce = true
		close(s.doneCh)
	}
	if s.progress != nil {
		s.progress(s.done, s.size)
	}
	if time.Since(s.lastSave) >= parallelSaveInterval {
		s.lastSave = time.Now()
		s.saveSeq++
		seq = s.saveSeq
		snap = s.snapshotLocked()
	}
	s.mu.Unlock()
	if snap != nil {
		_ = s.saveSnapshot(seq, snap)
	}
}

func (s *rangeScheduler) release(t *rangeTask) {
	s.mu.Lock()
	t.active = false
	s.mu.Unlock()
}

func (s *rangeScheduler) doneBytes() int64 {
	s.mu.Lock()
	n := s.done
	s.mu.Unlock()
	return n
}

func (s *rangeScheduler) allDone() bool {
	s.mu.Lock()
	ok := s.done == s.size
	s.mu.Unlock()
	return ok
}

func (s *rangeScheduler) persist() error {
	s.mu.Lock()
	s.saveSeq++
	seq := s.saveSeq
	snap := s.snapshotLocked()
	s.lastSave = time.Now()
	s.mu.Unlock()
	return s.saveSnapshot(seq, snap)
}

func (s *rangeScheduler) saveSnapshot(seq uint64, snap []rangeTask) error {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if seq < s.writtenSeq {
		return nil // 已有更新的快照成功落盘，跳过旧快照避免倒退
	}
	if err := saveRangeState(s.statePath, s.size, snap); err != nil {
		if s.logf != nil && time.Since(s.lastWarn) >= 10*time.Second {
			s.lastWarn = time.Now()
			s.logf("保存多路下载断点失败（不影响继续下载，中断后可能需重下）：%v", err)
		}
		return err
	}
	s.writtenSeq = seq
	return nil
}

func (s *rangeScheduler) snapshotLocked() []rangeTask {
	out := make([]rangeTask, len(s.tasks))
	for i, t := range s.tasks {
		out[i] = rangeTask{Start: t.Start, Done: t.Done, End: t.End}
	}
	return out
}

// downloadParallel 用 conns 条并发 HTTP/1.1 Range 连接分片下载到 <path>.part，
// 全部区间落盘完毕后原子改名为 path 并清理 .state；遇不支持 206 返回 errNoRange 由调用方退回单连接。
func (c *Client) downloadParallel(ctx context.Context, part Part, path string, conns int, progress func(done, total int64)) error {
	partPath, statePath := partPaths(path)
	tasks, initialDone, resumed := loadRangeState(partPath, statePath, part.Size)
	if !resumed {
		tasks = initialRanges(part.Size, conns)
		initialDone = 0
	}
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return &localFileError{err}
	}
	if !resumed {
		_ = os.Remove(statePath)
		if err := f.Truncate(part.Size); err != nil {
			f.Close()
			_ = os.Remove(partPath)
			return &localFileError{err}
		}
	}
	sched := newRangeScheduler(part.Size, conns, tasks, initialDone, statePath, progress, c.logf)
	// 在启动并发协程前同步通知一次初始进度，确保调用方（如 restore 的 SetBase）安全处理断点基线。
	if progress != nil {
		progress(initialDone, part.Size)
	}
	if err := c.runParallelWorkers(ctx, part, f, sched, conns); err != nil {
		_ = f.Close()
		if errors.Is(err, errSize) || errors.Is(err, errNoRange) {
			removePartFiles(path)
		} else if perr := sched.persist(); perr != nil && c.logf != nil {
			c.logf("下载中断后未能保存断点（下次可能需重新下载）：%v", perr)
		}
		return err
	}
	if !sched.allDone() {
		_ = f.Close()
		if perr := sched.persist(); perr != nil && c.logf != nil {
			c.logf("下载未完成且未能保存断点（下次可能需重新下载）：%v", perr)
		}
		return fmt.Errorf("下载不完整（%d/%d 字节）", sched.doneBytes(), part.Size)
	}
	if err := f.Close(); err != nil {
		return &localFileError{err}
	}
	if err := os.Rename(partPath, path); err != nil {
		return &localFileError{err}
	}
	_ = os.Remove(statePath)
	return nil
}

func (c *Client) runParallelWorkers(ctx context.Context, part Part, f *os.File, sched *rangeScheduler, conns int) error {
	parCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var errMu sync.Mutex
	var firstErr error
	fail := func(err error) {
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
		errMu.Unlock()
	}
	var wg sync.WaitGroup
	for range conns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := c.parallelWorker(parCtx, part, f, sched); err != nil {
				fail(err)
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	return ctx.Err()
}

func (c *Client) parallelWorker(ctx context.Context, part Part, f *os.File, sched *rangeScheduler) error {
	buf := make([]byte, sched.bufSize)
	failures := 0
	lastDone := sched.doneBytes()
	for {
		if ctx.Err() != nil {
			return nil
		}
		task := sched.claim()
		if task == nil {
			return nil
		}
		err := c.fetchRange(ctx, part, f, sched, task, buf)
		sched.release(task)
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		if isFatalParallelErr(err, sched.doneBytes()) {
			return err
		}
		if cur := sched.doneBytes(); cur > lastDone {
			lastDone = cur
			failures = 0
		}
		failures++
		if failures > c.Retries {
			return fmt.Errorf("下载多次中断，已放弃：%w", err)
		}
		wait := min(failures, 10)
		c.logf("分片下载中断（已下载 %d 字节）：%v，%d 秒后重试", sched.doneBytes(), err, wait)
		select {
		case <-ctx.Done():
			return nil
		case <-sched.doneCh:
			return nil
		case <-time.After(time.Duration(wait) * time.Second):
		}
	}
}

func isFatalParallelErr(err error, done int64) bool {
	if errors.Is(err, errSize) || errors.Is(err, errNoRange) {
		return true
	}
	var le *localFileError
	if errors.As(err, &le) {
		return true
	}
	var ce *ConnError
	return errors.As(err, &ce) && done == 0
}

func (c *Client) fetchRange(outer context.Context, part Part, f *os.File, sched *rangeScheduler, task *rangeTask, buf []byte) error {
	from, to := sched.rangeBounds(task)
	if from >= to {
		return nil
	}
	reqCtx, cancel := context.WithCancel(outer)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, part.URL, nil)
	if err != nil {
		return err
	}
	if part.Total > 0 {
		req.Header.Set(BeforeHeader, strconv.FormatInt(part.Before, 10))
		req.Header.Set(TotalHeader, strconv.FormatInt(part.Total, 10))
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", from, to-1))
	resp, err := c.http.Do(req)
	if err != nil {
		return explain(c.link, err)
	}
	defer resp.Body.Close()
	origEnd, err := checkRangeResponse(c.link, resp, from, to, part.Size)
	if err != nil {
		return err
	}
	return readRangeBody(outer, reqCtx, cancel, resp.Body, f, sched, task, origEnd, cmp.Or(c.ReadTimeout, 60*time.Second), buf)
}

func checkRangeResponse(link crypto.Link, resp *http.Response, from, to, wantSize int64) (int64, error) {
	switch resp.StatusCode {
	case http.StatusPartialContent:
		var cs, ce, total int64
		if _, err := fmt.Sscanf(resp.Header.Get("Content-Range"), "bytes %d-%d/%d", &cs, &ce, &total); err != nil {
			return 0, fmt.Errorf("旧服务器返回的分片位置不对：%q", resp.Header.Get("Content-Range"))
		}
		if total != wantSize {
			return 0, errSize
		}
		if cs != from || ce < from || ce >= wantSize {
			return 0, fmt.Errorf("旧服务器返回的分片位置不对：%q", resp.Header.Get("Content-Range"))
		}
		return min(to, ce+1), nil
	case http.StatusOK:
		if resp.ContentLength >= 0 && resp.ContentLength != wantSize {
			return 0, errSize
		}
		return 0, errNoRange
	default:
		return 0, statusError(link, resp.StatusCode)
	}
}

func readRangeBody(outer, reqCtx context.Context, cancel context.CancelFunc, body io.Reader, f *os.File, sched *rangeScheduler, task *rangeTask, origEnd int64, stall time.Duration, buf []byte) error {
	timer := time.AfterFunc(stall, cancel)
	defer timer.Stop()
	for {
		from, limit := sched.rangeBounds(task)
		rem := min(limit, origEnd) - from
		if rem <= 0 {
			if limit < origEnd {
				cancel() // 尾段已被更快的 worker 窃取，主动断开不必空读
				return nil
			}
			// 正常读满请求的区间，确认没有多余数据并释放连接供 Keep-Alive 复用。
			if n, _ := body.Read(buf[:1]); n > 0 {
				return errSize
			}
			return nil
		}
		slice := buf[:min(int64(len(buf)), rem)]
		n, rerr := body.Read(slice)
		if n > 0 {
			timer.Reset(stall)
			if _, err := f.WriteAt(slice[:n], from); err != nil {
				return &localFileError{err}
			}
			sched.advance(task, int64(n))
		}
		if rerr == io.EOF {
			from, limit = sched.rangeBounds(task)
			if from >= min(limit, origEnd) {
				return nil
			}
			return io.ErrUnexpectedEOF
		}
		if rerr != nil {
			from, limit = sched.rangeBounds(task)
			if from >= min(limit, origEnd) {
				return nil
			}
			if outer.Err() == nil && reqCtx.Err() != nil {
				return fmt.Errorf("连接卡住（%s没有收到数据）", stall)
			}
			return rerr
		}
	}
}
