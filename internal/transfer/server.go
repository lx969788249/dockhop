// Package transfer 负责两台服务器之间的传输：旧服务器上的下载服务，新服务器上的
// 下载（断点续传）和迁入结果通知。
package transfer

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lx969788249/dockhop/internal/crypto"
)

// Status 是新服务器迁入结束后发给旧服务器的结果。
type Status struct {
	Result  string `json:"result"` // success、partial（只迁入了一部分）或 failed
	Message string `json:"message,omitempty"`
}

// EventKind 是下载服务上发生的事。
type EventKind int

const (
	// DownloadProgress：新服务器在下载迁移包，Position 是已下载到的位置。
	DownloadProgress EventKind = iota
	// DownloadComplete：迁移包已经完整下载过一次。
	DownloadComplete
	// StatusReceived：收到了新服务器的迁入结果。
	StatusReceived
)

// Event 是下载服务通知调用方的一件事。
type Event struct {
	Kind     EventKind
	Position int64
	Size     int64
	Status   Status
	Remote   string
}

// Server 是旧服务器上的下载服务：只提供同一个随机路径下的迁移包、镜像文件和迁移计划，
// 并接收新服务器发来的迁入结果。支持断点续传。
type Server struct {
	link       crypto.Link
	prefix     string
	bundlePath string
	planPath   string
	images     map[string]string // 镜像文件名 → 路径
	size       int64
	notify     func(Event)
	logf       func(string, ...any)
	srv        *http.Server
	ln         net.Listener

	mu            sync.Mutex
	files         map[string]*byteSet // 每个文件已覆盖的字节区间（多路分片与重传下准确统计进度）
	reportedTotal int64               // 上次通知调用方的本轮总大小
	reportedPos   int64               // 同一轮下载里通知调用方的单调进度上限，防多路并发乱序回退
	complete      bool

	contactMu sync.Mutex
	contact   time.Time // 新服务器最后一次连过来的时间，见 LastContact
}

// 新服务器下载时带上这两个请求头：这一轮里排在这个文件前面的文件合计多少字节、这一轮
// 一共要下载多少字节。旧服务器据此显示一条总的下载进度，而不是每个文件从 0 重新开始。
const (
	BeforeHeader = "X-DockHop-Before"
	TotalHeader  = "X-DockHop-Total"
)

// Listen 从 port 开始找一个空闲端口监听（同时监听 IPv4 和 IPv6），最多往后找 50 个。
func Listen(port int) (net.Listener, int, error) {
	var lastErr error
	for p := port; p < port+50 && p <= 65535; p++ {
		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", p))
		if err == nil {
			return ln, p, nil
		}
		lastErr = err
	}
	return nil, 0, fmt.Errorf("端口 %d 往后的 50 个端口都被占用了（%v）", port, lastErr)
}

const (
	maxServerConns   = 64
	maxHeaderBytes   = 64 << 10
	logBurstPerMin   = 20
	logRepeatMinWait = time.Second
)

// NewServer 在 ln 上用 HTTPS 提供下载（证书见 crypto.Link.ServerTLS）。notify 收到下载进度
// 和迁入结果，可以为 nil。
func NewServer(ln net.Listener, link crypto.Link, bundlePath, planPath string, notify func(Event), logf func(string, ...any)) (*Server, error) {
	st, err := os.Stat(bundlePath)
	if err != nil {
		return nil, err
	}
	if notify == nil {
		notify = func(Event) {}
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	cfg, err := link.ServerTLS()
	if err != nil {
		return nil, err
	}
	ln = tls.NewListener(limitListener(ln, maxServerConns), cfg)
	prefix := "/" + link.Token + "/"
	s := &Server{link: link, prefix: prefix, bundlePath: bundlePath, planPath: planPath, size: st.Size(), notify: notify, logf: logf, ln: ln,
		files: map[string]*byteSet{}, contact: time.Now()}
	mux := http.NewServeMux()
	mux.HandleFunc(prefix+"bundle", s.contacted(s.serveBundle))
	mux.HandleFunc(prefix+"image/", s.contacted(s.serveImage))
	mux.HandleFunc(prefix+"plan", s.contacted(s.servePlan))
	mux.HandleFunc(prefix+"status", s.contacted(s.receiveStatus))
	mux.HandleFunc(prefix+"alive", s.contacted(alive))
	s.srv = &http.Server{
		Handler:           s.logged(mux),
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    maxHeaderBytes,
		// 连接层面的错误（扫描端口的程序常常握手到一半就断开）限速写进日志，不打到屏幕上，也防写爆磁盘。
		ErrorLog: log.New(&rateLimitedLog{logf: logf}, "", 0),
	}
	return s, nil
}

// rateLimitedLog 把下载服务自己的错误限速写进日志，防止公网端口扫描在迁移窗口内灌满磁盘。
type rateLimitedLog struct {
	mu      sync.Mutex
	logf    func(string, ...any)
	window  time.Time
	count   int
	last    time.Time
	dropped int
}

func (l *rateLimitedLog) Write(p []byte) (int, error) {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.window) >= time.Minute {
		l.window, l.count = now, 0
	}
	if l.count >= logBurstPerMin && now.Sub(l.last) < logRepeatMinWait {
		l.dropped++
		return len(p), nil
	}
	if l.dropped > 0 {
		l.logf("下载服务：（此前 1 秒内省略了 %d 条重复连接错误）", l.dropped)
		l.dropped = 0
	}
	l.count++
	l.last = now
	l.logf("下载服务：%s", strings.TrimSpace(string(p)))
	return len(p), nil
}

