// Package cli 解析命令和选项，把工作分派给迁出和迁入。
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/lx969788249/dockhop/internal/backup"
	"github.com/lx969788249/dockhop/internal/crypto"
	"github.com/lx969788249/dockhop/internal/restore"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 退出码。
const (
	ExitOK          = 0
	ExitFailed      = 1
	ExitUsage       = 2
	ExitInterrupted = 130
)

// Env 是程序运行的环境，测试时可以替换。
type Env struct {
	Stdout   io.Writer
	Stderr   io.Writer
	TTY      bool      // 标准错误是不是终端（决定颜色和进度的显示方式）
	Input    io.Reader // 可以提问时是终端输入，否则为 nil
	Getenv   func(string) string
	Version  string
	Context  context.Context
	HomeDir  func() (string, error)
	Platform string     // 例如 linux/amd64
	Width    func() int // 终端有多少列；0 表示不知道
	Args     []string
	Count    string // 成功完成迁移的次数的地址（见 count.go）；为空时不访问
	Failed   string // 迁移失败的次数的地址（见 count.go）；为空时不访问
	Report   string // 脱敏错误日志上报的地址（见 report.go）；为空时不询问也不上传
	// Interrupts 是用户按的 Ctrl+C（以及 SIGTERM、SIGHUP），按 watchInterrupts 的规则处理；为空时不处理。
	Interrupts <-chan os.Signal
	// Exit 立即结束程序（收尾时用户确认要停止，见 watchInterrupts），默认 os.Exit。
	Exit func(code int)

	// 一次运行只有一个屏幕和一个提问器：同一个终端输入只能有一个地方在读。
	screen *ui.Screen
	prompt *ui.Prompter
}

func (e *Env) fill() {
	if e.Getenv == nil {
		e.Getenv = os.Getenv
	}
	if e.Context == nil {
		e.Context = context.Background()
	}
	if e.HomeDir == nil {
		e.HomeDir = userHome
	}
	if e.Platform == "" {
		e.Platform = runtime.GOOS + "/" + runtime.GOARCH
	}
	if e.Version == "" {
		e.Version = "dev"
	}
	if e.Exit == nil {
		e.Exit = os.Exit
	}
}

// watchInterrupts 处理用户按的 Ctrl+C（以及 SIGTERM、SIGHUP）：平时让手上的事停下（cancel），已经改动过的
// 接着收尾（删除迁入的内容、放回原来的服务，恢复停下的容器），收尾要做完才退出。收尾时（见
// ui.Screen.Finish）按，或者已经停下了又按，提醒现在停止可能留下没收拾完的东西、确定就再按一次；提醒之后
// 再按，立即结束，下次运行接着收尾。平时连按两下只会停下、提醒：第一下引起的收尾照样做完。
func (e *Env) watchInterrupts(cancel func()) {
	reminded := false
	for range e.Interrupts {
		switch {
		case reminded:
			e.Exit(ExitInterrupted)
			return
		case e.Context.Err() == nil && !e.screen.Finishing():
			cancel()
		default:
			cancel()
			e.screen.Remind("正在收尾。现在停止可能会留下没收拾完的东西（比如没删完的迁入内容、还停着的服务），下次运行 DockHop " +
				"会接着处理。确定要立即停止，请再按一次 Ctrl+C")
			reminded = true
		}
	}
}

// userHome 是当前用户的主目录：先看 HOME，没设置时（例如有的定时任务里）按用户信息找。
func userHome() (string, error) {
	if h, err := os.UserHomeDir(); err == nil {
		return h, nil
	}
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	return u.HomeDir, nil
}

// dockhopHome 是日志、记录和工作文件的目录：DOCKHOP_HOME，默认 ~/.dockhop。总是绝对路径：
// 锁文件的路径记在临时容器的标签上，用来判断它是哪个任务的，从别的目录运行时也要认得出。
// 找不到主目录时不退回 /tmp：谁都能先在那里放一个软链接，以 root 运行时会跟着它改别的文件。
// own 表示它是 DockHop 自己的目录（默认的 ~/.dockhop）；用 DOCKHOP_HOME 指定的是用户的目录。
func (e *Env) dockhopHome() (home string, own bool, err error) {
	if h := e.Getenv("DOCKHOP_HOME"); h != "" {
		if abs, err := filepath.Abs(h); err == nil {
			return abs, false, nil
		}
		return h, false, nil
	}
	dir, err := e.HomeDir()
	if err == nil && dir == "" {
		err = errors.New("是空的")
	}
	if err != nil {
		return "", false, fmt.Errorf("找不到当前用户的主目录：%v", err)
	}
	home, err = filepath.Abs(filepath.Join(dir, ".dockhop"))
	return home, true, err
}

