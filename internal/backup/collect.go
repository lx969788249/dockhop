package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/compose"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/logging"
	"github.com/lx969788249/dockhop/internal/spec"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 项目目录里单个超过这个大小的文件不随项目迁移（通常是日志、备份、下载的安装包），
// 会提示用户。真正的数据应该在卷或挂载目录里，那些照常迁移。
const bigFileLimit = 100 << 20

// 停机之前停下的几种情况（ui.Failure 的 Kind）。
var (
	errUnstoppable = errors.New("要停下的容器停下之后放不回来")
	errChanged     = errors.New("容器在读取配置之后有了变化")
)

type volumeInfo struct {
	name      string
	driver    string
	anonymous bool
	raw       json.RawMessage
	opts      map[string]string
	labels    map[string]string
	bytes     int64  // -1 表示读不到大小
	imageID   string // 用哪个镜像创建读数据用的临时容器（任何本地镜像都行）
}

type bindInfo struct {
	id    string
	path  string            // 真实路径
	links []bundle.BindLink // 挂载用的路径是软链接时，记下它们（多个软链接可能指向同一个目录）
	dir   bool
	bytes int64
}

// addLinks 记下软链接（去掉重复的）。
func (b *bindInfo) addLinks(links []bundle.BindLink) {
	for _, l := range links {
		dup := false
		for _, k := range b.links {
			dup = dup || k.Link == l.Link
		}
		if !dup {
			b.links = append(b.links, l)
		}
	}
}

// link 是指向 path 本身的第一个软链接（写给只认一个软链接的老版本）。
func (b *bindInfo) link() string {
	for _, l := range b.links {
		if l.Target == b.path {
			return l.Link
		}
	}
	return ""
}

type networkInfo struct {
	name     string
	raw      json.RawMessage
	driver   string
	internal bool
	subnets  []string
	compose  bool
	project  string
}

type projectInfo struct {
	u          *unit
	excludes   []string                   // 项目目录里已经作为挂载目录迁移的路径
	outside    []string                   // 项目目录以外被引用的文件
	dirFiles   []string                   // sharedDir 时项目目录内实际打包的声明文件
	sharedDir  bool                       // 项目目录是共享/系统目录（如 /root、/opt、用户家目录），只打包 dirFiles
	skipped    []string                   // 太大没有迁移的文件
	mountDrift []string                   // 挂载配置和运行中的容器对不上的服务（停机前直接拦截，与目标端硬校验口径一致）
	drift      []string                   // 仅镜像/环境变量和运行中的容器对不上的服务（停机前询问是否按新文件启动）
	services   map[string]compose.Service // 从当前配置文件展开的服务定义（含 depends_on）
	dirBytes   int64
	outBytes   int64
	inBind     bool     // 项目目录本身在某个挂载目录里，随挂载目录迁移
	check      []string // inBind 时另外打包的配置文件，迁入前检查用（见 compose.CheckFiles）
}

type collected struct {
	sel        *selection
	inv        *inventory // 读配置时的全部容器，停机之前按它核对（见 recheck）
	volumes    []*volumeInfo
	binds      []*bindInfo
	networks   []*networkInfo
	projects   []*projectInfo
	imageBytes int64
	layerBytes map[*item]int64 // 容器里没挂载出来的改动有多大（停机期间要打包）
	shared     []*item         // 没选中、但和选中的容器共用数据并且正在运行的容器
	systemOnly []string        // 只重建挂载关系、不迁移内容的宿主机路径
	secrets    []string        // 需要在日志里隐藏的值
}

// hostRoot 是要从宿主机上打包的一份：迁移包里的一段（stream），里面是 paths 这几处（都过了 approveRoot）。
// 要从宿主机上打包什么只写在 hostRoots 这一处：打包（pack）、打包期间要一起停的容器（hostPaths）、估计的
// 大小（dataBytes）都从它来。
type hostRoot struct {
	stream     string   // 迁移包里的名字（见 bindStream、projectStream）
	label      string   // 进度里显示的
	fail       string   // 打包失败时的说明
	paths      []string // 要打包的路径（声明的写法）
	base       string   // 打包后的名字从哪里算起："/"，或者 Compose 项目目录
	excludes   []string // 不打包的：已经作为挂载目录打包的子目录（DockHop 自己的目录打包时另外排除）
	bigLimit   int64    // 大于 0 时，超过它的文件不打包（Compose 项目目录）
	bytes      int64    // 估计的大小
	verifyRoot string   // 非空时边打包边做 tar 安全与清点校验（宿主机挂载目录用）
}

func bindStream(b *bindInfo) string { return "binds/" + b.id }

// projectStream 是 Compose 项目的一部分在迁移包里的名字：dir 项目目录、check 迁入前检查用的配置文件（项目
// 目录在挂载目录里时）、outside 项目目录外的文件。
func projectStream(p *projectInfo, part string) string { return "compose/" + p.u.project + "/" + part }