// limitListener 限制同时打开的 TCP 连接数，防止未认证扫描耗尽文件描述符导致新服务器连不上。
func limitListener(ln net.Listener, max int) net.Listener {
	return &connLimitListener{Listener: ln, sem: make(chan struct{}, max)}
}

type connLimitListener struct {
	net.Listener
	sem chan struct{}
}

func (l *connLimitListener) Accept() (net.Conn, error) {
	l.sem <- struct{}{}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &limitedConn{Conn: c, release: func() { <-l.sem }}, nil
}

type limitedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

// Serve 开始提供下载，直到 Shutdown。
func (s *Server) Serve() error {
	err := s.srv.Serve(s.ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown 停止下载服务。
func (s *Server) Shutdown(ctx context.Context) error { return s.srv.Shutdown(ctx) }

// LastContact 是新服务器最后一次连过来的时间：取迁移计划、下载（下载时每发出一块都算）、迁入期间报到
// （见 KeepAlive）、报告迁入结果；还没连过来时是下载服务建起来的时间。扫描端口的程序、路径不对的请求不算。
func (s *Server) LastContact() time.Time {
	s.contactMu.Lock()
	defer s.contactMu.Unlock()
	return s.contact
}

// contacted 包住给新服务器的请求（这次迁移的随机路径下的）：记下新服务器这时连过来了。
func (s *Server) contacted(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.touch()
		h(w, r)
	}
}

// touch 记下新服务器这时连过来了。
func (s *Server) touch() {
	s.contactMu.Lock()
	s.contact = time.Now()
	s.contactMu.Unlock()
}

// alive 是新服务器迁入期间的报到（见 KeepAlive）：记下它连过来了（见 contacted），别的什么都不做。
func alive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "", http.StatusMethodNotAllowed)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Size 是迁移包的大小。
func (s *Server) Size() int64 { return s.size }

// logged 记录每个请求，日志里把随机路径替换掉。
func (s *Server) logged(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.ReplaceAll(r.URL.Path, s.link.Token, "<口令>")
		s.logf("下载服务：%s %s %s Range=%q", r.RemoteAddr, r.Method, path, r.Header.Get("Range"))
		h.ServeHTTP(w, r)
	})
}

// SetImages 设置可以下载的镜像文件（文件名 → 路径），必须在 Serve 之前调用。
func (s *Server) SetImages(files map[string]string) { s.images = files }

func (s *Server) serveBundle(w http.ResponseWriter, r *http.Request) {
	s.serveFile(w, r, s.bundlePath, true)
}

