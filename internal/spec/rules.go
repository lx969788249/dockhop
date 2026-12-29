// Package spec 是迁出和迁入共用的容器规则：哪些挂载路径属于宿主机本身、
// 容器之间的依赖、哪些可写层改动值得迁移、哪些环境变量是秘密。
package spec

import (
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/host"
)

// 宿主机系统路径只在新服务器上重建挂载关系，不迁移内容：这些路径属于宿主机本身
// （时区、DNS、内核模块、伪文件系统、Docker 自己的目录等），覆盖新服务器会把它弄坏。
// 第一组连同子路径都算；第二组是只在完全相同时才算的大目录。
var (
	systemPrefixes = []string{
		"/proc", "/sys", "/dev", "/run", "/var/run", "/boot", "/lib/modules", "/usr/lib/modules",
		"/var/lib/docker", "/var/lib/containerd", "/var/log", "/etc/docker", "/etc/systemd",
		"/lib/systemd", "/usr/lib/systemd", "/etc/localtime", "/etc/timezone", "/usr/share/zoneinfo",
		"/etc/hostname", "/etc/hosts", "/etc/resolv.conf", "/etc/machine-id", "/etc/os-release",
		"/usr/lib/os-release", "/etc/passwd", "/etc/group", "/etc/shadow", "/etc/gshadow",
		"/etc/ssl", "/etc/pki", "/etc/ca-certificates",
		"/etc/ssh", "/etc/sudoers", "/etc/sudoers.d", "/etc/pam.d",
		"/etc/cron.d", "/etc/crontab", "/etc/cron.hourly", "/etc/cron.daily", "/etc/cron.weekly", "/etc/cron.monthly",
		"/var/spool/cron", "/etc/ld.so.conf.d", "/etc/ld.so.preload", "/etc/profile.d",
		"/root/.ssh", "/usr/local/bin", "/usr/local/sbin", "/usr/sbin",
	}
	systemExact = []string{
		"/", "/etc", "/usr", "/usr/lib", "/usr/bin", "/usr/local", "/var", "/var/lib", "/lib", "/lib64",
		"/bin", "/sbin", "/opt", "/home", "/root", "/srv", "/mnt", "/media", "/tmp",
	}
)

// IsSystemPrefix 表示路径落在宿主机内核/安全/运行时前缀内（含 Docker socket）：
// 无论挂载目录、软链接还是 Compose 项目引用，都不应覆盖或写入这些位置。
func IsSystemPrefix(p string) bool {
	p = path.Clean(p)
	for _, s := range systemPrefixes {
		if p == s || strings.HasPrefix(p, s+"/") {
			return true
		}
	}
	return IsDockerSocket(p)
}

// IsSystemPath 表示挂载的宿主机路径是否属于宿主机本身（不迁移内容）。
func IsSystemPath(p string) bool {
	p = path.Clean(p)
	for _, e := range systemExact {
		if p == e {
			return true
		}
	}
	return IsSystemPrefix(p)
}

// 迁出、迁入共用的“谁在用这些数据”：迁出时找打包期间还可能改动数据的容器（要一起临时停下），迁入时找
// 在用要被换掉的数据的已有容器（要临时停下，保留着的就不能迁入）。数据是数据卷（按名字）和宿主机上的
// 地方（paths，都是解析软链接之后的实际位置，见 host.RealPath）。

// WritesData 表示容器 c 能不能改动这些数据：可写地挂载了其中的数据卷，或者可写地挂载的宿主机目录
// （或指向宿主机目录的 local 绑定卷，见 volPaths）和它们重叠（挂着上级目录也算，例如挂着 /srv、
// 要打包的在 /srv/app）。只读挂载的改不了，不算。
func WritesData(c *docker.Container, volumes map[string]bool, paths []string, volPaths map[string]string) bool {
	return mountsData(c, volumes, paths, volPaths, true)
}

// UsesData 表示容器 c 有没有在用这些数据，只读挂载的也算。
func UsesData(c *docker.Container, volumes map[string]bool, paths []string, volPaths map[string]string) bool {
	return mountsData(c, volumes, paths, volPaths, false)
}