func (c *collected) hostRoots() []hostRoot {
	var out []hostRoot
	for _, b := range c.binds {
		out = append(out, hostRoot{stream: bindStream(b), label: "目录 " + ui.ShortPath(b.path), fail: "打包目录 " + b.path + " 失败",
			paths: []string{b.path}, base: "/", bytes: b.bytes, verifyRoot: strings.TrimPrefix(b.path, "/")})
	}
	for _, p := range c.projects {
		name := "Compose 项目 " + p.u.project
		if !p.inBind {
			paths := []string{p.u.workingDir}
			if p.sharedDir {
				paths = p.dirFiles
			}
			if len(paths) > 0 {
				out = append(out, hostRoot{stream: projectStream(p, "dir"), label: name, fail: "打包 " + name + " 失败",
					paths: paths, base: p.u.workingDir, excludes: p.excludes, bigLimit: bigFileLimit, bytes: p.dirBytes})
			}
		}
		if len(p.check) > 0 {
			out = append(out, hostRoot{stream: projectStream(p, "check"), label: name + " 的配置文件", fail: "打包 " + name + " 的配置文件失败",
				paths: p.check, base: p.u.workingDir})
		}
		if len(p.outside) > 0 {
			out = append(out, hostRoot{stream: projectStream(p, "outside"), label: name + " 引用的文件", fail: "打包 " + name + " 引用的文件失败",
				paths: p.outside, base: "/", bytes: p.outBytes})
		}
	}
	return out
}

// hostPaths 是打包时要读的宿主机上的地方（实际位置），见 hostRoots；同时包含所有 local 绑定卷
// 的底层宿主机目录，确保通过直接 bind 挂载同一目录的容器也会被识别为共用写入者。
func (c *collected) hostPaths() []string {
	var out []string
	for _, r := range c.hostRoots() {
		for _, p := range r.paths {
			out = append(out, host.RealPath(p))
		}
	}
	for _, v := range c.volumes {
		if dev := spec.LocalBindDevice(v.driver, v.opts); dev != "" {
			out = append(out, host.RealPath(dev))
		}
	}
	return out
}

// volumeNames 是要打包的数据卷的名字。
func (c *collected) volumeNames() map[string]bool {
	m := map[string]bool{}
	for _, v := range c.volumes {
		m[v.name] = true
	}
	return m
}

func (c *collected) dataBytes() int64 {
	var n int64
	for _, v := range c.volumes {
		if v.bytes > 0 {
			n += v.bytes
		}
	}
	for _, r := range c.hostRoots() {
		n += r.bytes
	}
	for _, b := range c.layerBytes {
		n += b
	}
	return n
}

// collect 读取选中内容的全部配置和大小。只读，不改动任何东西。home 是 DockHop 自己的目录，估算大小时排除。
func collect(ctx context.Context, dc *docker.Client, tool *compose.Tool, inv *inventory, sel *selection, home string, screen *ui.Screen) (*collected, error) {
	out := &collected{sel: sel, inv: inv}
	var usage map[string]int64
	volumeUsage := func() map[string]int64 {
		if usage != nil {
			return usage
		}
		var err error
		usage, err = dc.VolumeUsage(ctx)
		if err != nil {
			screen.Detail("读取数据卷大小失败：%v", err)
			usage = map[string]int64{}
		} else if usage == nil {
			usage = map[string]int64{}
		}
		return usage
	}
	var ownExcludes []string
	if home != "" {
		ownExcludes = []string{host.RealPath(home)}
	}
	vols := map[string]*volumeInfo{}
	nets := map[string]*networkInfo{}
	var bindPaths []*bindInfo
	images := map[string]int64{}
	imgVols := map[string]map[string]struct{}{}
	for i, it := range sel.items {
		screen.Count("读取容器配置", i+1, len(sel.items), it.name())
		out.secrets = append(out.secrets, logging.EnvSecrets(it.c.Config.Env)...)
		if _, ok := images[it.c.Image]; !ok {
			images[it.c.Image], imgVols[it.c.Image] = inspectImageMeta(ctx, dc, it.c.Image)
		}
		for _, m := range it.c.Mounts {
			switch m.Type {
			case "volume":
				if err := collectVolume(ctx, dc, vols, it.c, m, volumeUsage, ownExcludes); err != nil {
					return nil, err
				}
			case "bind":
				real, system, err := approveRoot(bindRoot, m.Source, "")
				if err != nil {
					return nil, fmt.Errorf("容器 %s 挂载的目录 %s 读不到：%v", it.name(), m.Source, err)
				}
				if system {
					out.systemOnly = append(out.systemOnly, m.Source)
					continue
				}
				if st, err := os.Stat(real); err == nil && st.Mode()&fs.ModeSocket != 0 {
					out.systemOnly = append(out.systemOnly, m.Source)
					continue
				}
				b := &bindInfo{path: real}
				if real != filepath.Clean(m.Source) {
					b.links = []bundle.BindLink{{Link: filepath.Clean(m.Source), Target: real}}
				}
				bindPaths = append(bindPaths, b)
			}
		}
		for name := range it.c.NetworkSettings.Networks {
			if name == "bridge" || name == "host" || name == "none" || nets[name] != nil {
				continue
			}
			n, err := readNetwork(ctx, dc, name)
			if err != nil {
				return nil, err
			}
			nets[name] = n
		}
	}
	for _, size := range images {
		out.imageBytes += size
	}
	out.layerBytes = layerSizes(ctx, dc, sel.items, screen)
	for _, v := range vols {
		out.volumes = append(out.volumes, v)
	}
	sort.Slice(out.volumes, func(i, j int) bool { return out.volumes[i].name < out.volumes[j].name })
	for _, n := range nets {
		out.networks = append(out.networks, n)
	}
	sort.Slice(out.networks, func(i, j int) bool { return out.networks[i].name < out.networks[j].name })
	var err error
	if out.binds, err = mergeBinds(ctx, bindPaths, ownExcludes, screen); err != nil {
		return nil, err
	}
	for _, u := range sel.units {
		if u.project == "" {
			continue
		}
		p, err := collectProject(ctx, tool, u, out.binds, ownExcludes, imgVols, screen)
		if err != nil {
			return nil, err
		}
		out.projects = append(out.projects, p)
	}

	volList, err := dc.Volumes(ctx)
	if err != nil {
		return nil, &ui.Failure{Reason: "读取数据卷列表失败，没法确认有没有其他容器共用本地绑定卷目录", Err: err,
			Hint: "确认 Docker 运行正常且有权限列出数据卷后重新运行"}
	}
	shared, err := sharers(inv, sel.items, out.volumeNames(), out.hostPaths(), spec.LocalBindPaths(volList), screen)
	if err != nil {
		return nil, err
	}
	out.shared = shared
	return out, nil
}

