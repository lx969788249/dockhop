package restore

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/compose"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/preflight"
	"github.com/lx969788249/dockhop/internal/spec"
	"github.com/lx969788249/dockhop/internal/transfer"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 迁入前检查：从旧服务器取来迁移计划，按它检查新服务器能不能迁入。这时还没下载、也没改动
// 任何东西；迁移计划是检查和核对下载文件的依据，没有它不能迁入。

// client 连旧服务器，最多等 15 秒（测试时可以改短）。
func (r *run) client() *transfer.Client {
	return transfer.NewClient(r.opts.Link, cmp.Or(r.Test.ConnectTimeout, 15*time.Second), r.Log.Printf)
}

func (r *run) fetchPlan(ctx context.Context) (*bundle.Plan, error) {
	s := r.Screen
	s.Note("连接旧服务器 " + r.opts.Link.Host)
	raw, err := r.client().FetchPlan(ctx)
	if errors.Is(err, transfer.ErrNoPlan) {
		// 迁移计划是迁入前检查和核对下载文件的依据，没有它不能迁入。
		return nil, &ui.Failure{Kind: transfer.ErrNoPlan, Reason: "旧服务器没有提供迁移计划，没法做迁入前检查（还没有下载或改动任何东西）",
			Hint: "在旧服务器上重新运行迁出"}
	}
	if err != nil {
		var ce *transfer.ConnError
		if errors.As(err, &ce) {
			return nil, &ui.Failure{Kind: ce, Reason: ce.Reason, Hint: ce.Hint}
		}
		return nil, &ui.Failure{Reason: "连接旧服务器失败", Err: err}
	}
	p, err := bundle.DecryptPlan(bytes.NewReader(raw), r.opts.Link)
	switch {
	case errors.Is(err, bundle.ErrPlanOlder):
		return nil, &ui.Failure{Kind: err, Reason: "这个迁移链接是旧版本的 DockHop 生成的，要在旧服务器上用最新版本重新迁出（还没有下载或改动任何东西）",
			Hint: "在旧服务器上按 Ctrl+C 结束现在的迁出，运行 bash <(curl -fsSL https://dockhop.run) 选迁出，再用新的链接迁入"}
	case errors.Is(err, bundle.ErrPlanNewer):
		return nil, &ui.Failure{Kind: err, Reason: "这个迁移链接是更新版本的 DockHop 生成的，要用最新版本迁入（还没有下载或改动任何东西）",
			Hint: "运行 bash <(curl -fsSL https://dockhop.run)，选迁入"}
	case err != nil:
		return nil, &ui.Failure{Reason: "迁移计划解不开", Err: err, Hint: "确认用的是旧服务器这次显示的完整链接"}
	}
	return p, nil
}

// check 是迁入前检查，返回这一步的摘要。
func (r *run) check(ctx context.Context, chk *checked, tool *compose.Tool) (string, error) {
	s := r.Screen
	r.skipDone(ctx, chk)
	runner := &preflight.Runner{Screen: s, Prompt: r.Prompt, Auto: r.opts.Yes, AutoWorkdir: r.pickWorkdir,
		Collect: func() (*preflight.Target, error) {
			v := ""
			if tool != nil {
				v = tool.Version
			}
			t, err := preflight.Collect(ctx, r.Docker, v)
			if err == nil {
				seen := make(map[string]string, len(t.Containers))
				for name, tc := range t.Containers {
					seen[name] = tc.ID
				}
				chk.checkedContainers = seen
			}
			return t, err
		}}
	res, err := runner.Run(chk.plan, &chk.d, preflight.Options{Existing: r.opts.Existing, BaseDir: r.workBase(chk), Home: r.Home, LocalWork: localWork})
	if err != nil {
		return "", err // 取消，或者检查没通过（*ui.Failure）
	}
	b, _ := json.Marshal(chk.d)
	r.Log.Printf("检查时的选择：%s", b)
	summary := "没有发现问题"
	if runner.Raised() {
		summary = "检查完成"
	}
	if res.NeedBytes > 0 {
		summary += " · 需要约 " + ui.HumanBytes(res.NeedBytes) + " 磁盘空间"
	}
	return summary, nil
}

// localWork 列出要写的这些东西里只能在 Docker 所在的机器上做的事，Docker 不在本机时迁入前检查
// 据此停下：往宿主机上写目录（restoreBind）、放 Compose 项目文件（installProject），以及写之前要先
// 清空的数据卷（见 mustClear）。只写进新建的有名字的卷不用清空，Docker 在别的机器上也能做。
func localWork(w preflight.Writes, t *preflight.Target) []string {
	var what []string
	if len(w.Binds) > 0 {
		what = append(what, "放目录")
	}
	if len(w.Projects) > 0 {
		what = append(what, "放 Compose 项目文件")
	}
	for _, v := range w.Volumes {
		dev := w.VolumeDevices[v]
		hasDev := dev != "" && t.Exists != nil && t.Exists(dev)
		if mustClear(v, t.Volumes[v] != nil || hasDev) {
			what = append(what, "替换已有的数据卷")
			break
		}
	}
	return what
}

// pickWorkdir 在默认下载目录所在磁盘空间不足时，静默寻找一块容量满足的本地可写大盘（优先 Docker 数据目录
// 同盘的父目录），避开与迁入要写入的目录重叠，不额外弹窗打扰用户。
func (r *run) pickWorkdir(plan *bundle.Plan, t *preflight.Target, res *preflight.Result) string {
	var excludeDev uint64
	if d, err := host.DiskOf(filepath.Join(r.Home, "work")); err == nil {
		excludeDev = d.Dev
	}
	var rootDev uint64
	dockerRoot := ""
	if t.Local && t.DockerRoot != "" {
		dockerRoot = t.DockerRoot
		if rd, err := host.DiskOf(dockerRoot); err == nil {
			rootDev = rd.Dev
		}
	}
	baseNeed := uint64(max(res.NeedBytes, 0))
	imgBytes := uint64(max(plan.Sizes.Images, 0))
	if rootDev != 0 && excludeDev == rootDev && baseNeed >= imgBytes {
		baseNeed -= imgBytes
	}
	needFor := func(d host.Disk) uint64 {
		if rootDev != 0 && d.Dev == rootDev {
			return baseNeed + imgBytes
		}
		return baseNeed
	}
	ch, ok := host.PickWorkdir(dockerRoot, excludeDev, needFor, func(dir string) bool {
		return workdirClashes(plan, dir)
	})
	if !ok {
		return ""
	}
	r.Screen.Detail("默认下载目录所在磁盘空间不足，临时文件已改放到 %s（剩余 %s，迁入完成后自动删除）",
		ch.Dir, ui.HumanBytes(int64(ch.Disk.Free)))
	return ch.Dir
}

func workdirClashes(plan *bundle.Plan, dir string) bool {
	for _, b := range plan.Binds {
		for _, p := range append([]string{b.Path}, b.AllLinks()...) {
			if preflight.HomeClash(p, dir) != nil {
				return true
			}
		}
	}
	for _, v := range plan.Volumes {
		if dev := spec.LocalBindDevice(v.Driver, v.Opts); dev != "" && preflight.HomeClash(dev, dir) != nil {
			return true
		}
	}
	for _, p := range plan.Projects {
		for _, path := range append([]string{p.WorkingDir}, p.Outside...) {
			if preflight.HomeClash(path, dir) != nil {
				return true
			}
		}
	}
	return false
}
