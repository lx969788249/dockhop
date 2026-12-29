// Package preflight 是迁入前检查：下载迁移包、改动新服务器之前，根据迁移计划找出
// 会让迁入失败的问题，让用户针对性地选择怎么处理（换端口、跳过项目、自动分配 IP……）。
//
// 问题分三级：
//
//	Info  只提示，不停下（例如新服务器的 Docker 比旧服务器旧）
//	Ask   会导致迁入失败但可以处理，让用户选择（例如端口被占用）
//	Stop  无法继续（例如 CPU 类型不同）
//
// 用户的选择记在 Decisions 里，迁入时按它执行。检查本身（Evaluate）只读数据、
// 不访问 Docker，方便测试；Docker 和本机的情况由 Collect 读出来。
package preflight

import (
	"fmt"
	"maps"
	"net"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/spec"
	"github.com/lx969788249/dockhop/internal/ui"
)

// Level 是问题的严重程度。
type Level int

const (
	Note Level = iota // 只是说一声，不影响迁移，也不用处理
	Info              // 要让用户留意，但不用选择
	Ask               // 要用户选择怎么处理
	Stop              // 没法继续
)

// Issue 是检查发现的一个问题。
type Issue struct {
	Level     Level
	Kind      string
	Title     string
	Hint      string
	Container string
	Project   string
	Network   string
	Volume    string
	Path      string
	Image     string
	Port      *PortRef
	Suggest   string // 推荐的空闲端口
}

// PortRef 指向迁移计划里的一个端口映射。
type PortRef struct {
	Container     string `json:"container"`
	HostIP        string `json:"host_ip"`
	HostPort      string `json:"host_port"`
	ContainerPort string `json:"container_port"`
	Proto         string `json:"proto"`
}

// PortChange 是对一个端口映射的调整：换端口、改绑到所有地址或不再对外开放。
type PortChange struct {
	PortRef
	NewIP   string `json:"new_ip"`
	NewPort string `json:"new_port"`
	Drop    bool   `json:"drop,omitempty"`
}

// NetRef 是容器在某个网络里。
type NetRef struct {
	Container string `json:"container"`
	Network   string `json:"network"`
}

// Skip 记录跳过了什么、为什么，显示在结果里。
type Skip struct {
	Project   string `json:"project,omitempty"`
	Container string `json:"container,omitempty"`
	Reason    string `json:"reason"`
}

// Decisions 是用户（或 --yes）针对检查结果做的选择。
type Decisions struct {
	SkipProjects       []string                     `json:"skip_projects,omitempty"`
	SkipContainers     []string                     `json:"skip_containers,omitempty"`
	ReplaceProjects    []string                     `json:"replace_projects,omitempty"`
	ReplaceContainers  []string                     `json:"replace_containers,omitempty"`
	ReplaceContainerID map[string]string            `json:"replace_container_id,omitempty"` // 批准替换独立容器时锁定的不可变 ID
	ReplaceProjectIDs  map[string]map[string]string `json:"replace_project_ids,omitempty"`  // 批准替换 Compose 项目时锁定的成员容器名 → ID
	KeepVolumes        []string                     `json:"keep_volumes,omitempty"`
	KeepBinds          []string                     `json:"keep_binds,omitempty"`     // 宿主机网络共享挂载目录：仅保留原样供容器挂载，不写回旧快照
	AttachVolumes      []string                     `json:"attach_volumes,omitempty"` // 远端/外部共享卷：仅在新服务器挂载原存储，不回灌旧快照
	AutoSubnet         []string                     `json:"auto_subnet,omitempty"`
	ReuseNetwork       []string                     `json:"reuse_network,omitempty"`
	AllowIsolation     []string                     `json:"allow_isolation,omitempty"`  // 人工明确同意沿用外部访问隔离设置（internal）不同的已有同名网络
	ReuseNetworkID     map[string]string            `json:"reuse_network_id,omitempty"` // 批准沿用网络时锁定的网络 ID
	AutoIP             []NetRef                     `json:"auto_ip,omitempty"`
	Ports              []PortChange                 `json:"ports,omitempty"`
	BundleImages       []string                     `json:"bundle_images,omitempty"` // 改用迁移包里的镜像（去掉 @sha256）
	Workdir            string                       `json:"workdir,omitempty"`
	Skipped            []Skip                       `json:"skipped,omitempty"`
}

func add(list []string, v string) []string {
	if slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}

// Skipped 表示容器（或它所在的项目）是否按选择跳过。
func (d *Decisions) SkippedContainer(c bundle.PlanContainer) bool {
	return slices.Contains(d.SkipContainers, c.Name) || (c.Project != "" && slices.Contains(d.SkipProjects, c.Project))
}

// AutoIPFor 表示容器在这个网络里是否改为自动分配 IP（单独选择、网段改为自动、沿用已有网络时都是）。
func (d *Decisions) AutoIPFor(container, network string) bool {
	for _, r := range d.AutoIP {
		if r.Container == container && r.Network == network {
			return true
		}
	}
	return slices.Contains(d.AutoSubnet, network) || slices.Contains(d.ReuseNetwork, network)
}

// currentPort 是端口映射现在的样子：调整过就是调整后的，否则就是原来的。处理一个问题时
// 只改这次选的那一项，不能把之前对它做过的其他调整（例如改绑地址）冲掉。
func (d *Decisions) currentPort(r PortRef) PortChange {
	if ch, ok := d.PortFor(r); ok {
		return ch
	}
	return PortChange{PortRef: r, NewIP: r.HostIP, NewPort: r.HostPort}
}

// PortFor 返回端口映射的调整；没有调整时 ok 为 false。
func (d *Decisions) PortFor(r PortRef) (PortChange, bool) {
	for _, p := range d.Ports {
		if p.PortRef == r {
			return p, true
		}
	}
	return PortChange{}, false
}

// UseBundleImage 表示这个 digest 固定的镜像是否改用迁移包里的镜像。
func (d *Decisions) UseBundleImage(ref string) bool { return slices.Contains(d.BundleImages, ref) }

// KeepVolume 表示是否保留新服务器上已有的这个卷、不写入迁移过来的数据。
func (d *Decisions) KeepVolume(name string) bool { return slices.Contains(d.KeepVolumes, name) }

// KeepBind 表示是否保留新服务器上的这个宿主机挂载目录、不把旧快照写回（如宿主机 NFS/CIFS 共享存储）。
func (d *Decisions) KeepBind(path string) bool { return slices.Contains(d.KeepBinds, path) }

// AttachVolume 表示是否仅在新服务器挂载远端/外部共享卷、不回灌迁移包里的旧快照。
func (d *Decisions) AttachVolume(name string) bool { return slices.Contains(d.AttachVolumes, name) }

// ReuseExisting 表示是否沿用新服务器上已有的同名网络（仅限普通网段/驱动复用，不含隔离降级）。
func (d *Decisions) ReuseExisting(network string) bool {
	return slices.Contains(d.ReuseNetwork, network)
}

// AllowIsolationFor 表示用户是否已人工明确同意沿用外部访问隔离设置（internal）不同的已有同名网络。
func (d *Decisions) AllowIsolationFor(network string) bool {
	return slices.Contains(d.AllowIsolation, network)
}

// AutoSubnetFor 表示网络是否改为让 Docker 自动选择网段。
func (d *Decisions) AutoSubnetFor(network string) bool { return slices.Contains(d.AutoSubnet, network) }

