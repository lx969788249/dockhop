// Package backup 是迁出：在旧服务器上选择容器、读取配置、短暂停机打包数据、
// 保存镜像，生成加密的迁移包，并提供下载，直到新服务器迁入完成。
//
// 这个文件是迁出的骨架：Run 加锁、执行、收尾（恢复停下的容器、删掉工作文件）、显示结果；
// steps 按屏幕上的六个步骤依次调用各个环节。每个环节在自己的文件里：
//
//	select.go    选择要迁移的服务
//	collect.go   读取配置：容器、数据卷、目录、Compose 项目
//	confirm.go   停机之前的确认
//	capture.go   分批停下容器，读出要打包的数据（容器里的改动、数据卷、目录）
//	pack.go      停机打包、导出镜像
//	plan.go      迁移计划（新服务器下载之前据此检查）
//	serve.go     提供下载，等新服务器迁入
//	state.go     停机记录：被强制结束后把停下的容器恢复原状
//	report.go    结果摘要
package backup

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/lx969788249/dockhop/internal/compose"
	"github.com/lx969788249/dockhop/internal/crypto"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/helper"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/logging"
	"github.com/lx969788249/dockhop/internal/spec"
	"github.com/lx969788249/dockhop/internal/testpoint"
	"github.com/lx969788249/dockhop/internal/transfer"
	"github.com/lx969788249/dockhop/internal/ui"
)

// Options 是迁出的选项。
type Options struct {
	Include    []string
	StopShared bool
	Port       int
	Host       string
}

// Deps 是迁出需要的外部条件。
type Deps struct {
	Docker   *docker.Client
	Screen   *ui.Screen
	Prompt   *ui.Prompter
	Log      *logging.Logger
	Redactor *logging.Redactor
	Home     string
	OwnHome  bool // 默认 ~/.dockhop 时为 true；用户显式指定 DOCKHOP_HOME 时为 false（不越权换盘）
	Version  string
	Test     testpoint.Settings // 测试用的设置，照常运行时是零值（见 testpoint）
	// Failed 在停机打包之后迁出失败时调用一次，传入不含隐私信息的固定错误点代号（如 out:pack），
	// 可以为空；还没改动就取消或者停下、按 Ctrl+C 中断、传输开始之后自己结束传输时都不调用（见 ending）。
	// 之后还有收尾：显示结果。
	Failed func(point string)
}

// totalSteps 是迁出一共几步。
const totalSteps = 6

// run 保存一次迁出过程中的状态，出错或中断时据此收拾。
type run struct {
	Deps
	opts           Options
	started        time.Time
	rid            string
	engineID       string // 当前连接的 Docker 引擎稳定 ID（Info().ID），写入停机记录防跨引擎误删
	workdir        string
	stopped        []StoppedContainer // 已经停下、还没恢复的源容器
	chosen         string             // 迁移哪些服务，写在步骤结果和最终结果里
	restored       int
	toRestore      int
	downtime       time.Duration
	tempTags       []string // 为导出旧版本镜像临时加的名字
	composeVersion string
	server         *transfer.Server
	status         string // 新服务器报告的迁入结果
	summary        []string
}

// Run 执行迁出。不管成功、失败还是被中断，都会把源容器恢复原状、删除临时文件，
// 最后打印结果摘要。
func Run(ctx context.Context, d Deps, o Options) error {
	r := newRun(d, o)
	lock, err := host.TryLock(lockPath(d.Home))
	if err != nil {
		d.Screen.Problem(err.Error(), "")
		return ui.ErrReported
	}
	defer lock.Unlock()
	helper.Clean(ctx, d.Docker, lockPath(d.Home))
	dropStale(d.Home)

	err = r.runSteps(ctx)
	r.Screen.StepFailed(err)
	r.cleanup()
	end := r.ending(ctx, err)
	if end == endFailed && d.Failed != nil {
		d.Failed(r.failPoint(err))
	}
	return r.report(end)
}

