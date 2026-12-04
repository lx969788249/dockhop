package ui

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "用当前输出更新 testdata 里的快照")

// golden 把输出和 testdata 里的快照比较；带 -update 运行时改为写入快照。
func golden(t *testing.T, name string, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取快照 %s 失败（首次运行请加 -update）：%v", path, err)
	}
	if got != string(want) {
		t.Errorf("屏幕输出和快照 %s 不一致\n--- 实际 ---\n%s\n--- 快照 ---\n%s", path, got, want)
	}
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newScreen(tty bool) (*Screen, *bytes.Buffer, *fakeClock) {
	var out bytes.Buffer
	clock := &fakeClock{t: time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)}
	s := New(&out, tty, nil)
	s.now = clock.now
	return s, &out, clock
}

// 一次成功的迁入：步骤、警告、计数、结果摘要。
func scriptSuccess(s *Screen, clock *fakeClock) {
	s.Begin(1, 9, "检查环境")
	clock.advance(1 * time.Second)
	s.End("Docker 29.2.1")
	s.Begin(2, 9, "迁移前预检")
	s.Warn("新服务器的 Docker（20.10.24）比旧服务器（29.2.1）旧，一般不影响迁移")
	clock.advance(2 * time.Second)
	s.End("5 个容器 · 需要约 1.2GB")
	s.Begin(3, 9, "读取配置")
	s.Count("分析容器", 3, 3, "nextcloud-app")
	clock.advance(75 * time.Second)
	s.End("")
	s.PrintReport(Report{
		Title:   "迁入结果",
		Result:  "✅ 迁入成功",
		Lines:   []string{"容器：5 个（运行 5 / 暂停 0 / 停止 0）"},
		Elapsed: 78 * time.Second,
		Success: true,
	})
}

// 一次失败的迁入：失败原因只保留第一条，附日志位置；建议只在结果摘要里写一次。
func scriptFailure(s *Screen, clock *fakeClock) {
	s.Begin(8, 9, "恢复数据")
	clock.advance(4 * time.Second)
	s.Error("数据卷 mysql_data 写入失败：磁盘空间不足", "执行 df -h 查看剩余空间，清理后重试")
	s.Error("第二条原因不应出现在摘要里", "")
	s.Fail()
	s.PrintReport(Report{
		Title:   "迁入结果",
		Result:  "❌ 迁入失败，迁入的内容已全部删除",
		Lines:   []string{"失败步骤：" + s.FailedStage(), "新服务器：回到了迁入前的样子"},
		Elapsed: 4 * time.Second,
		LogPath: "/root/.dockhop/logs/in-20261021-120000-123.log",
	})
}

func TestScreenSnapshots(t *testing.T) {
	for _, tty := range []bool{false, true} {
		mode := "plain"
		if tty {
			mode = "tty"
		}
		s, out, clock := newScreen(tty)
		scriptSuccess(s, clock)
		golden(t, "success_"+mode, out.String())

		s, out, clock = newScreen(tty)
		scriptFailure(s, clock)
		golden(t, "failure_"+mode, out.String())
	}
}

func TestFailureKeepsFirstReason(t *testing.T) {
	s, _, clock := newScreen(false)
	scriptFailure(s, clock)
	f := s.Failure()
	if f == nil || !strings.Contains(f.Reason, "mysql_data") {
		t.Fatalf("应保留第一条失败原因，实际：%+v", f)
	}
	if got := s.FailedStage(); got != "[8/9] 恢复数据" {
		t.Fatalf("失败步骤：%q", got)
	}
}

func TestDetailOnlyLogged(t *testing.T) {
	s, out, _ := newScreen(false)
	s.Detail("只写日志")
	if out.Len() != 0 {
		t.Fatalf("细节不应显示在屏幕上：%q", out.String())
	}
}

