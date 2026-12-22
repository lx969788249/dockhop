package transfer

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lx969788249/dockhop/internal/crypto"
)

type recorder struct {
	mu     sync.Mutex
	events []Event
}

func (r *recorder) add(e Event) {
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
}

func (r *recorder) has(kind EventKind) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.events {
		if e.Kind == kind {
			return true
		}
	}
	return false
}

func startServer(t *testing.T) (crypto.Link, []byte, *recorder) {
	t.Helper()
	s := startTestServer(t)
	return s.link, s.data, s.rec
}

// liveServer 是开着的测试用下载服务。
type liveServer struct {
	*Server
	link crypto.Link
	data []byte // 迁移包的内容
	rec  *recorder
	logs func() string // 下载服务写进日志的内容
}

// startTestServer 开一个下载服务：迁移包是 3MB 随机数据，迁移计划是“PLAN”。
func startTestServer(t *testing.T) *liveServer {
	t.Helper()
	dir := t.TempDir()
	data := make([]byte, 3<<20)
	rand.Read(data)
	os.WriteFile(filepath.Join(dir, "bundle"), data, 0o600)
	os.WriteFile(filepath.Join(dir, "plan"), []byte("PLAN"), 0o600)
	ln, port, err := Listen(28000 + int(time.Now().UnixNano()%2000))
	if err != nil {
		t.Fatal(err)
	}
	link, _ := crypto.NewLink("127.0.0.1", port)
	rec := &recorder{}
	var mu sync.Mutex
	var logs strings.Builder
	logf := func(format string, args ...any) {
		mu.Lock()
		fmt.Fprintf(&logs, format+"\n", args...)
		mu.Unlock()
	}
	s, err := NewServer(ln, link, filepath.Join(dir, "bundle"), filepath.Join(dir, "plan"), rec.add, logf)
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve()
	t.Cleanup(func() { s.Shutdown(context.Background()) })
	return &liveServer{Server: s, link: link, data: data, rec: rec, logs: func() string {
		mu.Lock()
		defer mu.Unlock()
		return logs.String()
	}}
}

// get 像新服务器一样下载：按链接核对旧服务器的证书。
func get(t *testing.T, link crypto.Link, url, rangeHeader string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	resp, err := httpClient(link, 5*time.Second).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, b
}

func TestServerDownloadAndResume(t *testing.T) {
	link, data, rec := startServer(t)
	resp, body := get(t, link, link.PlanURL(), "")
	if resp.StatusCode != 200 || string(body) != "PLAN" {
		t.Fatalf("迁移计划：%d %q", resp.StatusCode, body)
	}
	// 先下一部分，再从断点继续。
	resp, first := get(t, link, link.BundleURL(), "bytes=0-1048575")
	if resp.StatusCode != http.StatusPartialContent || len(first) != 1<<20 {
		t.Fatalf("分段下载：%d %d", resp.StatusCode, len(first))
	}
	if rec.has(DownloadComplete) {
		t.Fatal("没下完时不应报告下载完成")
	}
	resp, rest := get(t, link, link.BundleURL(), fmt.Sprintf("bytes=%d-", len(first)))
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(append(first, rest...), data) {
		t.Fatalf("续传后的内容不一致：%d", resp.StatusCode)
	}
	if !rec.has(DownloadComplete) {
		t.Fatal("下完后应报告下载完成")
	}
	// 随机路径不对时什么也拿不到。
	resp, _ = get(t, link, strings.Replace(link.BundleURL(), link.Token, "wrongtoken12", 1), "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("错误的路径应返回 404：%d", resp.StatusCode)
	}
}