func (s *Server) serveImage(w http.ResponseWriter, r *http.Request) {
	path, ok := s.images[strings.TrimPrefix(r.URL.Path, s.prefix+"image/")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.serveFile(w, r, path, false)
}

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, path string, bundle bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "", http.StatusMethodNotAllowed)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, "", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, "", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/octet-stream")
	// 记录实际发出的字节区间：单线程开放式续传（bytes=start-）说明新机已有 [0, start)；
	// 多路闭区间分片（bytes=start-end）只计实际覆盖的区间，防止后段先传完时误报已完成。
	start, openEnded := parseRangeHeader(r.Header.Get("Range"))
	before, _ := strconv.ParseInt(r.Header.Get(BeforeHeader), 10, 64)
	total, _ := strconv.ParseInt(r.Header.Get(TotalHeader), 10, 64)
	fileSize := st.Size()
	cw := &countingWriter{ResponseWriter: w, onWrite: func(prev, cur int64) {
		s.advance(path, bundle, start+prev, start+cur, openEnded && prev == 0 && start > 0, fileSize, before, total, r.RemoteAddr)
	}}
	http.ServeContent(cw, r, "bundle", time.Time{}, f)
}

// advance 把 [from, to) 并入文件 path 的已覆盖区间，通知调用方单调递增的总下载进度；
// 迁移包全部区间覆盖完毕时触发一次 DownloadComplete。每发出一块都算新服务器连着。
func (s *Server) advance(path string, bundle bool, from, to int64, prefixCovered bool, size, before, total int64, remote string) {
	s.touch()
	if from < 0 {
		from = 0
	}
	if to > size {
		to = size
	}
	done := false
	s.mu.Lock()
	defer s.mu.Unlock()
	bs := s.files[path]
	if bs == nil {
		bs = &byteSet{}
		s.files[path] = bs
	}
	if prefixCovered {
		bs.add(0, min(from, size))
	}
	pos := bs.add(from, to)
	if bundle && pos >= s.size && !s.complete {
		s.complete, done = true, true
	}
	reportPos, reportSize := pos, size
	if total > 0 {
		reportPos, reportSize = min(before+pos, total), total
	}
	if reportSize == s.reportedTotal && reportPos < s.reportedPos {
		reportPos = s.reportedPos
	} else {
		s.reportedTotal, s.reportedPos = reportSize, reportPos
	}
	// 在锁内顺序投递进度与完成通知，确保多路并发写入时下游收到的进度严格单调不乱序。
	s.notify(Event{Kind: DownloadProgress, Position: reportPos, Size: reportSize, Remote: remote})
	if done {
		s.notify(Event{Kind: DownloadComplete, Position: reportPos, Size: reportSize, Remote: remote})
	}
}

type countingWriter struct {
	http.ResponseWriter
	status  int
	written int64
	onWrite func(prev, cur int64)
}

func (c *countingWriter) WriteHeader(code int) {
	c.status = code
	c.ResponseWriter.WriteHeader(code)
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	if n > 0 && (c.status == 0 || c.status == http.StatusOK || c.status == http.StatusPartialContent) {
		prev := c.written
		c.written += int64(n)
		c.onWrite(prev, c.written)
	}
	return n, err
}

func (s *Server) servePlan(w http.ResponseWriter, r *http.Request) {
	if s.planPath == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, s.planPath)
}

// StatusHeader 是迁入结果签名所在的请求头。
const StatusHeader = "X-DockHop-Signature"

func (s *Server) receiveStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64*1024))
	if err != nil {
		http.Error(w, "", http.StatusBadRequest)
		return
	}
	sig, err := hex.DecodeString(r.Header.Get(StatusHeader))
	if err != nil || !s.link.VerifyStatus(body, sig) {
		s.logf("下载服务：收到签名不对的迁入结果，已忽略")
		http.Error(w, "", http.StatusForbidden)
		return
	}
	var st Status
	if err := json.Unmarshal(body, &st); err != nil || (st.Result != "success" && st.Result != "partial" && st.Result != "failed") {
		http.Error(w, "", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
	s.notify(Event{Kind: StatusReceived, Status: st, Remote: r.RemoteAddr})
}

// SendStatus 由新服务器调用：把迁入结果通知旧服务器。旧服务器已经关闭或不认识
// 这个地址时返回错误，调用方忽略即可，不影响迁入。
func SendStatus(ctx context.Context, link crypto.Link, st Status) error {
	body, err := json.Marshal(st)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, link.StatusURL(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(StatusHeader, hex.EncodeToString(link.SignStatus(body)))
	resp, err := httpClient(link, 10*time.Second).Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("旧服务器返回 HTTP %d", resp.StatusCode)
	}
	return nil
}