func TestRenderProgress(t *testing.T) {
	cases := []struct {
		name string
		in   ProgressState
		want string
	}{
		{"知道总量", ProgressState{Label: "[5/7] 保存镜像", Current: 600 << 20, Total: 1000 << 20, Elapsed: 10 * time.Second, Rate: 50 << 20},
			"[5/7] 保存镜像 ████████████░░░░░░░░ 60% · 600MB/1000MB · 50MB/s · 剩余约 8 秒"},
		{"知道总量但停顿等待", ProgressState{Label: "[5/6] 打包镜像 · 2/5 immich:release", Current: 600 << 20, Total: 1000 << 20, Elapsed: 18 * time.Second, Spinner: "⠹", Hint: "Docker 打包中"},
			"[5/6] 打包镜像 · 2/5 immich:release ████████████░░░░░░░░ 60% · 600MB/1000MB · ⠹ 18 秒 · Docker 打包中"},
		{"到达总量也不显示 100%", ProgressState{Label: "下载", Current: 1000, Total: 1000, Elapsed: 3 * time.Second},
			"下载 ███████████████████░ 99% · 1000B/1000B · 3 秒"},
		{"超过估算总量改为已处理", ProgressState{Label: "下载", Current: 2000, Total: 1000, Elapsed: 3 * time.Second},
			"下载 已处理 2KB · 3 秒"},
		{"不知道总量", ProgressState{Label: "卷 data", Current: 3 << 30, Elapsed: 65 * time.Second, Rate: 45 << 20, Spinner: "⠹"},
			"卷 data ⠹ 已处理 3GB · 45MB/s · 1 分 5 秒"},
		{"没有字节数，长时间没有进展", ProgressState{Label: "[9/9] 启动服务 · nginx", Elapsed: 40 * time.Second, Hint: "正在等待健康检查"},
			"[9/9] 启动服务 · nginx 40 秒 · 正在等待健康检查"},
	}
	for _, c := range cases {
		if got := RenderProgress(c.in); got != c.want {
			t.Errorf("%s：\n实际 %q\n期望 %q", c.name, got, c.want)
		}
	}
}

func TestProgressLifecycle(t *testing.T) {
	s, out, _ := newScreen(true)
	s.Begin(4, 7, "停机并打包")
	p := s.StartProgress("卷 data", 0, "")
	p.SetWaitHint("打包中")
	p.SetLabel("1/2 data")
	p.Write(make([]byte, 1024))
	p.Done(nil)
	s.End("1 个卷")
	if !strings.HasSuffix(out.String(), "[4/7] 停机并打包 \033[32m✓\033[0m 1 个卷\n") {
		t.Fatalf("进度结束后应回到步骤行：%q", out.String())
	}
}

func TestProgressHintAndShortImage(t *testing.T) {
	if got := progressHint(4*time.Second, "Docker 打包中", "慢"); got != "" {
		t.Fatalf("4 秒不应显示提示：%q", got)
	}
	if got := progressHint(5*time.Second, "Docker 打包中", "慢"); got != "Docker 打包中" {
		t.Fatalf("满 5 秒应显示短停顿提示：%q", got)
	}
	if got := progressHint(StallAfter, "Docker 打包中", "Docker 正在打包镜像，请耐心等待"); got != "Docker 正在打包镜像，请耐心等待" {
		t.Fatalf("满 StallAfter 应升级为长停顿说明：%q", got)
	}
	if got := progressHint(StallAfter, "Docker 打包中", ""); got != "仍在进行，请耐心等待" {
		t.Fatalf("空长停顿说明应有默认值：%q", got)
	}
	for in, want := range map[string]string{
		"postgres:16": "postgres:16",
		"ghcr.io/immich-app/immich-server:release":     "immich-server:release",
		"docker.io/library/nginx@sha256:1234567890abc": "nginx",
	} {
		if got := ShortImage(in); got != want {
			t.Errorf("ShortImage(%q) = %q，期望 %q", in, got, want)
		}
	}
}