// Counterparts 说明新服务器上的已有容器在迁入时会怎样、迁移包里的哪些部分因此不迁入，迁入前检查和
// 迁入（restore）都按它判断。迁移包按一起迁入的单位分成几部分：每个 Compose 项目是一部分，每个单独
// 迁入的容器是一部分。每个已有容器只跟着其中一部分走：
//   - 它属于迁移包里也有的 Compose 项目时，跟着这个项目，即使迁移包里还有和它同名的容器：项目替换时
//     它随项目一起替换，名字空出来给同名的容器；
//   - 否则跟着迁移包里和它同名的容器所在的部分：单独迁入的容器，或者这个容器所在的 Compose 项目
//     （Compose 按原来的名字创建容器，例如写了 container_name 的），不管它是独立容器还是属于别的
//     Compose 项目。
//
// 跟着的部分迁入，就替换它（迁入前停下、备份，失败时放回）；跟着的部分不迁入（检查时选择跳过，或者
// --existing skip），就保留它。迁移包里的容器要用的名字被保留下来的已有容器占着时（它跟着别的部分），
// 这个容器所在的部分也不迁入。
type Counterparts struct {
	part    map[string]string // 迁移包里的容器 → 所在的部分（见 unitName）
	follows map[string]string // 新服务器上的已有容器 → 跟着的部分；没有对应的部分时不在里面
	project map[string]string // 新服务器上的已有容器 → 所属的 Compose 项目，独立容器为空
	there   map[string]bool   // 新服务器上有已有容器跟着的部分
	out     map[string]bool   // 不迁入的部分
}

// CounterpartsOf 按迁移包里的容器、新服务器上的已有容器（名字 → 所属的 Compose 项目）和用户的
// 选择（policy 是 --existing）建立 Counterparts。
func CounterpartsOf(plan []bundle.PlanContainer, existing map[string]string, d *Decisions, policy string) Counterparts {
	c := Counterparts{part: map[string]string{}, follows: map[string]string{}, project: existing,
		there: map[string]bool{}, out: map[string]bool{}}
	projects := map[string]bool{} // 迁移包里的 Compose 项目
	for _, pc := range plan {
		u := unitName(pc)
		c.part[pc.Name] = u
		if pc.Project != "" {
			projects[pc.Project] = true
		}
		if pc.Project != "" && slices.Contains(d.SkipProjects, pc.Project) || pc.Project == "" && slices.Contains(d.SkipContainers, pc.Name) {
			c.out[u] = true
		}
	}
	for name, p := range existing {
		u := c.part[name]
		if projects[p] {
			u = projectUnit(p)
		}
		if u != "" {
			c.follows[name], c.there[u] = u, true
		}
	}
	if policy == "skip" {
		for u := range c.there {
			c.out[u] = true
		}
	}
	// 名字被保留下来的已有容器占着的部分不迁入；它在新服务器上对应的已有容器也就保留下来，可能又占着
	// 别的部分要用的名字，所以一直算到没有变化。
	for changed := true; changed; {
		changed = false
		for name, u := range c.part {
			if h := c.Holder(name); h != "" && c.out[h] && !c.out[u] {
				c.out[u], changed = true, true
			}
		}
	}
	return c
}

// Of 返回已有容器 name 跟着迁移包里的哪一部分，例如“Compose 项目 blog”“容器 web”，没有时为空；
// 以及那部分是不是不迁入。
func (c Counterparts) Of(name string) (unit string, skipped bool) {
	unit = c.follows[name]
	return unit, unit != "" && c.out[unit]
}

// Replaced 表示迁入时会替换已有容器 name。
func (c Counterparts) Replaced(name string) bool {
	unit, skipped := c.Of(name)
	return unit != "" && !skipped
}

// Kept 表示已有容器 name 保留下来：它跟着的部分不迁入。
func (c Counterparts) Kept(name string) bool {
	unit, skipped := c.Of(name)
	return unit != "" && skipped
}

// Holder 返回占着迁移包里的容器 name 要用的名字、跟着迁移包里另一部分的已有容器跟着的那部分（只会是
// 它所属的 Compose 项目），没有时为空。那部分迁入时它随着替换，名字空出来（两者分在同一组）；不迁入时
// 名字被占着，name 所在的部分也不迁入。
func (c Counterparts) Holder(name string) string {
	if u, ok := c.part[name]; ok && c.follows[name] != u {
		return c.follows[name]
	}
	return ""
}

// ExistingFor 说明新服务器上跟着迁移包里的 Compose 项目 project 的已有容器，例如“同名的 Compose 项目
// blog”“容器 nginx，和 Compose 项目 blog 里的容器同名”；没有时为空。
func (c Counterparts) ExistingFor(project string) string {
	same := false
	var named []string // 不属于这个项目、和它里面的容器同名的
	for name, u := range c.follows {
		switch p := c.project[name]; {
		case u != projectUnit(project):
		case p == project:
			same = true
		case p != "":
			named = append(named, name+"（属于 Compose 项目 "+p+"）")
		default:
			named = append(named, name)
		}
	}
	slices.Sort(named)
	list := strings.Join(named, "、")
	switch {
	case same && len(named) > 0:
		return "同名的 Compose 项目 " + project + "，还有容器 " + list + " 和它里面的容器同名"
	case same:
		return "同名的 Compose 项目 " + project
	case len(named) > 0:
		return "容器 " + list + "，和 Compose 项目 " + project + " 里的容器同名"
	}
	return ""
}

// migrates 表示迁移包里的容器 pc 所在的部分迁入。
func (c Counterparts) migrates(pc bundle.PlanContainer) bool { return !c.out[c.part[pc.Name]] }

// keeps 表示迁移包里的容器 pc 是新服务器上保留下来的服务在旧服务器上的样子：它所在的部分在新服务器
// 上有对应的已有容器、不迁入，或者和它同名的已有容器保留下来了（名字被占着）。
func (c Counterparts) keeps(pc bundle.PlanContainer) bool {
	u := c.part[pc.Name]
	return c.there[u] && c.out[u] || c.Kept(pc.Name)
}

// Options 是检查的选项。
type Options struct {
	Existing string // replace、skip、fail；空表示有同名服务时询问
	BaseDir  string // 存放下载和解压文件的目录
	Home     string // DockHop 自己的目录，挂载目录不能和它重叠
	// LocalWork 由迁入给出：要写的这些东西（w）里，哪些事只能在 Docker 所在的机器上做。
	// Docker 不在这台服务器上、又有这样的事时，在下载之前停下。
	LocalWork func(w Writes, t *Target) []string
}

// Writes 是按眼下的选择，这次迁入要写到新服务器上的东西（见 WritesOf）。
type Writes struct {
	Binds         []string             // 宿主机上的目录和文件（迁移计划里记的真实路径）
	Projects      []bundle.PlanProject // 要放文件的 Compose 项目：项目目录和项目目录外的文件
	Volumes       []string             // 数据卷，包括匿名卷；检查时选了保留已有的不算
	VolumeDevices map[string]string    // 本地绑定卷（local 驱动且 o 含 bind）的卷名 → 底层宿主机目录
}

// WritesOf 是按迁移计划，要迁入的容器（migrating）会写到新服务器上的东西：它们挂载的目录和数据卷
// （含本地绑定卷的底层宿主机目录）、它们所在的 Compose 项目，以及装着项目目录的挂载目录。跳过的容器
// 独占的不算。迁入前检查和迁入都按它，不各算各的。
func WritesOf(plan *bundle.Plan, d *Decisions, migrating []bundle.PlanContainer) Writes {
	usedV, usedB, projects := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, c := range migrating {
		for _, v := range c.Volumes {
			usedV[v] = true
		}
		for _, b := range c.Binds {
			usedB[b] = true
		}
		if c.Project != "" {
			projects[c.Project] = true
		}
	}
	var w Writes
	for _, p := range plan.Projects {
		if !projects[p.Name] {
			continue
		}
		w.Projects = append(w.Projects, p)
		for _, b := range plan.Binds {
			if spec.Within(p.WorkingDir, b.Path) {
				usedB[b.Path] = true
			}
		}
	}
	for _, b := range plan.Binds {
		if usedB[b.Path] && !d.KeepBind(b.Path) {
			w.Binds = append(w.Binds, b.Path)
		}
	}
	for _, v := range plan.Volumes {
		if usedV[v.Name] && !d.KeepVolume(v.Name) && !d.AttachVolume(v.Name) {
			w.Volumes = append(w.Volumes, v.Name)
			if dev := spec.LocalBindDevice(v.Driver, v.Opts); dev != "" {
				if w.VolumeDevices == nil {
					w.VolumeDevices = map[string]string{}
				}
				w.VolumeDevices[v.Name] = dev
			}
		}
	}
	return w
}

