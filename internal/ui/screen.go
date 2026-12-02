// Package ui 负责用户在屏幕上看到的一切：分步骤显示、进度、警告、提问和结果摘要。
//
// 每个步骤在屏幕上只占一行：进行中时由进度原地刷新这一行，完成后换成
// “✓ 结果 · 耗时”。警告单独占一行并汇总到最终结果；细节只写日志。
// 步骤里问过问题（菜单、选择）的，这一步结束时清屏重画，屏幕上只留下程序名字和
// 各步骤的结果。
package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Logger 接收写进日志文件的内容。
type Logger interface {
	Printf(format string, args ...any)
}

// localLogger 是可选扩展：支持写入“仅留在本地日志、上传前整段剥离”的细节（如容器最后一行输出）。
type localLogger interface {
	LocalPrintf(format string, args ...any)
}

type nopLogger struct{}

func (nopLogger) Printf(string, ...any) {}

// Failure 是一步没能做下去的原因。迁入、迁出的逻辑出错时返回它，不自己显示，由步骤那一层用 StepFailed 显示：
//   - Reason 是给用户看的一句话；Err 是出错的细节（Docker、文件……的错误），显示时接在 Reason 后面，
//     没有 Reason 时只显示它（它本身就是给用户看的话）；
//   - Local 是仅限本机展示与本地日志的细节（例如容器最后一行 stdout/stderr），不会进入可上传的诊断日志；
//   - Hint 是建议，写在结果摘要里；
//   - Kind 是哪一种情况，不显示：要分情况处理的地方和测试按它判断（errors.Is）。
//
// 结果摘要里写本次任务的第一条失败（见 Screen.Failure），它通常就是根因。
type Failure struct {
	Kind      error
	Reason    string
	Local     string
	Err       error
	Hint      string
	LocalHint string
}

// Error 是显示出来的原因：Reason（及 Err），有 Local 时接在后面供本地排查。
func (f *Failure) Error() string {
	var base string
	switch {
	case f.Err == nil || f.Err.Error() == f.Reason:
		base = f.Reason
	case f.Reason == "":
		base = f.Err.Error()
	default:
		base = f.Reason + "：" + f.Err.Error()
	}
	if f.Local == "" {
		return base
	}
	if base == "" {
		return f.Local
	}
	return base + "，" + f.Local
}

// SafeError 是不含本地自由文本（Local）的报错原因，可安全记入常规诊断日志。
func (f *Failure) SafeError() string {
	switch {
	case f.Err == nil || SafeError(f.Err) == f.Reason:
		return f.Reason
	case f.Reason == "":
		return SafeError(f.Err)
	default:
		return f.Reason + "：" + SafeError(f.Err)
	}
}

// SafeError 返回 err 不含 Local 自由文本的报错文字。
func SafeError(err error) string {
	if err == nil {
		return ""
	}
	var f *Failure
	if errors.As(err, &f) {
		return f.SafeError()
	}
	return err.Error()
}

// LocalOf 返回 err 链里第一段仅限本地展示/日志的细节（如容器最后一行输出）。
func LocalOf(err error) string {
	var f *Failure
	for errors.As(err, &f) {
		if f.Local != "" {
			return f.Local
		}
		err = f.Err
	}
	return ""
}

// LocalHintOf 返回 err 链里第一段仅限本地展示/日志的建议（例如从容器输出提取的内网域名）。
func LocalHintOf(err error) string {
	var f *Failure
	for errors.As(err, &f) {
		if f.LocalHint != "" {
			return f.LocalHint
		}
		err = f.Err
	}
	return ""
}

// Unwrap 让 errors.Is、errors.As 认得出类别和出错的原因。
func (f *Failure) Unwrap() []error {
	var out []error
	for _, e := range []error{f.Kind, f.Err} {
		if e != nil {
			out = append(out, e)
		}
	}
	return out
}

// Timing 记录每个步骤的耗时，任务结束时写进日志。
type Timing struct {
	Title   string
	Elapsed time.Duration
}

type stage struct {
	num, total int
	title      string
	started    time.Time
}

