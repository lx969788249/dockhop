package backup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/lx969788249/dockhop/internal/crypto"
	"github.com/lx969788249/dockhop/internal/testpoint"
	"github.com/lx969788249/dockhop/internal/transfer"
	"github.com/lx969788249/dockhop/internal/ui"
)

func TestPortText(t *testing.T) {
	if got := portText(8080, 8080); got != "端口 8080" {
		t.Errorf("没换端口：%q", got)
	}
	if got := portText(8080, 8081); got != "端口 8081（8080 被占用）" {
		t.Errorf("换了端口：%q", got)
	}
}

// 交给用户的下一步：只有链接一样东西要复制；两条必须照做的提醒是橙色、不加粗
// （有的终端里加粗的中文会显示成乱码）；除了链接，每行在 80 列的终端里都不折行。
func TestInstructions(t *testing.T) {
	link, err := crypto.NewLink("127.0.0.1", 8080)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	r := testRun(t, Deps{Screen: ui.New(&out, true, nil), Prompt: ui.NewPrompter(strings.NewReader(""), &out)}, Options{})
	text := r.instructions(context.Background(), link)

	if strings.Count(text, link.String()) != 1 || strings.Contains(text, "dockhop.run) in") {
		t.Errorf("要复制的只能有链接一样：\n%s", text)
	}
	// 一行命令要写 https://：不写的话 curl 先走明文 HTTP，以 root 运行的脚本可能被路上的人改掉。
	for _, want := range []string{"\033[33m⚠ 请不要关闭这个窗口\033[0m", "\033[33m⚠ 请放行 TCP 8080 端口\033[0m", "选择「[2] 迁入」",
		"bash <(curl -fsSL https://dockhop.run)"} {
		if !strings.Contains(text, want) {
			t.Errorf("缺少 %q：\n%s", want, text)
		}
	}
	if strings.Contains(text, "\033[1") {
		t.Errorf("不应加粗：%q", text)
	}
	plain := regexp.MustCompile("\033\\[[0-9;]*m").ReplaceAllString(text, "")
	for _, line := range strings.Split(plain, "\n") {
		// 按 79 列算：⚠ 在有的终端里占两列。
		if line != link.String() && ui.Truncate(line, 79) != line {
			t.Errorf("这一行在 80 列的终端里会折行：%q", line)
		}
	}
}

// 新服务器一直没连过来：等满时限（照常是 30 分钟，这里改短）就自动结束传输，和按 Esc 再按回车一样收尾。
// 新服务器连过来过，就从那时重新算。
func TestServeEndsWhenIdle(t *testing.T) {
	dir := t.TempDir()
	bundlePath, planPath := filepath.Join(dir, "bundle"), filepath.Join(dir, "plan")
	os.WriteFile(bundlePath, []byte("BUNDLE"), 0o600)
	os.WriteFile(planPath, []byte("PLAN"), 0o600)
	ln, port, err := transfer.Listen(29000 + int(time.Now().UnixNano()%1000))
	if err != nil {
		t.Fatal(err)
	}
	link, err := crypto.NewLink("127.0.0.1", port)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	r := testRun(t, Deps{Screen: ui.New(&out, false, nil), Prompt: ui.NewPrompter(strings.NewReader(""), &out),
		Test: testpoint.Settings{ServeIdle: 500 * time.Millisecond}}, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var serveErr error
	start := time.Now()
	go func() { serveErr = r.serve(ctx, ln, link, bundlePath, planPath, nil); close(done) }()
	t.Cleanup(func() {
		cancel()
		<-done
		if r.server != nil {
			r.server.Shutdown(context.Background())
		}
	})

	// 新服务器在 300 毫秒时取了一次迁移计划：要从那时再等满 500 毫秒。
	time.Sleep(300 * time.Millisecond)
	if _, err := transfer.NewClient(link, 5*time.Second, nil).FetchPlan(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("新服务器一直没连过来，应自动结束传输")
	}
	if took := time.Since(start); serveErr != nil || took < 800*time.Millisecond {
		t.Fatalf("新服务器连过来之后应从那时重新算：%s 就结束了（%v）", took, serveErr)
	}
	if !strings.Contains(out.String(), "新服务器 30 分钟没有连过来，已自动结束传输，链接随即失效") {
		t.Errorf("应说明为什么结束：\n%s", out.String())
	}
}