var archAlias = map[string]string{"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64",
	"armv7l": "arm", "armhf": "arm", "arm": "arm"}

// Result 是一轮检查的结果。
type Result struct {
	Issues     []Issue
	Containers int   // 要迁入的容器数（去掉跳过的）
	NeedBytes  int64 // 需要的磁盘空间
}

// Evaluate 根据迁移计划和新服务器的情况找出问题。
func Evaluate(plan *bundle.Plan, t *Target, d *Decisions, o Options) *Result {
	res := &Result{}
	addIssue := func(i Issue) { res.Issues = append(res.Issues, i) }

	match, containers := migratingContainers(plan, t, d, o.Existing)
	res.Containers = len(containers)
	w := WritesOf(plan, d, containers)
	usedVolumes, usedBinds := map[string]bool{}, map[string]bool{}
	for _, v := range w.Volumes {
		usedVolumes[v] = true
	}
	for _, b := range w.Binds {
		usedBinds[b] = true
	}

	dockerIssues(plan, t, containers, addIssue)
	if !t.Local && o.LocalWork != nil {
		if what := o.LocalWork(w, t); len(what) > 0 {
			addIssue(Issue{Level: Stop, Kind: "remote_docker",
				Title: "Docker 不在这台服务器上（DOCKER_HOST 指向了别的机器），没法在 Docker 所在的服务器上" + strings.Join(what, "、"),
				Hint:  "请在 Docker 所在的服务器上直接运行 DockHop"})
		}
	}
	hardwareIssues(plan, t, d, containers, usedVolumes, addIssue)
	homeIssues(plan, o.Home, addIssue)
	if d.Workdir != "" {
		homeIssues(plan, host.WorkspaceRoot(d.Workdir), addIssue)
	}
	res.NeedBytes = diskIssues(plan, t, o, w, len(containers) > 0, addIssue)
	held := existingContainerIssues(plan, t, d, o, match, addIssue)
	existingProjectIssues(plan, d, o, match, held, addIssue)
	keptDataIssues(plan, t, d, containers, match, addIssue)
	existingVolumeIssues(plan, t, d, usedVolumes, addIssue)
	existingBindIssues(plan, t, usedBinds, addIssue)
	projectIssues(w, t, o.Home, addIssue)
	permissionIssues(plan, w, t, usedVolumes, addIssue)
	networkIssues(plan, t, d, containers, match, addIssue)
	portIssues(t, d, containers, match, addIssue)
	digestIssues(t, d, containers, addIssue)
	return res
}

// dockerIssues 检查新服务器的 Docker 环境：CPU 类型、Docker 版本，要迁移 Compose 项目时的 Docker Compose。
func dockerIssues(plan *bundle.Plan, t *Target, containers []bundle.PlanContainer, addIssue func(Issue)) {
	src, dst := plan.Source.Arch, t.Arch
	if src != "" && dst != "" && alias(src) != alias(dst) {
		addIssue(Issue{Level: Stop, Kind: "arch",
			Title: fmt.Sprintf("两台服务器的 CPU 类型不同：旧服务器是 %s，新服务器是 %s", src, dst),
			Hint:  "容器镜像只能在相同 CPU 类型的服务器上运行，请换一台和旧服务器相同类型的服务器"})
	}
	if older(t.DockerVersion, plan.Source.Docker) {
		addIssue(Issue{Level: Note, Kind: "docker_version",
			Title: fmt.Sprintf("新服务器的 Docker（%s）比旧服务器（%s）旧，一般不影响迁移", t.DockerVersion, plan.Source.Docker)})
	}
	hasProject := slices.ContainsFunc(containers, func(c bundle.PlanContainer) bool { return c.Project != "" })
	if hasProject && !t.HasCompose {
		addIssue(Issue{Level: Stop, Kind: "compose", Title: "要迁移 Compose 项目，但新服务器没有安装 Docker Compose",
			Hint: "先安装 Docker Compose（例如 apt install docker-compose-plugin）再重试"})
	}
	if hasProject && t.HasCompose && strings.HasPrefix(t.Compose, "1.") && !strings.HasPrefix(plan.Source.Compose, "1.") && plan.Source.Compose != "" {
		addIssue(Issue{Level: Info, Kind: "old_compose",
			Title: fmt.Sprintf("新服务器的 docker-compose 是老版本 %s，旧服务器用的是 Compose %s；有些写法老版本读不懂，迁入时可能失败（失败会自动删除迁入的内容）。"+
				"建议先在新服务器安装新版 Docker Compose", t.Compose, plan.Source.Compose)})
	}
}

// hardwareIssues 检查要迁入的容器要用的运行环境、显卡、设备和卷插件新服务器上有没有，内存够不够。
func hardwareIssues(plan *bundle.Plan, t *Target, d *Decisions, containers []bundle.PlanContainer, usedVolumes map[string]bool, addIssue func(Issue)) {
	for _, c := range containers {
		if c.Runtime != "" && len(t.Runtimes) > 0 && !t.Runtimes[c.Runtime] {
			addIssue(Issue{Level: Stop, Kind: "runtime", Container: c.Name,
				Title: fmt.Sprintf("容器 %s 需要 %s 运行环境，新服务器没有安装", c.Name, c.Runtime),
				Hint:  "先在新服务器安装它（例如 NVIDIA 显卡需要安装 NVIDIA Container Toolkit）再重试"})
		}
		if c.GPU && !t.Runtimes["nvidia"] && !t.Exists("/dev/nvidiactl") {
			addIssue(Issue{Level: Stop, Kind: "gpu", Container: c.Name,
				Title: fmt.Sprintf("容器 %s 要用显卡，新服务器没有 NVIDIA 显卡运行环境", c.Name),
				Hint:  "确认新服务器有显卡，并安装驱动和 NVIDIA Container Toolkit 后重试"})
		}
		for _, dev := range c.Devices {
			if dev != "" && !t.Exists(dev) {
				addIssue(Issue{Level: Stop, Kind: "device", Container: c.Name,
					Title: fmt.Sprintf("容器 %s 需要设备 %s，新服务器上没有", c.Name, dev),
					Hint:  "确认新服务器有这个硬件并已安装驱动"})
			}
		}
	}
	for _, v := range plan.Volumes {
		if !usedVolumes[v.Name] {
			continue
		}
		if v.Driver != "" && v.Driver != "local" && len(t.VolumePlugins) > 0 && !t.VolumePlugins[v.Driver] {
			addIssue(Issue{Level: Stop, Kind: "volume_plugin", Volume: v.Name,
				Title: fmt.Sprintf("数据卷 %s 使用 %s 插件存储，新服务器没有安装这个插件", v.Name, v.Driver),
				Hint:  "先在新服务器安装 " + v.Driver + " 卷插件再重试"})
			continue
		}
		if spec.IsRemoteVolume(v.Driver, v.Opts) && !d.KeepVolume(v.Name) && !d.AttachVolume(v.Name) {
			addIssue(Issue{Level: Ask, Kind: "volume_remote", Volume: v.Name,
				Title: fmt.Sprintf("数据卷 %s 使用外部/远端存储（%s），直接写入旧快照可能覆盖旧服务器正在使用的同一份共享数据",
					v.Name, spec.RemoteVolumeDesc(v.Driver, v.Opts)),
				Hint: "确认源端已停止写入后再仅挂载原存储，或改用独立存储后迁移"})
		}
	}
	var memNeed int64
	for _, c := range containers {
		memNeed += c.Memory
	}
	if t.MemTotal > 0 && memNeed > t.MemTotal {
		addIssue(Issue{Level: Info, Kind: "memory", Title: fmt.Sprintf("容器设置的内存上限合计 %s，超过新服务器的内存 %s，内存紧张时容器可能被系统结束",
			ui.HumanBytes(memNeed), ui.HumanBytes(t.MemTotal))})
	}
}

