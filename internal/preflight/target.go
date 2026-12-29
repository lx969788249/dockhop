package preflight

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/spec"
)

// Target 是新服务器的情况。
type Target struct {
	Arch          string
	DockerVersion string
	DockerRoot    string
	Runtimes      map[string]bool
	VolumePlugins map[string]bool
	MemTotal      int64
	HasCompose    bool
	Compose       string // 新服务器上 Compose 的版本
	Local         bool
	NonRoot       bool
	Containers    map[string]TargetContainer
	Volumes       map[string]*docker.Volume
	Networks      map[string]TargetNetwork
	DockerPorts   []DockerPort // 已有容器对外开放的端口
	Listeners     []host.Listener
	ListenersOK   bool
	HostIPs       map[string]bool // 本机的地址；为 nil 时不检查
	Exists        func(path string) bool
	HasContent    func(path string) bool                // path 上已经有东西：文件、软链接，或者不是空的目录
	Link          func(path string) string              // path 本身是软链接时是它指向的地方，否则为空
	MountsUnder   func(path string) ([]string, error)   // 挂在 path 里面的挂载点（见 host.MountsUnder）
	RemoteMount   func(path string) (fstype, mp string) // path 落在网络/共享文件系统挂载点下时返回类型和挂载点
	Disk          func(path string) (host.Disk, error)
	Writable      func(path string) error // 检查当前进程能否写入 path（或最近的已存在父目录）
	VolumeBytes   func(name string) int64 // 已有的数据卷占了多少空间，不知道时为 -1
	PathBytes     func(path string) int64 // 已有宿主机目录（如本地绑定卷底层目录）占了多少空间，不知道时为 -1
	Pullable      func(ref string) bool
}

// DockerPort 是新服务器上已有容器对外开放的一个端口，连同绑定的地址。
type DockerPort struct {
	Proto, IP, Port, Container string
}

// TargetContainer 是新服务器上已有的一个容器。
type TargetContainer struct {
	ID      string
	Project string
	State   string
	Volumes []string // 用到的数据卷
	Binds   []string // 挂载的目录
}

// TargetNetwork 是新服务器上已有的一个网络。
type TargetNetwork struct {
	ID       string
	Driver   string
	Internal bool
	Subnets  []string
	IPs      map[string]string // IP → 容器名
}

// hasContent 表示 path 上已经有东西：文件、软链接，或者不是空的目录。读不了的目录算有东西。
func hasContent(path string) bool {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	if !st.IsDir() {
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	names, _ := f.Readdirnames(1)
	return len(names) > 0
}

// volumeBytes 返回查已有数据卷大小的函数。大小优先由 Docker 统计（docker system df），
// 仅首次用到时查一次；本机 Docker 上遇到 local 绑定卷返回 0/-1 时回退按宿主机目录统计真实大小。
func volumeBytes(ctx context.Context, dc *docker.Client, t *Target) func(string) int64 {
	var sizes map[string]int64
	return func(name string) int64 {
		if sizes == nil {
			var err error
			if sizes, err = dc.VolumeUsage(ctx); err != nil {
				sizes = map[string]int64{}
			}
		}
		if n, ok := sizes[name]; ok && n > 0 {
			return n
		}
		if dc.Local() {
			if v := t.Volumes[name]; v != nil {
				if dev := spec.LocalBindDevice(v.Driver, v.Options); dev != "" {
					return localDirBytes(ctx, dev)
				}
			}
		}
		if n, ok := sizes[name]; ok {
			return n
		}
		return -1
	}
}

func localDirBytes(ctx context.Context, path string) int64 {
	if path == "" || spec.IsSystemPath(path) || spec.IsSystemPath(host.RealPath(path)) {
		return -1
	}
	var total int64
	err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil && info.Mode().IsRegular() {
			total += host.DataSize(p, info)
		}
		return nil
	})
	if err != nil {
		return -1
	}
	return total
}