func mountsData(c *docker.Container, volumes map[string]bool, paths []string, volPaths map[string]string, writable bool) bool {
	overlaps := func(src string) bool {
		for _, p := range paths {
			if PathsOverlap(src, p) {
				return true
			}
		}
		return false
	}
	for _, m := range c.Mounts {
		if writable && !m.RW {
			continue
		}
		switch m.Type {
		case "volume":
			if volumes[m.Name] {
				return true
			}
			if dev := volPaths[m.Name]; dev != "" && overlaps(dev) {
				return true
			}
		case "bind":
			if overlaps(host.RealPath(m.Source)) {
				return true
			}
		}
	}
	return false
}

// LocalBindPaths 从卷列表提取所有 local 驱动绑定卷（o 含 bind），返回“卷名 → 底层宿主机真实路径”。
// 迁出和迁入共用这份规则，避免命名绑定卷与直接 bind 挂载指向同一宿主机目录时漏检共用写入者。
func LocalBindPaths(vols []docker.VolumeSummary) map[string]string {
	var out map[string]string
	for _, v := range vols {
		if dev := LocalBindDevice(v.Driver, v.Options); dev != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[v.Name] = host.RealPath(dev)
		}
	}
	return out
}

// IsDockerSocket 表示路径是不是容器引擎的 socket（新服务器挂载它自己的）。
func IsDockerSocket(p string) bool {
	base := path.Base(p)
	return base == "docker.sock" || base == "podman.sock" || base == "containerd.sock"
}

// Within 表示 p 是否就是 dir 或在 dir 里面（按路径层级，不按字符串前缀）。
func Within(p, dir string) bool {
	p, dir = path.Clean(p), path.Clean(dir)
	return dir == "/" || p == dir || strings.HasPrefix(p, dir+"/")
}

// PathsOverlap 表示两个路径是否相同或一个在另一个里面（按路径层级，不按字符串前缀）。
func PathsOverlap(a, b string) bool {
	a, b = path.Clean(a), path.Clean(b)
	if a == "/" || b == "/" {
		return true
	}
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// IsAnonymousVolume 表示卷是不是匿名卷（镜像声明、没有名字，只有随机编号）。
var anonymousVolume = regexp.MustCompile(`^[0-9a-f]{64}$`)

func IsAnonymousVolume(name string) bool { return anonymousVolume.MatchString(name) }

// IsExplicitNamedVolume 判断容器 c 是否在 HostConfig.Binds 或 HostConfig.Mounts 中显式按名指定了卷 volName
// （即使卷名恰好是 64 位小写十六进制字符，也属于显式命名卷，绝不能按匿名卷跳过备份或直接清空/删除）。
func IsExplicitNamedVolume(c *docker.Container, volName string) bool {
	if c == nil || volName == "" {
		return false
	}
	for _, b := range c.HostConfig.Binds {
		src, _, ok := strings.Cut(b, ":")
		if ok && src == volName && !strings.HasPrefix(src, "/") {
			return true
		}
	}
	for _, m := range c.HostConfig.Mounts {
		if m.Type == "volume" && m.Source == volName {
			return true
		}
	}
	return false
}

// IsAnonymousMount 判断容器 c 的运行时挂载 m 是否为真正的匿名卷（64 位十六进制名且未在配置中显式指定卷名）。
func IsAnonymousMount(c *docker.Container, m docker.Mount) bool {
	return m.Type == "volume" && IsAnonymousVolume(m.Name) && !IsExplicitNamedVolume(c, m.Name)
}

// LocalBindDevice 返回 local 驱动绑定卷（driver_opts 里 o 含 bind 或 rbind）指定的宿主机目录；
// 不是本地绑定卷时为空。迁入前检查、分组、共享写者检测和迁入创建卷前都按它判断。
func LocalBindDevice(driver string, opts map[string]string) string {
	if driver != "" && driver != "local" || len(opts) == 0 {
		return ""
	}
	dev := opts["device"]
	if !path.IsAbs(dev) {
		return ""
	}
	for _, opt := range strings.Split(opts["o"], ",") {
		switch strings.TrimSpace(opt) {
		case "bind", "rbind":
			return path.Clean(dev)
		}
	}
	return ""
}

// IsRemoteVolume 表示数据卷指向远端或外部共享存储（非 local 卷插件，或 local 驱动挂载的 NFS/CIFS
// 等网络/外部文件系统）。新服务器若沿用源端参数创建并把旧快照写回该卷，会覆盖旧服务器正在使用的同一份共享数据。
func IsRemoteVolume(driver string, opts map[string]string) bool {
	if driver != "" && driver != "local" {
		return true
	}
	if len(opts) == 0 || LocalBindDevice(driver, opts) != "" {
		return false
	}
	fsType := strings.ToLower(strings.TrimSpace(opts["type"]))
	if fsType != "" && fsType != "none" && fsType != "tmpfs" {
		return true
	}
	for _, opt := range strings.Split(opts["o"], ",") {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(opt)), "addr=") {
			return true
		}
	}
	return false
}