const helpText = `DockHop：只需两步，完整迁移你的 Docker。

用法：
  dockhop                     显示菜单
  dockhop out [选项]          迁出：打包这台服务器上的服务，生成迁移链接（在旧服务器上运行）
  dockhop in [链接] [选项]    迁入：将服务迁到这台服务器（在新服务器上运行）
  dockhop version             显示版本

迁出选项：
  --port 端口          下载服务的端口（默认 8080，被占用时自动往后找）
  --host 地址          链接里使用的公网 IP 或域名（默认自动探测）
  --include a,b        按容器名只迁移指定的容器（填 Compose 项目中任一容器名会迁移整个项目），不显示菜单
  --stop-shared        不能提问时，允许临时停止和所选容器共用数据的其他容器

迁入选项（都是给不能提问的场合用的，平时会直接问你）：
  --yes                检查发现的问题自动采用推荐做法（未指定 --existing 时遇到同名服务默认替换）
  --existing 方式      已有同名服务时：replace 替换（失败时放回原来的）、skip 跳过、fail 遇到同名服务时停止
  --keep-succeeded     有服务没能启动时，保留已经正常运行的（默认全部删除）

环境变量：
  DOCKHOP_HOME         日志、记录和工作文件的目录（默认 ~/.dockhop），磁盘不够时换到大一点的盘
  DOCKHOP_NO_STATS=1   不统计、也不显示迁移次数（也认 DO_NOT_TRACK=1）

迁移链接里有特殊字符，在命令里使用时请用单引号括起来：dockhop in '链接'
`

// Run 运行一条命令，返回退出码。
func Run(args []string, env Env) int {
	// 迁入时在临时容器里运行的内部命令（清空数据卷、删除文件），不出现在帮助里。
	if len(args) >= 1 && (args[0] == "__clear" || args[0] == "__remove") {
		if err := restore.Helper(args[0], args[1:]); err != nil {
			fmt.Fprintln(env.Stderr, err)
			return ExitFailed
		}
		return ExitOK
	}
	env.fill()
	// 帮助和版本可以写在子命令前后任意位置。
	var rest []string
	for _, a := range args {
		switch a {
		case "-h", "--help", "help":
			fmt.Fprint(env.Stdout, helpText)
			return ExitOK
		case "--version":
			rest = append(rest, "version")
		default:
			rest = append(rest, a)
		}
	}
	cmd := ""
	if len(rest) > 0 {
		cmd, rest = rest[0], rest[1:]
	}
	env.Args = args
	cancel := func() {}
	if env.Interrupts != nil {
		env.Context, cancel = context.WithCancel(env.Context)
		defer cancel()
	}
	env.screen = ui.New(env.Stderr, env.TTY, nil).WithContext(env.Context)
	env.screen.SetWidth(env.Width)
	env.screen.SetBanner(ui.Banner(env.Version, env.TTY))
	if env.Interrupts != nil {
		go env.watchInterrupts(cancel)
	}
	env.prompt = ui.NewPrompter(env.Input, env.Stderr).WithContext(env.Context)
	err := dispatch(cmd, rest, &env)
	return exitCode(err, env.Stderr)
}

func dispatch(cmd string, args []string, env *Env) error {
	switch cmd {
	case "":
		return menu(env)
	case "version":
		fmt.Fprintf(env.Stdout, "DockHop %s（%s）\n", env.Version, env.Platform)
		return nil
	case "out":
		opts, err := parseOut(args)
		if err != nil {
			return err
		}
		env.screen.Start()
		return runOut(env, opts)
	case "in":
		opts, err := parseIn(args)
		if err != nil {
			return err
		}
		env.screen.Start()
		return runIn(env, opts)
	default:
		if strings.HasPrefix(cmd, "-") {
			return usageErr("不认识的选项 %s，运行 dockhop --help 查看用法", cmd)
		}
		return usageErr("不认识的命令 %s。迁出用 dockhop out，迁入用 dockhop in '链接'，运行 dockhop --help 查看全部用法", cmd)
	}
}

