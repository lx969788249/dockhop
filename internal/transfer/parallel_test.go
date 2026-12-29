package transfer

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lx969788249/dockhop/internal/crypto"
)

func startSizedServer(t *testing.T, data []byte, wrap func(http.Handler) http.Handler) (*liveServer, string) {
	t.Helper()
	dir := t.TempDir()
	bundlePath := filepath.Join(dir, "bundle")
	if err := os.WriteFile(bundlePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	link, err := crypto.NewLink("127.0.0.1", ln.Addr().(*net.TCPAddr).Port)
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	s, err := NewServer(ln, link, bundlePath, "", rec.add, nil)
	if err != nil {
		t.Fatal(err)
	}
	if wrap != nil {
		s.srv.Handler = wrap(s.srv.Handler)
	}
	go s.Serve()
	t.Cleanup(func() { s.Shutdown(context.Background()) })
	return &liveServer{Server: s, link: link, data: data, rec: rec}, dir
}

func newParallelClient(t *testing.T, link crypto.Link) *Client {
	t.Helper()
	c := NewClient(link, 5*time.Second, t.Logf)
	c.Connections = 4
	c.MinParallelSize = 64 << 10
	t.Cleanup(c.http.CloseIdleConnections)
	return c
}

// 大文件启用 4 路并发分片下载：真正同时建立多条 Range 连接，进度严格单调不回退，
// 完成后原子落盘并清理 .part/.state，再次调用直接命中已完成文件不再请求服务端。
func TestParallelDownloadBasicAndServerProgress(t *testing.T) {
	data := make([]byte, 2<<20) // 2MB
	rand.Read(data)
	var inFlight, maxInFlight, rangeReqs atomic.Int32
	s, dir := startSizedServer(t, data, func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Range") != "" {
				rangeReqs.Add(1)
				cur := inFlight.Add(1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(40 * time.Millisecond) // 拉开窗口，确认确实有多路同时在跑
				defer inFlight.Add(-1)
			}
			inner.ServeHTTP(w, r)
		})
	})

	c := newParallelClient(t, s.link)
	dst := filepath.Join(dir, "bundle-out")
	var lastDone int64
	progressCalls := 0
	sum, err := c.DownloadWithHash(context.Background(), Part{
		URL: s.link.BundleURL(), Size: int64(len(data)), Total: int64(len(data)),
	}, dst, func(done, total int64) {
		progressCalls++
		if done < lastDone || done > total || total != int64(len(data)) {
			t.Errorf("客户端进度异常：done=%d last=%d total=%d", done, lastDone, total)
		}
		lastDone = done
	})
	if err != nil {
		t.Fatalf("多路下载失败：%v", err)
	}
	if sum != "" {
		t.Errorf("多路乱序写盘应返回空流式摘要交由上层读盘校验，实际 %q", sum)
	}
	if maxInFlight.Load() < 2 || rangeReqs.Load() < 4 {
		t.Fatalf("应并发发起多路 Range 请求：maxInFlight=%d rangeReqs=%d", maxInFlight.Load(), rangeReqs.Load())
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("多路下载文件内容不一致：%d 字节 err=%v", len(got), err)
	}
	if lastDone != int64(len(data)) || progressCalls == 0 {
		t.Fatalf("最终进度不对：lastDone=%d calls=%d", lastDone, progressCalls)
	}
	for _, tmp := range []string{dst + ".part", dst + ".state"} {
		if _, err := os.Stat(tmp); !os.IsNotExist(err) {
			t.Errorf("完成后应清理临时文件 %s", tmp)
		}
	}
	// 服务端进度同样严格单调并在全部覆盖后触发 DownloadComplete。
	s.rec.mu.Lock()
	var prevSrv int64
	var completeCount int
	for _, e := range s.rec.events {
		switch e.Kind {
		case DownloadProgress:
			if e.Position < prevSrv || e.Position > int64(len(data)) {
				t.Errorf("服务端进度回退或越界：pos=%d prev=%d", e.Position, prevSrv)
			}
			prevSrv = e.Position
		case DownloadComplete:
			completeCount++
		}
	}
	s.rec.mu.Unlock()
	if prevSrv != int64(len(data)) || completeCount != 1 {
		t.Fatalf("服务端进度或完成事件不对：prevSrv=%d complete=%d", prevSrv, completeCount)
	}

	// 已下载完整的文件再次调用应直接返回，不向服务端发请求。
	before := rangeReqs.Load()
	if _, err := c.DownloadWithHash(context.Background(), Part{URL: s.link.BundleURL(), Size: int64(len(data))}, dst, nil); err != nil {
		t.Fatalf("已完成文件重复调用不应报错：%v", err)
	}
	if rangeReqs.Load() != before {
		t.Fatalf("已完成文件不应再发请求：新增 %d 次", rangeReqs.Load()-before)
	}
}