// homeIssues：挂载目录（连同指向它的软链接）及本地绑定卷的 device 目录不能盖住 DockHop 自己的文件（见 HomeClash）。
func homeIssues(plan *bundle.Plan, home string, addIssue func(Issue)) {
	for _, b := range plan.Binds {
		for _, p := range append([]string{b.Path}, b.AllLinks()...) {
			if is := HomeClash(p, home); is != nil {
				addIssue(*is)
			}
		}
	}
	for _, v := range plan.Volumes {
		if dev := spec.LocalBindDevice(v.Driver, v.Opts); dev != "" {
			if is := HomeClash(dev, home); is != nil {
				addIssue(*is)
			}
		}
	}
}

// HasHomeClash 检查候选目录 dir 是否与迁移计划要写入的挂载目录、本地绑定卷或项目目录重叠。
func HasHomeClash(plan *bundle.Plan, dir string) bool {
	clash := false
	homeIssues(plan, dir, func(Issue) { clash = true })
	for _, p := range plan.Projects {
		for _, path := range append([]string{p.WorkingDir}, p.Outside...) {
			if HomeClash(path, dir) != nil {
				return true
			}
		}
	}
	return clash
}

// existingContainerIssues 找出新服务器上已有的同名容器，按 --existing（o.Existing）和检查时的选择说明
// 怎么处理，还没选的问一下。按 --existing skip 保留、不迁入的也要说一声，所以看的是选择跳过的之外的
// 全部。返回里面的容器要用的名字被保留下来的已有容器占着、不迁入的 Compose 项目。
func existingContainerIssues(plan *bundle.Plan, t *Target, d *Decisions, o Options, match Counterparts, addIssue func(Issue)) map[string]bool {
	held := map[string]bool{}
	for _, c := range plan.Containers {
		if d.SkippedContainer(c) {
			continue
		}
		if h := match.Holder(c.Name); h != "" {
			// 同名的已有容器跟着另一个 Compose 项目 h 走（见 Counterparts），不单独问：h 替换时名字空出来，
			// 保留时名字被占着，c 所在的部分也不迁入。
			if match.Kept(c.Name) {
				what := "这个容器"
				if c.Project != "" {
					what, held[c.Project] = " Compose 项目 "+c.Project, true
				}
				addIssue(Issue{Level: Info, Kind: "existing_container", Container: c.Name, Project: c.Project,
					Title: fmt.Sprintf("新服务器上已有同名容器 %s，它属于保留的 %s，不迁入%s", c.Name, h, what)})
			}
			continue
		}
		if c.Project != "" || slices.Contains(d.ReplaceContainers, c.Name) {
			continue
		}
		tc, ok := t.Containers[c.Name]
		if !ok {
			continue
		}
		switch o.Existing {
		case "fail":
			addIssue(Issue{Level: Stop, Kind: "existing_container", Container: c.Name,
				Title: "新服务器上已经有同名容器 " + c.Name + "（--existing fail 不允许替换）",
				Hint:  "删除这个容器，或者去掉 --existing fail"})
		case "replace":
			addIssue(Issue{Level: Info, Kind: "existing_container", Container: c.Name,
				Title: "新服务器上已有同名容器 " + c.Name + "，会被替换（迁入失败时放回原来的）"})
		case "skip":
			addIssue(Issue{Level: Info, Kind: "existing_container", Container: c.Name,
				Title: "新服务器上已有同名容器 " + c.Name + "，保留它、不迁入这个容器"})
		default:
			if tc.Project != "" {
				addIssue(Issue{Level: Ask, Kind: "existing_container", Container: c.Name,
					Title: fmt.Sprintf("新服务器上已经有同名容器 %s（属于 Compose 项目 %s）", c.Name, tc.Project)})
			} else {
				addIssue(Issue{Level: Ask, Kind: "existing_container", Container: c.Name,
					Title: "新服务器上已经有同名容器 " + c.Name})
			}
		}
	}
	return held
}

// existingProjectIssues 找出新服务器上已有的同名 Compose 项目（或者它要用的容器名），和
// existingContainerIssues 一样说明怎么处理、还没选的问一下。held 里的项目已经说过不迁入了。
func existingProjectIssues(plan *bundle.Plan, d *Decisions, o Options, match Counterparts, held map[string]bool, addIssue func(Issue)) {
	for _, p := range projectNames(plan.Containers) {
		what := match.ExistingFor(p)
		if what == "" || held[p] || slices.Contains(d.SkipProjects, p) || slices.Contains(d.ReplaceProjects, p) {
			continue
		}
		switch o.Existing {
		case "fail":
			addIssue(Issue{Level: Stop, Kind: "existing_project", Project: p,
				Title: "新服务器上已经有" + what + "（--existing fail 不允许替换）",
				Hint:  "删除或改名新服务器上的这些容器，或者去掉 --existing fail"})
		case "replace":
			addIssue(Issue{Level: Info, Kind: "existing_project", Project: p,
				Title: "新服务器上已有" + what + "，会被替换（迁入失败时放回原来的）"})
		case "skip":
			addIssue(Issue{Level: Info, Kind: "existing_project", Project: p,
				Title: "新服务器上已有" + what + "，保留它、不迁入这个项目"})
		default:
			addIssue(Issue{Level: Ask, Kind: "existing_project", Project: p,
				Title: "新服务器上已经有" + what})
		}
	}
}

// existingVolumeIssues 找出新服务器上已有的同名数据卷：迁移过来的数据会替换它；存储方式和旧服务器不同的
// 问一下。对于 local 绑定卷（o=bind/rbind），指向系统目录时直接拦下；即使新服务器上没有同名卷，只要底层
// 宿主机目录已是软链接、有内容或挂着别的磁盘，也要按宿主机目录规则检查。
func existingVolumeIssues(plan *bundle.Plan, t *Target, d *Decisions, usedVolumes map[string]bool, addIssue func(Issue)) {
	for _, v := range plan.Volumes {
		if !usedVolumes[v.Name] || d.KeepVolume(v.Name) || (spec.IsAnonymousVolume(v.Name) && !v.Explicit) {
			continue
		}
		dev := spec.LocalBindDevice(v.Driver, v.Opts)
		if dev != "" && spec.IsSystemPath(dev) {
			addIssue(Issue{Level: Stop, Kind: "system_bind_volume", Volume: v.Name,
				Title: fmt.Sprintf("数据卷 %s 绑定了系统目录 %s，迁入会清空替换该目录，为了安全拒绝自动操作", v.Name, dev),
				Hint:  "请改用非系统数据目录，或在排除该服务后手动迁移"})
			continue
		}
		if dev != "" && t.RemoteMount != nil && !d.AttachVolume(v.Name) {
			if fsType, mp := t.RemoteMount(dev); fsType != "" {
				addIssue(Issue{Level: Ask, Kind: "volume_remote", Volume: v.Name,
					Title: fmt.Sprintf("数据卷 %s 绑定的目录 %s 位于远端/共享文件系统（%s，挂载点 %s），直接写入旧快照可能覆盖旧服务器正在使用的同一份共享数据",
						v.Name, dev, fsType, mp),
					Hint: "确认源端已停止写入后再仅挂载原存储，或改用独立本地目录后迁移"})
				continue
			}
		}
		cur, ok := t.Volumes[v.Name]
		if ok {
			if driverOf(cur.Driver) != driverOf(v.Driver) || !maps.Equal(cur.Options, v.Opts) {
				addIssue(Issue{Level: Ask, Kind: "volume_mismatch", Volume: v.Name,
					Title: "新服务器已有同名数据卷 " + v.Name + "，但它的存储方式和旧服务器不同"})
			} else if !d.AttachVolume(v.Name) && !spec.IsRemoteVolume(v.Driver, v.Opts) {
				addIssue(Issue{Level: Info, Kind: "volume_replace", Volume: v.Name,
					Title: "数据卷 " + v.Name + " 已存在，迁移过来的数据会替换它（失败时放回原来的）"})
				if dev != "" {
					checkLocalBindDir(v.Name, dev, t, addIssue, false)
				}
			}
			continue
		}
		if dev != "" {
			checkLocalBindDir(v.Name, dev, t, addIssue, true)
		}
	}
}