// 长时间停顿（如 Docker save/load 层间隙）不能把速度衰减成几 KB/s 算出几天剩余时间；
// 断点续传通过 SetBase 设好起点后，不能把已下载字节算进首秒速度。
func TestRateTrackerPauseAndResume(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	rt := rateTracker{lastAt: t0, changedAt: t0}
	const mb = 1 << 20

	// 第 1 秒写入 100MB → 100MB/s。
	rate, idle := rt.step(t0.Add(time.Second), 100*mb, 0, 0)
	if rate != 100*mb || idle != 0 {
		t.Fatalf("首秒速度应为 100MB/s：rate=%d idle=%v", rate, idle)
	}
	// 停顿 4 秒内保持真实速度不衰减；停顿满 5 秒后暂停显示速度（rate=0），不算出异常剩余时间。
	for sec := 2; sec <= 25; sec++ {
		rate, idle = rt.step(t0.Add(time.Duration(sec)*time.Second), 100*mb, 0, 0)
		if sec <= 5 && rate != 100*mb {
			t.Fatalf("第 %d 秒停顿不应衰减速度：%d", sec, rate)
		}
		if sec >= 6 && rate != 0 {
			t.Fatalf("停顿满 %v 后应暂停显示速度，实际 %d", idleRateAfter, rate)
		}
	}
	if idle != 24*time.Second {
		t.Fatalf("停顿耗时：%v", idle)
	}
	// 第 26 秒恢复写入 100MB：仍保持数十 MB/s，不会跌成几 KB/s。
	rate, idle = rt.step(t0.Add(26*time.Second), 200*mb, 0, 0)
	if rate < 50*mb || idle != 0 {
		t.Fatalf("恢复后速度异常衰减：rate=%d idle=%v", rate, idle)
	}

	// 断点续传：已有 8GB，首秒新下载 50MB → 速度应为 50MB/s 而非 8GB/s。
	const gb = 1 << 30
	resumed := rateTracker{lastAt: t0, changedAt: t0}
	rate, _ = resumed.step(t0.Add(time.Second), 8*gb+50*mb, 8*gb, 1)
	if rate != 50*mb {
		t.Fatalf("续传首秒速度不应计入已有字节：rate=%d", rate)
	}
	// 服务端退回 200 重下（cur < lastBytes）：重置速度。
	rate, _ = resumed.step(t0.Add(2*time.Second), 1*mb, 8*gb, 1)
	if rate != 0 {
		t.Fatalf("退回重下应清零速度：%d", rate)
	}
}

// 终端窄时，进度行要缩到一行以内：折行后 \r 回不到上一行，旧内容会留在屏幕上。
func TestFitProgress(t *testing.T) {
	p := ProgressState{Label: "[4/6] 停机打包数据 · 目录 /opt/1panel/apps/halo/halo/data", Current: 178 << 20, Total: 292 << 20,
		Elapsed: 3 * time.Second, Rate: 64 << 20}
	for _, w := range []int{120, 79, 60, 40, 20} {
		got := FitProgress(p, w)
		if displayWidth(got) > w {
			t.Errorf("宽度 %d：超出了（%d 列）%q", w, displayWidth(got), got)
		}
		if w >= 60 && !strings.Contains(got, "60%") {
			t.Errorf("宽度 %d：应保留百分比 %q", w, got)
		}
	}
	if got := FitProgress(p, 200); got != RenderProgress(p) {
		t.Errorf("够宽时应和 RenderProgress 一样：%q", got)
	}
	if got := FitProgress(p, 79); !strings.HasPrefix(got, "[4/6] 停机打包数据") {
		t.Errorf("截短的应是后面的对象，不是步骤名：%q", got)
	}
}

// 原地刷新的那一行（步骤标题、计数、说明）也不能超过终端宽度。
func TestDrawFitsWidth(t *testing.T) {
	s, out, _ := newScreen(true)
	s.SetWidth(func() int { return 30 })
	s.Begin(3, 6, "读取配置")
	s.Note("统计目录大小 · /opt/1panel/apps/halo/halo/data/very/long")
	for _, part := range strings.Split(out.String(), "\r") {
		line := strings.TrimSuffix(strings.TrimPrefix(part, "\033[K"), "\033[K")
		if displayWidth(line) > 29 {
			t.Errorf("超出终端宽度：%q", line)
		}
	}
}

// 步骤里问过问题的，这一步结束时清屏重画：只留下程序名字、之前的步骤结果和警告，不留菜单。
func TestRedrawAfterQuestions(t *testing.T) {
	s, out, _ := newScreen(true)
	s.SetBanner("DockHop\n\n")
	s.Begin(1, 6, "检查环境")
	s.End("Docker 29")
	s.Begin(2, 6, "选择要迁移的服务")
	s.Hold()
	s.Println("    1. web")
	s.Warn("自动加入 db")
	s.End("web")
	screen := out.String()[strings.LastIndex(out.String(), clearScreen)+len(clearScreen):]
	want := "DockHop\n\n[1/6] 检查环境 \033[32m✓\033[0m Docker 29\n    \033[33m!\033[0m 自动加入 db\n" +
		"[2/6] 选择要迁移的服务 \033[32m✓\033[0m web\n"
	if screen != want {
		t.Errorf("清屏重画后：\n实际 %q\n期望 %q", screen, want)
	}
	// 没问过问题的步骤不清屏。
	s.Begin(3, 6, "读取配置")
	s.End("")
	if strings.Count(out.String(), clearScreen) != 1 {
		t.Errorf("没问过问题的步骤不应清屏：%q", out.String())
	}
	// 不是终端时从不清屏。
	p, pout, _ := newScreen(false)
	p.Begin(2, 6, "选择要迁移的服务")
	p.Hold()
	p.End("web")
	if strings.Contains(pout.String(), clearScreen) {
		t.Errorf("不是终端时不应清屏：%q", pout.String())
	}
}