func menu(env *Env) error {
	if !env.prompt.Interactive() {
		fmt.Fprint(env.Stdout, helpText)
		return usageErr("没有可以输入的终端，请直接写明命令，例如 dockhop out 或 dockhop in '链接'")
	}
	n := migrations(env)
	env.screen.Start()
	if n >= shownFrom {
		env.screen.Println(" 已协助完成迁移：" + env.screen.Green(strconv.Itoa(n)) + " 次\n")
	}
	choice, err := env.prompt.Menu([]string{"迁出", "迁入"})
	if err != nil {
		return err
	}
	if choice == 1 {
		env.screen.Refresh()
		return runOut(env, OutOptions{Port: 8080})
	}
	return runIn(env, InOptions{}) // 粘贴完链接再清屏
}

func runOut(env *Env, opts OutOptions) error {
	t, err := startTask(env, "out")
	if err != nil {
		return err
	}
	if err := backup.RecoverInterrupted(env.Context, t.docker, t.home, t.screen, t.prompt); err != nil {
		t.finish(err)
		if ui.Canceled(err) {
			return err
		}
		t.screen.Problem(err.Error(), "")
		return ui.ErrReported
	}
	wait := func() {} // 迁出失败时发出的计数，退出前等它结束
	point := ""
	err = backup.Run(env.Context, backup.Deps{
		Docker: t.docker, Screen: t.screen, Prompt: t.prompt, Log: t.log, Redactor: t.redactor,
		Home: t.home, OwnHome: t.ownHome, Version: env.Version, Test: t.test,
		Failed: func(p string) { point = p; wait = countFailed(env, p) },
	}, backup.Options{Include: opts.Include, StopShared: opts.StopShared, Port: opts.Port, Host: opts.Host})
	t.finish(err)
	wait()
	if point == "" {
		point = backup.StepPoint(t.screen.Step())
	}
	offerLogUpload(t, err, "out", point, opts.Host, "")
	return err
}

// readLink 取得迁移链接：命令里写了就用，否则在终端里请用户粘贴。
func readLink(env *Env, given string) (crypto.Link, error) {
	if given != "" {
		return crypto.ParseLink(given)
	}
	if !env.prompt.Interactive() {
		return crypto.Link{}, usageErr("请在命令后面写上迁移链接，例如 dockhop in '链接'")
	}
	var link crypto.Link
	_, err := env.prompt.Ask("请粘贴旧服务器上显示的迁移链接：", func(s string) error {
		l, err := crypto.ParseLink(s)
		if err != nil {
			return err
		}
		link = l
		return nil
	})
	return link, err
}

func runIn(env *Env, opts InOptions) error {
	link, err := readLink(env, opts.Link)
	if err != nil {
		var le *crypto.LinkError
		if errors.As(err, &le) {
			env.screen.Problem(err.Error(), "")
			return ui.ErrReported
		}
		return err
	}
	if opts.Link == "" {
		env.screen.Refresh() // 菜单和粘贴的一长串链接不用留在屏幕上
	}
	t, err := startTask(env, "in")
	if err != nil {
		return err
	}
	t.redactor.AddSecret(link.Secret())
	wait := func() {} // 迁入成功、失败时发出的计数，退出前等它结束
	point := ""
	err = restore.Run(env.Context, restore.Deps{
		Docker: t.docker, Screen: t.screen, Prompt: t.prompt, Log: t.log, Redactor: t.redactor,
		Home: t.home, OwnHome: t.ownHome, Version: env.Version, Test: t.test,
		Succeeded: func() { wait = countSucceeded(env) },
		Failed:    func(p string) { point = p; wait = countFailed(env, p) },
	}, restore.Options{Link: link, Yes: opts.Yes, Existing: opts.Existing, KeepSucceeded: opts.KeepSucceeded})
	t.finish(err)
	wait()
	if point == "" {
		point = restore.StepPoint(t.screen.Step())
	}
	offerLogUpload(t, err, "in", point, link.Host, link.Token)
	return err
}

func exitCode(err error, stderr io.Writer) int {
	if err == nil {
		return ExitOK
	}
	var ue *UsageError
	switch {
	case errors.As(err, &ue):
		fmt.Fprintln(stderr, "✗ "+ue.Msg)
		return ExitUsage
	case errors.Is(err, ui.ErrCancelled):
		return ExitInterrupted
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(stderr, "\n已取消。")
		return ExitInterrupted
	case errors.Is(err, ui.ErrNotInteractive):
		fmt.Fprintln(stderr, "✗ 需要回答问题，但没有可以输入的终端")
		return ExitUsage
	case errors.Is(err, io.EOF):
		fmt.Fprintln(stderr, "\n已取消。")
		return ExitInterrupted
	case errors.Is(err, ui.ErrReported), errors.Is(err, flag.ErrHelp):
		return ExitFailed
	default:
		fmt.Fprintln(stderr, "✗ "+err.Error())
		return ExitFailed
	}
}