// newRun 按 d、o 准备一次迁出。
func newRun(d Deps, o Options) *run {
	return &run{Deps: d, opts: o, started: time.Now(), rid: randomID()}
}

// dropStale 删掉以前的迁出被强制结束时留下的工作目录（迁移包和镜像文件）。正常结束时 cleanup
// 会删掉；同一个目录里同时只能有一个迁出，拿到锁之后还在的都是遗留的。
func dropStale(home string) {
	dropStaleIn(filepath.Join(home, "work"))
}

func dropStaleIn(base string) {
	old, _ := filepath.Glob(filepath.Join(base, "out-*"))
	for _, dir := range old {
		if host.IsOwnedDir(dir) {
			_ = os.RemoveAll(dir)
		}
	}
}

// runSteps 执行 steps，兜住意外 panic 并转成失败错误，确保外层的 cleanup（恢复已停下的源容器、删临时文件）绝不会被跳过。
func (r *run) runSteps(ctx context.Context) (err error) {
	defer func() {
		if v := recover(); v != nil {
			r.Log.Printf("迁出过程发生未预料的内部错误（panic）：%v\n%s", v, debug.Stack())
			err = &ui.Failure{Reason: fmt.Sprintf("程序发生未预料的内部错误（%v）", v), Hint: "已尝试恢复停下的容器，请保留日志文件并反馈给开发者"}
		}
	}()
	return r.steps(ctx)
}