func TestServerStatus(t *testing.T) {
	link, _, rec := startServer(t)
	if err := SendStatus(context.Background(), link, Status{Result: "success"}); err != nil {
		t.Fatal(err)
	}
	if !rec.has(StatusReceived) {
		t.Fatal("应收到迁入结果")
	}
	// 拿着别的链接的新服务器：证书对不上，连结果都不发出去。
	other, _ := crypto.NewLink(link.Host, link.Port)
	other.Token = link.Token
	if err := SendStatus(context.Background(), other, Status{Result: "success"}); !errors.Is(err, crypto.ErrWrongServer) {
		t.Fatalf("证书对不上时不应发出结果：%v", err)
	}
	// 签名不对的结果被拒绝。
	post := func(body []byte, sig string) int {
		req, _ := http.NewRequest(http.MethodPost, link.StatusURL(), bytes.NewReader(body))
		req.Header.Set(StatusHeader, sig)
		resp, err := httpClient(link, 5*time.Second).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	body := []byte(`{"result":"success"}`)
	if code := post(body, hex.EncodeToString(other.SignStatus(body))); code != http.StatusForbidden {
		t.Fatalf("签名不对应返回 403：%d", code)
	}
	// 结果字段不对也会被拒绝。
	body = []byte(`{"result":"maybe"}`)
	if code := post(body, hex.EncodeToString(link.SignStatus(body))); code != http.StatusBadRequest {
		t.Fatalf("结果字段不对应返回 400：%d", code)
	}
}

// 新服务器最后一次连过来的时间：取迁移计划、下载、报告迁入结果都算，路径不对的请求不算。迁出据此在
// 新服务器很久没连过来时自动结束传输。
func TestServerLastContact(t *testing.T) {
	s := startTestServer(t)
	last := s.LastContact()
	if time.Since(last) > time.Minute {
		t.Fatalf("还没连过来时应是下载服务建起来的时间：%v", last)
	}
	contacted := func(what string) {
		t.Helper()
		if now := s.LastContact(); !now.After(last) {
			t.Errorf("%s应算新服务器连过来", what)
		} else {
			last = now
		}
	}
	time.Sleep(5 * time.Millisecond)
	if resp, _ := get(t, s.link, strings.Replace(s.link.PlanURL(), s.link.Token, "wrongtoken12", 1), ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("路径不对应返回 404：%d", resp.StatusCode)
	}
	if !s.LastContact().Equal(last) {
		t.Error("路径不对的请求不算新服务器连过来")
	}
	get(t, s.link, s.link.PlanURL(), "")
	contacted("取迁移计划")
	time.Sleep(5 * time.Millisecond)
	get(t, s.link, s.link.BundleURL(), "bytes=0-1023")
	contacted("下载")
	time.Sleep(5 * time.Millisecond)
	if err := SendStatus(context.Background(), s.link, Status{Result: "failed"}); err != nil {
		t.Fatal(err)
	}
	contacted("报告迁入结果")
}

// 新服务器迁入期间定时报到：每次都算连过来。旧服务器已经关了的，报到失败只写日志，接着报；ctx 结束就停。
func TestKeepAlive(t *testing.T) {
	s := startTestServer(t)
	var mu sync.Mutex
	var logs []string
	logf := func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	logged := func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(logs, "\n")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { KeepAlive(ctx, s.link, 20*time.Millisecond, logf); close(done) }()
	waitUntil := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}

	started := s.LastContact()
	waitUntil("报到应算新服务器连过来", func() bool { return s.LastContact().After(started) })
	s.Shutdown(context.Background())
	waitUntil("旧服务器关了时，报到失败应写进日志", func() bool { return strings.Contains(logged(), "向旧服务器报到失败") })
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ctx 结束后应停止报到")
	}
}

// 只拿到链接 # 前面那部分（没有密钥）的人不核对证书硬连（像 curl -k）：迁移计划、迁移包、
// 镜像文件一个字节也拿不到，也发不了迁入结果，旧服务器不会把它当成新服务器在下载。
func TestServerRequiresKey(t *testing.T) {
	link, _, rec := startServer(t)
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	try := func(method, url string, body []byte) {
		req, _ := http.NewRequest(method, url, bytes.NewReader(body))
		if resp, err := insecure.Do(req); err == nil {
			resp.Body.Close()
			t.Errorf("没有密钥也连上了：%s %s 返回 %d", method, strings.TrimPrefix(url, link.Base()), resp.StatusCode)
		}
	}
	for _, url := range []string{link.PlanURL(), link.BundleURL(), link.ImageURL("image-1")} {
		try(http.MethodGet, url, nil)
		try(http.MethodHead, url, nil)
	}
	try(http.MethodPost, link.StatusURL(), []byte(`{"result":"success"}`))
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.events) > 0 {
		t.Errorf("没有密钥的连接不应算作新服务器在下载或迁入：%+v", rec.events)
	}
}