// 某一路连接极慢时，其他下完的 worker 必须主动劈分窃取它的剩余区间，避免被单条慢连接拖死。
func TestParallelDownloadWorkStealing(t *testing.T) {
	data := make([]byte, 2<<20) // 2MB
	rand.Read(data)
	var totalReqs atomic.Int32
	s, dir := startSizedServer(t, data, func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := totalReqs.Add(1)
			if n == 1 {
				// 第 1 路故意缓慢（逐 4KB 停顿），迫使其他 3 路下完后多次劈分窃取它的尾段。
				start, _ := parseRangeHeader(r.Header.Get("Range"))
				var end int64 = int64(len(data)) - 1
				_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end)
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
				w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
				w.WriteHeader(http.StatusPartialContent)
				flusher, _ := w.(http.Flusher)
				for off := start; off <= end; off += 4096 {
					select {
					case <-r.Context().Done():
						return
					case <-time.After(30 * time.Millisecond):
					}
					hi := min(off+4096, end+1)
					if _, err := w.Write(data[off:hi]); err != nil {
						return
					}
					if flusher != nil {
						flusher.Flush()
					}
				}
				return
			}
			inner.ServeHTTP(w, r)
		})
	})

	c := newParallelClient(t, s.link)
	dst := filepath.Join(dir, "stolen")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Download(ctx, Part{URL: s.link.BundleURL(), Size: int64(len(data))}, dst, nil); err != nil {
		t.Fatalf("工作窃取下载失败：%v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("工作窃取拼接结果不一致：%d 字节 err=%v", len(got), err)
	}
	if totalReqs.Load() <= 4 {
		t.Fatalf("应发生工作窃取（请求数应大于初始 4 路），实际 %d 次", totalReqs.Load())
	}
}