// steps 按屏幕上的六个步骤依次执行各个环节。停机之前的检查和确认都在打包（第 4 步）之前做完。
func (r *run) steps(ctx context.Context) error {
	s, dc := r.Screen, r.Docker

	s.Begin(1, totalSteps, "检查环境")
	info, err := dc.Info(ctx)
	if err != nil {
		return &ui.Failure{Reason: "读取 Docker 信息失败", Err: err}
	}
	r.engineID = info.ID
	tool, terr := compose.Detect(ctx, dc.Host())
	envSummary := "Docker " + info.ServerVersion
	if terr == nil {
		r.composeVersion = tool.Version
		envSummary += " · Compose " + tool.Version
		r.Log.Printf("Compose：%s", tool)
	} else {
		tool = nil
	}
	s.End(envSummary)

	s.Begin(2, totalSteps, "选择要迁移的服务")
	inv, err := buildInventory(ctx, dc, s)
	if err != nil {
		return &ui.Failure{Err: err}
	}
	chosen, err := chooseUnits(inv, r.opts.Include, s, r.Prompt)
	if ui.Canceled(err) {
		return err
	}
	if err != nil {
		return &ui.Failure{Err: err}
	}
	sel, err := withDependencies(inv, chosen, s)
	if err != nil {
		return &ui.Failure{Err: err}
	}
	if tool == nil && sel.projectCount() > 0 {
		s.Warn("这台服务器上找不到 docker compose 命令，无法核对 Compose 配置，将直接迁移项目目录")
	}
	r.chosen = chosenText(sel)
	s.End(r.chosen)

	s.Begin(3, totalSteps, "读取配置")
	col, err := collect(ctx, dc, tool, inv, sel, r.Home, s)
	if err != nil {
		return &ui.Failure{Err: err}
	}
	for _, v := range col.secrets {
		r.Redactor.AddSecret(v)
	}
	if !dc.Local() && (len(col.binds) > 0 || len(col.projects) > 0) {
		return &ui.Failure{Reason: "Docker 不在这台服务器上（DOCKER_HOST 指向了别的机器），没法读取容器挂载的目录和 Compose 项目文件",
			Hint: "请在 Docker 所在的服务器上直接运行 DockHop"}
	}
	for _, p := range col.systemOnly {
		s.Detail("宿主机系统路径只在新服务器重建挂载、不迁移内容：%s", p)
	}
	if err := r.confirmDrift(col); err != nil {
		return err
	}
	if err := r.confirmShared(col); err != nil {
		return err
	}
	if err := r.checkAutoRemove(col); err != nil {
		return err
	}
	for _, it := range col.sel.items {
		switch {
		case it.c.State.Status == "restarting":
			s.Warn("容器 %s 在这台服务器上正在反复重启，迁到新服务器后很可能仍无法正常启动", it.name())
		case it.c.State.Health != nil && it.c.State.Health.Status == "unhealthy":
			s.Warn("容器 %s 在这台服务器上当前状态是不健康（unhealthy），迁入时只确认它稳定运行、不等健康检查通过", it.name())
		}
	}
	for _, it := range col.sel.items {
		if size := col.layerBytes[it]; size > largeLayer {
			s.Warn("容器 %s 里没挂载出来的改动有 %s，会在停机期间一起打包，停机时间会因此变长；"+
				"如果是日志、缓存、崩溃转储这类没用的文件，可以先删掉再迁出",
				it.name(), ui.HumanBytes(size))
		}
	}
	for _, p := range col.projects {
		for _, f := range p.skipped {
			s.Warn("Compose 项目 %s 目录里未挂载进容器的大文件 %s 没有迁移（超过 100MB，容器挂载目录和数据卷不限大小）；需要的话请手动复制", p.u.project, f)
		}
	}
	if unknown := unknownVolumeNames(col.volumes); len(unknown) > 0 {
		s.Warn("数据卷 %s 大小无法估算，未计入磁盘空间检查；如打包时磁盘不足，可用 DOCKHOP_HOME=空间更大的目录 重试", ui.Names(unknown))
	}
	need := col.dataBytes() + col.imageBytes
	dockerRoot := ""
	if dc.Local() {
		dockerRoot = info.DockerRootDir
	}
	disk, err := r.chooseWorkdir(need, dockerRoot)
	if err != nil {
		return err
	}
	if err := host.MarkOwnedDir(r.workdir); err != nil {
		return &ui.Failure{Reason: "无法创建工作目录 " + r.workdir, Err: err}
	}
	ln, port, err := transfer.Listen(r.opts.Port)
	if err != nil {
		return &ui.Failure{Err: err, Hint: "用 --port 换一个端口"}
	}
	addr := transfer.Address{Host: r.opts.Host}
	if addr.Host == "" {
		addr = transfer.DetectAddress(ctx)
	}
	if addr.Note != "" {
		s.Warn("%s", addr.Note)
	}
	link, err := crypto.NewLink(addr.Host, port)
	if err != nil {
		ln.Close()
		return &ui.Failure{Reason: "生成迁移链接失败", Err: err}
	}
	r.Redactor.AddSecret(link.Secret())
	free := "剩余空间未知"
	if disk.Total > 0 {
		free = "剩余 " + ui.HumanBytes(int64(disk.Free))
	}
	s.End(fmt.Sprintf("数据和镜像约 %s · 磁盘%s", ui.HumanBytes(need), free))

	bundlePath := filepath.Join(r.workdir, "bundle")
	planPath := filepath.Join(r.workdir, "plan")
	m, size, sum, err := r.pack(ctx, col, link, bundlePath)
	if err != nil {
		ln.Close()
		return err
	}
	images := len(m.Images.Refs)

	// 迁移计划是新服务器做迁入前检查、核对下载的文件的依据，没有它不能迁入。
	if err := writePlan(planPath, link, buildPlan(m, col, size, sum)); err != nil {
		ln.Close()
		return &ui.Failure{Reason: "生成迁移计划失败", Err: err, Hint: "执行 df -h 检查磁盘空间后重新运行"}
	}
	s.End(fmt.Sprintf("%d 个镜像 · 迁移包共 %s", images, ui.HumanBytes(size+imageFileBytes(m.ImageFiles))))

	s.Begin(6, totalSteps, "启动下载服务")
	return r.serve(ctx, ln, link, bundlePath, planPath, m.ImageFiles)
}