func checkLocalBindDir(volName, dev string, t *Target, addIssue func(Issue), reportContent bool) {
	if t.Link != nil {
		if dest := t.Link(dev); dest != "" {
			addIssue(Issue{Level: Stop, Kind: "bind_link", Volume: volName, Title: LinkedBind(dev, dest),
				Hint: "用不着这个软链接就删掉它；想让数据放在它指向的地方，删掉软链接后把那个目录挂载（mount --bind）到 " + dev + "。处理好之后重新运行迁入"})
			return
		}
	}
	if reportContent && t.HasContent != nil && t.HasContent(dev) {
		addIssue(Issue{Level: Info, Kind: "volume_replace", Volume: volName,
			Title: fmt.Sprintf("数据卷 %s 绑定的目录 %s 已有文件，迁移过来的数据会替换它（失败时放回原来的）", volName, dev)})
	}
	if t.MountsUnder != nil {
		switch inner, err := t.MountsUnder(dev); {
		case err != nil:
			addIssue(Issue{Level: Stop, Kind: "nested_mount", Volume: volName,
				Title: "没法确认目录 " + dev + " 里面有没有挂着别的磁盘：" + err.Error(),
				Hint:  "确认 /proc 可以读取后重新检查"})
		case len(inner) > 0:
			addIssue(Issue{Level: Stop, Kind: "nested_mount", Volume: volName,
				Title: fmt.Sprintf("数据卷 %s 绑定的目录 %s 里面还挂着 %s：迁入要清空替换该目录，会连带动到挂在里面的东西", volName, dev, strings.Join(inner, "、")),
				Hint:  "先把它们卸载（umount），或者挂到这个目录外面，再重新检查"})
		}
	}
}

// existingBindIssues 检查新服务器上要替换的目录。目录和数据卷一样整个替换，迁入成功后原来的内容就删了，
// 所以里面有东西时也要说一声。目录是软链接的停下（见 LinkedBind）。里面还挂着别的磁盘时不能替换：挂在
// 里面的会跟着挪进备份，提交后删备份会连那块盘上的东西一起删掉。
func existingBindIssues(plan *bundle.Plan, t *Target, usedBinds map[string]bool, addIssue func(Issue)) {
	for _, b := range plan.Binds {
		if !usedBinds[b.Path] {
			continue
		}
		if dest := t.Link(b.Path); dest != "" {
			addIssue(Issue{Level: Stop, Kind: "bind_link", Title: LinkedBind(b.Path, dest),
				Hint: "用不着这个软链接就删掉它；想让数据放在它指向的地方，删掉软链接后把那个目录挂载（mount --bind）到 " + b.Path + "。处理好之后重新运行迁入"})
			continue
		}
		if t.RemoteMount != nil {
			if fsType, mp := t.RemoteMount(b.Path); fsType != "" {
				addIssue(Issue{Level: Ask, Kind: "bind_remote", Path: b.Path,
					Title: fmt.Sprintf("目录 %s 位于远端/共享文件系统（%s，挂载点 %s），直接写入旧快照可能覆盖旧服务器正在使用的同一份共享数据",
						b.Path, fsType, mp),
					Hint: "确认源端已停止写入后再保留该共享目录不回灌旧快照，或改用独立本地存储后迁移"})
				continue
			}
		}
		if t.HasContent(b.Path) {
			addIssue(Issue{Level: Info, Kind: "bind_replace",
				Title: "目录 " + b.Path + " 已存在，迁移过来的内容会替换它（失败时放回原来的）"})
		}
		switch inner, err := t.MountsUnder(b.Path); {
		case err != nil:
			addIssue(Issue{Level: Stop, Kind: "nested_mount",
				Title: "没法确认目录 " + b.Path + " 里面有没有挂着别的磁盘：" + err.Error(),
				Hint:  "确认 /proc 可以读取后重新检查"})
		case len(inner) > 0:
			addIssue(Issue{Level: Stop, Kind: "nested_mount",
				Title: fmt.Sprintf("目录 %s 里面还挂着 %s：迁入要整个替换这个目录，会连带动到挂在里面的东西", b.Path, strings.Join(inner, "、")),
				Hint:  "先把它们卸载（umount），或者挂到这个目录外面，再重新检查"})
		}
	}
}

// projectIssues 检查要放 Compose 项目文件的地方（见 projectPaths）：在新服务器上是软链接时停下（见
// LinkedProject）；在 DockHop 自己的目录（home）里面时放不进去，也停下。
func projectIssues(w Writes, t *Target, home string, addIssue func(Issue)) {
	for _, p := range w.Projects {
		for _, path := range projectPaths(p, w.Binds) {
			if dest := t.Link(path); dest != "" {
				addIssue(Issue{Level: Stop, Kind: "project_link", Project: p.Name, Title: LinkedProject(p.Name, path, dest),
					Hint: "用不着这个软链接就删掉它；想让文件放在它指向的地方，在旧服务器上也把它放到那里再迁移。处理好之后重新运行迁入"})
				continue
			}
			if t.RemoteMount != nil {
				if fsType, mp := t.RemoteMount(path); fsType != "" {
					addIssue(Issue{Level: Stop, Kind: "project_remote", Project: p.Name,
						Title: fmt.Sprintf("Compose 项目 %s 的路径 %s 位于远端/共享文件系统（%s，挂载点 %s），为了避免覆盖旧服务器共用的项目文件已中止自动写入",
							p.Name, path, fsType, mp),
						Hint: "请将项目文件放到独立本地目录，或排除该项目后手动迁移"})
					continue
				}
			}
			if home != "" && spec.Within(path, home) {
				addIssue(Issue{Level: Stop, Kind: "project_home", Project: p.Name,
					Title: fmt.Sprintf("Compose 项目 %s 的文件 %s 在 DockHop 存放迁移文件、回滚资料的目录 %s 里面，放不进去", p.Name, path, home),
					Hint:  "设置 DOCKHOP_HOME=其他目录（例如 /var/tmp/dockhop）后重新运行"})
			}
		}
	}
}

// projectPaths 是迁入要放 Compose 项目 p 的文件的地方：项目目录和项目目录外的文件。在要整个替换的挂载目录
// （binds）里面的除外：它们随挂载目录一起换掉，挂载目录本身另外检查（见 existingBindIssues、homeIssues）。
func projectPaths(p bundle.PlanProject, binds []string) []string {
	var out []string
	for _, path := range append([]string{p.WorkingDir}, p.Outside...) {
		if !slices.ContainsFunc(binds, func(b string) bool { return spec.Within(path, b) }) {
			out = append(out, path)
		}
	}
	return out
}

// permissionIssues 在下载和改动之前检查当前用户对要写入的宿主机路径有没有写权限，避免非 root（例如只在
// docker 组里）用户下载完、动手写入到一半才因 permission denied 失败；非 root 恢复挂载目录时也提醒无法保留原属主。
func permissionIssues(plan *bundle.Plan, w Writes, t *Target, usedVolumes map[string]bool, addIssue func(Issue)) {
	if t.Writable != nil {
		var paths []string
		for _, b := range w.Binds {
			paths = append(paths, b, filepath.Dir(b))
		}
		for _, p := range w.Projects {
			for _, path := range projectPaths(p, w.Binds) {
				paths = append(paths, path, filepath.Dir(path))
			}
		}
		for _, v := range plan.Volumes {
			if !usedVolumes[v.Name] {
				continue
			}
			if dev := spec.LocalBindDevice(v.Driver, v.Opts); dev != "" {
				paths = append(paths, dev, filepath.Dir(dev))
			}
		}
		seen := map[string]bool{}
		for _, p := range paths {
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			if err := t.Writable(p); err != nil {
				addIssue(Issue{Level: Stop, Kind: "permission",
					Title: fmt.Sprintf("当前用户没有权限写入 %s（%v）", p, err),
					Hint:  "请用 root（sudo）重新运行迁入"})
				break // 一处不可写就已经需要 root，不刷屏
			}
		}
	}
	if t.NonRoot && len(w.Binds) > 0 {
		addIssue(Issue{Level: Info, Kind: "non_root",
			Title: "当前不是 root 用户，恢复挂载目录时无法保留原文件的属主（UID/GID），数据库等容器可能因权限不足无法启动；建议改用 root（sudo）运行"})
	}
}

