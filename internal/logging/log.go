// Package logging 负责运行日志和诊断文件。
//
// 屏幕只显示步骤、进度、警告和结果；每一步的细节、执行的操作和返回的错误都
// 写进日志。成功、或者什么都没做就取消时日志自动删除，失败时保留并在结果里给出
// 位置，方便用户反馈。
// 写入前统一隐藏密钥和密码。
package logging

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Logger 写一份运行日志。零值和 nil 都可以安全使用（什么也不写）。
type Logger struct {
	mu       sync.Mutex
	f        *os.File
	path     string
	redactor *Redactor
	now      func() time.Time
}

// Open 在 dir 下创建一份日志，文件名形如 in-20261021-120000-1234.log。
// 目录和文件只有当前用户能读。
func Open(dir, kind string, redactor *Redactor) (*Logger, error) {
	if redactor == nil {
		redactor = &Redactor{}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	_ = os.Chmod(dir, 0o700)
	name := fmt.Sprintf("%s-%s-%d.log", kind, time.Now().Format("20060102-150405"), os.Getpid())
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	return &Logger{f: f, path: path, redactor: redactor, now: time.Now}, nil
}

// Path 是日志文件的位置；没有日志时为空。
func (l *Logger) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// 本地专用日志片段的边界标记：包含容器 stdout/stderr、健康检查输出等任意业务自由文本。
// 它们完整保存在用户本机日志里方便排障，上传脱敏日志前由 SanitizeForUpload 整段剥离。
const (
	localBegin = "<<< DOCKHOP LOCAL-ONLY BEGIN >>>"
	localEnd   = "<<< DOCKHOP LOCAL-ONLY END >>>"
)

func escapeLocalMarkers(s string) string {
	s = strings.ReplaceAll(s, localBegin, "[local-marker]")
	return strings.ReplaceAll(s, localEnd, "[local-marker]")
}

// Printf 追加一行带时间的日志（同时转义可能伪造的本地段边界标记，防止普通日志截断上传内容）。
func (l *Logger) Printf(format string, args ...any) {
	if l == nil || l.f == nil {
		return
	}
	msg := escapeLocalMarkers(l.redactor.Redact(fmt.Sprintf(format, args...)))
	l.mu.Lock()
	defer l.mu.Unlock()
	ts := l.now().Format("15:04:05")
	for _, line := range strings.Split(strings.TrimRight(msg, "\n"), "\n") {
		fmt.Fprintf(l.f, "[%s] %s\n", ts, line)
	}
}

// LocalPrintf 追加一条仅保留在本地日志的记录（如容器输出摘要、健康检查输出），
// 上传脱敏日志前会被整段剥离，绝不会离开本机。
func (l *Logger) LocalPrintf(format string, args ...any) {
	l.LocalBlock("", fmt.Sprintf(format, args...))
}

// LocalBlock 写入一段仅保留在本地日志的多行内容（如容器最后 100 行输出），
// 上传脱敏日志前会被整段剥离。写入前会转义内容里可能出现的边界标记，防止伪造截断。
func (l *Logger) LocalBlock(header, text string) {
	if l == nil || l.f == nil {
		return
	}
	clean := func(s string) string {
		return escapeLocalMarkers(l.redactor.Redact(s))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	ts := l.now().Format("15:04:05")
	fmt.Fprintln(l.f, localBegin)
	if header != "" {
		fmt.Fprintf(l.f, "[%s] %s\n", ts, clean(header))
	}
	if trimmed := strings.TrimRight(clean(text), "\n"); trimmed != "" {
		for _, line := range strings.Split(trimmed, "\n") {
			if header == "" {
				fmt.Fprintf(l.f, "[%s] %s\n", ts, line)
			} else {
				fmt.Fprintln(l.f, line)
			}
		}
	}
	fmt.Fprintln(l.f, localEnd)
}

// Block 原样写入一段多行内容（如环境信息），同样会隐藏秘密并转义边界标记。
func (l *Logger) Block(text string) {
	if l == nil || l.f == nil {
		return
	}
	safe := escapeLocalMarkers(l.redactor.Redact(text))
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprint(l.f, safe)
	if !strings.HasSuffix(safe, "\n") {
		fmt.Fprintln(l.f)
	}
}

// Outcome 是任务的结局，决定日志留不留。
type Outcome int

const (
	// Failed 失败了：日志留着，方便反馈问题。
	Failed Outcome = iota
	// Cancelled 什么都没做就取消了：这份日志没有用。
	Cancelled
	// Succeeded 成功了：这份日志，和同一种任务以前失败时留下的日志，都用不上了。
	Succeeded
)

// Finish 结束日志，按结局删掉用不上的（keep 时都留着，测试用），目录空了就顺手删掉。
// 返回这份日志是否还在。
func (l *Logger) Finish(o Outcome, keep bool) bool {
	if l == nil || l.f == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.f.Close()
	l.f = nil
	if keep || o == Failed {
		return true
	}
	_ = os.Remove(l.path)
	if o == Succeeded {
		// 文件名按时间排序：只删更早的。更晚的属于同时开始的另一个任务（例如没拿到锁的）。
		name := filepath.Base(l.path)
		kind, _, _ := strings.Cut(name, "-")
		old, _ := filepath.Glob(filepath.Join(filepath.Dir(l.path), kind+"-*.log"))
		for _, p := range old {
			if filepath.Base(p) < name {
				_ = os.Remove(p)
			}
		}
	}
	_ = os.Remove(filepath.Dir(l.path))
	return false
}
