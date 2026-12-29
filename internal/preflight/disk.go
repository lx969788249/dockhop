package preflight

import (
	"fmt"
	"slices"
	"strings"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/spec"
	"github.com/lx969788249/dockhop/internal/ui"
)

// diskTrack 按物理设备（Dev）记录迁入各阶段的实时占用与峰值占用。
// 查不到容量的磁盘（如 ramfs / 不报容量的 FUSE）标记为 known=false，只做累计、不报空间不足。
type diskTrack struct {
	disk  host.Disk
	known bool
	cur   int64
	peak  int64
	paths []string
}

func (tr *diskTrack) add(n int64) {
	if tr == nil || n <= 0 {
		return
	}
	tr.cur += n
	if tr.cur > tr.peak {
		tr.peak = tr.cur
	}
}

func (tr *diskTrack) sub(n int64) {
	if tr == nil || n <= 0 {
		return
	}
	tr.cur = max(tr.cur-n, 0)
}

func (tr *diskTrack) notePath(p string) {
	if tr != nil && p != "" && !slices.Contains(tr.paths, p) {
		tr.paths = append(tr.paths, p)
	}
}

type diskTracker struct {
	query  func(string) (host.Disk, error)
	byDev  map[uint64]*diskTrack
	order  []*diskTrack // 按首次出现的设备顺序，保证告警顺序确定
	byPath map[string]*diskTrack
}

func newDiskTracker(query func(string) (host.Disk, error)) *diskTracker {
	return &diskTracker{
		query:  query,
		byDev:  map[uint64]*diskTrack{},
		byPath: map[string]*diskTrack{},
	}
}

func (dt *diskTracker) of(path string) *diskTrack {
	if dt.query == nil {
		return nil
	}
	if tr, ok := dt.byPath[path]; ok {
		return tr
	}
	d, err := dt.query(path)
	if err != nil {
		dt.byPath[path] = nil
		return nil
	}
	tr := dt.byDev[d.Dev]
	if tr == nil {
		tr = &diskTrack{disk: d, known: true}
		dt.byDev[d.Dev] = tr
		dt.order = append(dt.order, tr)
	}
	dt.byPath[path] = tr
	return tr
}

type diskBudget struct {
	base       *diskTrack
	docker     *diskTrack
	home       *diskTrack
	hasBackups bool
	all        []*diskTrack
}

func migratingContainers(plan *bundle.Plan, t *Target, d *Decisions, existingPolicy string) (Counterparts, []bundle.PlanContainer) {
	existing := map[string]string{}
	for name, tc := range t.Containers {
		existing[name] = tc.Project
	}
	match := CounterpartsOf(plan.Containers, existing, d, existingPolicy)
	var containers []bundle.PlanContainer
	for _, c := range plan.Containers {
		if !d.SkippedContainer(c) && match.migrates(c) {
			containers = append(containers, c)
		}
	}
	return match, containers
}

// WorkdirNeed 按当前迁入选择与真实恢复阶段顺序，计算把下载与解包工作目录放到 o.BaseDir 时
// 所在磁盘的峰值空间需求。预检、自动换盘（pickWorkdir）和界面展示共用同一份计算。
func WorkdirNeed(plan *bundle.Plan, t *Target, d *Decisions, o Options) int64 {
	if t == nil || t.Disk == nil {
		return 0
	}
	_, containers := migratingContainers(plan, t, d, o.Existing)
	w := WritesOf(plan, d, containers)
	return simulateDisks(plan, t, o, w, len(containers) > 0).base.peak
}

