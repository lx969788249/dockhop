package transfer

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/lx969788249/dockhop/internal/crypto"
)

// Client 是新服务器上的下载客户端，从一条链接对应的旧服务器下载。
type Client struct {
	link crypto.Link
	http *http.Client
	// Retries 是没有进展时下载中断自动续传的最大连续次数；有进展时清零。
	Retries int
	// ReadTimeout 是下载期间一直收不到任何字节时的卡死超时（为 0 时默认 60 秒）。
	ReadTimeout time.Duration
	// Connections 是大文件并发下载的连接数（为 0 时默认 4；设为 1 时仅用单连接）。
	Connections int
	// MinParallelSize 是启用多路并发下载的最小文件体积（为 0 时默认 32MB）。
	MinParallelSize int64
	logf            func(string, ...any)
}

// NewClient 创建下载客户端。connectTimeout 是连接旧服务器的超时时间：连不上时要很快说明
// 原因，不能重试好几分钟。
func NewClient(link crypto.Link, connectTimeout time.Duration, logf func(string, ...any)) *Client {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Client{link: link, http: httpClient(link, connectTimeout), Retries: 20, logf: logf}
}

// httpClient 是连接旧服务器用的 HTTPS 客户端：按链接里的密钥核对旧服务器的证书（见
// crypto.Link.ClientTLS）。
func httpClient(link crypto.Link, connectTimeout time.Duration) *http.Client {
	return &http.Client{Transport: &http.Transport{
		Proxy:                 nil, // 两台服务器直连，不走代理
		DialContext:           (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       link.ClientTLS(),
		TLSHandshakeTimeout:   connectTimeout,
		ResponseHeaderTimeout: 2 * time.Minute,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       30 * time.Second,
	}}
}

// ConnError 说明为什么连不上旧服务器，以及怎么处理。
type ConnError struct {
	Reason string
	Hint   string
	Err    error
}

func (e *ConnError) Error() string { return e.Reason }
func (e *ConnError) Unwrap() error { return e.Err }

// ErrNoPlan 表示旧服务器有迁移包，但没有提供迁移计划（v1.1.6 之前的版本生成计划失败时会这样）。
var ErrNoPlan = errors.New("旧服务器没有提供迁移计划")

// explain 把连接错误换成大白话。
func explain(link crypto.Link, err error) error {
	where := fmt.Sprintf("旧服务器 %s 的端口 %d", link.Host, link.Port)
	firewall := fmt.Sprintf("在旧服务器的云服务器安全组和防火墙里放行 TCP %d 端口（例如 ufw allow %d/tcp），然后重新运行", link.Port, link.Port)
	var ne net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, crypto.ErrWrongServer), errors.Is(err, http.ErrSchemeMismatch):
		// 证书对不上，或者对方根本不是 HTTPS：这个端口上不是这次的迁出。
		return &ConnError{Reason: "连上的不是这次迁出：" + where + " 和链接对不上",
			Hint: "旧服务器上的迁出可能已经结束或重新运行过；请用旧服务器上最新显示的链接", Err: err}
	case errors.Is(err, syscall.ECONNREFUSED):
		return &ConnError{Reason: "连接被拒绝：" + where + " 拒绝连接",
			Hint: "确认旧服务器上的 DockHop 迁出还在运行（没有按回车结束），并" + firewall, Err: err}
	case errors.As(err, &ne) && ne.Timeout():
		return &ConnError{Reason: "连接超时：连接" + where + " 超时",
			Hint: firewall + "；也请确认链接里的地址是旧服务器的公网地址", Err: err}
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return &ConnError{Reason: "网络不通：到旧服务器 " + link.Host + " 的网络不可达",
			Hint: "确认链接里的地址是旧服务器的公网地址，两台服务器之间网络是通的", Err: err}
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return &ConnError{Reason: "找不到旧服务器的地址 " + link.Host, Hint: "确认链接完整、地址没有写错", Err: err}
	}
	return &ConnError{Reason: fmt.Sprintf("连接旧服务器 %s 的端口 %d 失败：%v", link.Host, link.Port, err), Hint: firewall, Err: err}
}

