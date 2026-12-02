package spec

import (
	"fmt"
	"path"
	"path/filepath"
	"sort"

	"github.com/lx969788249/dockhop/internal/compose"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/host"
)

// MountSpec 是容器运行态或 Compose 配置在某个容器路径上的挂载描述。
// 源端漂移检查、目标端预检与容器创建后的实际挂载核对共用这一套结构与 CompareMounts，
// 避免同一条挂载规则在多处重复实现导致跨阶段口径不一致。
type MountSpec struct {
	Type     string // "volume" 或 "bind"
	Target   string // 容器内目标路径（Cleaned）
	Volume   string // Type=="volume" 时命名卷名；匿名卷为空
	Subpath  string // Type=="volume" 时卷内子路径
	Source   string // Type=="bind" 时宿主机路径
	ReadOnly bool   // Compose 声明的 read_only
	RW       bool   // Docker 运行态 Mount.RW
	Mode     string // Docker 运行态 Mount.Mode
}

// Label 返回面向用户与日志的简短挂载描述。
func (m MountSpec) Label() string {
	if m.Type == "bind" {
		return "目录 " + m.Source
	}
	if m.Volume == "" {
		return "匿名卷"
	}
	if m.Subpath != "" {
		return "数据卷 " + m.Volume + "（子目录 " + m.Subpath + "）"
	}
	return "数据卷 " + m.Volume
}

// MountCompareOpts 控制 CompareMounts 的边界语义。
type MountCompareOpts struct {
	IgnoreMissingAnon bool                // 比对 YAML 与运行容器时，允许未写在 YAML 中的匿名卷（见 ImageVolumes）
	ImageVolumes      map[string]struct{} // 非 nil 时，仅跳过出现在镜像 Config.Volumes 中的匿名卷
	SkipRemoved       bool                // 容器含 VolumesFrom 时不反查“已移除挂载”
	ExactRW           bool                // 两端均为真实容器挂载时（创建后核对），直接按 RW 比较
}

// MountMismatch 描述单个目标路径上的挂载不一致。
type MountMismatch struct {
	Target string
	Kind   string // "added"、"removed"、"changed"
	Detail string
}

// ContainerMounts 从运行中或刚创建的容器配置提取全部 volume/bind 挂载映射（目标路径 → MountSpec）。
func ContainerMounts(c *docker.Container) map[string]MountSpec {
	if c == nil {
		return nil
	}
	out := make(map[string]MountSpec, len(c.Mounts))
	for _, m := range c.Mounts {
		if m.Type != "volume" && m.Type != "bind" {
			continue
		}
		dest := path.Clean(m.Destination)
		ms := MountSpec{
			Type:   m.Type,
			Target: dest,
			Source: m.Source,
			RW:     m.RW,
			Mode:   m.Mode,
		}
		if m.Type == "volume" {
			if !IsAnonymousVolume(m.Name) {
				ms.Volume = m.Name
			}
			ms.Subpath = ContainerMountSubpath(c, dest)
		}
		out[dest] = ms
	}
	return out
}

// ComposeMounts 从 Compose 展开的服务卷声明提取全部 volume/bind 挂载映射；
// 若在临时检查目录 stageDir 中解析，会把相对绑定目录映射回真实 workDir。
func ComposeMounts(volumes []compose.VolumeMount, workDir, stageDir string) map[string]MountSpec {
	out := make(map[string]MountSpec, len(volumes))
	for _, vm := range volumes {
		if vm.Target == "" || (vm.Type != "volume" && vm.Type != "bind") {
			continue
		}
		dest := path.Clean(vm.Target)
		ms := MountSpec{
			Type:     vm.Type,
			Target:   dest,
			Volume:   vm.Volume,
			Subpath:  vm.Subpath(),
			Source:   mapStagePath(vm.Source, workDir, stageDir),
			ReadOnly: vm.ReadOnly,
		}
		out[dest] = ms
	}
	return out
}

// CompareMounts 双向核对实际挂载（actual）与目标/配置挂载（want），按目标路径排序返回所有差异。
func CompareMounts(actual, want map[string]MountSpec, opts MountCompareOpts) []MountMismatch {
	var diffs []MountMismatch
	for dest, wm := range want {
		am, ok := actual[dest]
		if !ok {
			diffs = append(diffs, MountMismatch{Target: dest, Kind: "added", Detail: "新增了挂载 " + wm.Label()})
			continue
		}
		if detail := singleMountMismatch(am, wm, opts.ExactRW); detail != "" {
			diffs = append(diffs, MountMismatch{Target: dest, Kind: "changed", Detail: detail})
		}
	}
	if !opts.SkipRemoved {
		for dest, am := range actual {
			if _, ok := want[dest]; ok {
				continue
			}
			if opts.IgnoreMissingAnon && am.Type == "volume" && am.Volume == "" {
				if opts.ImageVolumes == nil {
					continue
				}
				if _, fromImage := opts.ImageVolumes[dest]; fromImage {
					continue
				}
			}
			diffs = append(diffs, MountMismatch{Target: dest, Kind: "removed", Detail: "已移除原挂载 " + am.Label()})
		}
	}
	sort.Slice(diffs, func(i, j int) bool {
		if ri, rj := mismatchRank(diffs[i].Kind), mismatchRank(diffs[j].Kind); ri != rj {
			return ri < rj
		}
		return diffs[i].Target < diffs[j].Target
	})
	return diffs
}

func mismatchRank(kind string) int {
	switch kind {
	case "changed":
		return 0
	case "added":
		return 1
	default:
		return 2
	}
}

func singleMountMismatch(am, wm MountSpec, exactRW bool) string {
	if am.Type != wm.Type {
		return fmt.Sprintf("由%s变为%s", am.Label(), wm.Label())
	}
	if am.Type == "volume" {
		if am.Volume != wm.Volume || am.Subpath != wm.Subpath {
			return fmt.Sprintf("由%s变为%s", am.Label(), wm.Label())
		}
	} else if wm.Source != "" && !SameHostPath(am.Source, wm.Source) {
		return fmt.Sprintf("绑定目录由 %s 变为 %s", am.Source, wm.Source)
	}
	if exactRW {
		if am.RW != wm.RW {
			return "读写模式与旧服务器不一致"
		}
		return ""
	}
	if (wm.ReadOnly && am.RW) || (!wm.ReadOnly && !am.RW && IsReadOnlyMode(am.Mode)) {
		return "读写模式与运行中的容器不一致"
	}
	return ""
}

// SameHostPath 判断两个宿主机路径在清理或解析软链接后是否指向同一位置。
func SameHostPath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b) || host.RealPath(a) == host.RealPath(b)
}

func mapStagePath(p, workDir, stageDir string) string {
	if stageDir != "" && workDir != "" && Within(p, stageDir) {
		if rel, err := filepath.Rel(stageDir, p); err == nil {
			return filepath.Join(workDir, rel)
		}
	}
	return p
}
