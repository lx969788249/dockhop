package ui

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 进度行的三种样子：
//
//	知道总量：  [5/7] 保存镜像 ██████░░░░ 58% · 1.2GB/2.1GB · 45MB/s · 剩余约 20 秒
//	不知道总量：[4/7] 停机并打包 · 卷 mysql_data ⠹ 已处理 1.2GB · 45MB/s · 1 分 3 秒
//	没有字节数：[9/9] 启动服务 · nginx ⠹ 1 分 3 秒
//
// 长时间没有进展时在后面加一句说明（hint），让用户知道程序仍在运行、在等什么。

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// ProgressState 是画一行进度需要的全部信息，方便单独测试。
type ProgressState struct {
	Label   string
	Current int64
	Total   int64 // 0 表示不知道总量
	Elapsed time.Duration
	Rate    int64 // 字节/秒，0 表示不显示
	Spinner string
	Hint    string
}

// RenderProgress 生成一行进度文字（不含换行）。只在确实知道总量时显示百分比，
// 不用“假进度条”误导用户。
func RenderProgress(p ProgressState) string {
	label, tail := progressParts(p, 20, true)
	return label + tail
}

// FitProgress 和 RenderProgress 一样，但保证不超过 width 列：终端窄时依次去掉速度、
// 缩短进度条、截短正在处理的对象。一行进度一旦折行，\r 只能回到最后一行的开头，
// 前面那一截就会留在屏幕上。width 为 0 表示不限。
func FitProgress(p ProgressState, width int) string {
	if width <= 0 {
		return RenderProgress(p)
	}
	for _, v := range []struct {
		bar  int
		rate bool
	}{{20, true}, {20, false}, {10, false}} {
		label, tail := progressParts(p, v.bar, v.rate)
		if displayWidth(label)+displayWidth(tail) <= width {
			return label + tail
		}
	}
	label, tail := progressParts(p, 10, false)
	if room := width - displayWidth(tail); room >= 12 {
		return Truncate(label, room) + tail
	}
	return Truncate(label+tail, width)
}

// progressParts 把进度行拆成开头（步骤和对象）和后面的进度部分。
func progressParts(p ProgressState, barWidth int, showRate bool) (string, string) {
	var b strings.Builder
	cur, total := p.Current, p.Total
	if cur < 0 {
		cur = 0
	}
	switch {
	case total > 0 && cur <= total:
		percent := int(cur * 100 / total)
		// 总量常常是估算值，命令真正结束前不显示 100%。
		if percent > 99 {
			percent = 99
		}
		filled := percent * barWidth / 100
		fmt.Fprintf(&b, " %s%s %d%% · %s/%s",
			strings.Repeat("█", filled), strings.Repeat("░", barWidth-filled),
			percent, HumanBytes(cur), HumanBytes(total))
		if p.Rate > 0 && showRate {
			b.WriteString(" · " + HumanBytes(p.Rate) + "/s")
		}
		if p.Rate > 0 && total > cur {
			if left := time.Duration((total-cur)/p.Rate) * time.Second; left > 0 {
				b.WriteString(" · 剩余约 " + Elapsed(left))
			} else {
				b.WriteString(" · 即将完成")
			}
		} else if p.Spinner != "" {
			b.WriteString(" · " + p.Spinner + " " + Elapsed(p.Elapsed))
		} else {
			b.WriteString(" · " + Elapsed(p.Elapsed))
		}
	case cur > 0:
		if p.Spinner != "" {
			b.WriteString(" " + p.Spinner)
		}
		b.WriteString(" 已处理 " + HumanBytes(cur))
		if p.Rate > 0 && showRate {
			b.WriteString(" · " + HumanBytes(p.Rate) + "/s")
		}
		b.WriteString(" · " + Elapsed(p.Elapsed))
	default:
		if p.Spinner != "" {
			b.WriteString(" " + p.Spinner)
		}
		b.WriteString(" " + Elapsed(p.Elapsed))
	}
	if p.Hint != "" {
		b.WriteString(" · " + p.Hint)
	}
	return p.Label, b.String()
}

// Progress 显示一个耗时操作的进度：终端里每秒原地刷新，非终端每 10 秒输出一行。
type Progress struct {
	s        *Screen
	label    string
	hint     string
	mu       sync.Mutex
	display  string
	waitHint string
	current  atomic.Int64
	total    atomic.Int64
	base     atomic.Int64
	baseGen  atomic.Int64
	started  time.Time
	stop     chan struct{}
	done     chan struct{}
}

// StallAfter 是多久没有进展后显示说明。
var StallAfter = 30 * time.Second

// idleRateAfter 是多久没有新字节进展后暂停显示速度和预计剩余时间，
// 避免 Docker 导出/加载层间隙停顿时把速度衰减到几 KB/s、算出数天剩余时间。
const idleRateAfter = 5 * time.Second

// StartProgress 开始显示进度。total 为 0 表示不知道总量；hint 是长时间没有
// 进展时显示的说明，为空时显示“仍在进行，请耐心等待”。用完必须调用 Done。
func (s *Screen) StartProgress(label string, total int64, hint string) *Progress {
	p := &Progress{s: s, label: label, display: label, hint: hint, started: s.now(),
		stop: make(chan struct{}), done: make(chan struct{})}
	p.total.Store(total)
	s.log.Printf("开始：%s", label)
	interval := 10 * time.Second
	if s.tty {
		interval = time.Second
	}
	go p.loop(interval)
	return p
}