// RemoteVolumeDesc 返回远端/外部存储卷的简短说明（用于提示和报错）。
func RemoteVolumeDesc(driver string, opts map[string]string) string {
	if driver != "" && driver != "local" {
		return "驱动=" + driver
	}
	var parts []string
	if t := strings.TrimSpace(opts["type"]); t != "" {
		parts = append(parts, "type="+t)
	}
	if d := strings.TrimSpace(opts["device"]); d != "" {
		parts = append(parts, "device="+d)
	}
	if len(parts) == 0 {
		return "外部挂载"
	}
	return strings.Join(parts, "，")
}

// ContainerMountSubpath 返回容器在目标路径 dest 上挂载命名卷的子路径（subpath）；未指定时为空。
// 依次检查 HostConfig.Mounts.VolumeOptions.Subpath、Mount.Subpath 与 Mount.Source 中的 /_data/<subpath>。
func ContainerMountSubpath(c *docker.Container, dest string) string {
	if c == nil {
		return ""
	}
	dest = path.Clean(dest)
	for _, hm := range c.HostConfig.Mounts {
		if path.Clean(hm.Target) == dest && hm.VolumeOptions != nil && hm.VolumeOptions.Subpath != "" {
			return cleanSubpath(hm.VolumeOptions.Subpath)
		}
	}
	for _, m := range c.Mounts {
		if path.Clean(m.Destination) != dest {
			continue
		}
		if m.Subpath != "" {
			return cleanSubpath(m.Subpath)
		}
		if m.Type == "volume" {
			if _, sub, ok := strings.Cut(m.Source, "/_data/"); ok && sub != "" {
				return cleanSubpath(sub)
			}
		}
	}
	return ""
}

func cleanSubpath(s string) string {
	s = strings.TrimPrefix(path.Clean(s), "/")
	if s == "." {
		return ""
	}
	return s
}

// IsReadOnlyMode 判断 Docker Mount.Mode 字符串是否包含只读标记 ro。
func IsReadOnlyMode(mode string) bool {
	for _, part := range strings.Split(mode, ",") {
		if strings.TrimSpace(part) == "ro" {
			return true
		}
	}
	return false
}

// Dep 是容器依赖的另一个容器（名字或 ID）。Running 表示 Docker 要求被依赖的容器先在
// 运行（借用它的网络、进程、IPC 命名空间，--link）；否则只要求它先存在（--volumes-from）。
type Dep struct {
	Ref     string
	Running bool
}

// Deps 返回容器依赖的其他容器。离开它们，这个容器无法创建或启动。
func Deps(c *docker.Container) []Dep {
	var deps []Dep
	for _, mode := range []string{c.HostConfig.NetworkMode, c.HostConfig.PidMode, c.HostConfig.IpcMode} {
		if ref, ok := strings.CutPrefix(mode, "container:"); ok && ref != "" {
			deps = append(deps, Dep{Ref: ref, Running: true})
		}
	}
	// Links 形如 "/db:/web/database"，第一段是被链接的容器。
	for _, l := range c.HostConfig.Links {
		target, _, _ := strings.Cut(l, ":")
		if target = strings.TrimPrefix(target, "/"); target != "" {
			deps = append(deps, Dep{Ref: target, Running: true})
		}
	}
	// VolumesFrom 形如 "data" 或 "data:ro"。
	for _, v := range c.HostConfig.VolumesFrom {
		if name, _, _ := strings.Cut(v, ":"); name != "" {
			deps = append(deps, Dep{Ref: name})
		}
	}
	return deps
}