// simulateDisks 按迁入实际执行顺序逐阶段累计每块物理磁盘（Dev）的实时与峰值占用：
//  1. 下载加密迁移包与单独的镜像文件到 base；
//  2. 解包把迁移包内全部分段（含被跳过项）落盘到 base；
//  3. 逐个加载镜像进 Docker（v2 每加载完一个立即删除对应镜像下载文件）；
//  4. 逐个恢复数据卷（替换已有卷先写回滚备份到 home 并保留至提交，写完卷后立即删除对应分段）；
//  5. 逐个恢复挂载目录（解到目标盘同级临时目录、原子改名不重复计费，替换后立即删除对应分段）；
//  6. 安装 Compose 项目文件（先解到 base 临时目录再复制到目标盘，完后删临时目录）；
//  7. 复制容器可写层改动进新容器（Docker 盘）。
func simulateDisks(plan *bundle.Plan, t *Target, o Options, w Writes, hasContainers bool) diskBudget {
	dt := newDiskTracker(t.Disk)
	base := dt.of(o.BaseDir)
	if base == nil {
		// base 所在文件系统不报告容量时，仍用虚拟轨道算出展示用的预估需求，但不做空间不足告警。
		base = &diskTrack{known: false}
	}
	docker := dt.of(t.DockerRoot)
	home := dt.of(o.Home)

	// 1. 下载：加密迁移包（成功前不删除）+ 镜像文件（按全从旧服务器下载保守估算）。
	base.add(plan.Sizes.Bundle + plan.Sizes.ImageFiles)

	// 2. 解包：v1 镜像在包内解开；v2 镜像单独流式加载，不占解压目录。
	v2 := len(plan.Images) > 0 || plan.Sizes.ImageFiles > 0
	extractedImages := plan.Sizes.Images
	if v2 {
		extractedImages = 0
	}
	base.add(extractedImages + plan.Sizes.Volumes + plan.Sizes.Binds + plan.Sizes.Projects + plan.Sizes.Changes)

	// 3. 加载镜像。
	applyImages(plan, v2, base, docker)

	// 4. 恢复数据卷（按实际要写入的 Writes.Volumes）。
	hasBackups := applyVolumes(plan, t, w, dt, base, docker, home)

	// 5. 恢复宿主机挂载目录（按实际要写入的 Writes.Binds）。
	applyBinds(plan, w, dt, base)

	// 6. 安装 Compose 项目目录与目录外文件。
	applyProjects(plan, w, dt, base)

	// 7. 写入容器可写层改动。
	if hasContainers {
		docker.add(plan.Sizes.Changes)
	}

	return diskBudget{base: base, docker: docker, home: home, hasBackups: hasBackups, all: dt.order}
}

func applyImages(plan *bundle.Plan, v2 bool, base, docker *diskTrack) {
	if !v2 {
		docker.add(plan.Sizes.Images)
		return
	}
	var loadedSize, freedFiles int64
	for _, f := range plan.Images {
		docker.add(f.Size)
		base.sub(f.Bytes)
		loadedSize += f.Size
		freedFiles += f.Bytes
	}
	if plan.Sizes.Images > loadedSize {
		docker.add(plan.Sizes.Images - loadedSize)
	}
	if plan.Sizes.ImageFiles > freedFiles {
		base.sub(plan.Sizes.ImageFiles - freedFiles)
	}
}

func applyVolumes(plan *bundle.Plan, t *Target, w Writes, dt *diskTracker, base, docker, home *diskTrack) bool {
	used := map[string]bool{}
	for _, v := range w.Volumes {
		used[v] = true
	}
	var listedBytes int64
	hasBackups := false
	for _, v := range plan.Volumes {
		listedBytes += max(v.Bytes, 0)
		if !used[v.Name] {
			continue
		}
		if t.Volumes[v.Name] != nil && t.VolumeBytes != nil {
			// 替换已有卷前先把原卷整份备份到回滚目录（home），提交后才删除。
			if bk := max(t.VolumeBytes(v.Name), 0); bk > 0 {
				home.add(bk)
				hasBackups = true
			}
		} else if dev := w.VolumeDevices[v.Name]; dev != "" && !spec.IsSystemPath(dev) && t.HasContent != nil && t.HasContent(dev) && t.PathBytes != nil {
			// 目标机尚无同名卷但 local 绑定卷底层宿主机目录已有内容：迁入前同样会完整备份到 home。
			if bk := max(t.PathBytes(dev), 0); bk > 0 {
				home.add(bk)
				hasBackups = true
			}
		}
		target := docker
		if dev := w.VolumeDevices[v.Name]; dev != "" && !spec.IsSystemPath(dev) {
			if tr := dt.of(dev); tr != nil {
				target = tr
				target.notePath(dev)
			}
		}
		target.add(v.Bytes)
		base.sub(v.Bytes)
	}
	// 迁移计划汇总里有未逐项列出的卷字节数且本次确有写入卷时，补记到 Docker 盘。
	if len(used) > 0 && plan.Sizes.Volumes > listedBytes {
		rem := plan.Sizes.Volumes - listedBytes
		docker.add(rem)
		base.sub(rem)
	}
	return hasBackups
}