// digestIssues 找出按摘要固定了版本、又没选用迁移包里的镜像，新服务器却连不上镜像仓库按摘要补齐的。
func digestIssues(t *Target, d *Decisions, containers []bundle.PlanContainer, addIssue func(Issue)) {
	seen := map[string]bool{}
	for _, c := range containers {
		if !c.DigestPinned || seen[c.Image] || d.UseBundleImage(c.Image) {
			continue
		}
		seen[c.Image] = true
		if t.Pullable != nil && !t.Pullable(c.Image) {
			addIssue(Issue{Level: Ask, Kind: "digest", Image: c.Image, Container: c.Name,
				Title: fmt.Sprintf("容器 %s 的镜像按摘要固定了版本（%s），新服务器连不上镜像仓库，没法按摘要补齐", c.Name, shortRef(c.Image))})
		}
	}
}

// keptDataIssues 找出要迁入的容器（containers）里和保留下来的已有服务共用数据的。保留的服务（检查时
// 选择了保留，或者 --existing skip）不迁入，但共用数据的其他容器迁入时会写入它的卷和目录，等于没保住
// 它的数据。保留的服务用到的数据按新服务器上它实际挂载的、加上旧服务器上同名服务挂载的算。
type pathOwner struct{ path, who string }

func volBindDevices(plan *bundle.Plan, t *Target) map[string]string {
	devs := map[string]string{}
	for _, v := range plan.Volumes {
		if dev := spec.LocalBindDevice(v.Driver, v.Opts); dev != "" {
			devs[v.Name] = dev
		}
	}
	for name, v := range t.Volumes {
		if dev := spec.LocalBindDevice(v.Driver, v.Options); dev != "" {
			devs[name] = dev
		}
	}
	return devs
}

func keptOverlap(binds []pathOwner, p string) string {
	if spec.IsSystemPath(p) {
		return ""
	}
	real := host.RealPath(p)
	for _, k := range binds {
		if spec.PathsOverlap(real, k.path) {
			return k.who
		}
	}
	return ""
}

func keptDataIssues(plan *bundle.Plan, t *Target, d *Decisions, containers []bundle.PlanContainer, match Counterparts, addIssue func(Issue)) {
	volDev := volBindDevices(plan, t)
	keptVolumes := map[string]string{} // 卷名 → 谁在用
	var keptBinds []pathOwner
	use := func(who string, vols, binds []string) {
		for _, v := range vols {
			if !spec.IsAnonymousVolume(v) {
				keptVolumes[v] = who
			}
			if dev := volDev[v]; dev != "" && !spec.IsSystemPath(dev) {
				keptBinds = append(keptBinds, pathOwner{host.RealPath(dev), who})
			}
		}
		for _, b := range binds {
			if !spec.IsSystemPath(b) {
				keptBinds = append(keptBinds, pathOwner{host.RealPath(b), who})
			}
		}
	}
	for _, c := range plan.Containers {
		if match.keeps(c) {
			use(unitName(c), c.Volumes, c.Binds)
		}
	}
	for name, tc := range t.Containers {
		if unit, skipped := match.Of(name); unit != "" && skipped {
			use(unit, tc.Volumes, tc.Binds)
		}
	}
	reported := map[string]bool{}
	for _, c := range containers {
		if reported[unitName(c)] {
			continue
		}
		who, what := sharedWithKept(c, d, volDev, keptVolumes, keptBinds)
		if who == "" {
			continue
		}
		reported[unitName(c)] = true
		addIssue(Issue{Level: Ask, Kind: "skip_with_data", Container: c.Name, Project: c.Project,
			Title: fmt.Sprintf("%s 和保留的%s 共用%s，迁入会覆盖%s 正在用的数据", unitName(c), who, what, who),
			Hint:  "把共用数据的服务一起跳过，或者替换保留的服务"})
	}
}

func sharedWithKept(c bundle.PlanContainer, d *Decisions, volDev, keptVolumes map[string]string, keptBinds []pathOwner) (who, what string) {
	for _, v := range c.Volumes {
		if d.KeepVolume(v) || d.AttachVolume(v) {
			continue
		}
		if w, ok := keptVolumes[v]; ok {
			return w, "数据卷 " + v
		}
		if dev := volDev[v]; dev != "" {
			if w := keptOverlap(keptBinds, dev); w != "" {
				return w, "数据卷 " + v + "（目录 " + dev + "）"
			}
		}
	}
	for _, b := range c.Binds {
		if w := keptOverlap(keptBinds, b); w != "" {
			return w, "目录 " + b
		}
	}
	return "", ""
}

// unitName 是迁移时的单位：Compose 项目里的容器跟着项目走。
func unitName(c bundle.PlanContainer) string {
	if c.Project != "" {
		return projectUnit(c.Project)
	}
	return "容器 " + c.Name
}

func projectUnit(project string) string { return "Compose 项目 " + project }

// networkIssues 检查要迁入的网络：macvlan、ipvlan 要新服务器的网卡名称一样；和新服务器上已有的网络冲突的
// （见 networkClash）要处理；固定 IP 被占着的也要处理（见 ipIssues）。
func networkIssues(plan *bundle.Plan, t *Target, d *Decisions, containers []bundle.PlanContainer, match Counterparts, addIssue func(Issue)) {
	used := map[string]bool{}
	projects := map[string]bool{}
	for _, c := range containers {
		if c.Project != "" {
			projects[c.Project] = true
		}
		for _, n := range c.Networks {
			used[n.Name] = true
		}
	}
	for _, n := range plan.Networks {
		if !used[n.Name] || n.Name == "bridge" || n.Name == "host" || n.Name == "none" {
			continue
		}
		checkNetwork(n, t, d, containers, projects, addIssue)
	}
	ipIssues(t, d, containers, match, addIssue)
}

func checkNetwork(n bundle.PlanNetwork, t *Target, d *Decisions, containers []bundle.PlanContainer, projects map[string]bool, addIssue func(Issue)) {
	// 所属的 Compose 项目也在迁入时，新建网络交给 Compose 自己建；但若目标机已存在同名网络，
	// 仍必须检查外部访问隔离（Internal）和驱动冲突，绝不在 preflight 放行隔离降级。
	if n.Compose && (n.Project == "" || projects[n.Project]) {
		checkComposeNetwork(n, t, d, containers, addIssue)
		return
	}
	if n.Driver == "macvlan" || n.Driver == "ipvlan" {
		addIssue(Issue{Level: Info, Kind: "macvlan", Network: n.Name,
			Title: fmt.Sprintf("网络 %s 使用 %s，需要新服务器的网卡名称和旧服务器一致", n.Name, n.Driver)})
	}
	kind, problem := networkClash(n, t)
	switch kind {
	case "network_isolation":
		if !d.AllowIsolationFor(n.Name) {
			addIssue(networkProblem(n, containers, kind, problem))
		}
	case "network_mismatch", "subnet_conflict":
		if !d.ReuseExisting(n.Name) && !d.AutoSubnetFor(n.Name) {
			addIssue(networkProblem(n, containers, kind, problem))
		}
	}
}

func checkComposeNetwork(n bundle.PlanNetwork, t *Target, d *Decisions, containers []bundle.PlanContainer, addIssue func(Issue)) {
	have, ok := t.Networks[n.Name]
	if !ok {
		return
	}
	kind, problem := composeNetworkClash(n, have)
	if kind == "" || (kind == "network_isolation" && d.AllowIsolationFor(n.Name)) {
		return
	}
	addIssue(composeNetworkProblem(n, containers, kind, problem))
}