// 多路下载中途被取消或断连重启：未完成时不生成正式目标文件（保留 .part 和 .state）；
// 重新调用时从 .state 续传，只补下载剩余区间，首帧进度直接反映已有字节，拼出完整一致的文件。
func TestParallelDownloadInterruptAndResume(t *testing.T) {
	data := make([]byte, 2<<20) // 2MB
	rand.Read(data)
	var phase atomic.Int32
	phase.Store(1)
	var dropOnce atomic.Int32
	var reqMu sync.Mutex
	var phase2Ranges []byteSpan
	s, dir := startSizedServer(t, data, func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// 模拟第 1 个分片发一半就断开，验证自动重连续传。
			if dropOnce.Add(1) == 1 && r.Header.Get("Range") != "" {
				var start, end int64
				_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end)
				hj, _ := w.(http.Hijacker)
				conn, buf, _ := hj.Hijack()
				chunk := min(end-start+1, 64<<10)
				fmt.Fprintf(buf, "HTTP/1.1 206 Partial Content\r\nContent-Range: bytes %d-%d/%d\r\nContent-Length: %d\r\n\r\n",
					start, end, len(data), end-start+1)
				buf.Write(data[start : start+chunk])
				buf.Flush()
				conn.Close()
				return
			}
			if phase.Load() == 2 {
				var start, end int64
				if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end); err == nil {
					reqMu.Lock()
					phase2Ranges = append(phase2Ranges, byteSpan{start: start, end: end + 1})
					reqMu.Unlock()
				}
			}
			inner.ServeHTTP(w, r)
		})
	})

	c := newParallelClient(t, s.link)
	dst := filepath.Join(dir, "resumed")

	// 第 1 次：下到 512KB 以上后主动取消，模拟 Ctrl+C 中断。
	ctx1, cancel1 := context.WithCancel(context.Background())
	err := c.Download(ctx1, Part{URL: s.link.BundleURL(), Size: int64(len(data))}, dst, func(done, total int64) {
		if done >= 512<<10 {
			cancel1()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后应返回 context.Canceled，实际：%v", err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatal("未完成时绝不能提前生成正式目标文件")
	}
	if _, err := os.Stat(dst + ".part"); err != nil {
		t.Fatalf("中断后应保留 .part：%v", err)
	}
	rawState, err := os.ReadFile(dst + ".state")
	if err != nil {
		t.Fatalf("中断后应保留 .state：%v", err)
	}
	var saved rangeState
	if err := json.Unmarshal(rawState, &saved); err != nil {
		t.Fatalf("解析 .state 失败：%v", err)
	}
	var savedDone int64
	for _, r := range saved.Ranges {
		savedDone += r.Done
	}
	if savedDone < 512<<10 || savedDone >= int64(len(data)) {
		t.Fatalf("断点状态应记录已落盘字节：savedDone=%d", savedDone)
	}

	// 第 2 次：从断点续传，只请求剩余未完成区间（绝不重请已完成字节），首帧进度精确等于断点字节。
	phase.Store(2)
	var firstProgress int64 = -1
	if err := c.Download(context.Background(), Part{URL: s.link.BundleURL(), Size: int64(len(data))}, dst, func(done, total int64) {
		if firstProgress < 0 {
			firstProgress = done
		}
	}); err != nil {
		t.Fatalf("断点续传失败：%v", err)
	}
	if firstProgress != savedDone {
		t.Fatalf("续传首帧进度应等于 .state 已落盘字节：got=%d want=%d", firstProgress, savedDone)
	}
	reqMu.Lock()
	reqs := append([]byteSpan(nil), phase2Ranges...)
	reqMu.Unlock()
	if len(reqs) == 0 {
		t.Fatal("续传应发出剩余区间的 Range 请求")
	}
	var covered byteSet
	for _, req := range reqs {
		for _, r := range saved.Ranges {
			doneEnd := r.Start + r.Done
			if req.start < doneEnd && req.end > r.Start {
				t.Fatalf("续传重复请求了已完成区间：req=[%d,%d) done=[%d,%d)", req.start, req.end, r.Start, doneEnd)
			}
		}
		covered.add(req.start, req.end)
	}
	if covered.total != int64(len(data))-savedDone {
		t.Fatalf("续传请求的唯一字节数应恰好覆盖剩余部分：got=%d want=%d", covered.total, int64(len(data))-savedDone)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("续传拼接内容不一致：%d 字节 err=%v", len(got), err)
	}
	for _, tmp := range []string{dst + ".part", dst + ".state"} {
		if _, err := os.Stat(tmp); !os.IsNotExist(err) {
			t.Errorf("续传完成后应清理 %s", tmp)
		}
	}
}

// 服务端不支持 Range（返回 200 OK）时，必须平滑退回单连接下载并清理临时文件；
// 服务端返回错误大小（errSize）或遇到损坏的 .state 时，分别立即失败删临时文件 / 自动丢弃坏状态重下。
func TestParallelDownloadFallbackAndErrors(t *testing.T) {
	data := make([]byte, 512<<10)
	rand.Read(data)

	// 1. 服务端忽略 Range 返回 200 OK：自动退回单线程完成。
	noRange := httptestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	})
	link1, _ := crypto.NewLink("127.0.0.1", noRange.port)
	c1 := NewClient(link1, 5*time.Second, t.Logf)
	c1.Connections = 4
	c1.MinParallelSize = 64 << 10
	dst1 := filepath.Join(t.TempDir(), "fallback")
	if err := c1.Download(context.Background(), Part{URL: noRange.url, Size: int64(len(data))}, dst1, nil); err != nil {
		t.Fatalf("不支持 206 时应自动回退单线程成功：%v", err)
	}
	got1, _ := os.ReadFile(dst1)
	if !bytes.Equal(got1, data) {
		t.Fatal("回退单线程下载内容不一致")
	}
	for _, tmp := range []string{dst1 + ".part", dst1 + ".state"} {
		if _, err := os.Stat(tmp); !os.IsNotExist(err) {
			t.Errorf("回退后应清理 %s", tmp)
		}
	}

	// 2. 服务端 Content-Range 总大小与计划不符：立即报 errSize，删掉 .part/.state，不重试。
	var badReqs atomic.Int32
	badSize := httptestServer(t, func(w http.ResponseWriter, r *http.Request) {
		badReqs.Add(1)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-1023/%d", len(data)+100))
		w.Header().Set("Content-Length", "1024")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data[:1024])
	})
	link2, _ := crypto.NewLink("127.0.0.1", badSize.port)
	c2 := NewClient(link2, 5*time.Second, t.Logf)
	c2.Connections = 4
	c2.MinParallelSize = 64 << 10
	dst2 := filepath.Join(t.TempDir(), "badsize")
	err := c2.Download(context.Background(), Part{URL: badSize.url, Size: int64(len(data))}, dst2, nil)
	if !errors.Is(err, errSize) {
		t.Fatalf("大小不符应返回 errSize，实际：%v", err)
	}
	for _, p := range []string{dst2, dst2 + ".part", dst2 + ".state"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("大小不符时应删掉 %s", p)
		}
	}
	if badReqs.Load() > 4 {
		t.Fatalf("大小不符不应重试，实际请求 %d 次", badReqs.Load())
	}

	// 3. 损坏的 .state 文件：自动忽略并从头完整下载。
	s3, dir3 := startSizedServer(t, data, nil)
	dst3 := filepath.Join(dir3, "corrupt-state")
	os.WriteFile(dst3+".part", make([]byte, len(data)), 0o600)
	os.WriteFile(dst3+".state", []byte("{broken json"), 0o600)
	c3 := newParallelClient(t, s3.link)
	if err := c3.Download(context.Background(), Part{URL: s3.link.BundleURL(), Size: int64(len(data))}, dst3, nil); err != nil {
		t.Fatalf("损坏的 .state 应自动重建并下载成功：%v", err)
	}
	got3, _ := os.ReadFile(dst3)
	if !bytes.Equal(got3, data) {
		t.Fatal("重建状态后下载内容不一致")
	}

	// 4. 本地目标路径是目录（写盘失败）：立刻失败，不发起网络请求也不退避重试。
	dirTarget := filepath.Join(dir3, "isdir")
	os.MkdirAll(dirTarget, 0o700)
	start := time.Now()
	if err := c3.Download(context.Background(), Part{URL: s3.link.BundleURL(), Size: int64(len(data))}, dirTarget, nil); err == nil {
		t.Fatal("目标路径为目录时应失败")
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("本地写盘错误不应退避重试，耗时 %v", time.Since(start))
	}
}