// Start 在终端里先清屏再显示程序名字；不是终端时只写名字。
func TestStart(t *testing.T) {
	s, out, _ := newScreen(true)
	s.SetBanner("DockHop\n")
	s.Start()
	if out.String() != clearScreen+"DockHop\n" {
		t.Errorf("终端里：%q", out.String())
	}
	p, pout, _ := newScreen(false)
	p.SetBanner("DockHop\n")
	p.Start()
	p.Refresh()
	if pout.String() != "DockHop\n" {
		t.Errorf("不是终端时：%q", pout.String())
	}
}

// Error 当场只写原因（建议在结果摘要里）；Problem 用在没有结果摘要的地方，当场写出建议。
func TestErrorAndProblem(t *testing.T) {
	s, out, _ := newScreen(false)
	s.Error("磁盘满了", "清理磁盘")
	if out.String() != "✗ 磁盘满了\n" || s.Failure().Hint != "清理磁盘" {
		t.Errorf("Error：%q %+v", out.String(), s.Failure())
	}
	p, pout, _ := newScreen(false)
	p.Problem("连不上 Docker", "systemctl start docker")
	if pout.String() != "✗ 连不上 Docker\n  建议：systemctl start docker\n" {
		t.Errorf("Problem：%q", pout.String())
	}
}

// 颜色只上色、不加粗：有的终端里加粗的中文会显示成乱码。
func TestColorsNotBold(t *testing.T) {
	s, _, _ := newScreen(true)
	for _, c := range []string{s.Green("链接"), s.Orange("⚠ 请不要关闭这个窗口")} {
		if strings.Contains(c, "\033[1") {
			t.Errorf("不应加粗：%q", c)
		}
	}
	p, _, _ := newScreen(false)
	if p.Green("链接") != "链接" {
		t.Error("不是终端时不应上色")
	}
}

func TestNames(t *testing.T) {
	if got := Names([]string{"a", "b"}); got != "a、b" {
		t.Errorf("两个：%q", got)
	}
	if got := Names([]string{"a", "b", "c", "d", "e", "f", "g"}); got != "a、b、c、d、e 等 7 项" {
		t.Errorf("七个：%q", got)
	}
}

func TestCanceled(t *testing.T) {
	if !Canceled(context.Canceled) || !Canceled(fmt.Errorf("读取：%w", io.EOF)) || Canceled(errors.New("别的错误")) {
		t.Error("Canceled 判断不对")
	}
}

func TestInfoIsNotWarning(t *testing.T) {
	s, out, _ := newScreen(false)
	s.Info("自动加入 db：web 依赖它，必须一起迁移")
	if len(s.Warnings()) != 0 || !strings.Contains(out.String(), "    · 自动加入 db") {
		t.Fatalf("说明不算警告：%q %v", out.String(), s.Warnings())
	}
}

func TestShortPathAndTruncate(t *testing.T) {
	if got := ShortPath("/opt/1panel/apps/halo/halo/data"); got != "…/halo/data" {
		t.Errorf("ShortPath 长路径：%q", got)
	}
	if got := ShortPath("/root/site"); got != "/root/site" {
		t.Errorf("ShortPath 短路径不变：%q", got)
	}
	if got := Truncate("停机打包数据", 7); got != "停机打…" {
		t.Errorf("Truncate 中文：%q", got)
	}
	if got := Truncate("abc", 3); got != "abc" {
		t.Errorf("Truncate 不用截：%q", got)
	}
}

// 按 Ctrl+C 时，正在等输入的提问要马上返回，不用再按一次回车。
func TestPromptCancel(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	p := NewPrompter(r, io.Discard).WithContext(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := p.Choose([]string{"a", "b"})
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("应返回 context.Canceled：%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消后提问没有返回")
	}
}