// Screen 把输出写到终端（通常是标准错误）。
type Screen struct {
	mu        sync.Mutex
	out       io.Writer
	tty       bool
	log       Logger
	now       func() time.Time
	cur       *stage
	failed    string
	failedNum int
	warnings  []string
	timings   []Timing
	failure   *Failure
	// lineBusy 表示当前行正被步骤标题或进度占用，输出别的内容前要先清掉。
	lineBusy bool
	lastNote time.Time
	width    func() int
	banner   string   // 最上面的程序名字，清屏后重新显示
	kept     []string // 清屏重画时要留下的行：步骤结果、警告、说明
	asked    bool     // 当前步骤里问过问题
	ctx      context.Context
	// finishing 是正在做的收尾（见 Finish）有几处：大于 0 时按 Ctrl+C 先提醒、再按一次才立即结束。
	finishing atomic.Int32
}

// New 创建屏幕输出。tty 为 true 时使用颜色并原地刷新进度。
func New(out io.Writer, tty bool, log Logger) *Screen {
	if log == nil {
		log = nopLogger{}
	}
	return &Screen{out: out, tty: tty, log: log, now: time.Now}
}

// WithContext 设置用户按 Ctrl+C 时取消的 context，见 StepFailed。
func (s *Screen) WithContext(ctx context.Context) *Screen {
	s.ctx = ctx
	return s
}

// SetLogger 设置日志：日志要等任务开始、知道写在哪里之后才有。
func (s *Screen) SetLogger(log Logger) { s.log = log }

// SetWidth 设置读取终端宽度的方法，原地刷新的那一行不会超过这个宽度。
func (s *Screen) SetWidth(f func() int) { s.width = f }

// room 是原地刷新的那一行最多能写多少列；0 表示不知道终端宽度、不限制。
// 留出最后一列：有的终端写满一整行就会自动换行。
func (s *Screen) room() int {
	if s.width == nil {
		return 0
	}
	if w := s.width(); w > 1 {
		return w - 1
	}
	return 0
}

// SetBanner 设置最上面显示的程序名字（见 Banner）。
func (s *Screen) SetBanner(b string) { s.banner = b }

// Start 开始显示：终端里先清屏，屏幕上只留下这次运行的内容。
func (s *Screen) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tty {
		fmt.Fprint(s.out, clearScreen)
	}
	fmt.Fprint(s.out, s.banner)
}

// Refresh 清屏重画，去掉菜单、问题这些已经回答过的内容（见 redraw）。
func (s *Screen) Refresh() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.redraw()
}

// keep 输出一行要一直留在屏幕上的内容（清屏重画时也会重新显示）。调用方需持有锁。
func (s *Screen) keep(line string) {
	fmt.Fprintln(s.out, line)
	s.kept = append(s.kept, line)
}

// redraw 清屏，重新显示程序名字和留下来的行，去掉菜单、问题这些已经回答过的内容。
// 调用方需持有锁。
func (s *Screen) redraw() {
	if !s.tty {
		return
	}
	s.clearLine()
	var b strings.Builder
	b.WriteString(clearScreen + s.banner)
	for _, l := range s.kept {
		b.WriteString(l + "\n")
	}
	fmt.Fprint(s.out, b.String())
}

// IsTTY 表示输出是否是交互终端。
func (s *Screen) IsTTY() bool { return s.tty }

// 只上色、不加粗：有的终端里加粗的中文会显示成乱码。多数终端主题把黄色显示成橙色。
const (
	green  = "32"
	red    = "31"
	orange = "33"
)

func (s *Screen) color(code, text string) string {
	if !s.tty {
		return text
	}
	return "\033[" + code + "m" + text + "\033[0m"
}

// Green 把文字显示成绿色（例如要复制的链接）；不是终端时原样返回。
func (s *Screen) Green(text string) string { return s.color(green, text) }

// Orange 把文字显示成橙色（例如必须照做的提醒）；不是终端时原样返回。
func (s *Screen) Orange(text string) string { return s.color(orange, text) }

// clearLine 清掉被步骤标题或进度占用的当前行。调用方需持有锁。
func (s *Screen) clearLine() {
	if s.tty && s.lineBusy {
		fmt.Fprint(s.out, "\r\033[K")
	}
	s.lineBusy = false
}