func inspectImageMeta(ctx context.Context, dc *docker.Client, id string) (int64, map[string]struct{}) {
	img, err := dc.InspectImage(ctx, id)
	if err != nil {
		return 0, nil
	}
	vols := make(map[string]struct{}, len(img.Config.Volumes))
	for dest := range img.Config.Volumes {
		vols[filepath.Clean(dest)] = struct{}{}
	}
	return img.Size, vols
}

func collectVolume(ctx context.Context, dc *docker.Client, vols map[string]*volumeInfo, c *docker.Container, m docker.Mount, usageFn func() map[string]int64, ownExcludes []string) error {
	isAnon := spec.IsAnonymousMount(c, m)
	if existing := vols[m.Name]; existing != nil {
		if !isAnon {
			existing.anonymous = false
		}
		return nil
	}
	v, err := readVolume(ctx, dc, m.Name, c.Image, usageFn(), ownExcludes)
	if err != nil {
		return err
	}
	v.anonymous = isAnon
	vols[m.Name] = v
	return nil
}

// readVolume 读取数据卷 name 的配置，大小优先从 usage（/system/df）里取；本机 Docker 上若遇到
// local 绑定卷报 0/-1 或普通 local 卷缺失用量，回退按宿主机目录统计真实大小（测不到时记为 -1）。
// imageID 是用到它的容器的镜像，打包时用它创建读数据的临时容器。
func readVolume(ctx context.Context, dc *docker.Client, name, imageID string, usage map[string]int64, ownExcludes []string) (*volumeInfo, error) {
	raw, err := dc.InspectVolumeRaw(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("读取数据卷 %s 失败：%v", name, err)
	}
	v := &volumeInfo{name: name, anonymous: spec.IsAnonymousVolume(name), raw: raw, imageID: imageID, bytes: -1}
	var meta struct {
		Driver     string            `json:"Driver"`
		Mountpoint string            `json:"Mountpoint"`
		Options    map[string]string `json:"Options"`
		Labels     map[string]string `json:"Labels"`
	}
	_ = json.Unmarshal(raw, &meta)
	v.driver, v.opts, v.labels = meta.Driver, meta.Options, meta.Labels
	if size, ok := usage[name]; ok {
		v.bytes = size
	}
	if dc.Local() {
		v.bytes = estimateLocalVolumeSize(ctx, v, meta.Mountpoint, ownExcludes)
	}
	return v, nil
}

// estimateLocalVolumeSize 在 /system/df 漏算本地数据卷时按实际落盘目录补测体积；远端共享卷与插件卷不碰宿主机路径。
func estimateLocalVolumeSize(ctx context.Context, v *volumeInfo, mountpoint string, excludes []string) int64 {
	if dev := spec.LocalBindDevice(v.driver, v.opts); dev != "" {
		if v.bytes > 0 {
			return v.bytes
		}
		if spec.IsSystemPath(dev) || spec.IsSystemPath(host.RealPath(dev)) {
			return -1
		}
		if n := volumeDirSize(ctx, dev, excludes); n >= 0 {
			return n
		}
		return -1
	}
	if v.bytes >= 0 || (v.driver != "" && v.driver != "local") || spec.IsRemoteVolume(v.driver, v.opts) {
		return v.bytes
	}
	// 普通 local 卷的 Mountpoint 位于 Docker 数据目录（如 /var/lib/docker/volumes/.../_data），
	// 这里只避开根目录，不按宿主机挂载目录的 IsSystemPath 拦截。
	if mountpoint == "" || filepath.Clean(mountpoint) == "/" {
		return -1
	}
	return volumeDirSize(ctx, mountpoint, excludes)
}