// Dependencies 返回容器依赖的其他容器的名字或 ID（见 Deps）。
func Dependencies(c *docker.Container) []string {
	var refs []string
	for _, d := range Deps(c) {
		refs = append(refs, d.Ref)
	}
	return refs
}

// StopRisk 是停下一个正在运行的容器、之后再恢复它时会出的问题。
type StopRisk int

const (
	// StopSafe：可以停下，之后原样恢复。
	StopSafe StopRisk = iota
	// StopRemoves：用 --rm 启动的，一停止 Docker 就把它连同匿名卷和容器里没挂载出来的
	// 改动一起删掉，恢复不了。
	StopRemoves
	// StopReplaced：Swarm 服务的任务，停了会被 Swarm 换成新的，新的照样在用数据，停不住。
	StopReplaced
)

// StopRiskOf 判断能不能停下 c 再恢复。没在运行（也没暂停）的容器不用停，总是安全的。
// 迁出时停机打包、迁入时临时停下共用数据的容器或替换同名服务，都按这一条规则判断。
func StopRiskOf(c *docker.Container) StopRisk {
	switch {
	case !c.State.Running && !c.State.Paused:
		return StopSafe
	case IsSwarmTask(c.Config.Labels):
		return StopReplaced
	case c.HostConfig.AutoRemove:
		return StopRemoves
	}
	return StopSafe
}

// 运行时临时目录里的改动不算可写层改动；Docker 自己管理的几个文件也不算。
var (
	runtimeDir    = regexp.MustCompile(`^/(tmp|var/tmp|run|var/run|var/cache|root/\.cache|dev|proc|sys)(/|$)`)
	dockerManaged = map[string]bool{"/etc/hosts": true, "/etc/hostname": true, "/etc/resolv.conf": true, "/.dockerenv": true,
		"/sbin/docker-init": true} // --init 时 Docker 放进去的程序
)

// LayerChanges 从 docker diff 的结果里找出值得迁移的改动：新增或修改的路径（只取最上层，
// 新增的目录整个算一项）和删除的路径。这些不算：运行时临时目录、Docker 自己管理的文件、
// 挂载点（新版 Docker 会把为挂载创建的空目录也算作新增）和它们的上级目录、只因为子项
// 变化而被标记为“修改”的目录。
func LayerChanges(changes []docker.Change, mounts []string) (keep, deleted []string) {
	parents := map[string]bool{}
	for _, c := range changes {
		for p := path.Dir(c.Path); p != "/" && p != "."; p = path.Dir(p) {
			parents[p] = true
		}
	}
	// 挂载点和 Docker 放进去的文件，连同为它们新建的上级目录（例如镜像里本来没有
	// /sbin，--init 时 Docker 为 /sbin/docker-init 建的 /sbin）都不算改动。
	mountDirs := map[string]bool{}
	for _, m := range append(append([]string(nil), mounts...), managedPaths()...) {
		for p := path.Clean(m); p != "/" && p != "."; p = path.Dir(p) {
			mountDirs[p] = true
		}
	}
	var adds, dels []string
	for _, c := range changes {
		p := path.Clean(c.Path)
		if runtimeDir.MatchString(p) || dockerManaged[p] || mountDirs[p] {
			continue
		}
		switch c.Kind {
		case 2:
			dels = append(dels, p)
		case 0:
			if !parents[p] {
				adds = append(adds, p)
			}
		default:
			adds = append(adds, p)
		}
	}
	return topmost(adds), topmost(dels)
}