// 下载服务走 HTTPS：不加密的请求拿不到任何东西，握手失败只写进日志，不打到屏幕上。
func TestServerRefusesPlainHTTP(t *testing.T) {
	s := startTestServer(t)
	link, data, logs := s.link, s.data, s.logs
	plain := strings.Replace(link.BundleURL(), "https://", "http://", 1)
	resp, err := http.Get(plain)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || bytes.Contains(b, data[:64]) {
		t.Fatalf("不加密的请求应被拒绝：%d %q", resp.StatusCode, b)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logs(), "下载服务：http: TLS handshake error") {
		if time.Now().After(deadline) {
			t.Fatalf("握手失败应写进日志：%q", logs())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestListenSkipsBusyPort(t *testing.T) {
	busy, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	ln, got, err := Listen(port)
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	if got == port {
		t.Fatalf("被占用的端口 %d 应自动往后找", port)
	}
}

func TestIsPublic(t *testing.T) {
	cases := map[string]bool{"8.8.8.8": true, "10.0.0.1": false, "192.168.1.1": false, "100.64.0.1": false, "127.0.0.1": false, "2001:4860::1": true, "fd00::1": false, "fe80::1": false}
	for s, want := range cases {
		if got := isPublic(net.ParseIP(s)); got != want {
			t.Errorf("isPublic(%s) = %v", s, got)
		}
	}
}

// 镜像文件和迁移包一样可以下载、续传；新服务器带上这一轮的总大小时，旧服务器的进度是
// 合起来的一条，迁移包下完才算下载完成。没登记的文件名拿不到任何东西。
func TestServerImagesAndTotalProgress(t *testing.T) {
	dir := t.TempDir()
	bundleData, imageData := make([]byte, 1<<20), make([]byte, 512<<10)
	rand.Read(bundleData)
	rand.Read(imageData)
	os.WriteFile(filepath.Join(dir, "bundle"), bundleData, 0o600)
	os.WriteFile(filepath.Join(dir, "image-1"), imageData, 0o600)
	ln, port, err := Listen(30000 + int(time.Now().UnixNano()%2000))
	if err != nil {
		t.Fatal(err)
	}
	link, _ := crypto.NewLink("127.0.0.1", port)
	rec := &recorder{}
	s, err := NewServer(ln, link, filepath.Join(dir, "bundle"), "", rec.add, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.SetImages(map[string]string{"image-1": filepath.Join(dir, "image-1")})
	go s.Serve()
	t.Cleanup(func() { s.Shutdown(context.Background()) })

	total := int64(len(imageData) + len(bundleData))
	fetch := func(url string, before int64, rangeHeader string) []byte {
		req, _ := http.NewRequest(http.MethodGet, url, nil)
		req.Header.Set(BeforeHeader, fmt.Sprint(before))
		req.Header.Set(TotalHeader, fmt.Sprint(total))
		if rangeHeader != "" {
			req.Header.Set("Range", rangeHeader)
		}
		resp, err := httpClient(link, 5*time.Second).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return b
	}
	first := fetch(link.ImageURL("image-1"), 0, "bytes=0-1023")
	rest := fetch(link.ImageURL("image-1"), 0, "bytes=1024-")
	if !bytes.Equal(append(first, rest...), imageData) {
		t.Fatal("镜像文件续传后的内容不一致")
	}
	if rec.has(DownloadComplete) {
		t.Fatal("迁移包还没下载，不应报告下载完成")
	}
	if b := fetch(link.BundleURL(), int64(len(imageData)), ""); !bytes.Equal(b, bundleData) {
		t.Fatal("迁移包内容不一致")
	}
	rec.mu.Lock()
	var last Event
	for _, e := range rec.events {
		if e.Kind == DownloadProgress {
			if e.Size != total || e.Position > total {
				t.Errorf("进度应按这一轮的总大小算：%+v", e)
			}
			last = e
		}
	}
	rec.mu.Unlock()
	if last.Position != total || !rec.has(DownloadComplete) {
		t.Fatalf("全部下完时进度应到头并报告下载完成：%+v", last)
	}
	for _, name := range []string{"image-2", "bundle", "plan"} {
		resp, _ := get(t, link, link.Base()+"image/"+name, "")
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("没登记的镜像文件 %q 应返回 404：%d", name, resp.StatusCode)
		}
	}
}

// 探测公网 IP 时必须绕过 HTTP_PROXY（不能把代理出口 IP 写进链接），并并发请求多个地址取最先返回的。
func TestQueryExternalIPv4IgnoresProxyAndRaces(t *testing.T) {
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "198.51.100.99\n")
	}))
	defer proxySrv.Close()
	t.Setenv("HTTP_PROXY", proxySrv.URL)
	t.Setenv("HTTPS_PROXY", proxySrv.URL)

	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "203.0.113.7\n")
	}))
	defer fast.Close()

	start := time.Now()
	ip := queryExternalIPv4(context.Background(), []string{slow.URL, fast.URL}, 2*time.Second)
	if ip == nil || ip.String() != "203.0.113.7" {
		t.Fatalf("应绕过代理并取到 203.0.113.7，实际 %v", ip)
	}
	if time.Since(start) > time.Second {
		t.Errorf("并发探测不应等慢地址超时：%s", time.Since(start))
	}
}