// largeLayer：容器里没挂载出来的改动超过这么大时，停机前提醒。
const largeLayer = 100 << 20

// cleanup 收尾：恢复还停着的源容器、删掉临时快照和临时容器、关闭下载服务、
// 删除工作目录。中断时也会执行，开始了就做完（见 ui.Screen.Finish），最多等 5 分钟。
func (r *run) cleanup() {
	r.Screen.Finish(context.Background(), func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		if r.server != nil {
			_ = r.server.Shutdown(ctx)
		}
		if len(r.stopped) > 0 {
			failed := restoreStates(ctx, r.Docker, r.stopped, r.Screen)
			r.restored = r.toRestore - len(failed)
			if len(failed) == 0 {
				_ = removeStopped(r.Home)
			} else {
				r.Screen.Error(fmt.Sprintf("有 %d 个源容器没能恢复原来的状态：%s", len(failed), strings.Join(failed, "、")),
					"立即执行 docker ps -a 检查，并用 docker start 容器名 手动启动")
			}
			r.stopped = nil
		}
		r.removeTempTags()
		helper.Clean(ctx, r.Docker, lockPath(r.Home))
		if r.workdir != "" {
			if err := os.RemoveAll(r.workdir); err != nil {
				r.Screen.Warn("临时文件没能删除，请手动删除：%s", r.workdir)
			} else if parent := filepath.Dir(r.workdir); filepath.Clean(parent) != filepath.Clean(filepath.Join(r.Home, "work")) {
				host.RemoveOwnedWorkdirIfEmpty(parent)
			}
		}
	})
}

// chooseWorkdir 选择临时打包目录：默认放在 r.Home/work；若所在磁盘空间不够且 Docker 数据目录在另一块
// 更大的本地盘上，静默放到其同盘父目录 .dockhop-work，结束后自动删除。
func (r *run) chooseWorkdir(need int64, dockerRoot string) (host.Disk, error) {
	r.workdir = filepath.Join(r.Home, "work", "out-"+r.rid)
	disk, err := host.DiskOf(r.workdir)
	if err != nil || disk.Free >= uint64(need) {
		return disk, nil
	}
	if r.OwnHome {
		if dir, altDisk, ok := host.DockerWorkdir(dockerRoot, disk.Dev, uint64(need)); ok && !spec.IsSystemPath(filepath.Dir(dir)) {
			if ws, err := host.PrepareOwnedWorkdir(dir); err == nil {
				dropStaleIn(ws)
				r.workdir = filepath.Join(ws, "out-"+r.rid)
				r.Screen.Detail("默认工作目录所在磁盘空间不足（剩余 %s），临时迁移包改放到 %s（剩余 %s，结束后自动删除）",
					ui.HumanBytes(int64(disk.Free)), ws, ui.HumanBytes(int64(altDisk.Free)))
				return altDisk, nil
			}
		}
	}
	return host.Disk{}, &ui.Failure{Reason: fmt.Sprintf("磁盘空间可能不够：迁移包最多需要约 %s（压缩前），%s 所在磁盘只剩 %s",
		ui.HumanBytes(need), disk.Path, ui.HumanBytes(int64(disk.Free))),
		Hint: "清理磁盘，或在命令前面加上 DOCKHOP_HOME=空间更大的目录 再运行"}
}

// removeTempTags 删掉为导出旧版本镜像临时加的名字（只删名字，镜像本身还在用）。
func (r *run) removeTempTags() {
	ctx := context.Background()
	var left []string
	for _, ref := range r.tempTags {
		if err := r.Docker.RemoveImage(ctx, ref); err != nil && !docker.IsNotFound(err) {
			left = append(left, ref)
		}
	}
	r.tempTags = left
}

func randomID() string {
	const alphabet = "abcdefghijkmnopqrstuvwxyz23456789"
	b := make([]byte, 10)
	for i := range b {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		b[i] = alphabet[n.Int64()]
	}
	return string(b)
}