// LayerParentDirs 返回 docker diff 里因存在子项变化而被 LayerChanges 跳过、但自身被标为修改（Kind=0）
// 的目录列表（按最深路径优先排序），用于只采集并还原这些父目录自身的权限与属主元数据，而不递归打包整个目录。
func LayerParentDirs(changes []docker.Change, mounts []string) []string {
	keep, _ := LayerChanges(changes, mounts)
	kept := make(map[string]bool, len(keep))
	for _, p := range keep {
		kept[p] = true
	}
	parents := map[string]bool{}
	for _, c := range changes {
		for p := path.Dir(c.Path); p != "/" && p != "."; p = path.Dir(p) {
			parents[p] = true
		}
	}
	mountDirs := map[string]bool{}
	for _, m := range append(append([]string(nil), mounts...), managedPaths()...) {
		for p := path.Clean(m); p != "/" && p != "."; p = path.Dir(p) {
			mountDirs[p] = true
		}
	}
	seen := map[string]bool{}
	var dirs []string
	for _, c := range changes {
		p := path.Clean(c.Path)
		if c.Kind != 0 || !parents[p] || seen[p] || kept[p] || hasAncestor(p, kept) {
			continue
		}
		if runtimeDir.MatchString(p) || dockerManaged[p] || mountDirs[p] {
			continue
		}
		seen[p] = true
		dirs = append(dirs, p)
	}
	sort.Slice(dirs, func(i, j int) bool {
		di, dj := strings.Count(dirs[i], "/"), strings.Count(dirs[j], "/")
		if di != dj {
			return di > dj // 深层目录在前，避免父目录设为只读后阻塞子目录更新
		}
		return dirs[i] < dirs[j]
	})
	return dirs
}

func managedPaths() []string {
	out := make([]string, 0, len(dockerManaged))
	for p := range dockerManaged {
		out = append(out, p)
	}
	return out
}

// topmost 去掉已经被任意上级路径包含的路径（按祖先集合检查，避免 ASCII 里 '-' < '/' 导致漏判）。
func topmost(paths []string) []string {
	sort.Strings(paths)
	kept := make(map[string]bool, len(paths))
	var out []string
	for _, p := range paths {
		if kept[p] || hasAncestor(p, kept) {
			continue
		}
		kept[p] = true
		out = append(out, p)
	}
	return out
}

func hasAncestor(p string, kept map[string]bool) bool {
	for dir := path.Dir(p); dir != "/" && dir != "."; dir = path.Dir(dir) {
		if kept[dir] {
			return true
		}
	}
	return false
}

// WritableChanged 表示可写层里有没有值得迁移的改动。
func WritableChanged(changes []docker.Change, mounts []string) bool {
	keep, deleted := LayerChanges(changes, mounts)
	return len(keep)+len(deleted) > 0
}

// MountDestinations 返回容器内所有挂载点（包括不在 Mounts 里的 --tmpfs）。
// 迁出检查容器改动与迁入备份原有 Compose 容器共用此函数。
func MountDestinations(c *docker.Container) []string {
	mounts := make([]string, 0, len(c.Mounts)+len(c.HostConfig.Tmpfs))
	for _, m := range c.Mounts {
		mounts = append(mounts, m.Destination)
	}
	for dest := range c.HostConfig.Tmpfs {
		mounts = append(mounts, dest)
	}
	return mounts
}

// 面板（宝塔、1Panel）自身的容器，迁移后可能导致面板异常，默认不选。
// 1Panel 商店装的业务容器（1panel/openresty、1panel/php 或挂载 /opt/1panel/apps、www、runtime）不算面板自身。
func IsPanelContainer(c *docker.Container) bool {
	img := strings.ToLower(c.Config.Image)
	for _, k := range []string{"btpanel", "baota"} {
		if strings.Contains(img, k) {
			return true
		}
	}
	// 1Panel 自身镜像名最后一段为 1panel（如 moelin/1panel:latest、1panel/1panel:v1）。
	repo := img
	if i := strings.IndexByte(repo, '@'); i >= 0 {
		repo = repo[:i]
	}
	if i := strings.LastIndexByte(repo, ':'); i > strings.LastIndexByte(repo, '/') {
		repo = repo[:i]
	}
	if path.Base(repo) == "1panel" {
		return true
	}
	for _, m := range c.Mounts {
		src := path.Clean(m.Source)
		if Within(src, "/www/server/panel") {
			return true
		}
		if Within(src, "/opt/1panel") && !Within(src, "/opt/1panel/apps") && !Within(src, "/opt/1panel/www") && !Within(src, "/opt/1panel/runtime") {
			return true
		}
	}
	return false
}

// IsSwarmTask 表示容器是不是 Swarm 服务创建的（不支持迁移）。
func IsSwarmTask(labels map[string]string) bool {
	_, ok := labels["com.docker.swarm.service.id"]
	return ok
}