// volumeDirSize 统计本机数据卷目录的去重/稀疏后实际大小；目录不存在或当前用户无权遍历时返回 -1
// （打包阶段仍经 Docker 接口以守护进程权限读取，不在此处拦截非 root 用户）。
func volumeDirSize(ctx context.Context, dir string, excludes []string) int64 {
	if _, err := os.Stat(dir); err != nil {
		return -1
	}
	s := &sizer{ctx: ctx, excludes: excludes, seen: map[host.FileID]bool{}}
	_ = walkRoot(dir, s.add)
	if s.permErr != nil || ctx.Err() != nil {
		return -1
	}
	return s.total
}

func unknownVolumeNames(vols []*volumeInfo) []string {
	var out []string
	for _, v := range vols {
		if v.bytes < 0 {
			out = append(out, displayVolume(v))
		}
	}
	return out
}

// readNetwork 读取网络 name 的配置：驱动、是不是 Compose 建的、子网。
func readNetwork(ctx context.Context, dc *docker.Client, name string) (*networkInfo, error) {
	raw, err := dc.InspectNetworkRaw(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("读取网络 %s 失败：%v", name, err)
	}
	n := &networkInfo{name: name, raw: raw}
	var meta struct {
		Driver   string            `json:"Driver"`
		Internal bool              `json:"Internal"`
		Labels   map[string]string `json:"Labels"`
		IPAM     struct {
			Config []struct {
				Subnet string `json:"Subnet"`
			} `json:"Config"`
		} `json:"IPAM"`
	}
	_ = json.Unmarshal(raw, &meta)
	n.driver = meta.Driver
	n.internal = meta.Internal
	_, n.compose = meta.Labels["com.docker.compose.network"]
	n.project = meta.Labels["com.docker.compose.project"]
	for _, c := range meta.IPAM.Config {
		if c.Subnet != "" {
			n.subnets = append(n.subnets, c.Subnet)
		}
	}
	return n, nil
}

// layerSizes 量一下容器里没挂载出来的改动有多大：它们要在停机期间打包，太大的提前提醒（停机会更久）。
// 只读根文件系统的容器没有改动；量不出来的不记。
func layerSizes(ctx context.Context, dc *docker.Client, items []*item, screen *ui.Screen) map[*item]int64 {
	sizes := map[*item]int64{}
	for i, it := range items {
		if it.c.HostConfig.ReadonlyRootfs {
			continue
		}
		screen.Count("统计容器里的改动", i+1, len(items), it.name())
		size, err := dc.ContainerSize(ctx, it.c.ID)
		if err != nil {
			screen.Detail("读不到容器 %s 里改动的大小：%v", it.name(), err)
			continue
		}
		sizes[it] = size
	}
	return sizes
}