func composeNetworkClash(n bundle.PlanNetwork, have TargetNetwork) (kind, problem string) {
	if have.Internal != n.Internal {
		return "network_isolation", fmt.Sprintf("新服务器已有同名网络 %s，但外部访问隔离设置不同（旧服务器 %s，新服务器 %s）",
			n.Name, isolationText(n.Internal), isolationText(have.Internal))
	}
	if driverOf(have.Driver) != driverOf(n.Driver) {
		return "network_mismatch", fmt.Sprintf("新服务器已有同名网络 %s，但网络驱动不同（旧服务器 %s，新服务器 %s）",
			n.Name, driverOf(n.Driver), driverOf(have.Driver))
	}
	return "", ""
}

func composeNetworkProblem(n bundle.PlanNetwork, containers []bundle.PlanContainer, kind, problem string) Issue {
	proj := n.Project
	if proj == "" {
		for _, c := range containers {
			if c.Project == "" {
				continue
			}
			for _, cn := range c.Networks {
				if cn.Name == n.Name {
					proj = c.Project
					break
				}
			}
			if proj != "" {
				break
			}
		}
	}
	return Issue{Level: Ask, Kind: kind, Network: n.Name, Project: proj, Title: problem,
		Hint: "在新服务器上处理好这个网络（删除或调整它的隔离/驱动设置），或跳过相关 Compose 项目后重新运行"}
}

// networkClash 说明要迁入的网络 n 和新服务器上已有的网络冲突在哪里：同名、但隔离设置不同
// （network_isolation）、网段或驱动不同（network_mismatch），或者网段和别的网络重叠
// （subnet_conflict）；不冲突时 kind 为空。
func networkClash(n bundle.PlanNetwork, t *Target) (kind, problem string) {
	if have, ok := t.Networks[n.Name]; ok {
		if have.Internal != n.Internal {
			return "network_isolation", fmt.Sprintf("新服务器已有同名网络 %s，但外部访问隔离设置不同（旧服务器 %s，新服务器 %s）",
				n.Name, isolationText(n.Internal), isolationText(have.Internal))
		}
		if !sameSet(have.Subnets, n.Subnets) || driverOf(have.Driver) != driverOf(n.Driver) {
			return "network_mismatch", fmt.Sprintf("新服务器已有同名网络 %s，但网段不同（旧服务器 %s，新服务器 %s）", n.Name, joinOr(n.Subnets, "自动"), joinOr(have.Subnets, "自动"))
		}
		return "", ""
	}
	for _, s := range n.Subnets {
		_, mine, err := net.ParseCIDR(s)
		if err != nil {
			continue
		}
		if clash := overlapping(mine, t.Networks); clash != "" {
			return "subnet_conflict", fmt.Sprintf("网络 %s 要用的网段 %s 和新服务器上的网络 %s 重叠", n.Name, s, clash)
		}
	}
	return "", ""
}

func isolationText(internal bool) string {
	if internal {
		return "仅内部访问（internal）"
	}
	return "允许访问外部网络"
}

// overlapping 是新服务器上网段和 mine 重叠的网络，写成“名字（网段）”；没有时为空。
func overlapping(mine *net.IPNet, networks map[string]TargetNetwork) string {
	clash := ""
	for other, have := range networks {
		for _, hs := range have.Subnets {
			if _, theirs, err := net.ParseCIDR(hs); err == nil && (mine.Contains(theirs.IP) || theirs.Contains(mine.IP)) {
				clash = fmt.Sprintf("%s（%s）", other, hs)
			}
		}
	}
	return clash
}

// networkProblem 是网络 n 的冲突（kind、problem）要问用户的那一条。处理这种问题要让网络里的容器改为
// 自动分配 IP；Compose 项目的固定 IP 写在用户自己的配置文件里，迁入时不会去改，所以对它们不提供这个
// 做法，只能处理后重查或者跳过项目。
func networkProblem(n bundle.PlanNetwork, containers []bundle.PlanContainer, kind, problem string) Issue {
	for _, c := range containers {
		for _, cn := range c.Networks {
			if cn.Name == n.Name && cn.IP != "" && c.Project != "" {
				return Issue{Level: Ask, Kind: kind, Network: n.Name, Container: c.Name, Project: c.Project,
					Title: fmt.Sprintf("%s；Compose 项目 %s 的容器 %s 在这个网络里用固定 IP %s", problem, c.Project, c.Name, cn.IP),
					Hint:  "在新服务器上处理好这个网络，或者修改 " + c.Project + " 配置文件里的固定 IP 后重新运行"}
			}
		}
	}
	return Issue{Level: Ask, Kind: kind, Network: n.Name, Title: problem}
}

// ipIssues 找出要用的固定 IP 在新服务器上已经被别的容器占着的。迁入前会替换的已有容器（见 Counterparts）
// 让出 IP，不算。
func ipIssues(t *Target, d *Decisions, containers []bundle.PlanContainer, match Counterparts, addIssue func(Issue)) {
	for _, c := range containers {
		for _, n := range c.Networks {
			if n.IP == "" || d.AutoIPFor(c.Name, n.Name) {
				continue
			}
			holder := t.Networks[n.Name].IPs[n.IP]
			if holder != "" && !match.Replaced(holder) {
				addIssue(Issue{Level: Ask, Kind: "ip_conflict", Container: c.Name, Project: c.Project, Network: n.Name,
					Title: fmt.Sprintf("网络 %s 中的 IP %s 已被容器 %s 使用，%s需要它", n.Name, n.IP, holder, who(c))})
			}
		}
	}
}

var wildcard = map[string]bool{"": true, "0.0.0.0": true, "::": true, "*": true, "[::]": true}

// sameAddress 表示绑定在这两个地址上的同一个端口会互相冲突：其中一个是“所有地址”，
// 或者是同一个地址。绑定在不同的具体地址上可以用同一个端口。
func sameAddress(a, b string) bool { return wildcard[a] || wildcard[b] || a == b }

// binding 是迁移包里的一个容器要把端口绑定在哪个地址上。
type binding struct{ ip, container string }

func portIssues(t *Target, d *Decisions, containers []bundle.PlanContainer, match Counterparts, addIssue func(Issue)) {
	// 推荐的空闲端口要避开：新服务器上已被占用的、迁移包里的容器要用的，以及这一轮已经推荐
	// 给别的容器的（suggest 选中时记进来），否则一次接受几个推荐（--yes）时会互相冲突。
	taken := map[string]bool{}
	for _, l := range t.Listeners {
		taken[l.Proto+"/"+strconv.Itoa(l.Port)] = true
	}
	for _, p := range t.DockerPorts {
		taken[p.Proto+"/"+p.Port] = true
	}
	for _, c := range containers {
		for _, p := range c.Ports {
			if ch := d.currentPort(portRef(c, p)); !ch.Drop {
				taken[p.Proto+"/"+ch.NewPort] = true
			}
		}
	}
	requested := map[string][]binding{} // 协议/端口 → 迁移包里要用它的容器
	for _, c := range containers {
		if c.NetworkMode == "host" || strings.HasPrefix(c.NetworkMode, "container:") {
			continue
		}
		stopped := c.State != "running" && c.State != "paused" && c.State != "restarting"
		for _, p := range c.Ports {
			ref := portRef(c, p)
			ch := d.currentPort(ref)
			if ch.Drop {
				continue
			}
			ip, port := ch.NewIP, ch.NewPort
			// 端口绑定的具体 IP 在新服务器上不存在（C12）。
			if !wildcard[ip] && !isLoopback(ip) && t.HostIPs != nil && !t.HostIPs[ip] {
				addIssue(Issue{Level: Ask, Kind: "host_ip", Container: c.Name, Project: c.Project, Port: &ref,
					Title: fmt.Sprintf("%s的端口 %s 绑定在地址 %s 上，新服务器没有这个地址", who(c), port, ip)})
				continue
			}
			key := p.Proto + "/" + port
			if stopped {
				continue // 源端本来就停着，迁入后也不启动，不会占用端口
			}
			if other := conflicting(requested[key], c.Name, ip); other != "" {
				addIssue(Issue{Level: Ask, Kind: "port", Container: c.Name, Project: c.Project, Port: &ref,
					Title:   fmt.Sprintf("端口 %s 同时被迁移包里的 %s 和%s使用", port, other, who(c)),
					Suggest: suggest(p.Proto, port, taken)})
				continue
			}
			requested[key] = append(requested[key], binding{ip: ip, container: c.Name})
			// 迁入前会替换的已有容器（见 Counterparts）让出端口。
			if holder := portHolder(t, p.Proto, ip, port, match.Replaced); holder != "" {
				addIssue(Issue{Level: Ask, Kind: "port", Container: c.Name, Project: c.Project, Port: &ref,
					Title:   fmt.Sprintf("端口 %s 已被%s占用，%s需要使用它", port, ui.CJKSpaced(holder), who(c)),
					Suggest: suggest(p.Proto, port, taken)})
			}
		}
	}
	if !t.ListenersOK && len(containers) > 0 {
		for _, c := range containers {
			if len(c.Ports) > 0 {
				addIssue(Issue{Level: Info, Kind: "port_unchecked", Title: "读不到这台服务器正在监听的端口，只检查了 Docker 容器占用的端口"})
				break
			}
		}
	}
}