// 服务端区间集合与 Range 头解析单元测试：验证乱序插入、重叠合并、重复区间幂等以及开/闭区间区分。
func TestByteSetMergeAndParseRange(t *testing.T) {
	var bs byteSet
	if got := bs.add(100, 100); got != 0 {
		t.Fatalf("空区间不应计字节：%d", got)
	}
	if got := bs.add(200, 100); got != 0 {
		t.Fatalf("倒置区间不应计字节：%d", got)
	}
	// 先插入后段，再在前面插入不相邻段（回归测试：不能覆盖切片原元素）
	if got := bs.add(200, 300); got != 100 {
		t.Fatalf("add [200,300) = %d, want 100", got)
	}
	if got := bs.add(0, 50); got != 150 || len(bs.spans) != 2 {
		t.Fatalf("add [0,50) = %d spans=%v", got, bs.spans)
	}
	// 相邻拼接 [50, 100)
	if got := bs.add(50, 100); got != 200 || len(bs.spans) != 2 {
		t.Fatalf("add [50,100) = %d spans=%v", got, bs.spans)
	}
	// 跨段桥接 [80, 220) 合并成单一区间 [0, 300)
	if got := bs.add(80, 220); got != 300 || len(bs.spans) != 1 || bs.spans[0] != (byteSpan{0, 300}) {
		t.Fatalf("add [80,220) = %d spans=%v", got, bs.spans)
	}
	// 重复子区间完全幂等
	if got := bs.add(120, 180); got != 300 || len(bs.spans) != 1 {
		t.Fatalf("重复区间不应改变覆盖量：%d spans=%v", got, bs.spans)
	}

	cases := []struct {
		header string
		start  int64
		open   bool
	}{
		{"", 0, true},
		{"bytes=1024-", 1024, true},
		{"bytes=1024-2047", 1024, false},
		{"bytes=0-0", 0, false},
		{"bytes=0-100, 200-300", 0, true},
		{"bytes=-500", 0, true},
		{"invalid", 0, true},
	}
	for _, tc := range cases {
		s, open := parseRangeHeader(tc.header)
		if s != tc.start || open != tc.open {
			t.Errorf("parseRangeHeader(%q) = (%d, %v), want (%d, %v)", tc.header, s, open, tc.start, tc.open)
		}
	}
}