func statusError(link crypto.Link, code int) error {
	if code == http.StatusNotFound {
		// 证书已经对上了（密钥没错），只是下载口令不对：链接被改动过。
		return &ConnError{Reason: "链接里的下载地址不对（旧服务器返回 404）",
			Hint: "可能复制时改动了字符，请完整复制旧服务器上显示的链接"}
	}
	return &ConnError{Reason: fmt.Sprintf("旧服务器 %s 返回 HTTP %d", link.Host, code), Hint: "确认链接完整，并且旧服务器上的迁出还在运行"}
}

// FetchPlan 下载加密的迁移计划（很小）。旧服务器没有提供时返回 ErrNoPlan。
// 与 Download 一样对正文读取做无进展超时与总时限保护，避免收到响应头后连接卡死导致迁入一直挂起。
func (c *Client) FetchPlan(ctx context.Context) ([]byte, error) {
	stall := cmp.Or(c.ReadTimeout, 60*time.Second)
	totalLimit := max(stall*4, 2*time.Minute)
	if c.ReadTimeout > 0 && c.ReadTimeout < time.Second {
		totalLimit = max(stall*10, 5*time.Second)
	}
	reqCtx, cancel := context.WithTimeout(ctx, totalLimit)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.link.PlanURL(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, explain(c.link, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// 区分“计划没生成”和“整个迁移不存在”：迁移包还在就只是没有计划。
		if c.bundleExists(ctx) {
			return nil, ErrNoPlan
		}
		return nil, statusError(c.link, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, statusError(c.link, resp.StatusCode)
	}
	return readAllWithStall(ctx, reqCtx, cancel, io.LimitReader(resp.Body, 64<<20), stall)
}

func readAllWithStall(outer, reqCtx context.Context, cancel context.CancelFunc, r io.Reader, stall time.Duration) ([]byte, error) {
	timer := time.AfterFunc(stall, cancel)
	defer timer.Stop()
	var out bytes.Buffer
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			timer.Reset(stall)
			out.Write(buf[:n])
		}
		if err == io.EOF {
			return out.Bytes(), nil
		}
		if err != nil {
			if outer.Err() == nil && reqCtx.Err() != nil {
				return nil, fmt.Errorf("读取迁移计划超时（连接卡住，%s没有收到数据）", stall)
			}
			return nil, err
		}
	}
}