// mergeBinds 去掉重复和嵌套的挂载目录：外层目录迁移了，里面的就不用再迁一次。数据只迁一份，但每个
// 软链接都要记下：容器挂载时用的可能是其中任何一个。留下的编上号、统计大小。
func mergeBinds(ctx context.Context, paths []*bindInfo, ownExcludes []string, screen *ui.Screen) ([]*bindInfo, error) {
	sort.Slice(paths, func(i, j int) bool { return len(paths[i].path) < len(paths[j].path) })
	var binds []*bindInfo
	for _, b := range paths {
		covered := false
		for _, kept := range binds {
			if b.path == kept.path || strings.HasPrefix(b.path, kept.path+"/") {
				kept.addLinks(b.links)
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		st, err := os.Stat(b.path)
		if err != nil {
			return nil, fmt.Errorf("挂载的目录 %s 读不到：%v", b.path, err)
		}
		b.dir = st.IsDir()
		b.id = fmt.Sprintf("b%03d", len(binds)+1)
		screen.Note("统计目录大小 · " + ui.ShortPath(b.path))
		b.bytes, _, err = treeSize(ctx, []string{b.path}, ownExcludes, 0)
		if err != nil {
			return nil, permFailure(err)
		}
		binds = append(binds, b)
	}
	return binds, nil
}

// collectProject 读取 Compose 项目 u 要打包的东西：项目目录（在挂载的目录 binds 里面的已经随它打包，
// 只另外打包迁入前检查用的配置文件）、项目目录外的文件，以及配置和正在运行的容器对不上的地方。
// 项目目录本身是共享/系统目录（如 /root、/opt、用户家目录）时，只打包配置声明的文件（见 collectSharedProjectFiles）。
func collectProject(ctx context.Context, tool *compose.Tool, u *unit, binds []*bindInfo, ownExcludes []string, imgVols map[string]map[string]struct{}, screen *ui.Screen) (*projectInfo, error) {
	p := &projectInfo{u: u}
	stop := func(err error) error {
		return &ui.Failure{Reason: "Compose 项目 " + u.project + " 没法迁移", Err: err,
			Hint: "把它改成普通的目录或文件（或者让它指向一个单独的地方）后重新运行，或者不迁移这个项目"}
	}
	// 挂载目录记的是真实路径，项目目录本身是软链接时也按它的真实路径比较。
	dir, _, err := approveRoot(projectRoot, u.workingDir, "")
	if err != nil {
		return nil, stop(err)
	}
	for _, b := range binds {
		if b.path == dir || strings.HasPrefix(dir, b.path+"/") {
			p.inBind = true
		} else if strings.HasPrefix(b.path, dir+"/") {
			p.excludes = append(p.excludes, b.path)
		}
	}
	cp := compose.Project{Name: u.project, WorkingDir: u.workingDir, Files: u.files, EnvFiles: u.envFiles}
	if !p.inBind {
		sizeExcludes := slices.Concat(p.excludes, ownExcludes)
		if spec.IsSystemPath(dir) || host.IsUserHome(dir) {
			if err := collectSharedProjectFiles(ctx, p, cp, dir, sizeExcludes, screen); err != nil {
				var f *ui.Failure
				if errors.As(err, &f) {
					return nil, err
				}
				return nil, stop(err)
			}
		} else {
			screen.Note("统计项目目录 · " + ui.ShortPath(u.workingDir))
			if p.dirBytes, p.skipped, err = treeSize(ctx, []string{u.workingDir}, sizeExcludes, bigFileLimit); err != nil {
				return nil, permFailure(err)
			}
		}
	}
	if p.inBind {
		for _, f := range compose.CheckFiles(cp) {
			_, system, err := approveRoot(checkRoot, f, dir)
			if err != nil {
				return nil, stop(err)
			}
			if !system {
				p.check = append(p.check, f)
			}
		}
	}
	files, unknown := compose.DeclaredFiles(cp)
	for _, r := range files {
		_, system, err := approveRoot(outsideRoot, r, dir)
		if err != nil {
			return nil, stop(err)
		}
		if system {
			continue
		}
		p.outside = append(p.outside, r)
	}
	if p.outBytes, _, err = treeSize(ctx, p.outside, nil, 0); err != nil { // 和打包时一样是一份（见 hostRoots）
		return nil, permFailure(err)
	}
	if len(unknown) > 0 {
		screen.Warn("Compose 项目 %s 的配置里有带变量的路径（%s），没法确定是哪个文件，不会一起迁移；迁入后请确认新服务器上有这些文件",
			u.project, ui.Names(unknown))
	}
	if tool != nil {
		if services, err := tool.Services(ctx, cp); err != nil {
			screen.LocalDetail("Compose 项目 %s 的配置算不出来：%v", u.project, err)
		} else if services != nil {
			p.services = services
			for _, it := range u.items {
				svc := it.c.Config.Labels[labelService]
				if md := mountDrift(services[svc].Mounts(), it.c, imgVols[it.c.Image]); md != "" {
					p.mountDrift = append(p.mountDrift, svc+"（"+md+"）")
				}
				if why := configDriftReason(services[svc], it.c); why != "" {
					p.drift = append(p.drift, svc+"（"+why+"）")
				}
			}
		}
	}
	return p, nil
}

// collectSharedProjectFiles 处理项目目录本身是共享/系统目录（如 /root、/opt、用户家目录）的 Compose 项目：
// 只打包配置里声明的文件和子目录，避免把 .ssh、缓存或其他项目的文件打包并覆盖到新服务器。
func collectSharedProjectFiles(ctx context.Context, p *projectInfo, cp compose.Project, dir string, excludes []string, screen *ui.Screen) error {
	p.sharedDir = true
	files, skippedSelf := compose.ProjectFiles(cp)
	for _, f := range files {
		real, system, err := approveRoot(checkRoot, f, dir)
		if err != nil {
			return err
		}
		if system || slices.ContainsFunc(p.excludes, func(ex string) bool { return spec.Within(real, ex) }) {
			continue
		}
		p.dirFiles = append(p.dirFiles, f)
	}
	screen.Note("统计项目文件 · " + ui.ShortPath(p.u.workingDir))
	var err error
	if p.dirBytes, p.skipped, err = treeSize(ctx, p.dirFiles, excludes, bigFileLimit); err != nil {
		return permFailure(err)
	}
	extra := ""
	if skippedSelf {
		extra = "（build: . 不打包整个目录，已构建好的镜像会直接迁过去）"
	}
	screen.Warn("Compose 项目 %s 的目录是 %s，只打包配置里用到的文件，不打包这个目录里的其他文件%s", p.u.project, p.u.workingDir, extra)
	return nil
}

// sharers 找出打包时要和选中的容器 sel 一起临时停止的容器，菜单里不能选的容器（docker compose run
// 的临时容器等）也算：没选中、正在运行、打包期间还可能改动要打包的数据的（见 spec.WritesData），否则打包时它还在写，
// 数据前后对不上；借用要停止的容器的网络、进程空间的（如 VPN 的 sidecar），被借用的容器一停它们就断了，
// 重启后也不会自己接回去，所以一起临时停止、再一起恢复。Swarm 服务的容器一停就会被重新创建，停不住，
// 遇到时停下。
func sharers(inv *inventory, sel []*item, vols map[string]bool, paths []string, volPaths map[string]string, screen *ui.Screen) ([]*item, error) {
	stopping := map[*item]bool{}
	for _, it := range sel {
		stopping[it] = true
	}
	var out []*item
	share := func(it *item) error {
		if spec.StopRiskOf(it.c) == spec.StopReplaced {
			svc := it.c.Config.Labels[labelSwarmService]
			return &ui.Failure{Kind: errUnstoppable,
				Reason: fmt.Sprintf("容器 %s 属于 Swarm 服务 %s，和选中的容器共用数据，但它一停就会被 Swarm 重新启动，打包的数据没法保证一致，已取消（什么都没有改动）", it.name(), svc),
				Hint:   "先执行 docker service scale " + svc + "=0，迁出后再改回原来的个数"}
		}
		out = append(out, it)
		stopping[it] = true
		return nil
	}
	for _, it := range inv.all {
		if stopping[it] || !it.c.State.Running || !spec.WritesData(it.c, vols, paths, volPaths) {
			continue
		}
		if err := share(it); err != nil {
			return nil, err
		}
	}
	for changed := true; changed; {
		changed = false
		for _, it := range inv.all {
			if stopping[it] || !it.c.State.Running {
				continue
			}
			for _, ref := range spec.Dependencies(it.c) {
				if dep := inv.lookup(ref); dep != nil && stopping[dep] {
					if err := share(it); err != nil {
						return nil, err
					}
					changed = true
					break
				}
			}
		}
	}
	return out, nil
}

// recheck 在停机之前再看一次和这次迁出有关的容器：选中的、要一起停的，以及按现在的样子会要一起停的。
// 从读容器到停机，中间可能隔了好一会儿（选菜单、回答问题），这期间有容器启动、停下、暂停、改名、被重建，
// 或者新建了共用数据的容器，再按读的时候的样子停机打包就不对了：新启动的共用数据的容器没停下，打包时
// 它还在写；已经停下的容器打包完会被启动起来；被重建的容器打包的是旧的配置。有变化就停下，什么都不动，
// 重新运行会按现在的样子重新读。
func (r *run) recheck(ctx context.Context, col *collected) error {
	s := r.Screen
	list, err := r.Docker.Containers(ctx, true)
	if err != nil {
		return &ui.Failure{Reason: "读取容器列表失败，为了安全没有停止任何容器", Err: err}
	}
	selected := make(map[string]*item, len(col.sel.items))
	for _, it := range col.sel.items {
		selected[it.c.ID] = it
	}
	var mutated []string
	// 未选中的已知容器照旧用读的时候的配置，名字和状态按现在的；新出现的以及选中的容器都重新读取，
	// 捕获等待确认期间 docker update（内存/重启策略）或 docker network connect/disconnect 等同 ID 在线修改。
	now := &inventory{byName: map[string]*item{}, byID: map[string]*item{}}
	for _, sum := range list {
		it := col.inv.byID[sum.ID]
		if it == nil || selected[sum.ID] != nil {
			c, raw, err := r.Docker.InspectContainer(ctx, sum.ID)
			if docker.IsNotFound(err) {
				continue // 刚好被删掉了
			}
			if err != nil {
				return &ui.Failure{Reason: "读取容器 " + sum.Name() + " 失败，为了安全没有停止任何容器", Err: err}
			}
			if prev := selected[sum.ID]; prev != nil && mutableRuntimeSig(prev.c) != mutableRuntimeSig(c) {
				mutated = append(mutated, sum.Name())
			}
			it = &item{c: c, raw: raw}
		}
		c := *it.c
		c.Name = "/" + sum.Name()
		c.State.Status = sum.State
		c.State.Running = sum.State == "running" || sum.State == "restarting" || sum.State == "paused"
		c.State.Paused = sum.State == "paused"
		cur := &item{c: &c, raw: it.raw}
		now.all = append(now.all, cur)
		now.byName[cur.name()] = cur
		now.byID[c.ID] = cur
	}
	var sel []*item
	for _, it := range col.sel.items {
		if cur := now.byID[it.c.ID]; cur != nil {
			sel = append(sel, cur)
		}
	}
	volList, err := r.Docker.Volumes(ctx)
	if err != nil {
		return &ui.Failure{Reason: "读取数据卷列表失败，没法确认有没有其他容器共用本地绑定卷目录，为了安全没有停止任何容器", Err: err,
			Hint: "确认 Docker 运行正常且有权限列出数据卷后重新运行"}
	}
	shared, err := sharers(now, sel, col.volumeNames(), col.hostPaths(), spec.LocalBindPaths(volList), s)
	if err != nil {
		return err
	}
	before := scene(append(slices.Clone(col.sel.items), col.shared...))
	after := scene(append(sel, shared...))
	changed := append([]string(nil), mutated...)
	for _, e := range append(slices.Clone(before), after...) {
		if slices.Contains(before, e) != slices.Contains(after, e) {
			changed = append(changed, strings.Fields(e)[0])
		}
	}
	if len(changed) > 0 {
		slices.Sort(changed)
		return &ui.Failure{Kind: errChanged,
			Reason: "容器 " + strings.Join(slices.Compact(changed), "、") + " 在读取配置之后有了变化（启动、停下、暂停、改名、修改运行参数/网络或者被重建了），为了安全没有停止任何容器",
			Hint:   "重新运行迁出，会按现在的样子重新读取"}
	}
	return nil
}

// mutableRuntimeSig 提取同容器 ID 可被 docker update 或 docker network connect/disconnect 在线修改的重建相关字段，
// 供停机前 recheck 发现等待确认期间的参数漂移。
func mutableRuntimeSig(c *docker.Container) string {
	var pids int64
	if c.HostConfig.PidsLimit != nil {
		pids = *c.HostConfig.PidsLimit
	}
	var nets []string
	for name, ep := range c.NetworkSettings.Networks {
		ip4, ip6 := "", ""
		if ep.IPAMConfig != nil {
			ip4, ip6 = ep.IPAMConfig.IPv4Address, ep.IPAMConfig.IPv6Address
		}
		aliases := slices.Clone(ep.Aliases)
		sort.Strings(aliases)
		nets = append(nets, fmt.Sprintf("%s=%s/%s/%s", name, ip4, ip6, strings.Join(aliases, ",")))
	}
	sort.Strings(nets)
	return fmt.Sprintf("mem=%d/%d;cpu=%d/%d;pids=%d;rp=%s/%d;nets=%s",
		c.HostConfig.Memory, c.HostConfig.MemorySwap, c.HostConfig.NanoCpus, c.HostConfig.CpuShares,
		pids, c.HostConfig.RestartPolicy.Name, c.HostConfig.RestartPolicy.MaximumRetryCount, strings.Join(nets, ";"))
}

// scene 是这些容器的名字、ID 和状态（运行、重启中、暂停、停止），与 stoppedState 保持同一区分。
func scene(items []*item) []string {
	var out []string
	for _, it := range items {
		state := "stopped"
		switch {
		case it.c.State.Paused:
			state = "paused"
		case it.c.State.Status == "restarting":
			state = "restarting"
		case it.c.State.Running:
			state = "running"
		}
		out = append(out, it.name()+" "+it.c.ID+" "+state)
	}
	slices.Sort(out)
	return out
}

// rootPolicy 是一种要从宿主机上打包的路径过检查的规则（见 approveRoot）。
type rootPolicy struct {
	what       string // 给人看的叫法
	mustExist  bool   // 读不到就停下
	skipSystem bool   // 它本身或者它指向的地方是系统路径时不打包（新服务器上自己有）
	guardLink  bool   // 经过软链接时不能指向系统路径、它自己的上级目录或者项目目录的上级目录：会把整个系统目录、或者别的项目一起打进去
}

// 要从宿主机上打包的每一处都过 approveRoot，各种路径的规则都写在这里。不经过软链接、配置里直接写的照原样
// 打包：项目目录哪怕是系统路径（例如 compose.yml 直接放在 /root 下），项目目录外的文件哪怕是项目的上级
// 目录（例如 build: ..，构建上下文是仓库根目录）。
var (
	bindRoot    = rootPolicy{what: "挂载的目录", mustExist: true, skipSystem: true}
	projectRoot = rootPolicy{what: "项目目录", guardLink: true}
	outsideRoot = rootPolicy{what: "项目目录外的文件", skipSystem: true, guardLink: true}
	checkRoot   = rootPolicy{what: "迁入前检查用的配置文件", skipSystem: true, guardLink: true}
)

// approveRoot 按 pol 检查一处要从宿主机上打包的路径，返回它的实际位置（解析掉软链接，打包的是它指向的
// 内容，见 walkRoot）。project 是它所属的 Compose 项目目录的实际位置，不属于项目时为空。system 表示它是
// 系统路径、不打包；返回错误表示不能迁移，要停下。
func approveRoot(pol rootPolicy, path, project string) (real string, system bool, err error) {
	if pol.skipSystem && spec.IsSystemPath(path) {
		return "", true, nil
	}
	real = host.RealPath(path)
	if pol.mustExist {
		if real, err = filepath.EvalSymlinks(path); err != nil {
			return "", false, err
		}
	}
	if pol.skipSystem && spec.IsSystemPath(real) {
		return real, true, nil
	}
	if pol.guardLink && real != filepath.Clean(path) {
		around := func(p string) bool {
			return p != "" && (p == real || strings.HasPrefix(p, real+string(filepath.Separator)))
		}
		if spec.IsSystemPath(real) || around(host.RealPath(filepath.Dir(path))) || around(project) {
			return "", false, fmt.Errorf("%s %s 经过软链接指向 %s（系统目录，或者它自己、项目目录的上级目录），打包会把整个目录一起打进去", pol.what, path, real)
		}
	}
	return real, false, nil
}

// permFailure 是停机前的统计阶段发现权限不足时的错误：不停止容器，直接提示用 root 重试。
func permFailure(err error) error {
	return &ui.Failure{Reason: "当前用户没有权限读取要迁移的文件（还没有停止任何容器）", Err: err, Hint: "请用 root（sudo）重新运行迁出"}
}

// treeSize 统计打包成一份的这几处（目录或文件）迁过去要占的磁盘，和打包时一样：root 本身是软链接时统计
// 它指向的内容（见 walkRoot）；同一个文件的几个名字（硬链接）只算一次；有空洞的文件只算有数据的部分（见
// host.DataSize），不然迁入前检查会以为磁盘不够。excludes 里的路径不统计（按原来的写法或者真实路径）；
// bigLimit 大于 0 时，超过它的文件不统计并返回它们的路径。遇到没有权限读取的目录或文件时立即返回错误，
// 避免在停机打包阶段才失败。
func treeSize(ctx context.Context, roots []string, excludes []string, bigLimit int64) (int64, []string, error) {
	s := &sizer{ctx: ctx, excludes: excludes, bigLimit: bigLimit, checkRead: os.Geteuid() != 0, seen: map[host.FileID]bool{}}
	for _, root := range roots {
		_ = walkRoot(root, s.add)
		if s.permErr != nil {
			return 0, nil, s.permErr
		}
	}
	return s.total, s.skipped, nil
}

// sizer 是 treeSize 统计到哪里了。
type sizer struct {
	ctx       context.Context
	excludes  []string
	bigLimit  int64
	checkRead bool
	seen      map[host.FileID]bool // 已经算过的有几个名字的文件
	total     int64
	skipped   []string
	permErr   error
}

func (s *sizer) add(p, real string, d fs.DirEntry, err error) error {
	if s.ctx.Err() != nil {
		return filepath.SkipAll // 按了 Ctrl+C：不用统计完，调用的地方接着会发现
	}
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			s.permErr = fmt.Errorf("无法读取 %s：%w", p, err)
			return filepath.SkipAll
		}
		return nil
	}
	for _, e := range s.excludes {
		if p == e || real == e {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
	}
	if !d.Type().IsRegular() {
		return nil
	}
	info, err := d.Info()
	if err != nil {
		return nil
	}
	if s.bigLimit > 0 && info.Size() > s.bigLimit {
		s.skipped = append(s.skipped, p)
		return nil
	}
	if s.checkRead {
		f, err := os.Open(real)
		if err != nil {
			if errors.Is(err, fs.ErrPermission) {
				s.permErr = fmt.Errorf("无法读取 %s：%w", p, err)
				return filepath.SkipAll
			}
			return nil
		}
		f.Close()
	}
	if id, ok := host.HardLinked(info); ok {
		if s.seen[id] {
			return nil
		}
		s.seen[id] = true
	}
	s.total += host.DataSize(real, info)
	return nil
}

// driftReason 核对按现在的文件算出来的服务配置和正在运行的容器：镜像、挂载卷/目录或
// 环境变量和容器里的不一样时，说明启动后改过文件，或者启动时用了 shell 里临时设置的变量。
// 返回不一样的地方；一致时返回空。
func driftReason(svc compose.Service, c *docker.Container) string {
	return driftReasonWithImage(svc, c, nil)
}

func driftReasonWithImage(svc compose.Service, c *docker.Container, imgVols map[string]struct{}) string {
	if md := mountDrift(svc.Mounts(), c, imgVols); md != "" {
		return md
	}
	return configDriftReason(svc, c)
}

// configDriftReason 只检查镜像与环境变量漂移（目标端允许按新配置文件启动）；
// 挂载漂移由 mountDrift 单独判定并在源端直接拦截，确保源端给用户的选择与目标端规则一致。
func configDriftReason(svc compose.Service, c *docker.Container) string {
	if svc.Image != "" && svc.Image != c.Config.Image {
		return "镜像 " + c.Config.Image + " → " + svc.Image
	}
	env := map[string]string{}
	for _, e := range c.Config.Env {
		k, v, _ := strings.Cut(e, "=")
		env[k] = v
	}
	var diff []string
	for k, v := range svc.Environment {
		if v == nil {
			continue // 只写了变量名，值来自启动时的环境，无法核对
		}
		if cur, ok := env[k]; !ok || cur != *v {
			diff = append(diff, k)
		}
	}
	if len(diff) == 0 {
		return ""
	}
	sort.Strings(diff)
	return "环境变量 " + strings.Join(diff, "、")
}

// mountDrift 复用 spec.CompareMounts 双向核对 Compose 配置声明与运行中容器的实际卷/目录挂载。
func mountDrift(declared []compose.VolumeMount, c *docker.Container, imgVols map[string]struct{}) string {
	mismatches := spec.CompareMounts(
		spec.ContainerMounts(c),
		spec.ComposeMounts(declared, "", ""),
		spec.MountCompareOpts{
			IgnoreMissingAnon: true,
			ImageVolumes:      imgVols,
			SkipRemoved:       len(c.HostConfig.VolumesFrom) > 0,
		},
	)
	if len(mismatches) == 0 {
		return ""
	}
	diffs := make([]string, len(mismatches))
	for i, mm := range mismatches {
		diffs[i] = mm.Target + "（" + mm.Detail + "）"
	}
	return "挂载 " + strings.Join(diffs, "、")
}