// draw 在当前行原地画出一行内容（只用于终端）。调用方需持有锁。
func (s *Screen) draw(line string) {
	// 一次写入覆盖旧内容，再清除右侧残留；先写一整行空格会在慢终端上闪烁。
	// 超过终端宽度会折行，\r 只能回到最后一行，所以先截短。
	fmt.Fprint(s.out, "\r"+Truncate(line, s.room())+"\033[K")
	s.lineBusy = true
}

// prefix 是当前步骤的前缀，例如“[5/7] 保存镜像”。调用方需持有锁。
func (s *Screen) prefix() string {
	if s.cur == nil {
		return ""
	}
	return fmt.Sprintf("[%d/%d] %s", s.cur.num, s.cur.total, s.cur.title)
}

// label 是进度行开头：步骤前缀加上正在处理的对象；子步骤与步骤同名时不重复。
func (s *Screen) label(item string) string {
	p := s.prefix()
	if s.cur != nil && item == s.cur.title {
		item = ""
	}
	switch {
	case p != "" && item != "":
		return p + " · " + item
	default:
		return p + item
	}
}

// Begin 开始一个步骤。
func (s *Screen) Begin(num, total int, title string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cur = &stage{num: num, total: total, title: title, started: s.now()}
	s.asked = false
	s.log.Printf("===== %s =====", s.prefix())
	if s.tty {
		s.draw(s.prefix() + " …")
	} else {
		fmt.Fprintln(s.out, s.prefix())
	}
}

// Hold 在步骤中需要列菜单或提问时，先把步骤标题固定成完整的一行。
func (s *Screen) Hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.tty || s.cur == nil {
		return
	}
	s.asked = true
	s.draw(s.prefix())
	fmt.Fprintln(s.out)
	s.lineBusy = false
}

// End 结束当前步骤，显示“✓ 结果 · 耗时”。
func (s *Screen) End(summary string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur == nil {
		return
	}
	elapsed := s.now().Sub(s.cur.started)
	s.timings = append(s.timings, Timing{Title: s.cur.title, Elapsed: elapsed})
	// 不到 1 秒的步骤不写“0 秒”。
	tail := summary
	if elapsed >= time.Second {
		if tail != "" {
			tail += " · "
		}
		tail += Elapsed(elapsed)
	}
	s.log.Printf("完成：%s · %s", s.prefix(), tail)
	s.clearLine()
	if s.asked {
		s.redraw()
	}
	s.keep(strings.TrimRight(s.prefix()+" "+s.Green("✓")+" "+tail, " "))
	s.cur = nil
}

// Fail 把当前步骤标为失败。
func (s *Screen) Fail() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur == nil {
		return
	}
	s.timings = append(s.timings, Timing{Title: s.cur.title, Elapsed: s.now().Sub(s.cur.started)})
	s.failed = s.prefix()
	s.failedNum = s.cur.num
	s.log.Printf("失败：%s", s.failed)
	s.clearLine()
	s.keep(s.failed + " " + s.color(red, "✗"))
	s.cur = nil
}

// Step 返回当前步骤或失败步骤的序号（从 1 开始）；不在任何步骤里时返回 0。
func (s *Screen) Step() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur != nil {
		return s.cur.num
	}
	return s.failedNum
}

// FailedStage 返回失败的步骤，例如“[8/9] 恢复数据”；没有失败时为空。
func (s *Screen) FailedStage() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed
}

// Detail 只写进日志，不显示在屏幕上。
func (s *Screen) Detail(format string, args ...any) {
	s.log.Printf(format, args...)
}

// LocalDetail 只写进本地专用日志段（上传脱敏日志前会整段剥离），不显示在屏幕上。
func (s *Screen) LocalDetail(format string, args ...any) {
	if ll, ok := s.log.(localLogger); ok {
		ll.LocalPrintf(format, args...)
	}
}

// Warn 显示一条警告，写进日志，并汇总到最终结果。
func (s *Screen) Warn(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	s.log.Printf("警告：%s", msg)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearLine()
	s.keep("    " + s.Orange("!") + " " + msg)
	s.warnings = append(s.warnings, msg)
}

// Info 显示一条需要知道、但不用处理的说明（例如自动加入了依赖的容器），
// 不算警告，不汇总到最终结果。
func (s *Screen) Info(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	s.log.Printf("说明：%s", msg)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearLine()
	s.keep("    · " + msg)
}