func (c *Client) bundleExists(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, c.link.BundleURL(), nil)
	if err != nil {
		return false
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// Part 是要下载的一个文件，以及它在这一轮下载里的位置：旧服务器据此显示总的下载进度。
type Part struct {
	URL    string // link.BundleURL() 或 link.ImageURL(文件名)
	Size   int64  // 文件应有的大小（迁移计划里记的，经过认证）；0 表示不知道
	Before int64  // 这一轮里排在它前面的文件合计多少字节
	Total  int64  // 这一轮一共要下载多少字节；0 表示只看这一个文件
}

// errSize 表示旧服务器发来的文件大小和迁移计划里记的不一样：不是要下载的那个文件。
var errSize = errors.New("旧服务器发来的文件大小和迁移计划里记的不一样")

// localFileError 表示本地写盘/打开/截断失败（如磁盘空间不足、权限错误），重试没有意义。
type localFileError struct{ err error }

func (e *localFileError) Error() string { return e.err.Error() }
func (e *localFileError) Unwrap() error { return e.err }

// streamHash 在从零开始的下载（含中途断线续传）中同步累加 SHA-256，省去下完后再全盘重读一遍。
// 若文件下载前本地已有残留字节，则保持无效，交给上层在核对时读盘校验。
type streamHash struct {
	h hash.Hash
	n int64
}

func (s *streamHash) reset() {
	s.h = sha256.New()
	s.n = 0
}

func (s *streamHash) invalidate() {
	s.h = nil
	s.n = 0
}

func (s *streamHash) write(p []byte) {
	if s.h != nil {
		s.h.Write(p)
		s.n += int64(len(p))
	}
}

func (s *streamHash) sum(total int64) string {
	if s.h == nil || s.n != total {
		return ""
	}
	return hex.EncodeToString(s.h.Sum(nil))
}

// Download 把旧服务器上的一个文件（迁移包或镜像文件）下载到 path。path 已经有一部分时
// 从断点继续；中途断开会自动续传，连续没有进展超过 Retries 次才放弃（只要有字节推进就清零计数）。
// progress 收到这个文件已经下载的字节数和它的大小。
func (c *Client) Download(ctx context.Context, part Part, path string, progress func(done, total int64)) error {
	_, err := c.DownloadWithHash(ctx, part, path, progress)
	return err
}

// DownloadWithHash 与 Download 相同，并在单路完整覆盖 0..total 时一并返回文件的十六进制 SHA-256；
// 大文件（>= MinParallelSize 且已知大小）默认启用多路并发分片下载，完成后返回空摘要由上层读盘校验。
func (c *Client) DownloadWithHash(ctx context.Context, part Part, path string, progress func(done, total int64)) (string, error) {
	if st, err := os.Stat(path); err == nil {
		if st.IsDir() {
			return "", &localFileError{&os.PathError{Op: "open", Path: path, Err: syscall.EISDIR}}
		}
		if part.Size > 0 && st.Size() == part.Size {
			removePartFiles(path)
			if progress != nil {
				progress(part.Size, part.Size)
			}
			return "", nil
		}
		if st.Size() > 0 {
			// 本地已有单连接留下的未完文件：直接沿单连接续传完，避免浪费已有字节。
			return c.downloadSingle(ctx, part, path, progress)
		}
	}
	conns := cmp.Or(c.Connections, defaultConnections)
	minSize := cmp.Or(c.MinParallelSize, defaultMinParallelSize)
	if conns > 1 && part.Size >= minSize && part.Size >= int64(conns) {
		err := c.downloadParallel(ctx, part, path, conns, progress)
		if err == nil {
			return "", nil
		}
		if !errors.Is(err, errNoRange) {
			return "", err
		}
		c.logf("旧服务器不支持分片下载，自动改用单连接下载")
	}
	return c.downloadSingle(ctx, part, path, progress)
}

func (c *Client) downloadSingle(ctx context.Context, part Part, path string, progress func(done, total int64)) (string, error) {
	failures := 0
	var prevDone int64
	if st, err := os.Stat(path); err == nil {
		prevDone = st.Size()
	}
	var sh streamHash
	for {
		done, total, err := c.downloadOnce(ctx, part, path, &sh, progress)
		if err == nil && done == total {
			return sh.sum(total), nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if errors.Is(err, errSize) {
			_ = os.Remove(path)
			return "", err
		}
		var le *localFileError
		if errors.As(err, &le) {
			return "", err // 本地磁盘错误（如空间满、权限不足）：立即失败，不再退避重试
		}
		var ce *ConnError
		if errors.As(err, &ce) && done == 0 {
			return "", err // 一开始就连不上：马上说明原因
		}
		if done > prevDone {
			prevDone = done
			failures = 0
		}
		failures++
		if failures > c.Retries {
			if err == nil {
				err = fmt.Errorf("下载不完整（%d/%d 字节）", done, total)
			}
			return "", fmt.Errorf("下载多次中断，已放弃：%w", err)
		}
		wait := min(failures, 10)
		c.logf("下载中断（已下载 %d 字节）：%v，%d 秒后从断点继续", done, err, wait)
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Duration(wait) * time.Second):
		}
	}
}