func TestFormat(t *testing.T) {
	bytesCases := map[int64]string{0: "0B", 1023: "1023B", 1536: "1.5KB", 10 * 1024: "10KB", 1 << 30: "1GB", 1288490188: "1.2GB", -5: "0B"}
	for in, want := range bytesCases {
		if got := HumanBytes(in); got != want {
			t.Errorf("HumanBytes(%d) = %q，期望 %q", in, got, want)
		}
	}
	durCases := map[time.Duration]string{0: "0 秒", 59 * time.Second: "59 秒", 61 * time.Second: "1 分 1 秒", 3723 * time.Second: "1 小时 2 分 3 秒"}
	for in, want := range durCases {
		if got := Elapsed(in); got != want {
			t.Errorf("Elapsed(%v) = %q，期望 %q", in, got, want)
		}
	}
	if got := CJKSpaced("nginx"); got != " nginx " {
		t.Errorf("CJKSpaced 英文：%q", got)
	}
	if got := CJKSpaced("其他程序"); got != "其他程序" {
		t.Errorf("CJKSpaced 中文：%q", got)
	}
}

func TestPrompter(t *testing.T) {
	var out bytes.Buffer
	p := NewPrompter(strings.NewReader("9\nabc\n2\n\n1\nn\n"), &out)
	n, err := p.Choose([]string{"改用空闲端口 8361（推荐）", "取消"})
	if err != nil || n != 2 {
		t.Fatalf("Choose = %d, %v", n, err)
	}
	if !strings.HasPrefix(out.String(), "  1. 改用空闲端口 8361（推荐）\n  2. 取消\n  请输入数字：") ||
		!strings.Contains(out.String(), "请输入 1 到 2 之间的数字。") || strings.Contains(out.String(), "[") {
		t.Fatalf("选项、提示的样子不对，或输入无效时没有提示：%q", out.String())
	}
	// 没有默认值：直接回车不算，提示后等着输入序号。
	out.Reset()
	n, err = p.Choose([]string{"a", "b"})
	if err != nil || n != 1 || !strings.Contains(out.String(), "请输入 1 到 2 之间的数字。") {
		t.Fatalf("直接回车不应替用户选：%d, %v, %q", n, err, out.String())
	}
	ok, err := p.Confirm("现在启动它们吗？", true)
	if err != nil || ok {
		t.Fatalf("Confirm = %v, %v", ok, err)
	}
	none := NewPrompter(nil, &out)
	if _, err := none.Choose([]string{"a"}); !errors.Is(err, ErrNotInteractive) {
		t.Fatalf("不能交互时应返回 ErrNotInteractive：%v", err)
	}
	if _, err := none.Menu([]string{"a"}); !errors.Is(err, ErrNotInteractive) {
		t.Fatalf("不能交互时应返回 ErrNotInteractive：%v", err)
	}
	// 首页的菜单：和首页的其他行一样缩进 1 格，序号写成 [1]。同样没有默认值，直接回车不算。
	out.Reset()
	n, err = NewPrompter(strings.NewReader("\n2\n"), &out).Menu([]string{"迁出", "迁入"})
	if want := " [1]  迁出\n [2]  迁入\n 请输入数字： 请输入 1 到 2 之间的数字。\n 请输入数字："; err != nil || n != 2 || out.String() != want {
		t.Fatalf("首页菜单的样子不对：%d, %v, %q", n, err, out.String())
	}
}

func TestBanner(t *testing.T) {
	if got := Banner("1.0.1", false); got != "DockHop 1.0.1\n" {
		t.Errorf("不是终端时只写一行：%q", got)
	}
	got := Banner("1.0.1", true)
	if !strings.Contains(got, "|____/") || !strings.Contains(got, "DockHop 1.0.1") || !strings.Contains(got, Tagline) {
		t.Errorf("终端里应显示 logo、版本和一句话介绍：%q", got)
	}
}