// Error 记录失败原因和建议，当场只显示一行原因：原因和建议都会写在最后的结果摘要里，
// 不重复两遍。只有第一条会出现在结果摘要里，它通常就是根因。
func (s *Screen) Error(reason, hint string) {
	s.logFailure(reason, hint)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure == nil {
		s.failure = &Failure{Reason: reason, Hint: hint}
	}
	s.clearLine()
	s.keep(s.color(red, "✗") + " " + reason)
}

// ErrReported 表示失败原因已经显示过（当场一行，结果摘要里再写一遍），调用方只需返回失败的退出码。
var ErrReported = errors.New("已显示")

// StepFailed 显示步骤没能做下去的原因 err（是 *Failure 时连同建议），和 Error 一样只把第一条写进结果摘要。
// 由步骤那一层调用：逻辑里出错时返回 *Failure，不自己显示。取消（Canceled）和已经显示过的（ErrReported）
// 不显示；用户已经按了 Ctrl+C（WithContext 给的 context 已取消）时，这一步是被打断的，失败只是结果：只写进
// 日志，结果里会说已取消或已中断。被打断以后还得让用户知道的问题（例如停下的容器没能恢复）用 Error。
// 没有屏幕（s 为 nil）时什么都不做。
func (s *Screen) StepFailed(err error) {
	if s == nil || err == nil || Canceled(err) || errors.Is(err, ErrReported) {
		return
	}
	if s.ctx != nil && s.ctx.Err() != nil {
		s.log.Printf("被打断：%s", SafeError(err))
		return
	}
	s.recordError(err.Error(), SafeError(err), LocalOf(err), HintOf(err), LocalHintOf(err))
}

// recordError 把失败原因显示在屏幕上，同时把不含容器自由文本的 safeReason 和 safe hint 写入常规日志，
// 仅限本机的 local 细节与 localHint 写入本地专用日志段。
// s.failure.Reason 严格保留不含 Local 的安全原因，防止跨机状态通知或日志复用把容器输出带出本机。
func (s *Screen) recordError(display, safeReason, local, hint, localHint string) {
	s.logFailure(safeReason, hint)
	if ll, ok := s.log.(localLogger); ok {
		if local != "" {
			ll.LocalPrintf("失败细节（仅本地）：%s", local)
		}
		if localHint != "" {
			ll.LocalPrintf("本地排查建议（仅本地）：%s", localHint)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure == nil {
		s.failure = &Failure{Reason: safeReason, Local: local, Hint: hint, LocalHint: localHint}
	}
	s.clearLine()
	s.keep(s.color(red, "✗") + " " + display)
}

// HintOf 是 err 里的建议：第一个有建议的 *Failure 的（外层只把别的错误包成 *Failure、没给建议时，用它包着的）。
func HintOf(err error) string {
	var f *Failure
	for errors.As(err, &f) {
		if f.Hint != "" {
			return f.Hint
		}
		err = f.Err
	}
	return ""
}

// Problem 显示一个没法继续的问题和建议，用在不会再有结果摘要的地方
// （例如还没开始就连不上 Docker）。
func (s *Screen) Problem(reason, hint string) {
	s.logFailure(reason, hint)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearLine()
	s.keep(s.color(red, "✗") + " " + reason)
	if hint != "" {
		s.keep("  建议：" + hint)
	}
}

func (s *Screen) logFailure(reason, hint string) {
	if hint != "" {
		s.log.Printf("失败原因：%s（建议：%s）", reason, hint)
	} else {
		s.log.Printf("失败原因：%s", reason)
	}
}

// Failure 返回第一条失败原因；没有失败时为 nil。
func (s *Screen) Failure() *Failure {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failure
}

// Warnings 返回已经显示过的警告。
func (s *Screen) Warnings() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.warnings...)
}

// Finish 做开始了就要做完的收尾 f（回滚、恢复停下的容器）：给它的 context 不随 Ctrl+C 取消。收尾时用户按
// Ctrl+C，先提醒现在停止可能留下没收拾完的东西，再按一次才立即结束（按键的处理见 cli）。
func (s *Screen) Finish(ctx context.Context, f func(context.Context)) {
	s.finishing.Add(1)
	defer s.finishing.Add(-1)
	f(context.WithoutCancel(ctx))
}

