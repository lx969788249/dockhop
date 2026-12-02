package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lx969788249/dockhop/internal/crypto"
	"github.com/lx969788249/dockhop/internal/logging"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 只有正式发布的版本、用户没有关闭时才统计（没有设置地址时也不访问，见 TestCountFailed）。
func TestCountOn(t *testing.T) {
	cases := []struct {
		version string
		env     map[string]string
		on      bool
	}{
		{"1.1.2", nil, true},
		{"dev", nil, false},
		{"0.0.0-ci", nil, false},
		{"1.1.2", map[string]string{"DOCKHOP_NO_STATS": "1"}, false},
		{"1.1.2", map[string]string{"DO_NOT_TRACK": "1"}, false},
		{"1.1.2", map[string]string{"DO_NOT_TRACK": "0"}, true},
	}
	for _, c := range cases {
		e := Env{Version: c.version, Getenv: func(k string) string { return c.env[k] }}
		if got := e.countOn(); got != c.on {
			t.Errorf("%s %v：%v，应为 %v", c.version, c.env, got, c.on)
		}
	}
}

// 迁出、迁入失败时把失败的次数加一，并带上不含隐私信息的固定错误点代号：在后台带着版本号发 POST，
// wait 等它发完。关了统计、没有设置地址时不发。
func TestCountFailed(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, r.Method+" "+r.URL.Path+" "+r.Header.Get("User-Agent")+" "+strings.TrimSpace(string(body)))
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	env := func(vars map[string]string) *Env {
		return &Env{Version: "1.1.2", Count: srv.URL + "/count", Failed: srv.URL + "/failed", Context: t.Context(),
			Getenv: func(k string) string { return vars[k] }}
	}
	countFailed(env(nil), "in:start")()
	countFailed(env(map[string]string{"DOCKHOP_NO_STATS": "1"}), "in:start")()
	noURL := env(nil)
	noURL.Failed = ""
	countFailed(noURL, "in:start")()
	mu.Lock()
	defer mu.Unlock()
	want := `POST /failed DockHop/1.1.2 {"point":"in:start"}`
	if strings.Join(got, "、") != want {
		t.Errorf("应只发一次带错误点的失败计数：%v，应为 %s", got, want)
	}
}