// 单路连接静默卡死（触发 ReadTimeout）时能自动断开、重连并完整恢复。
func TestParallelDownloadStallRecovery(t *testing.T) {
	data := make([]byte, 512<<10)
	rand.Read(data)

	var reqCount atomic.Int32
	s, dir := startSizedServer(t, data, func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if reqCount.Add(1) == 1 && r.Header.Get("Range") != "" {
				var start, end int64
				_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end)
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
				w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(data[start : start+8192])
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				<-r.Context().Done()
				return
			}
			inner.ServeHTTP(w, r)
		})
	})

	c := newParallelClient(t, s.link)
	c.ReadTimeout = 120 * time.Millisecond
	dst := filepath.Join(dir, "stall-recovered")
	if err := c.Download(context.Background(), Part{URL: s.link.BundleURL(), Size: int64(len(data))}, dst, nil); err != nil {
		t.Fatalf("单路卡死后应自动恢复完成：%v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("恢复后文件内容不一致：%d 字节 err=%v", len(got), err)
	}
}

// 某路出错进入退避睡眠期间，若其余活跃 worker 接管并下完整个文件，doneCh 必须立即唤醒睡眠中的 worker 退出。
func TestParallelDownloadDoneWakeup(t *testing.T) {
	data := make([]byte, 512<<10)
	rand.Read(data)

	var reqCount atomic.Int32
	s, dir := startSizedServer(t, data, func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := reqCount.Add(1)
			if n == 1 && r.Header.Get("Range") != "" {
				// 第 1 路写 8KB 后立刻断连，让该 worker 释放区间并进入 1s 退避睡眠。
				var start, end int64
				_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end)
				hj, _ := w.(http.Hijacker)
				conn, buf, _ := hj.Hijack()
				fmt.Fprintf(buf, "HTTP/1.1 206 Partial Content\r\nContent-Range: bytes %d-%d/%d\r\nContent-Length: %d\r\n\r\n",
					start, end, len(data), end-start+1)
				buf.Write(data[start : start+8192])
				buf.Flush()
				conn.Close()
				return
			}
			if n == 2 {
				// 第 2 路稍慢 50ms，保证第 1 路释放区间时仍有存活 worker 立即接手并完成全文件。
				time.Sleep(50 * time.Millisecond)
			}
			inner.ServeHTTP(w, r)
		})
	})

	c := newParallelClient(t, s.link)
	dst := filepath.Join(dir, "done-wakeup")
	start := time.Now()
	if err := c.Download(context.Background(), Part{URL: s.link.BundleURL(), Size: int64(len(data))}, dst, nil); err != nil {
		t.Fatalf("其余 worker 接管后应完成下载：%v", err)
	}
	if elapsed := time.Since(start); elapsed >= 700*time.Millisecond {
		t.Fatalf("全部下完后应由 doneCh 立即唤醒退避中的 worker，不应干等 1s 退避，实际耗时 %v", elapsed)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("接管完成后内容不一致：%d 字节 err=%v", len(got), err)
	}
}