// 步骤没能做下去时，逻辑返回 *Failure（不自己显示），步骤那一层用 StepFailed 显示：原因后面接着出错的细节，
// 建议写进结果摘要，只记第一条。取消和已经显示过的不显示；按了 Ctrl+C 之后，被打断的那一步失败只写日志，
// 不显示、不算失败原因。
func TestStepFailed(t *testing.T) {
	var out bytes.Buffer
	s := New(&out, false, nil)
	s.StepFailed(&Failure{Reason: "数据卷 mysql_data 写入失败", Err: errors.New("磁盘空间不足"), Hint: "执行 df -h 查看剩余空间"})
	s.StepFailed(errors.New("第二条不进结果摘要"))
	if out.String() != "✗ 数据卷 mysql_data 写入失败：磁盘空间不足\n✗ 第二条不进结果摘要\n" {
		t.Errorf("显示：%q", out.String())
	}
	if f := s.Failure(); f == nil || f.Reason != "数据卷 mysql_data 写入失败：磁盘空间不足" || f.Hint != "执行 df -h 查看剩余空间" {
		t.Errorf("结果摘要里的原因和建议：%+v", f)
	}
	// 外层只说明这是步骤没能做下去（把别的错误包成 *Failure），建议用它包着的那个的。
	out.Reset()
	s = New(&out, false, nil)
	s.StepFailed(&Failure{Err: &Failure{Reason: "Compose 项目 blog 的配置和运行中的容器不一致", Hint: "处理好之后重新运行"}})
	if f := s.Failure(); out.String() != "✗ Compose 项目 blog 的配置和运行中的容器不一致\n" || f == nil || f.Hint != "处理好之后重新运行" {
		t.Errorf("包着的失败：%q %+v", out.String(), f)
	}
	for _, err := range []error{nil, context.Canceled, io.EOF, ErrReported, fmt.Errorf("只迁入了一部分：%w", ErrReported)} {
		out.Reset()
		quiet := New(&out, false, nil)
		quiet.StepFailed(err)
		if out.Len() != 0 || quiet.Failure() != nil {
			t.Errorf("%v 不应显示：%q", err, out.String())
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out.Reset()
	s = New(&out, false, nil).WithContext(ctx)
	s.StepFailed(&Failure{Reason: "读取 Docker 信息失败", Err: context.Canceled})
	if s.Failure() != nil || out.Len() != 0 {
		t.Errorf("被打断时不应显示失败：%q", out.String())
	}
	var none *Screen
	none.StepFailed(errors.New("没有屏幕时什么都不做"))
}

// Failure 是逻辑返回的错误：显示的是原因，细节不一样时接在后面；errors.Is 认得出它的类别和出错的原因。
// 它不是取消：出错的原因碰巧是 io.EOF（文件读到头）也不算用户按了 Ctrl+D。
func TestFailureIsError(t *testing.T) {
	kind, cause := errors.New("类别"), errors.New("permission denied")
	for _, c := range []struct {
		f    *Failure
		want string
	}{
		{&Failure{Reason: "读取 Docker 信息失败"}, "读取 Docker 信息失败"},
		{&Failure{Reason: "读取 Docker 信息失败", Err: cause}, "读取 Docker 信息失败：permission denied"},
		{&Failure{Reason: "permission denied", Err: cause}, "permission denied"},
		{&Failure{Err: cause, Hint: "用 sudo 运行"}, "permission denied"},
	} {
		if got := c.f.Error(); got != c.want {
			t.Errorf("%+v：%q，应为 %q", c.f, got, c.want)
		}
	}
	var err error = &Failure{Kind: kind, Reason: "读取 Docker 信息失败", Err: cause}
	if !errors.Is(err, kind) || !errors.Is(err, cause) || errors.Is(err, ErrReported) {
		t.Errorf("类别和原因要认得出：%v", err)
	}
	if Canceled(&Failure{Reason: "迁移包不完整", Err: io.EOF}) || !Canceled(fmt.Errorf("回答问题时：%w", io.EOF)) {
		t.Error("失败不是取消")
	}
}

// Finish 做开始了就要做完的收尾：给它的 context 不随外面的取消而取消，做的时候 Finishing 为真（按 Ctrl+C 时
// 据此先提醒，见 cli）；做完就不是了。
func TestFinish(t *testing.T) {
	s := New(io.Discard, false, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if s.Finishing() {
		t.Fatal("还没开始收尾")
	}
	s.Finish(ctx, func(ctx context.Context) {
		if ctx.Err() != nil || !s.Finishing() {
			t.Errorf("收尾时：取消了 %v，Finishing %v", ctx.Err(), s.Finishing())
		}
	})
	if s.Finishing() {
		t.Error("收尾做完了")
	}
}