func portRef(c bundle.PlanContainer, p bundle.PlanPort) PortRef {
	return PortRef{Container: c.Name, HostIP: p.HostIP, HostPort: p.HostPort, ContainerPort: p.ContainerPort, Proto: p.Proto}
}

// conflicting 返回迁移包里和这个地址抢同一个端口的容器；没有时为空。同一个容器的双栈端口映射
// （例如 Docker -p 80:80 自动生成的 0.0.0.0:80 和 [::]:80）分属 IPv4/IPv6，不和自己冲突。
func conflicting(list []binding, container, ip string) string {
	fam := ipFamily(ip)
	for _, b := range list {
		if b.container == container && fam != 0 && ipFamily(b.ip) != 0 && fam != ipFamily(b.ip) {
			continue
		}
		if sameAddress(b.ip, ip) {
			return b.container
		}
	}
	return ""
}

// ipFamily 返回地址属于 IPv4（4）、IPv6（6）还是未指定（0，空字符串或 *）。
func ipFamily(ip string) int {
	ip = strings.Trim(ip, "[]")
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return 0
	}
	if parsed.To4() != nil {
		return 4
	}
	return 6
}

// portHolder 返回在这个地址上占着端口、迁入时不会让开的程序；没有时为空。同一个端口可能
// 被几个容器绑定在不同的地址上，要逐个看：releases 的容器迁入前会停下，不算占用。
func portHolder(t *Target, proto, ip, port string, releases func(container string) bool) string {
	for _, p := range t.DockerPorts {
		if p.Proto == proto && p.Port == port && sameAddress(p.IP, ip) && !releases(p.Container) {
			return "容器 " + p.Container
		}
	}
	n, _ := strconv.Atoi(port)
	for _, l := range t.Listeners {
		if l.Proto == proto && l.Port == n && sameAddress(l.Addr, ip) && !dockerListener(t, l) {
			return "其他程序"
		}
	}
	return ""
}

// dockerListener 表示这个监听是 Docker 为容器开放的端口（docker-proxy），上面已经按容器查过。
func dockerListener(t *Target, l host.Listener) bool {
	for _, p := range t.DockerPorts {
		if p.Proto == l.Proto && p.Port == strconv.Itoa(l.Port) && sameAddress(p.IP, l.Addr) {
			return true
		}
	}
	return false
}

// suggest 找一个空闲端口：在任何地址上都没人用、也没推荐给别人的才算，免得换过去又冲突。
// 选中的记进 taken。
func suggest(proto, port string, taken map[string]bool) string {
	n, err := strconv.Atoi(port)
	if err != nil {
		return ""
	}
	for p := n + 1; p < n+200 && p <= 65535; p++ {
		if k := proto + "/" + strconv.Itoa(p); !taken[k] {
			taken[k] = true
			return strconv.Itoa(p)
		}
	}
	return ""
}

func who(c bundle.PlanContainer) string {
	if c.Project != "" {
		return fmt.Sprintf("Compose 项目 %s 的容器 %s ", c.Project, c.Name)
	}
	return "容器 " + c.Name + " "
}

func projectNames(cs []bundle.PlanContainer) []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range cs {
		if c.Project != "" && !seen[c.Project] {
			seen[c.Project] = true
			out = append(out, c.Project)
		}
	}
	sort.Strings(out)
	return out
}

func alias(a string) string {
	if v, ok := archAlias[a]; ok {
		return v
	}
	return a
}

// older 表示版本 a 比 b 旧（只比较前两段）。
func older(a, b string) bool {
	pa, pb := versionParts(a), versionParts(b)
	if pa == nil || pb == nil {
		return false
	}
	if pa[0] != pb[0] {
		return pa[0] < pb[0]
	}
	return pa[1] < pb[1]
}

func versionParts(v string) []int {
	var out []int
	cur := -1
	for _, r := range v + "." {
		if r >= '0' && r <= '9' {
			if cur < 0 {
				cur = 0
			}
			cur = cur*10 + int(r-'0')
			continue
		}
		if cur >= 0 {
			out = append(out, cur)
			cur = -1
			if len(out) == 2 {
				return out
			}
		}
	}
	return nil
}

func driverOf(d string) string {
	if d == "" {
		return "local"
	}
	return d
}

func sameSet(a, b []string) bool {
	x := append([]string(nil), a...)
	y := append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	return strings.Join(x, ",") == strings.Join(y, ",")
}

func joinOr(s []string, empty string) string {
	if len(s) == 0 {
		return empty
	}
	return strings.Join(s, "、")
}

func isLoopback(ip string) bool {
	p := net.ParseIP(strings.Trim(ip, "[]"))
	return p != nil && p.IsLoopback()
}

func shortRef(ref string) string {
	if name, digest, ok := strings.Cut(ref, "@sha256:"); ok && len(digest) > 12 {
		return name + "@sha256:" + digest[:12] + "…"
	}
	return ref
}

// LinkedBind 说明为什么要迁入的目录在新服务器上是软链接时不迁入：跟着它写，会整个替换掉它指向的地方
// （可能是系统目录或者一整块盘）；把它换成普通目录，数据又写到了软链接所在的盘上。迁入前检查和真正
// 写入之前都按它停下。
func LinkedBind(path, dest string) string {
	return fmt.Sprintf("新服务器上的 %s 是软链接，指向 %s：迁入不会跟着它去替换它指向的地方，也不会把它换成普通目录", path, dest)
}

// LinkedProject 说明为什么要放 Compose 项目文件的地方在新服务器上是软链接时不放：跟着它放，文件会放到它
// 指向的、没检查过的地方（可能是系统目录）；换成普通的目录或文件，又改掉了这台服务器原来的安排。迁入前
// 检查和真正放之前都按它停下。
func LinkedProject(project, path, dest string) string {
	return fmt.Sprintf("新服务器上的 %s 是软链接，指向 %s：迁入不会跟着它把 Compose 项目 %s 的文件放到它指向的地方", path, dest, project)
}

// HomeClash 检查迁入的目录 p 会不会盖住 DockHop 存放迁移文件、回滚资料的目录 home。
// 迁入前检查按迁移计划查一遍，解开迁移包后按实际要写的目录再查一遍，用的是这同一条规则。
func HomeClash(p, home string) *Issue {
	if p == "" || home == "" || spec.IsSystemPath(p) || !spec.PathsOverlap(host.RealPath(p), host.RealPath(home)) {
		return nil
	}
	return &Issue{Level: Stop, Kind: "bind_home",
		Title: fmt.Sprintf("挂载目录 %s 和 DockHop 存放迁移文件、回滚资料的目录 %s 重叠，迁入会把它们覆盖", p, home),
		Hint:  "设置 DOCKHOP_HOME=其他目录（例如 /var/tmp/dockhop）后重新运行"}
}