// 兼容性与极端恢复边界：
// 1. 本地已有单连接留下的半截目标文件：直接沿单连接续传（不丢弃已有字节，不建 .part/.state）；
// 2. Connections=1 显式强制单连接模式：即使超过阈值也走单连接并返回流式 SHA-256；
// 3. 进程在 .state 全部写满后、原子改名前崩溃：重启后零网络请求直接改名完成并清理 .state。
func TestParallelDownloadSingleStreamCompatAndCrashRecovery(t *testing.T) {
	data := make([]byte, 512<<10)
	rand.Read(data)
	wantSum := sha256.Sum256(data)
	wantHex := hex.EncodeToString(wantSum[:])
	var reqs atomic.Int32
	var lastRange atomic.Value
	s, dir := startSizedServer(t, data, func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqs.Add(1)
			lastRange.Store(r.Header.Get("Range"))
			inner.ServeHTTP(w, r)
		})
	})

	// 1. 已有单连接半截目标文件：继续走单连接从断点续传。
	dst1 := filepath.Join(dir, "legacy-partial")
	partial := 128 << 10
	if err := os.WriteFile(dst1, data[:partial], 0o600); err != nil {
		t.Fatal(err)
	}
	c := newParallelClient(t, s.link)
	if _, err := c.DownloadWithHash(context.Background(), Part{URL: s.link.BundleURL(), Size: int64(len(data))}, dst1, nil); err != nil {
		t.Fatalf("已有单连接半截文件续传失败：%v", err)
	}
	if reqs.Load() != 1 || lastRange.Load() != fmt.Sprintf("bytes=%d-", partial) {
		t.Fatalf("应仅发 1 次单连接续传请求 bytes=%d-，实际 reqs=%d range=%v", partial, reqs.Load(), lastRange.Load())
	}
	got1, _ := os.ReadFile(dst1)
	if !bytes.Equal(got1, data) {
		t.Fatal("单连接续传结果不一致")
	}

	// 2. Connections=1 强制单连接并返回流式摘要。
	reqs.Store(0)
	cSingle := NewClient(s.link, 5*time.Second, t.Logf)
	cSingle.Connections = 1
	cSingle.MinParallelSize = 64 << 10
	t.Cleanup(cSingle.http.CloseIdleConnections)
	dst2 := filepath.Join(dir, "forced-single")
	sum, err := cSingle.DownloadWithHash(context.Background(), Part{URL: s.link.BundleURL(), Size: int64(len(data))}, dst2, nil)
	if err != nil {
		t.Fatalf("Connections=1 下载失败：%v", err)
	}
	if reqs.Load() != 1 || sum != wantHex {
		t.Fatalf("Connections=1 应只发 1 次请求并返回正确流式摘要：reqs=%d sum=%q want=%q", reqs.Load(), sum, wantHex)
	}

	// 3. 模拟全部区间已落盘但原子改名前崩溃：零网络请求直接完成改名并删 .state。
	reqs.Store(0)
	dst3 := filepath.Join(dir, "crash-before-rename")
	if err := os.WriteFile(dst3+".part", data, 0o600); err != nil {
		t.Fatal(err)
	}
	rawState, _ := json.Marshal(rangeState{
		Size: int64(len(data)),
		Ranges: []rangeTask{
			{Start: 0, Done: 256 << 10, End: 256 << 10},
			{Start: 256 << 10, Done: 256 << 10, End: 512 << 10},
		},
	})
	if err := os.WriteFile(dst3+".state", rawState, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Download(context.Background(), Part{URL: s.link.BundleURL(), Size: int64(len(data))}, dst3, nil); err != nil {
		t.Fatalf("改名前崩溃恢复失败：%v", err)
	}
	if reqs.Load() != 0 {
		t.Fatalf("已全部写满的 .part/.state 恢复不应发起网络请求，实际 %d 次", reqs.Load())
	}
	got3, _ := os.ReadFile(dst3)
	if !bytes.Equal(got3, data) {
		t.Fatal("改名前崩溃恢复内容不一致")
	}
	for _, tmp := range []string{dst3 + ".part", dst3 + ".state"} {
		if _, err := os.Stat(tmp); !os.IsNotExist(err) {
			t.Errorf("恢复完成后应清理 %s", tmp)
		}
	}
}