// Collect 读出新服务器的情况。读不到的部分留空，相应的检查就跳过。
func Collect(ctx context.Context, dc *docker.Client, compose string) (*Target, error) {
	info, err := dc.Info(ctx)
	if err != nil {
		return nil, err
	}
	t := &Target{
		Arch: info.Architecture, DockerVersion: info.ServerVersion, DockerRoot: info.DockerRootDir,
		MemTotal: info.MemTotal, HasCompose: compose != "", Compose: compose, Local: dc.Local(), NonRoot: os.Geteuid() != 0,
		Runtimes: map[string]bool{}, VolumePlugins: map[string]bool{},
		Containers: map[string]TargetContainer{},
		Volumes:    map[string]*docker.Volume{}, Networks: map[string]TargetNetwork{},
		Exists:      func(p string) bool { _, err := os.Stat(p); return err == nil },
		HasContent:  hasContent,
		Link:        func(p string) string { dest, _ := os.Readlink(p); return dest },
		MountsUnder: host.MountsUnder,
		Disk:        host.DiskOf,
		Writable:    host.CheckWritable,
	}
	t.VolumeBytes = volumeBytes(ctx, dc, t)
	if dc.Local() {
		t.PathBytes = func(p string) int64 { return localDirBytes(ctx, p) }
	}
	if t.DockerRoot == "" {
		t.DockerRoot = "/var/lib/docker"
	}
	for name := range info.Runtimes {
		t.Runtimes[name] = true
	}
	for _, p := range info.Plugins.Volume {
		t.VolumePlugins[p] = true
	}
	if err := t.readContainers(ctx, dc); err != nil {
		return nil, err
	}
	t.readVolumes(ctx, dc)
	t.readNetworks(ctx, dc)
	if ls, err := host.Listeners(); err == nil {
		t.Listeners, t.ListenersOK = ls, true
	}
	if dc.Local() {
		t.HostIPs = hostIPs()
	}
	t.Pullable = func(ref string) bool {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		return dc.DistributionInspect(c, ref) == nil
	}
	if !t.Local {
		t.RemoteMount = nil
	} else {
		t.RemoteMount = func(path string) (string, string) {
			fsType, mp, _ := host.RemoteMountOf(path)
			return fsType, mp
		}
	}
	return t, nil
}

// readContainers 读已有的容器：所在的 Compose 项目、状态、用到的数据卷和目录、对外开放的端口。
func (t *Target) readContainers(ctx context.Context, dc *docker.Client) error {
	list, err := dc.Containers(ctx, true)
	if err != nil {
		return err
	}
	for _, c := range list {
		tc := TargetContainer{ID: c.ID, Project: c.Labels["com.docker.compose.project"], State: c.State}
		for _, m := range c.Mounts {
			switch m.Type {
			case "volume":
				tc.Volumes = append(tc.Volumes, m.Name)
			case "bind":
				tc.Binds = append(tc.Binds, m.Source)
			}
		}
		t.Containers[c.Name()] = tc
		for _, p := range c.Ports {
			if p.PublicPort > 0 {
				t.DockerPorts = append(t.DockerPorts, DockerPort{Proto: p.Type, IP: p.IP, Port: strconv.Itoa(p.PublicPort), Container: c.Name()})
			}
		}
	}
	return nil
}

// readVolumes 读已有的数据卷；读不到的跳过。
func (t *Target) readVolumes(ctx context.Context, dc *docker.Client) {
	vols, err := dc.Volumes(ctx)
	if err != nil {
		return
	}
	for _, v := range vols {
		if full, err := dc.InspectVolume(ctx, v.Name); err == nil {
			t.Volumes[v.Name] = full
		}
	}
}

// readNetworks 读已有的网络：网段，和每个容器在里面的 IP；读不到的跳过。
func (t *Target) readNetworks(ctx context.Context, dc *docker.Client) {
	nets, err := dc.Networks(ctx)
	if err != nil {
		return
	}
	for _, n := range nets {
		full, err := dc.InspectNetwork(ctx, n.ID)
		if err != nil {
			continue
		}
		tn := TargetNetwork{ID: full.ID, Driver: full.Driver, Internal: full.Internal, IPs: map[string]string{}}
		for _, c := range full.IPAM.Config {
			if c.Subnet != "" {
				tn.Subnets = append(tn.Subnets, c.Subnet)
			}
		}
		for _, c := range full.Containers {
			if ip, _, _ := strings.Cut(c.IPv4Address, "/"); ip != "" {
				tn.IPs[ip] = c.Name
			}
		}
		t.Networks[full.Name] = tn
	}
}

// hostIPs 是本机的地址；读不到时为 nil，不检查。
func hostIPs() map[string]bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	ips := map[string]bool{}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			ips[ipn.IP.String()] = true
		}
	}
	return ips
}