func (c *Client) downloadOnce(ctx context.Context, part Part, path string, sh *streamHash, progress func(done, total int64)) (int64, int64, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, 0, &localFileError{err}
	}
	defer f.Close()
	have, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, 0, &localFileError{err}
	}
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stall := cmp.Or(c.ReadTimeout, 60*time.Second)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, part.URL, nil)
	if err != nil {
		return have, 0, err
	}
	if part.Total > 0 {
		req.Header.Set(BeforeHeader, strconv.FormatInt(part.Before, 10))
		req.Header.Set(TotalHeader, strconv.FormatInt(part.Total, 10))
	}
	if have > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return have, 0, explain(c.link, err)
	}
	defer resp.Body.Close()
	var total int64
	switch resp.StatusCode {
	case http.StatusOK:
		// 服务器不认断点（或是从头开始）：从头写。
		if err := f.Truncate(0); err != nil {
			return 0, 0, &localFileError{err}
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return 0, 0, &localFileError{err}
		}
		have = 0
		sh.reset()
		total = resp.ContentLength
	case http.StatusPartialContent:
		var start, end int64
		if _, err := fmt.Sscanf(resp.Header.Get("Content-Range"), "bytes %d-%d/%d", &start, &end, &total); err != nil || start != have {
			return have, 0, fmt.Errorf("旧服务器返回的续传位置不对：%q", resp.Header.Get("Content-Range"))
		}
		if sh.h != nil && sh.n != have {
			sh.invalidate()
		}
	case http.StatusRequestedRangeNotSatisfiable:
		// 已经下载完整了（或者本地文件比服务器上的还大，说明不是同一个包）。
		var size int64
		if _, err := fmt.Sscanf(resp.Header.Get("Content-Range"), "bytes */%d", &size); err == nil && size == have &&
			(part.Size == 0 || size == part.Size) {
			if progress != nil {
				progress(have, have)
			}
			return have, have, nil
		}
		if err := f.Truncate(0); err != nil {
			return 0, 0, &localFileError{err}
		}
		sh.invalidate()
		return 0, 0, errors.New("本地已有的下载文件和旧服务器上的对不上，重新下载")
	default:
		return have, 0, statusError(c.link, resp.StatusCode)
	}
	// 大小以迁移计划为准：旧服务器（或网络上的设备）说的大小不对，或者发来的数据比应有的多，
	// 都不是要下载的那个文件，不能一直往磁盘里写。
	if part.Size > 0 {
		if total >= 0 && total != part.Size {
			return have, 0, errSize
		}
		total = part.Size
	}
	if progress != nil {
		progress(have, total)
	}
	// 长时间收不到任何数据时主动断开，交给外层从断点重连（防止 NAT/防火墙静默丢连接后永久卡死）。
	timer := time.AfterFunc(stall, cancel)
	defer timer.Stop()
	buf := make([]byte, 256<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if part.Size > 0 && have+int64(n) > part.Size {
			return have, total, errSize
		}
		if n > 0 {
			timer.Reset(stall)
			if _, err := f.Write(buf[:n]); err != nil {
				return have, total, &localFileError{err} // 写盘失败（磁盘满等），续传也没用
			}
			sh.write(buf[:n])
			have += int64(n)
			if progress != nil {
				progress(have, total)
			}
		}
		if rerr == io.EOF {
			return have, total, nil
		}
		if rerr != nil {
			if ctx.Err() == nil && reqCtx.Err() != nil {
				return have, total, fmt.Errorf("连接卡住（%s没有收到数据）", stall)
			}
			return have, total, rerr
		}
	}
}

// SendStatusQuiet 通知旧服务器迁入结果，最多等几秒；旧服务器已经关闭时忽略。
func SendStatusQuiet(ctx context.Context, link crypto.Link, st Status) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return SendStatus(ctx, link, st)
}

// 旧服务器 IdleLimit 没见到新服务器连过来（取迁移计划、下载、报到、报告迁入结果都算），就自动结束传输
// （迁出时的提示里写的“30 分钟”就是它）；新服务器迁入期间每隔 AliveEvery 报到一次（见 KeepAlive）。
// 报到的间隔比时限短得多，断一两次也不要紧。
const (
	IdleLimit  = 30 * time.Minute
	AliveEvery = 5 * time.Minute
)

// KeepAlive 由新服务器在迁入期间调用：每隔 every 向旧服务器报到一次，直到 ctx 结束。迁入时可能很久不用
// 下载（解开数据、拉镜像、启动容器），中途却还可能回来下载镜像，失败了还要用同一个链接重试：一直报到，旧服务器
// 就不会因为很久没连过来而结束传输。报到失败只写日志：旧服务器可能已经结束，不影响迁入。
func KeepAlive(ctx context.Context, link crypto.Link, every time.Duration, logf func(string, ...any)) {
	client := httpClient(link, 10*time.Second)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := sendAlive(ctx, client, link); err != nil {
			logf("向旧服务器报到失败（可能已经结束）：%v", err)
		}
	}
}

// sendAlive 向旧服务器报到一次。
func sendAlive(ctx context.Context, client *http.Client, link crypto.Link) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, link.AliveURL(), nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("旧服务器返回 HTTP %d", resp.StatusCode)
	}
	return nil
}