// Finishing 表示眼下正在做 Finish 的收尾。
func (s *Screen) Finishing() bool { return s.finishing.Load() > 0 }

// Remind 显示一条提醒，写进日志。和警告一样醒目，但不汇总到最终结果（见 Warn）。
func (s *Screen) Remind(msg string) {
	s.log.Printf("提醒：%s", msg)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearLine()
	s.keep("    " + s.Orange("!") + " " + msg)
}

// Println 输出普通文字（菜单、说明等），会先清掉进度行。
func (s *Screen) Println(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearLine()
	fmt.Fprintln(s.out, text)
}

// Note 在步骤行里显示一条状态（如健康检查等待中）。非终端时最多每 10 秒一行。
func (s *Screen) Note(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tty {
		s.draw(s.label(text))
		return
	}
	if now := s.now(); now.Sub(s.lastNote) >= 10*time.Second {
		s.lastNote = now
		fmt.Fprintf(s.out, "[进度] %s\n", s.label(text))
	}
}

// Count 在步骤行里显示“第几个/共几个”，例如逐个分析容器时。
func (s *Screen) Count(label string, current, total int, item string) {
	line := fmt.Sprintf("%s %d/%d", label, current, total)
	if item != "" {
		line += "（" + item + "）"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tty {
		s.draw(s.label(line))
	} else if current == total || current%20 == 0 {
		fmt.Fprintf(s.out, "[进度] %s\n", s.label(line))
	}
}

// Report 是任务结束时的结果摘要。
type Report struct {
	Title   string   // 例如“迁入结果”
	Result  string   // 例如“✅ 迁入成功”
	Lines   []string // 结果下面的其他行
	Next    []string // “接下来”要做的事
	Elapsed time.Duration
	Success bool
	LogPath string // 失败时显示的日志位置
}

// PrintReport 打印结果摘要。失败时附上原因、建议和日志位置。各步骤的耗时只写日志。
func (s *Screen) PrintReport(r Report) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearLine()
	var b strings.Builder
	middle := " DockHop " + r.Title + " "
	b.WriteString("\n" + strings.Repeat("━", 10) + middle + strings.Repeat("━", 10) + "\n")
	b.WriteString("结果：" + r.Result + "\n")
	for _, l := range r.Lines {
		b.WriteString(l + "\n")
	}
	if r.Elapsed >= time.Second {
		b.WriteString("耗时：" + Elapsed(r.Elapsed) + "\n")
	}
	if len(s.timings) > 0 {
		parts := make([]string, 0, len(s.timings))
		for _, t := range s.timings {
			parts = append(parts, t.Title+" "+Elapsed(t.Elapsed))
		}
		s.log.Printf("各步骤耗时：%s", strings.Join(parts, " · "))
	}
	if len(s.warnings) > 0 {
		seen := map[string]bool{}
		var uniq []string
		for _, w := range s.warnings {
			if !seen[w] {
				seen[w] = true
				uniq = append(uniq, w)
			}
		}
		b.WriteString("需要留意：\n")
		for i, w := range uniq {
			if i == 10 {
				fmt.Fprintf(&b, "  · ……还有 %d 条，见日志\n", len(uniq)-10)
				break
			}
			b.WriteString("  · " + w + "\n")
		}
	}
	if len(r.Next) > 0 {
		b.WriteString("接下来：\n")
		for _, l := range r.Next {
			b.WriteString("  · " + l + "\n")
		}
	}
	if !r.Success {
		if s.failure != nil {
			b.WriteString("原因：" + s.failure.Error() + "\n")
			hint := s.failure.LocalHint
			if hint == "" {
				hint = s.failure.Hint
			}
			if hint != "" {
				b.WriteString("建议：" + hint + "\n")
			}
		}
		if r.LogPath != "" {
			b.WriteString("日志：" + r.LogPath + "\n")
			b.WriteString("      本地日志保留容器输出以便排查（已隐藏密钥密码）；若手动贴到公开 Issue，发帖前请先核对。\n")
		}
	}
	b.WriteString(strings.Repeat("━", 20+displayWidth(middle)) + "\n")
	fmt.Fprint(s.out, b.String())
}