// DH-20：并发持久化多路下载断点时按单调序号串行落盘（旧快照绝不覆盖新快照、不残留临时文件），
// 并在落盘失败时返回错误且记录节流日志。
func TestParallelPersistSerializesAndLogsFailure(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "bundle.state")
	var logs []string
	var logMu sync.Mutex
	logf := func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	sched := newRangeScheduler(1024, 2, []*rangeTask{{Start: 0, Done: 0, End: 1024}}, 0, statePath, nil, logf)

	// 先落盘序号 10 的较新快照，再提交序号 5 的较旧快照：不得倒退。
	if err := sched.saveSnapshot(10, []rangeTask{{Start: 0, Done: 800, End: 1024}}); err != nil {
		t.Fatalf("保存新快照失败：%v", err)
	}
	if err := sched.saveSnapshot(5, []rangeTask{{Start: 0, Done: 100, End: 1024}}); err != nil {
		t.Fatalf("跳过旧快照不应报错：%v", err)
	}
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var st rangeState
	if err := json.Unmarshal(raw, &st); err != nil || len(st.Ranges) != 1 || st.Ranges[0].Done != 800 {
		t.Fatalf("旧快照绝不能覆盖新快照：got=%+v err=%v", st, err)
	}

	// 并发大量写入不应产生竞态或残留临时文件。
	var wg sync.WaitGroup
	for i := 1; i <= 16; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_ = sched.saveSnapshot(uint64(10+n), []rangeTask{{Start: 0, Done: int64(800 + n), End: 1024}})
		}(i)
	}
	wg.Wait()
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "bundle.state" {
			t.Errorf("并发保存后残留临时文件：%s", e.Name())
		}
	}

	// 目标父目录不存在时，persist 返回错误并记录告警日志。
	badSched := newRangeScheduler(1024, 1, []*rangeTask{{Start: 0, Done: 64, End: 1024}}, 64, filepath.Join(dir, "missing", "x.state"), nil, logf)
	if err := badSched.persist(); err == nil {
		t.Fatal("写入不存在目录的断点文件必须返回错误")
	}
	logMu.Lock()
	gotLogs := len(logs)
	logMu.Unlock()
	if gotLogs == 0 {
		t.Fatal("断点写入失败时应通过 logf 记录告警日志")
	}
}