// 下载大文件时每次断线只要有实际进展，失败计数就要清零（否则长距离传输累计断过 Retries 次就放弃）；
// 中途连接卡死不发数据时也要超时断开并从断点续传，不能无限挂死。
func TestDownloadResetsRetriesOnProgressAndAbortsStall(t *testing.T) {
	payload := bytes.Repeat([]byte("dockhop-"), 1024) // 8KB
	var mu sync.Mutex
	attempt := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attempt++
		cur := attempt
		mu.Unlock()
		start := 0
		if rng := r.Header.Get("Range"); rng != "" {
			fmt.Sscanf(rng, "bytes=%d-", &start)
		}
		if start >= len(payload) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(payload)))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(payload)-1, len(payload)))
		w.Header().Set("Content-Length", fmt.Sprint(len(payload)-start))
		w.WriteHeader(http.StatusPartialContent)
		flusher, _ := w.(http.Flusher)
		chunk := min(2048, len(payload)-start)
		if cur == 1 {
			// 第 1 次发 1KB 后无限卡住，测试读卡死超时能否自动断开续传。
			w.Write(payload[start : start+chunk])
			flusher.Flush()
			<-r.Context().Done()
			return
		}
		// 后续每次发 1KB 就直接断连（共需 8 次 > Retries=2），测试有进展时失败计数清零。
		w.Write(payload[start : start+chunk])
		flusher.Flush()
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				conn.Close()
			}
		}
	}))
	defer srv.Close()

	c := &Client{http: srv.Client(), Retries: 2, ReadTimeout: 150 * time.Millisecond, logf: t.Logf}
	dst := filepath.Join(t.TempDir(), "bundle")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := c.Download(ctx, Part{URL: srv.URL, Size: int64(len(payload))}, dst, nil); err != nil {
		t.Fatalf("有进展的断线和单次卡死应能续传完成：%v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("下载内容不一致：%d 字节 %v", len(got), err)
	}
}

// 多路分片下载时，服务端必须按实际覆盖的字节区间统计进度：
// 后半段分片先传完时，进度不能瞬间跳到 100%，也不能在前半段还没传完前提前触发 DownloadComplete；
// 重复重传已覆盖区间时不能重复计字节，全部区间覆盖完后才触发一次 DownloadComplete。
func TestServerParallelRangeProgress(t *testing.T) {
	s := startTestServer(t)
	size := int64(len(s.data)) // 3MB
	half := size / 2

	// 先下载后半段 [half, size-1]
	resp, tail := get(t, s.link, s.link.BundleURL(), fmt.Sprintf("bytes=%d-%d", half, size-1))
	if resp.StatusCode != http.StatusPartialContent || int64(len(tail)) != size-half {
		t.Fatalf("后半段分片下载不对：%d %d", resp.StatusCode, len(tail))
	}
	if s.rec.has(DownloadComplete) {
		t.Fatal("前半段还没下载，后半段传完时绝不能提前触发 DownloadComplete")
	}
	s.rec.mu.Lock()
	var afterTail int64
	for _, e := range s.rec.events {
		if e.Kind == DownloadProgress {
			afterTail = e.Position
		}
	}
	s.rec.mu.Unlock()
	if afterTail != size-half {
		t.Fatalf("只下了后半段时进度应为 %d，实际 %d", size-half, afterTail)
	}

	// 重传后半段的一小块（模拟断线重传）：覆盖字节数不能增加，也不能误报完成。
	resp, _ = get(t, s.link, s.link.BundleURL(), fmt.Sprintf("bytes=%d-%d", half, half+4095))
	if resp.StatusCode != http.StatusPartialContent || s.rec.has(DownloadComplete) {
		t.Fatalf("重传已覆盖区间不应触发完成：%d", resp.StatusCode)
	}

	// 再下载前半段 [0, half-1]：全部覆满后应触发 DownloadComplete 且进度到 size。
	resp, head := get(t, s.link, s.link.BundleURL(), fmt.Sprintf("bytes=0-%d", half-1))
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(append(head, tail...), s.data) {
		t.Fatalf("拼接内容不一致：%d", resp.StatusCode)
	}
	if !s.rec.has(DownloadComplete) {
		t.Fatal("全部区间下载完成后应触发 DownloadComplete")
	}
	s.rec.mu.Lock()
	var finalPos int64
	for _, e := range s.rec.events {
		if e.Kind == DownloadProgress {
			finalPos = e.Position
		}
	}
	s.rec.mu.Unlock()
	if finalPos != size {
		t.Fatalf("全部下完后进度应为 %d，实际 %d", size, finalPos)
	}
}