func applyBinds(plan *bundle.Plan, w Writes, dt *diskTracker, base *diskTrack) {
	used := map[string]bool{}
	for _, b := range w.Binds {
		used[b] = true
	}
	for _, b := range plan.Binds {
		if spec.IsSystemPath(b.Path) || !used[b.Path] || b.Bytes <= 0 {
			continue
		}
		target := dt.of(b.Path)
		target.notePath(b.Path)
		// 先解到目标盘同级临时目录（swap.stage），原子改名不额外占空间，随后删除 base 上的对应分段。
		target.add(b.Bytes)
		base.sub(b.Bytes)
	}
}

func applyProjects(plan *bundle.Plan, w Writes, dt *diskTracker, base *diskTrack) {
	if len(w.Projects) == 0 || plan.Sizes.Projects <= 0 {
		return
	}
	// installProject 先在工作目录解出临时 stage，再复制到项目目录，最后删除 stage。
	base.add(plan.Sizes.Projects)
	seen := map[*diskTrack]bool{}
	for _, p := range w.Projects {
		tr := dt.of(p.WorkingDir)
		if tr == nil || seen[tr] {
			continue
		}
		seen[tr] = true
		tr.notePath(p.WorkingDir)
		tr.add(plan.Sizes.Projects)
	}
	base.sub(plan.Sizes.Projects)
}

func diskIssues(plan *bundle.Plan, t *Target, o Options, w Writes, hasContainers bool, addIssue func(Issue)) int64 {
	if t.Disk == nil {
		return 0
	}
	b := simulateDisks(plan, t, o, w, hasContainers)
	if b.base.known {
		if int64(b.base.disk.Free) < b.base.peak {
			what := "下载和解开"
			if b.base == b.docker || len(b.base.paths) > 0 || (b.home == b.base && b.hasBackups) {
				what = "迁入"
			}
			addIssue(Issue{Level: Ask, Kind: "disk_base",
				Title: fmt.Sprintf("磁盘空间不够：%s需要约 %s，%s 所在磁盘只剩 %s",
					what, ui.HumanBytes(b.base.peak), b.base.disk.Path, ui.HumanBytes(int64(b.base.disk.Free))),
				Hint: "清理磁盘后重新检查，或换一个空间更大的磁盘存放下载文件"})
		} else if b.base == b.docker && float64(b.base.disk.Free) < float64(b.base.peak)*1.2 {
			addIssue(Issue{Level: Note, Kind: "disk_tight",
				Title: fmt.Sprintf("磁盘空间偏紧：迁入需要约 %s，剩余 %s", ui.HumanBytes(b.base.peak), ui.HumanBytes(int64(b.base.disk.Free)))})
		}
	}
	if b.docker != nil && b.docker != b.base && b.docker.known && b.docker.peak > 0 && int64(b.docker.disk.Free) < b.docker.peak {
		addIssue(Issue{Level: Ask, Kind: "disk_docker",
			Title: fmt.Sprintf("磁盘空间不够：Docker 存放镜像和数据卷需要约 %s，%s 所在磁盘只剩 %s",
				ui.HumanBytes(b.docker.peak), b.docker.disk.Path, ui.HumanBytes(int64(b.docker.disk.Free))),
			Hint: "清理磁盘后重新检查（docker system prune 可以清理不用的镜像和容器）"})
	}
	if b.home != nil && b.home != b.base && b.home != b.docker && b.home.known && b.home.peak > 0 && int64(b.home.disk.Free) < b.home.peak {
		addIssue(Issue{Level: Ask, Kind: "disk_rollback",
			Title: fmt.Sprintf("磁盘空间不够：替换已有的数据卷之前要先把原来的数据备份到回滚资料里，需要约 %s，%s 所在磁盘只剩 %s",
				ui.HumanBytes(b.home.peak), b.home.disk.Path, ui.HumanBytes(int64(b.home.disk.Free))),
			Hint: "清理这块磁盘后重新检查，或者用环境变量 DOCKHOP_HOME 把 DockHop 的目录换到空间更大的磁盘"})
	}
	for _, tr := range b.all {
		if tr == b.base || tr == b.docker || tr == b.home || !tr.known || tr.peak <= 0 || int64(tr.disk.Free) >= tr.peak {
			continue
		}
		label := tr.disk.Path
		if len(tr.paths) > 0 {
			label = strings.Join(tr.paths, "、")
		}
		addIssue(Issue{Level: Ask, Kind: "disk_bind",
			Title: fmt.Sprintf("磁盘空间不够：目录 %s 需要约 %s，所在磁盘只剩 %s",
				label, ui.HumanBytes(tr.peak), ui.HumanBytes(int64(tr.disk.Free))),
			Hint: "清理这块磁盘后重新检查"})
	}
	return b.base.peak
}