// Add 增加已处理的字节数。
func (p *Progress) Add(n int64) { p.current.Add(n) }

// Set 设置已处理的字节数。
func (p *Progress) Set(n int64) { p.current.Store(n) }

// SetLabel 在进行中更新当前正在处理的对象名（如切换到下一个镜像）。
func (p *Progress) SetLabel(label string) {
	p.mu.Lock()
	p.display = label
	p.mu.Unlock()
}

// SetWaitHint 设置短暂停顿（满 5 秒无新字节）时立即显示的简短说明，避免用户误以为卡死。
func (p *Progress) SetWaitHint(hint string) {
	p.mu.Lock()
	p.waitHint = hint
	p.mu.Unlock()
}

// SetBase 设置续传起点：把当前进度设为 n，但不把已有的 n 字节算进传输速度。
func (p *Progress) SetBase(n int64) {
	p.base.Store(n)
	p.baseGen.Add(1)
	p.current.Store(n)
}

// SetTotal 在开始后才知道总量时（如下载拿到响应头）设置总量。
func (p *Progress) SetTotal(n int64) { p.total.Store(n) }

// Write 让 Progress 可以直接接在 io.Copy 的数据流上计数。
func (p *Progress) Write(b []byte) (int, error) {
	p.current.Add(int64(len(b)))
	return len(b), nil
}

type rateTracker struct {
	lastAt    time.Time
	changedAt time.Time
	lastBytes int64
	rate      int64
	seenBase  int64
}

func (rt *rateTracker) step(now time.Time, cur, base, baseGen int64) (rate int64, idle time.Duration) {
	if baseGen != rt.seenBase {
		rt.seenBase = baseGen
		rt.lastBytes = base
		if cur <= base {
			rt.changedAt = now
		} else {
			rt.changedAt = rt.lastAt
		}
	}
	switch {
	case cur > rt.lastBytes:
		// 只在有新字节推进时更新速度，并按上次推进以来的真实耗时折算，不把停顿周期的 0 字节衰减进速度。
		if dt := now.Sub(rt.changedAt).Seconds(); dt > 0 {
			sample := int64(float64(cur-rt.lastBytes) / dt)
			if rt.rate == 0 {
				rt.rate = sample
			} else {
				rt.rate = (rt.rate*7 + sample*3) / 10
			}
		}
		rt.changedAt = now
	case cur < rt.lastBytes:
		rt.rate = 0
		rt.changedAt = now
	}
	rt.lastBytes, rt.lastAt = cur, now
	idle = now.Sub(rt.changedAt)
	if idle >= idleRateAfter {
		return 0, idle
	}
	return rt.rate, idle
}

func progressHint(idle time.Duration, waitHint, stallHint string) string {
	switch {
	case idle >= StallAfter:
		if stallHint != "" {
			return stallHint
		}
		return "仍在进行，请耐心等待"
	case idle >= idleRateAfter:
		return waitHint
	default:
		return ""
	}
}

func (p *Progress) loop(interval time.Duration) {
	defer close(p.done)
	t := time.NewTicker(interval)
	defer t.Stop()
	rt := rateTracker{lastAt: p.started, changedAt: p.started}
	tick := 0
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
		}
		now := p.s.now()
		gen := p.baseGen.Load()
		rate, idle := rt.step(now, p.current.Load(), p.base.Load(), gen)
		p.mu.Lock()
		display, waitHint := p.display, p.waitHint
		p.mu.Unlock()
		hint := progressHint(idle, waitHint, p.hint)
		st := ProgressState{Current: rt.lastBytes, Total: p.total.Load(), Elapsed: now.Sub(p.started), Rate: rate, Hint: hint}
		p.s.mu.Lock()
		st.Label = p.s.label(display)
		if p.s.tty {
			st.Spinner = spinnerFrames[tick%len(spinnerFrames)]
			p.s.draw(FitProgress(st, p.s.room()))
		} else {
			fmt.Fprintf(p.s.out, "[进度] %s\n", RenderProgress(st))
		}
		p.s.mu.Unlock()
		tick++
	}
}

// Done 结束进度显示。err 不为空时只记日志：失败原因由步骤结果统一说明，
// 屏幕上不重复报错。
func (p *Progress) Done(err error) {
	close(p.stop)
	<-p.done
	elapsed := p.s.now().Sub(p.started)
	cur := p.current.Load()
	extra := ""
	if cur > 0 {
		extra = " · " + HumanBytes(cur)
	}
	if err != nil {
		p.s.log.Printf("失败：%s（%v，耗时 %s%s）", p.label, err, Elapsed(elapsed), extra)
	} else {
		p.s.log.Printf("完成：%s · %s%s", p.label, Elapsed(elapsed), extra)
	}
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	if p.s.tty {
		// 回到步骤行，不留下已完成子步骤的进度文字。
		if p.s.cur != nil {
			p.s.draw(p.s.prefix() + " …")
		} else {
			p.s.clearLine()
		}
	}
}