// 迁出、迁入在改动之前就停下了（这里是要迁出的服务不存在、连不上旧服务器）：显示失败、退出码 1，但成功
// 和失败的计数都不发（问题表 D10）。失败的次数只算动了手之后没成功的（见 backup、restore 的 TestEnding）。
func TestStopBeforeChangeNotCounted(t *testing.T) {
	var mu sync.Mutex
	var posts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		posts = append(posts, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	t.Setenv("DOCKER_HOST", localDocker(t))
	link, _ := crypto.NewLink("127.0.0.1", 1)
	cases := []struct {
		name string
		vars map[string]string
		args []string
		want string
	}{
		{"迁出", nil, []string{"out", "--include", "nosuch"}, ""},
		{"迁入", nil, []string{"in", link.String()}, ""},
	}
	for _, c := range cases {
		mu.Lock()
		posts = nil
		mu.Unlock()
		var errb bytes.Buffer
		code := Run(c.args, Env{Stdout: &bytes.Buffer{}, Stderr: &errb, Version: "1.2.1", Platform: "linux/amd64",
			Getenv: func(k string) string { return c.vars[k] }, HomeDir: func() (string, error) { return t.TempDir(), nil },
			Context: context.Background(), Count: srv.URL + "/count", Failed: srv.URL + "/failed"})
		mu.Lock()
		got := strings.Join(posts, "、")
		mu.Unlock()
		if code != ExitFailed || got != c.want {
			t.Errorf("%s：退出码 %d，计数 %q，应为 %q\n%s", c.name, code, got, c.want, errb.String())
		}
	}
}

// 读得到时菜单里显示次数；出错、内容不对、太慢、连不上时不显示，也不报错。
func TestMenuShowsCount(t *testing.T) {
	var mu sync.Mutex
	var posts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("case") {
		case "ok":
			if r.Method == http.MethodPost {
				mu.Lock()
				posts = append(posts, r.Header.Get("User-Agent"))
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Write([]byte("1234\n"))
		case "quota":
			http.Error(w, "error code: 1027", http.StatusTooManyRequests)
		case "html":
			w.Write([]byte("<html>"))
		case "slow":
			time.Sleep(3 * time.Second)
			w.Write([]byte("1234\n"))
		}
	}))
	defer srv.Close()
	t.Setenv("DOCKER_HOST", "unix:///nonexistent/docker.sock")
	var vars map[string]string // 环境变量
	menu := func(url string) (string, time.Duration) {
		var errb bytes.Buffer
		start := time.Now()
		Run(nil, Env{Stderr: &errb, Stdout: &bytes.Buffer{}, TTY: true, Input: strings.NewReader("1\n"), Version: "1.1.2", Count: url,
			Getenv: func(k string) string { return vars[k] }, HomeDir: func() (string, error) { return t.TempDir(), nil }})
		return errb.String(), time.Since(start)
	}
	if out, _ := menu(srv.URL + "?case=ok"); !strings.Contains(out, "已协助完成迁移：") || !strings.Contains(out, "1234") {
		t.Errorf("应显示次数：%q", out)
	}
	for _, c := range []string{"quota", "html", "slow", "closed"} {
		url := srv.URL + "?case=" + c
		if c == "closed" {
			url = "http://127.0.0.1:1/count"
		}
		out, took := menu(url)
		if strings.Contains(out, "已协助完成迁移") || !strings.Contains(out, "[1]  迁出") || took > 2500*time.Millisecond {
			t.Errorf("%s：不应显示次数，菜单照常出来（用时 %s）：%q", c, took, out)
		}
	}

	// 通过一行命令运行时，run.sh 把 dockhop.run 填好的次数交过来：直接显示，不再去问（地址连不上
	// 也照样显示）；交来的不是数字时照常去读；关了统计时照样不显示。
	vars = map[string]string{"DOCKHOP_COUNT": "42"}
	if out, took := menu("http://127.0.0.1:1/count"); !strings.Contains(out, "已协助完成迁移：") || !strings.Contains(out, "42") || took > time.Second {
		t.Errorf("应直接显示交来的次数（用时 %s）：%q", took, out)
	}
	vars = map[string]string{"DOCKHOP_COUNT": "abc"}
	if out, _ := menu(srv.URL + "?case=ok"); !strings.Contains(out, "1234") {
		t.Errorf("交来的不是数字时应照常去读：%q", out)
	}
	vars = map[string]string{"DOCKHOP_COUNT": "42", "DOCKHOP_NO_STATS": "1"}
	if out, _ := menu("http://127.0.0.1:1/count"); strings.Contains(out, "已协助完成迁移") {
		t.Errorf("关了统计时不应显示：%q", out)
	}
	// 次数还少（不到 shownFrom）时不显示，满了显示真实的次数。
	for n, shown := range map[string]bool{"19": false, "20": true} {
		vars = map[string]string{"DOCKHOP_COUNT": n}
		if out, _ := menu("http://127.0.0.1:1/count"); strings.Contains(out, "已协助完成迁移：") != shown {
			t.Errorf("次数 %s：显示=%v，应为 %v：%q", n, !shown, shown, out)
		}
	}

	// 迁入成功时加一：在后台带着版本号发一个空的 POST，wait 等它发完。
	wait := countSucceeded(&Env{Version: "1.1.2", Count: srv.URL + "?case=ok", Context: t.Context(), Getenv: func(string) string { return "" }})
	wait()
	mu.Lock()
	defer mu.Unlock()
	if len(posts) != 1 || posts[0] != "DockHop/1.1.2" {
		t.Errorf("应发一次计数：%v", posts)
	}
}

// 失败后经用户明确同意才上传脱敏日志：默认回车选否、非交互、关闭统计、开发版、取消都不上传；
// 同意后先深度脱敏（隐藏密钥、IP、迁移链接、口令、邮箱和家目录用户名）再上传，上传失败不影响退出码。
func TestOfferLogUpload(t *testing.T) {
	var mu sync.Mutex
	var uploaded []reportPayload
	var statusCode = http.StatusCreated
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/report" || r.Header.Get("User-Agent") != "DockHop/1.3.1" {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		var p reportPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			http.Error(w, "json", http.StatusBadRequest)
			return
		}
		mu.Lock()
		code := statusCode
		if code == http.StatusCreated {
			uploaded = append(uploaded, p)
		}
		mu.Unlock()
		w.WriteHeader(code)
		if code == http.StatusCreated {
			_, _ = w.Write([]byte("R-1234abcd\n"))
		}
	}))
	defer srv.Close()

	makeTask := func(version string, vars map[string]string, input io.Reader) (*task, *bytes.Buffer) {
		var out bytes.Buffer
		env := &Env{
			Stderr:   &out,
			Version:  version,
			Platform: "linux/amd64",
			Context:  t.Context(),
			Report:   srv.URL + "/report",
			Getenv:   func(k string) string { return vars[k] },
		}
		home := t.TempDir()
		red := &logging.Redactor{}
		red.AddSecret("secret-db-pass-999")
		l, err := logging.Open(home, "in", red)
		if err != nil {
			t.Fatal(err)
		}
		l.Printf("链接 https://203.0.113.7:8080/k3Jx9QmP2vLa/#a7j8zg6qtzkg8ddwxnzl94th3c4ns7ckdzjxu0w0fypeapduldmqq2q4nn")
		l.Printf("用户 /home/alice/app 邮箱 ops@corp.example 内网 10.0.0.8 密码 secret-db-pass-999")
		l.Finish(logging.Failed, true)
		return &task{
			env:      env,
			home:     home,
			ownHome:  false,
			log:      l,
			redactor: red,
			screen:   ui.New(&out, false, nil),
			prompt:   ui.NewPrompter(input, &out),
		}, &out
	}

	// 1. 直接回车（默认否）、输入 n、非交互、关闭统计、开发版、取消：均不上传
	for _, tc := range []struct {
		name    string
		version string
		vars    map[string]string
		input   io.Reader
		runErr  error
	}{
		{"默认回车选否", "1.3.1", nil, strings.NewReader("\n"), ui.ErrReported},
		{"明确拒绝", "1.3.1", nil, strings.NewReader("n\n"), ui.ErrReported},
		{"非交互终端", "1.3.1", nil, nil, ui.ErrReported},
		{"关闭统计", "1.3.1", map[string]string{"DOCKHOP_NO_STATS": "1"}, strings.NewReader("y\n"), ui.ErrReported},
		{"DO_NOT_TRACK", "1.3.1", map[string]string{"DO_NOT_TRACK": "1"}, strings.NewReader("y\n"), ui.ErrReported},
		{"开发版", "dev", nil, strings.NewReader("y\n"), ui.ErrReported},
		{"用户取消", "1.3.1", nil, strings.NewReader("y\n"), ui.ErrCancelled},
	} {
		tk, _ := makeTask(tc.version, tc.vars, tc.input)
		offerLogUpload(tk, tc.runErr, "in", "in:start", "203.0.113.7", "k3Jx9QmP2vLa")
	}
	mu.Lock()
	if len(uploaded) != 0 {
		t.Fatalf("未同意或禁止上报的场景不应上传，实际上传了 %d 次", len(uploaded))
	}
	mu.Unlock()

	// 2. 明确输入 y：提示不含隐私、深度脱敏后上传并打印感谢文案（不再显示编号行）
	tk, out := makeTask("1.3.1", nil, strings.NewReader("y\n"))
	offerLogUpload(tk, ui.ErrReported, "in", "in:start", "203.0.113.7", "k3Jx9QmP2vLa")
	text := out.String()
	for _, want := range []string{"不会上传", "隐私", "[y/N]", "感谢帮助改进 DockHop！"} {
		if !strings.Contains(text, want) {
			t.Errorf("终端输出缺少 %q：\n%s", want, text)
		}
	}
	for _, forbid := range []string{"已上传脱敏日志", "R-1234abcd"} {
		if strings.Contains(text, forbid) {
			t.Errorf("终端输出不应包含 %q：\n%s", forbid, text)
		}
	}
	mu.Lock()
	if len(uploaded) != 1 {
		mu.Unlock()
		t.Fatalf("应上传 1 次，实际 %d 次", len(uploaded))
	}
	got := uploaded[0]
	mu.Unlock()
	if got.Mode != "in" || got.Point != "in:start" || got.Platform != "linux/amd64" {
		t.Errorf("元数据不对：%+v", got)
	}
	hostName, _ := os.Hostname()
	for _, secret := range []string{"203.0.113.7", "k3Jx9QmP2vLa", "alice", "ops@corp.example", "10.0.0.8", "secret-db-pass-999"} {
		if strings.Contains(got.Log, secret) {
			t.Errorf("上传的日志泄露了 %q：\n%s", secret, got.Log)
		}
	}
	if len(hostName) >= 4 && strings.Contains(got.Log, hostName) {
		t.Errorf("上传的日志泄露了主机名 %q", hostName)
	}

	// 3. 服务端返回 503：给出温和提示，不崩溃
	mu.Lock()
	statusCode = http.StatusServiceUnavailable
	mu.Unlock()
	tk2, out2 := makeTask("1.3.1", nil, strings.NewReader("y\n"))
	offerLogUpload(tk2, ui.ErrReported, "out", "out:pack", "", "")
	if !strings.Contains(out2.String(), "上传失败（不影响本地日志）") {
		t.Errorf("服务端出错时应提示不影响本地日志：\n%s", out2.String())
	}
}
