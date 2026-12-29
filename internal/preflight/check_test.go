package preflight

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/ui"
)

func testPlan() *bundle.Plan {
	return &bundle.Plan{
		Source: bundle.Source{Arch: "x86_64", Docker: "29.2.1"},
		Sizes:  bundle.PlanSizes{Bundle: 100 << 20, Images: 200 << 20, Volumes: 50 << 20},
		Containers: []bundle.PlanContainer{
			{Name: "web", State: "running", Image: "nginx", Ports: []bundle.PlanPort{{HostPort: "80", ContainerPort: "80", Proto: "tcp"}},
				Networks: []bundle.PlanNetAddr{{Name: "appnet", IP: "172.20.0.10"}}, Volumes: []string{"data"}},
			{Name: "old", State: "exited", Image: "busybox", Ports: []bundle.PlanPort{{HostPort: "22", ContainerPort: "22", Proto: "tcp"}}},
			{Name: "site-app-1", Project: "site", State: "running", Image: "app", Ports: []bundle.PlanPort{{HostPort: "3000", ContainerPort: "3000", Proto: "tcp"}}},
		},
		Projects: []bundle.PlanProject{{Name: "site", Services: []string{"app"}}},
		Volumes:  []bundle.PlanVolume{{Name: "data", Driver: "local", Bytes: 50 << 20}},
		Networks: []bundle.PlanNetwork{{Name: "appnet", Driver: "bridge", Subnets: []string{"172.20.0.0/16"}}},
	}
}

func testTarget() *Target {
	return &Target{
		Arch: "x86_64", DockerVersion: "29.2.1", DockerRoot: "/var/lib/docker", HasCompose: true, Local: true,
		Runtimes: map[string]bool{"runc": true}, Containers: map[string]TargetContainer{},
		Volumes: map[string]*docker.Volume{}, Networks: map[string]TargetNetwork{},
		ListenersOK: true, Exists: func(string) bool { return true }, HasContent: func(string) bool { return false },
		Disk:        func(string) (host.Disk, error) { return host.Disk{Path: "/", Free: 100 << 30, Dev: 1}, nil },
		MountsUnder: func(string) ([]string, error) { return nil, nil },
		Link:        func(string) string { return "" },
	}
}

func kinds(r *Result, level Level) []string {
	var out []string
	for _, i := range r.Issues {
		if i.Level == level {
			out = append(out, i.Kind)
		}
	}
	return out
}

func find(r *Result, kind string) *Issue {
	for i := range r.Issues {
		if r.Issues[i].Kind == kind {
			return &r.Issues[i]
		}
	}
	return nil
}

func TestEvaluateClean(t *testing.T) {
	r := Evaluate(testPlan(), testTarget(), &Decisions{}, Options{})
	if len(r.Issues) != 0 || r.Containers != 3 {
		t.Fatalf("没有问题时不应报告：%+v", r.Issues)
	}
	// 同一块盘上：下载包(100) + 解包(镜像200+卷50) + 加载镜像(200) + 写入数据卷同时保留分段(50) = 600MB。
	if r.NeedBytes != (100+200+50)<<20+200<<20+50<<20 {
		t.Errorf("同一块磁盘时需要的空间：%d", r.NeedBytes)
	}
}

// Compose 项目的文件和容器里的改动也会解开、写入，要算进需要的磁盘空间。
func TestDiskCountsProjectsAndChanges(t *testing.T) {
	p := testPlan()
	p.Sizes.Projects, p.Sizes.Changes = 30<<20, 40<<20
	r := Evaluate(p, testTarget(), &Decisions{}, Options{})
	// 单盘峰值在写入容器改动时：包(100)+解包镜像(200)+加载镜像(200)+卷写入后留1份(50)+项目包与目标(30+30)+改动包与容器层(40+40)=690MB。
	if r.NeedBytes != (100+200+50+30+40)<<20+(200+30+40)<<20 {
		t.Errorf("需要的空间：%d", r.NeedBytes)
	}
}

// 格式版本 2 的镜像单独加密传输、直接流式加载进 Docker，不会解开到解压目录里：
// 同一块盘上只需算 1 份下载文件 + 1 份加载进 Docker 的镜像，不能把 Images 在 extracted 里再算一遍。
func TestDiskV2ImagesNotDoubleCounted(t *testing.T) {
	p := testPlan()
	p.Sizes.ImageFiles = 120 << 20
	p.Images = []bundle.ImageFile{{File: "image-1", Bytes: 120 << 20, Size: 200 << 20}}
	r := Evaluate(p, testTarget(), &Decisions{}, Options{})
	want := (100 + 120 + 50 + 200) << 20
	if r.NeedBytes != int64(want) {
		t.Errorf("v2 同一块磁盘需要的空间：%d，应为 %d（不应在 extracted 里多算一份 Images）", r.NeedBytes, want)
	}
	// 分盘时，下载盘同样不含解开后的 Images。
	tg := testTarget()
	tg.Disk = func(path string) (host.Disk, error) {
		if path == "/var/lib/docker" {
			return host.Disk{Path: path, Free: 500 << 20, Dev: 2}, nil
		}
		return host.Disk{Path: path, Free: 300 << 20, Dev: 1}, nil // 够 (100+120+50)=270MB，但不够 470MB
	}
	r2 := Evaluate(p, tg, &Decisions{}, Options{BaseDir: "/tmp"})
	if find(r2, "disk_base") != nil {
		t.Errorf("v2 分盘时下载盘有 300MB 足够 270MB，不应误报空间不够：%+v", r2.Issues)
	}
}

func TestEvaluatePorts(t *testing.T) {
	tg := testTarget()
	tg.Listeners = []host.Listener{{Proto: "tcp", Addr: "0.0.0.0", Port: 80}, {Proto: "tcp", Addr: "0.0.0.0", Port: 81}, {Proto: "tcp", Addr: "::", Port: 22}}
	tg.DockerPorts = append(tg.DockerPorts, DockerPort{Proto: "tcp", Port: "3000", Container: "other"})
	r := Evaluate(testPlan(), tg, &Decisions{}, Options{})
	var ports []*Issue
	for i := range r.Issues {
		if r.Issues[i].Kind == "port" {
			ports = append(ports, &r.Issues[i])
		}
	}
	if len(ports) != 2 {
		t.Fatalf("应发现 web 的 80 和 site 的 3000 被占用（old 本来就停着，不检查 22）：%+v", r.Issues)
	}
	if ports[0].Container != "web" || ports[0].Suggest != "82" || !strings.Contains(ports[0].Title, "其他程序") {
		t.Errorf("web 的端口问题：%+v", ports[0])
	}
	if ports[1].Project != "site" || !strings.Contains(ports[1].Title, "容器 other") {
		t.Errorf("site 的端口问题：%+v", ports[1])
	}
	// 选择换端口之后不再报告；占用端口的是将被替换的同名容器时也不算冲突。
	d := &Decisions{Ports: []PortChange{{PortRef: *ports[0].Port, NewPort: "8080"}}}
	tg.DockerPorts = []DockerPort{{Proto: "tcp", Port: "3000", Container: "site-app-1"}}
	tg.Containers["site-app-1"] = TargetContainer{Project: "site"}
	r = Evaluate(testPlan(), tg, d, Options{Existing: "replace"})
	if find(r, "port") != nil {
		t.Errorf("不应再有端口问题：%+v", r.Issues)
	}
	// 迁移包里两个容器要同一个端口。
	p := testPlan()
	p.Containers[1].State = "running"
	p.Containers[1].Ports[0].HostPort = "80"
	r = Evaluate(p, testTarget(), &Decisions{}, Options{})
	if i := find(r, "port"); i == nil || !strings.Contains(i.Title, "同时被迁移包里的 web") {
		t.Errorf("应发现迁移包内部的端口冲突：%+v", r.Issues)
	}
	// 同一容器的双栈端口映射（Docker -p 80:80 自动生成的 0.0.0.0:80 + [::]:80）不应误报自己和自己冲突；
	// 但两个不同容器各自绑 0.0.0.0:80 和 [::]:80 仍应报冲突。
	pDual := testPlan()
	pDual.Containers[0].Ports = []bundle.PlanPort{
		{HostIP: "0.0.0.0", HostPort: "80", ContainerPort: "80", Proto: "tcp"},
		{HostIP: "::", HostPort: "80", ContainerPort: "80", Proto: "tcp"},
	}
	rDual := Evaluate(pDual, testTarget(), &Decisions{}, Options{})
	if i := find(rDual, "port"); i != nil {
		t.Errorf("同一容器的双栈 0.0.0.0 + :: 端口映射不应误报自冲突：%+v", i)
	}
	pCross := testPlan()
	pCross.Containers[0].Ports = []bundle.PlanPort{{HostIP: "0.0.0.0", HostPort: "80", ContainerPort: "80", Proto: "tcp"}}
	pCross.Containers[1].State = "running"
	pCross.Containers[1].Ports = []bundle.PlanPort{{HostIP: "::", HostPort: "80", ContainerPort: "80", Proto: "tcp"}}
	if i := find(Evaluate(pCross, testTarget(), &Decisions{}, Options{}), "port"); i == nil {
		t.Error("两个不同容器分别绑 0.0.0.0:80 和 [::]:80 应报端口冲突")
	}
}

// 属于未迁移的 Compose 项目的网络（Compose: true 但 Project 不在迁入列表里）在迁入时会由 DockHop
// 自己创建，所以预检阶段也要检查它的网段冲突。
func TestEvaluateComposeNetworkWhenOwnerNotMigrated(t *testing.T) {
	p := testPlan()
	p.Networks = []bundle.PlanNetwork{{Name: "appnet", Driver: "bridge", Subnets: []string{"172.20.0.0/16"}, Compose: true, Project: "other-proj"}}
	tg := testTarget()
	tg.Networks["existing"] = TargetNetwork{Driver: "bridge", Subnets: []string{"172.20.0.0/16"}}
	r := Evaluate(p, tg, &Decisions{}, Options{})
	if i := find(r, "subnet_conflict"); i == nil {
		t.Fatalf("所属 Compose 项目未迁移时，应检查该网络的网段冲突：%+v", r.Issues)
	}
}

// 非 root 用户迁入宿主机目录或项目文件时：没有写入权限应在预检阶段就停下（不下载、不动手）；
// 有写入权限但非 root 时也要提醒无法保留原文件属主（UID/GID）。
func TestEvaluatePermissions(t *testing.T) {
	p := testPlan()
	p.Containers[0].Binds = []string{"/opt/app/data"}
	p.Binds = []bundle.PlanBind{{Path: "/opt/app/data", Bytes: 1024}}
	p.Projects = []bundle.PlanProject{{Name: "site", Services: []string{"app"}, WorkingDir: "/opt/site"}}

	tg := testTarget()
	tg.NonRoot = true
	tg.Writable = func(path string) error {
		if strings.HasPrefix(path, "/opt") {
			return os.ErrPermission
		}
		return nil
	}
	r := Evaluate(p, tg, &Decisions{}, Options{})
	if i := find(r, "permission"); i == nil || i.Level != Stop || !strings.Contains(i.Hint, "root") {
		t.Fatalf("没有写入权限时应在预检停下并提示用 root：%+v", r.Issues)
	}
	if i := find(r, "non_root"); i == nil || i.Level != Info {
		t.Fatalf("非 root 恢复挂载目录时应提示无法保留属主：%+v", r.Issues)
	}
}

// local 驱动的数据卷带 driver_opts：o=bind 时 device 目录要走家目录重叠和写权限检查；
// type=nfs/cifs 等外部文件系统挂载要在预检时提前提示。
func TestEvaluateLocalVolumeDriverOpts(t *testing.T) {
	p := testPlan()
	p.Containers[0].Volumes = []string{"bindvol", "nfsvol"}
	p.Volumes = []bundle.PlanVolume{
		{Name: "bindvol", Driver: "local", Opts: map[string]string{"type": "none", "o": "bind", "device": "/root/.dockhop/sub"}},
		{Name: "nfsvol", Driver: "local", Opts: map[string]string{"type": "nfs", "o": "addr=10.0.0.1,rw", "device": ":/export/data"}},
	}
	r := Evaluate(p, testTarget(), &Decisions{}, Options{Home: "/root/.dockhop"})
	if i := find(r, "bind_home"); i == nil || i.Level != Stop {
		t.Errorf("local bind 卷的 device 与 DOCKHOP_HOME 重叠时应停下：%+v", r.Issues)
	}
	if i := find(r, "volume_remote"); i == nil || i.Level != Ask || !strings.Contains(i.Title, "nfs") {
		t.Errorf("local NFS 卷应在预检要求人工确认（防回灌覆盖共享存储）：%+v", r.Issues)
	}
	rAttach := Evaluate(p, testTarget(), &Decisions{AttachVolumes: []string{"nfsvol"}}, Options{Home: "/root/.dockhop"})
	if find(rAttach, "volume_remote") != nil {
		t.Errorf("确认仅挂载原远端存储后不应再重复询问：%+v", rAttach.Issues)
	}
}

func TestEvaluateHostIP(t *testing.T) {
	p := testPlan()
	p.Containers[0].Ports[0].HostIP = "10.9.9.9"
	tg := testTarget()
	tg.HostIPs = map[string]bool{"127.0.0.1": true, "192.168.1.5": true}
	r := Evaluate(p, tg, &Decisions{}, Options{})
	i := find(r, "host_ip")
	if i == nil || i.Level != Ask {
		t.Fatalf("新服务器没有这个地址时应询问：%+v", r.Issues)
	}
	d := &Decisions{}
	d.setPort(PortChange{PortRef: *i.Port, NewIP: "", NewPort: "80"})
	if find(Evaluate(p, tg, d, Options{}), "host_ip") != nil {
		t.Error("改绑到所有地址之后不应再报告")
	}
}

func TestEvaluateExisting(t *testing.T) {
	tg := testTarget()
	tg.Containers["web"] = TargetContainer{}
	tg.Containers["site-app-1"] = TargetContainer{Project: "site"}
	if got := kinds(Evaluate(testPlan(), tg, &Decisions{}, Options{}), Ask); strings.Join(got, ",") != "existing_container,existing_project" {
		t.Errorf("不写 --existing 时应询问：%v", got)
	}
	if got := kinds(Evaluate(testPlan(), tg, &Decisions{}, Options{Existing: "fail"}), Stop); len(got) != 2 {
		t.Errorf("--existing fail 时应停下：%v", got)
	}
	r := Evaluate(testPlan(), tg, &Decisions{}, Options{Existing: "replace"})
	if len(kinds(r, Ask)) != 0 || len(kinds(r, Info)) != 2 {
		t.Errorf("--existing replace 时只提示：%+v", r.Issues)
	}
	if find(Evaluate(testPlan(), tg, &Decisions{}, Options{Existing: "skip"}), "skip_with_data") != nil {
		t.Error("保留的服务的数据没有别的容器要写入，不用处理")
	}
	if len(kinds(Evaluate(testPlan(), tg, &Decisions{ReplaceContainers: []string{"web"}, SkipProjects: []string{"site"}}, Options{}), Ask)) != 0 {
		t.Error("做了选择之后不应再询问")
	}
}

// 保留新服务器上已有的服务时，和它共用数据的其他容器迁入会覆盖它的数据：选择保留和
// --existing skip 一样要处理。保留的服务用到的数据按新、旧服务器上的挂载一起算。
func TestEvaluateKeptData(t *testing.T) {
	p := testPlan()
	p.Containers[1].Volumes = []string{"data"} // old 和 web 共用卷 data
	p.Containers[2].Binds = []string{"/srv/shared/site"}
	tg := testTarget()
	tg.Containers["web"] = TargetContainer{Binds: []string{"/srv/shared"}}
	for name, d := range map[string]*Decisions{
		"选择保留":            {SkipContainers: []string{"web"}},
		"--existing skip": {},
	} {
		o := Options{}
		if d.SkipContainers == nil {
			o.Existing = "skip"
		}
		r := Evaluate(p, tg, d, o)
		var got []string
		for _, i := range r.Issues {
			if i.Kind == "skip_with_data" {
				got = append(got, i.Container)
			}
		}
		// old 和旧服务器上的 web 共用卷；site 的目录在新服务器上的 web 挂载的目录里面。
		if strings.Join(got, ",") != "old,site-app-1" {
			t.Errorf("%s：%v", name, r.Issues)
		}
	}
	if find(Evaluate(p, tg, &Decisions{ReplaceContainers: []string{"web"}}, Options{}), "skip_with_data") != nil {
		t.Error("替换已有的服务时不用处理")
	}
	d := &Decisions{SkipContainers: []string{"web"}}
	r := &Runner{Screen: ui.New(io.Discard, false, nil), Prompt: ui.NewPrompter(strings.NewReader("1\n1\n"), io.Discard),
		Collect: func() (*Target, error) { return tg, nil }}
	if _, err := r.Run(p, d, Options{}); err != nil || !d.SkippedContainer(p.Containers[1]) || !slices.Contains(d.SkipProjects, "site") {
		t.Fatalf("选择一起跳过之后应能继续：%v %+v", err, d)
	}
}

func TestEvaluateNetworksAndVolumes(t *testing.T) {
	tg := testTarget()
	tg.Networks["other"] = TargetNetwork{Driver: "bridge", Subnets: []string{"172.20.5.0/24"}}
	r := Evaluate(testPlan(), tg, &Decisions{}, Options{})
	if find(r, "subnet_conflict") == nil {
		t.Errorf("网段重叠：%+v", r.Issues)
	}
	if find(Evaluate(testPlan(), tg, &Decisions{AutoSubnet: []string{"appnet"}}, Options{}), "subnet_conflict") != nil {
		t.Error("选择自动网段后不应再报告")
	}
	tg = testTarget()
	tg.Networks["appnet"] = TargetNetwork{Driver: "bridge", Subnets: []string{"172.30.0.0/16"}, IPs: map[string]string{}}
	if find(Evaluate(testPlan(), tg, &Decisions{}, Options{}), "network_mismatch") == nil {
		t.Error("同名网络网段不同时应询问")
	}
	tg.Networks["appnet"] = TargetNetwork{Driver: "bridge", Subnets: []string{"172.20.0.0/16"}, IPs: map[string]string{"172.20.0.10": "someone"}}
	r = Evaluate(testPlan(), tg, &Decisions{}, Options{})
	if find(r, "network_mismatch") != nil || find(r, "ip_conflict") == nil {
		t.Errorf("同名同网段网络沿用；固定 IP 被占用要询问：%+v", r.Issues)
	}
	tg = testTarget()
	tg.Volumes["data"] = &docker.Volume{Name: "data", Driver: "nfs"}
	if find(Evaluate(testPlan(), tg, &Decisions{}, Options{}), "volume_mismatch") == nil {
		t.Error("同名卷存储方式不同时应询问")
	}
	tg.Volumes["data"] = &docker.Volume{Name: "data", Driver: "local"}
	if i := find(Evaluate(testPlan(), tg, &Decisions{}, Options{}), "volume_replace"); i == nil || i.Level != Info {
		t.Error("同名同存储方式的卷只提示会替换")
	}
	// 选项条数一样、名字不同：值都是空的也是不同的存储方式（以前会当成一样）。
	tg.Volumes["data"] = &docker.Volume{Name: "data", Driver: "local", Options: map[string]string{"device": ""}}
	p := testPlan()
	p.Volumes[0].Opts = map[string]string{"type": ""}
	if find(Evaluate(p, tg, &Decisions{}, Options{}), "volume_mismatch") == nil {
		t.Error("同名卷的选项名字不同时应询问")
	}
	// 新服务器上的同一个目录里已经有东西时，和数据卷一样提示会被替换；没有这个目录、或者是空目录时不提。
	p = testPlan()
	p.Containers[0].Binds = []string{"/srv/web"}
	p.Binds = []bundle.PlanBind{{Path: "/srv/web", Bytes: 1 << 20}}
	tg = testTarget()
	tg.HasContent = func(path string) bool { return path == "/srv/web" }
	if i := find(Evaluate(p, tg, &Decisions{}, Options{}), "bind_replace"); i == nil || i.Level != Info || !strings.Contains(i.Title, "/srv/web") {
		t.Errorf("已有的目录会被替换时应提示：%+v", i)
	}
	tg.HasContent = func(string) bool { return false }
	if i := find(Evaluate(p, tg, &Decisions{}, Options{}), "bind_replace"); i != nil {
		t.Errorf("目录不存在或是空的，不用提示：%+v", i)
	}
}

func TestEvaluateStops(t *testing.T) {
	tg := testTarget()
	tg.Arch = "aarch64"
	tg.HasCompose = false
	tg.Local = false
	p := testPlan()
	p.Binds = []bundle.PlanBind{{Path: "/root/.dockhop/x"}}
	p.Containers[0].GPU = true
	p.Containers[0].Devices = []string{"/dev/ttyUSB0"}
	tg.Exists = func(string) bool { return false }
	r := Evaluate(p, tg, &Decisions{}, Options{Home: "/root/.dockhop", LocalWork: func(Writes, *Target) []string { return []string{"放目录"} }})
	got := strings.Join(kinds(r, Stop), ",")
	for _, want := range []string{"arch", "compose", "remote_docker", "gpu", "device", "bind_home"} {
		if !strings.Contains(got, want) {
			t.Errorf("应停下：%s（实际 %s）", want, got)
		}
	}
}

// Docker 不在这台服务器上时，按迁入给出的“只能在 Docker 所在的机器上做的事”在下载之前停下。交给它的
// 是按眼下的选择真正要写的东西：跳过的容器独占的目录、保留的卷不算。
func TestEvaluateRemoteDocker(t *testing.T) {
	p := testPlan()
	p.Containers = append(p.Containers, bundle.PlanContainer{Name: "cron", State: "running", Image: "busybox", Volumes: []string{"cache"}, Binds: []string{"/srv/cron"}})
	p.Containers[0].Binds = []string{"/srv/web"}
	p.Volumes = append(p.Volumes, bundle.PlanVolume{Name: "cache", Driver: "local"})
	p.Binds = []bundle.PlanBind{{Path: "/srv/web"}, {Path: "/srv/cron"}}
	d := &Decisions{SkipContainers: []string{"cron"}, KeepVolumes: []string{"data"}}
	var got []Writes
	o := Options{LocalWork: func(w Writes, _ *Target) []string {
		got = append(got, w)
		return []string{"放目录", "放 Compose 项目文件"}
	}}
	tg := testTarget()
	if i := find(Evaluate(p, tg, d, o), "remote_docker"); i != nil || len(got) > 0 {
		t.Fatalf("Docker 在本机时不用问：%+v %v", i, got)
	}
	tg.Local = false
	i := find(Evaluate(p, tg, d, o), "remote_docker")
	if i == nil || i.Level != Stop || !strings.Contains(i.Title, "放目录、放 Compose 项目文件") {
		t.Fatalf("应停下并说明要做的事：%+v", i)
	}
	if len(got) != 1 || !slices.Equal(got[0].Binds, []string{"/srv/web"}) || len(got[0].Projects) != 1 || got[0].Projects[0].Name != "site" ||
		len(got[0].Volumes) != 0 {
		t.Errorf("交给迁入的：%+v，应为目录 /srv/web、项目 site、没有卷", got)
	}
	o.LocalWork = func(Writes, *Target) []string { return nil }
	if i := find(Evaluate(p, tg, d, o), "remote_docker"); i != nil {
		t.Errorf("没有只能在本机做的事，不用停：%+v", i)
	}
}

func TestEvaluateDiskAndDigest(t *testing.T) {
	tg := testTarget()
	tg.Disk = func(string) (host.Disk, error) { return host.Disk{Path: "/", Free: 100 << 20, Dev: 1}, nil }
	if i := find(Evaluate(testPlan(), tg, &Decisions{}, Options{}), "disk_base"); i == nil || !strings.Contains(i.Title, "600MB") {
		t.Errorf("磁盘不够：%+v", i)
	}
	p := testPlan()
	p.Containers[0].DigestPinned = true
	p.Containers[0].Image = "nginx:1.25@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tg = testTarget()
	tg.Pullable = func(string) bool { return false }
	if find(Evaluate(p, tg, &Decisions{}, Options{}), "digest") == nil {
		t.Error("拉不到 digest 镜像时应询问")
	}
	if find(Evaluate(p, tg, &Decisions{BundleImages: []string{p.Containers[0].Image}}, Options{}), "digest") != nil {
		t.Error("选择改用迁移包里的镜像后不应再询问")
	}
}

// 替换已有的数据卷之前，要先把原来的数据整份备份到回滚资料里（DockHop 自己的目录下），提交之后才删：
// 这份空间也要算上（问题表 D15）。和下载目录在同一块磁盘上时一起算，不在时单独看那块磁盘。
func TestEvaluateDiskCountsVolumeBackups(t *testing.T) {
	tg := testTarget()
	tg.Volumes["data"] = &docker.Volume{Name: "data", Driver: "local"}
	tg.VolumeBytes = func(name string) int64 {
		if name == "data" {
			return 3 << 30
		}
		return -1
	}
	tg.Disk = func(string) (host.Disk, error) { return host.Disk{Path: "/", Free: 2 << 30, Dev: 1}, nil }
	o := Options{BaseDir: "/work", Home: "/root/.dockhop"}
	if i := find(Evaluate(testPlan(), tg, &Decisions{}, o), "disk_base"); i == nil || !strings.Contains(i.Title, "3.6GB") {
		t.Errorf("同一块磁盘：要算上备份原有数据卷的空间：%+v", i)
	}
	if i := find(Evaluate(testPlan(), tg, &Decisions{KeepVolumes: []string{"data"}}, o), "disk_base"); i != nil {
		t.Errorf("保留已有的数据卷时不用备份：%+v", i)
	}
	tg.Disk = func(p string) (host.Disk, error) {
		if p == o.Home {
			return host.Disk{Path: "/home", Free: 1 << 30, Dev: 2}, nil
		}
		return host.Disk{Path: "/", Free: 100 << 30, Dev: 1}, nil
	}
	if i := find(Evaluate(testPlan(), tg, &Decisions{}, o), "disk_rollback"); i == nil || i.Level != Ask || !strings.Contains(i.Title, "3GB") {
		t.Errorf("DockHop 的目录在另一块磁盘上：单独看那块：%+v", i)
	}
}

// 项目目录在迁移的挂载目录里面时，项目文件随这个目录一起放回去：没有容器直接挂载它，也是要写的目录，
// 要一样检查（迁入前检查和迁入按同一份清单，见 WritesOf）。以前迁入前检查只看容器挂载的，漏查它。
func TestEvaluateBindHoldingProject(t *testing.T) {
	p := &bundle.Plan{
		Containers: []bundle.PlanContainer{{Name: "site-web-1", Project: "site", NetworkMode: "bridge"}},
		Projects:   []bundle.PlanProject{{Name: "site", Services: []string{"web"}, WorkingDir: "/srv/app/compose"}},
		Binds:      []bundle.PlanBind{{Path: "/srv/app"}},
	}
	tg := testTarget()
	tg.Link = func(path string) string {
		if path == "/srv/app" {
			return "/mnt/disk"
		}
		return ""
	}
	if i := find(Evaluate(p, tg, &Decisions{}, Options{}), "bind_link"); i == nil || i.Level != Stop {
		t.Errorf("装着项目目录的挂载目录也要检查：%+v", i)
	}
}

// 要放 Compose 项目文件的地方（项目目录、项目目录外的文件）在新服务器上是软链接时，迁入会跟着它把文件
// 放到它指向的地方；在 DockHop 自己的目录里面时放不进去：都在下载之前停下。项目目录在要整个替换的挂载
// 目录里面的不看：它随挂载目录一起换掉。
func TestEvaluateProjectPaths(t *testing.T) {
	plan := func(dir string) *bundle.Plan {
		return &bundle.Plan{
			Containers: []bundle.PlanContainer{{Name: "site-web-1", Project: "site", NetworkMode: "bridge"}},
			Projects:   []bundle.PlanProject{{Name: "site", Services: []string{"web"}, WorkingDir: dir, Outside: []string{"/etc/site.env"}}},
			Binds:      []bundle.PlanBind{{Path: "/srv/apps"}},
		}
	}
	links := map[string]string{"/opt/site": "/mnt/site", "/etc/site.env": "/mnt/site.env", "/srv/apps/site": "/mnt/other"}
	tg := testTarget()
	tg.Link = func(p string) string { return links[p] }
	o := Options{Home: "/root/.dockhop"}
	var got []string
	for _, i := range Evaluate(plan("/opt/site"), tg, &Decisions{}, o).Issues {
		if i.Kind == "project_link" && i.Level == Stop {
			got = append(got, i.Title)
		}
	}
	if len(got) != 2 || !strings.Contains(got[0], "/opt/site") || !strings.Contains(got[1], "/etc/site.env") {
		t.Errorf("要放项目文件的地方是软链接：%q", got)
	}
	for _, i := range Evaluate(plan("/srv/apps/site"), tg, &Decisions{}, o).Issues {
		if strings.Contains(i.Title, "/srv/apps/site") {
			t.Errorf("项目目录在要整个替换的挂载目录里面，不用看：%+v", i)
		}
	}
	tg.Link = func(string) string { return "" }
	if i := find(Evaluate(plan("/data/dockhop/site"), tg, &Decisions{}, Options{Home: "/data/dockhop"}), "project_home"); i == nil || i.Level != Stop {
		t.Errorf("项目目录在 DockHop 自己的目录里面：%+v", i)
	}
}

// WritesOf 是迁入要写到新服务器上的东西：要迁入的容器挂载的目录和数据卷（检查时选了保留已有的数据卷
// 不算）、它们的 Compose 项目，以及装着项目目录的挂载目录。跳过的容器独占的不算。
func TestWritesOf(t *testing.T) {
	plan := &bundle.Plan{
		Containers: []bundle.PlanContainer{
			{Name: "solo", Volumes: []string{"data", "kept"}, Binds: []string{"/srv/solo"}},
			{Name: "site-web-1", Project: "site", Volumes: []string{"site_db"}},
			{Name: "skipped", Volumes: []string{"other"}, Binds: []string{"/srv/other"}},
		},
		Projects: []bundle.PlanProject{{Name: "site", WorkingDir: "/srv/apps/site", Outside: []string{"/etc/site.env"}}},
		Volumes:  []bundle.PlanVolume{{Name: "data"}, {Name: "kept"}, {Name: "site_db"}, {Name: "other"}},
		Binds:    []bundle.PlanBind{{Path: "/srv/apps"}, {Path: "/srv/solo"}, {Path: "/srv/other"}},
	}
	w := WritesOf(plan, &Decisions{KeepVolumes: []string{"kept"}}, plan.Containers[:2])
	if !slices.Equal(w.Binds, []string{"/srv/apps", "/srv/solo"}) || !slices.Equal(w.Volumes, []string{"data", "site_db"}) ||
		len(w.Projects) != 1 || w.Projects[0].Name != "site" {
		t.Errorf("要写的：%+v", w)
	}
}

func TestRunnerAuto(t *testing.T) {
	tg := testTarget()
	tg.Listeners = []host.Listener{{Proto: "tcp", Addr: "0.0.0.0", Port: 80}}
	tg.Containers["web"] = TargetContainer{}
	var out bytes.Buffer
	r := &Runner{Screen: ui.New(&out, false, nil), Prompt: ui.NewPrompter(nil, &out), Auto: true,
		Collect: func() (*Target, error) { return tg, nil }}
	d := &Decisions{}
	if _, err := r.Run(testPlan(), d, Options{}); err != nil {
		t.Fatalf("--yes 应自动处理：%v\n%s", err, out.String())
	}
	if len(d.Ports) != 1 || d.Ports[0].NewPort != "81" || !slices.Contains(d.ReplaceContainers, "web") {
		t.Errorf("自动处理的结果：%+v", d)
	}
	sum := strings.Join(d.Summary(), "\n")
	if !strings.Contains(sum, "端口变更：web 80 → 81") {
		t.Errorf("结果里应列出调整：%s", sum)
	}
	// 不能提问、也没有 --yes：列出问题后停下。
	r = &Runner{Screen: ui.New(&out, false, nil), Prompt: ui.NewPrompter(nil, &out), Collect: func() (*Target, error) { return tg, nil }}
	_, err := r.Run(testPlan(), &Decisions{}, Options{})
	if f, ok := err.(*ui.Failure); !ok || !strings.Contains(f.Hint, "--yes") {
		t.Errorf("应提示 --yes：%v", err)
	}
}

// 只是说一声的（新服务器的 Docker 旧一点）不算要留意的问题：显示成说明，不算警告。
func TestRunnerRaised(t *testing.T) {
	tg := testTarget()
	tg.DockerVersion = "27.5.1"
	var out bytes.Buffer
	s := ui.New(&out, false, nil)
	r := &Runner{Screen: s, Prompt: ui.NewPrompter(nil, &out), Collect: func() (*Target, error) { return tg, nil }}
	if _, err := r.Run(testPlan(), &Decisions{}, Options{}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if r.Raised() || len(s.Warnings()) != 0 || !strings.Contains(out.String(), "· 新服务器的 Docker（27.5.1）比旧服务器（29.2.1）旧") {
		t.Errorf("只是说一声：Raised=%v 警告=%v\n%s", r.Raised(), s.Warnings(), out.String())
	}

	tg.Containers["web"] = TargetContainer{}
	r = &Runner{Screen: s, Prompt: ui.NewPrompter(nil, &out), Collect: func() (*Target, error) { return tg, nil }}
	if _, err := r.Run(testPlan(), &Decisions{}, Options{Existing: "replace"}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !r.Raised() || len(s.Warnings()) == 0 {
		t.Errorf("要替换同名容器时应提醒：Raised=%v 警告=%v", r.Raised(), s.Warnings())
	}
}

func TestRunnerInteractive(t *testing.T) {
	tg := testTarget()
	tg.Listeners = []host.Listener{{Proto: "tcp", Addr: "0.0.0.0", Port: 80}}
	var out bytes.Buffer
	// 选“输入其他端口”，先输入错的，再输入 8081。
	in := strings.NewReader("2\nabc\n8081\n")
	r := &Runner{Screen: ui.New(&out, false, nil), Prompt: ui.NewPrompter(in, &out), Collect: func() (*Target, error) { return tg, nil }}
	d := &Decisions{}
	if _, err := r.Run(testPlan(), d, Options{}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if len(d.Ports) != 1 || d.Ports[0].NewPort != "8081" || !strings.Contains(out.String(), "请输入 1 到 65535") {
		t.Errorf("交互处理：%+v\n%s", d, out.String())
	}
}

func TestStripDigest(t *testing.T) {
	d := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	cases := map[string]string{
		"nginx:1.25@" + d:            "nginx:1.25",
		"ghcr.io/a/b@" + d:           "ghcr.io/a/b:pinned-0123456789ab",
		"localhost:5000/app@" + d:    "localhost:5000/app:pinned-0123456789ab",
		"localhost:5000/app:v1@" + d: "localhost:5000/app:v1",
		"nginx:1.25":                 "nginx:1.25",
	}
	for in, want := range cases {
		if got := StripDigest(in); got != want {
			t.Errorf("%s → %s，期望 %s", in, got, want)
		}
	}
}

func TestEvaluateOldCompose(t *testing.T) {
	p := testPlan()
	p.Source.Compose = "5.0.2"
	tg := testTarget()
	tg.Compose = "1.29.2"
	if i := find(Evaluate(p, tg, &Decisions{}, Options{}), "old_compose"); i == nil || i.Level != Info {
		t.Error("新服务器只有老的 docker-compose 时应提前提醒")
	}
	tg.Compose = "2.30.0"
	if find(Evaluate(p, tg, &Decisions{}, Options{}), "old_compose") != nil {
		t.Error("新版 Compose 不用提醒")
	}
}

// 端口绑定在新服务器没有的地址上、端口又被占用：先改绑所有地址、再换端口，两次选择都要保留，
// 不能后一次把前一次冲掉（以前会来回问个没完）。交互和 --yes 都要能处理完。
func TestRunnerIPThenPort(t *testing.T) {
	plan := func() *bundle.Plan {
		p := testPlan()
		p.Containers = p.Containers[:1]
		p.Containers[0].Ports[0].HostIP = "10.9.9.9"
		return p
	}
	tg := testTarget()
	tg.HostIPs = map[string]bool{"192.168.1.5": true}
	tg.Listeners = []host.Listener{{Proto: "tcp", Addr: "0.0.0.0", Port: 80}}
	for _, auto := range []bool{false, true} {
		var out bytes.Buffer
		in := io.Reader(strings.NewReader("1\n1\n"))
		if auto {
			in = nil
		}
		r := &Runner{Screen: ui.New(&out, false, nil), Prompt: ui.NewPrompter(in, &out), Auto: auto,
			Collect: func() (*Target, error) { return tg, nil }}
		d := &Decisions{}
		if _, err := r.Run(plan(), d, Options{}); err != nil {
			t.Fatalf("--yes=%v：应能处理完：%v\n%s", auto, err, out.String())
		}
		if len(d.Ports) != 1 || d.Ports[0].NewIP != "" || d.Ports[0].NewPort != "81" {
			t.Fatalf("--yes=%v：应改绑所有地址并换到 81：%+v", auto, d.Ports)
		}
		sum := strings.Join(d.Summary(), "\n")
		if !strings.Contains(sum, "端口变更：web 80 → 81") || !strings.Contains(sum, "改绑到所有地址") {
			t.Errorf("--yes=%v：结果里两项调整都要写：%s", auto, sum)
		}
	}
}

// 端口冲突按地址判断：绑定在不同的具体地址上可以用同一个端口；同一个地址、或者其中一个是
// 所有地址，才冲突。迁移包里的容器、新服务器上已有的容器、其他程序都一样。
func TestPortConflictsByAddress(t *testing.T) {
	bind := func(name, ip string) bundle.PlanContainer {
		return bundle.PlanContainer{Name: name, State: "running", Ports: []bundle.PlanPort{{HostIP: ip, HostPort: "8080", ContainerPort: "80", Proto: "tcp"}}}
	}
	cases := []struct {
		name       string
		containers []bundle.PlanContainer
		docker     []DockerPort
		listeners  []host.Listener
		conflict   bool
	}{
		{"迁移包里不同的地址", []bundle.PlanContainer{bind("a", "127.0.0.1"), bind("b", "127.0.0.2")}, nil, nil, false},
		{"迁移包里同一个地址", []bundle.PlanContainer{bind("a", "127.0.0.1"), bind("b", "127.0.0.1")}, nil, nil, true},
		{"迁移包里所有地址和具体地址", []bundle.PlanContainer{bind("a", "0.0.0.0"), bind("b", "127.0.0.1")}, nil, nil, true},
		{"已有容器在别的地址", []bundle.PlanContainer{bind("a", "127.0.0.2")}, []DockerPort{{Proto: "tcp", IP: "127.0.0.1", Port: "8080", Container: "x"}}, nil, false},
		{"已有容器在所有地址", []bundle.PlanContainer{bind("a", "127.0.0.2")}, []DockerPort{{Proto: "tcp", IP: "0.0.0.0", Port: "8080", Container: "x"}}, nil, true},
		{"迁移包要所有地址、已有容器在具体地址", []bundle.PlanContainer{bind("a", "")}, []DockerPort{{Proto: "tcp", IP: "127.0.0.1", Port: "8080", Container: "x"}}, nil, true},
		{"其他程序在别的地址", []bundle.PlanContainer{bind("a", "127.0.0.2")}, nil, []host.Listener{{Proto: "tcp", Addr: "127.0.0.1", Port: 8080}}, false},
		{"其他程序在同一个地址", []bundle.PlanContainer{bind("a", "127.0.0.1")}, nil, []host.Listener{{Proto: "tcp", Addr: "127.0.0.1", Port: 8080}}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := testPlan()
			p.Containers = c.containers
			tg := testTarget()
			tg.DockerPorts, tg.Listeners = c.docker, c.listeners
			if got := find(Evaluate(p, tg, &Decisions{}, Options{}), "port") != nil; got != c.conflict {
				t.Errorf("冲突：%v，应该：%v", got, c.conflict)
			}
		})
	}
}

// 同一个端口被几个已有容器绑定在不同的地址上：替换掉其中一个，另一个还占着，仍然冲突，
// 不管 Docker 先列出哪个。全都会被替换时不算冲突，Docker 为它们开的监听（docker-proxy）也不算。
func TestPortHeldByOthers(t *testing.T) {
	p := testPlan()
	p.Containers = []bundle.PlanContainer{{Name: "web", State: "running", Ports: []bundle.PlanPort{{HostPort: "8080", ContainerPort: "80", Proto: "tcp"}}}}
	web := DockerPort{Proto: "tcp", IP: "127.0.0.1", Port: "8080", Container: "web"}
	other := DockerPort{Proto: "tcp", IP: "127.0.0.2", Port: "8080", Container: "other"}
	for _, ports := range [][]DockerPort{{web, other}, {other, web}} {
		tg := testTarget()
		tg.Containers["web"], tg.Containers["other"] = TargetContainer{State: "running"}, TargetContainer{State: "running"}
		tg.DockerPorts = ports
		i := find(Evaluate(p, tg, &Decisions{}, Options{Existing: "replace"}), "port")
		if i == nil || !strings.Contains(i.Title, "other") {
			t.Errorf("%v：%+v", ports, i)
		}
	}
	tg := testTarget()
	tg.Containers["web"] = TargetContainer{State: "running"}
	tg.DockerPorts = []DockerPort{web}
	tg.Listeners = []host.Listener{{Proto: "tcp", Addr: "127.0.0.1", Port: 8080}}
	if i := find(Evaluate(p, tg, &Decisions{}, Options{Existing: "replace"}), "port"); i != nil {
		t.Errorf("占用者都会被替换时不算冲突：%+v", i)
	}
}

// 几个容器的端口都被占用时，一轮里推荐的空闲端口互不相同，也不会是迁移包里别的容器要用的，
// --yes 一次全部接受就能通过。
func TestSuggestedPortsDistinct(t *testing.T) {
	p := testPlan()
	p.Containers = nil
	tg := testTarget()
	for i := 0; i < 4; i++ {
		port := 8080 + i
		p.Containers = append(p.Containers, bundle.PlanContainer{Name: fmt.Sprintf("web%d", i+1), State: "running",
			Ports: []bundle.PlanPort{{HostPort: fmt.Sprint(port), ContainerPort: "80", Proto: "tcp"}}})
		tg.Listeners = append(tg.Listeners, host.Listener{Proto: "tcp", Addr: "0.0.0.0", Port: port})
	}
	// 8084 是迁移包里另一个（停着的）容器的端口，不能推荐。
	p.Containers = append(p.Containers, bundle.PlanContainer{Name: "spare", State: "exited",
		Ports: []bundle.PlanPort{{HostPort: "8084", ContainerPort: "80", Proto: "tcp"}}})
	var got []string
	for _, i := range Evaluate(p, tg, &Decisions{}, Options{}).Issues {
		got = append(got, i.Suggest)
	}
	if strings.Join(got, ",") != "8085,8086,8087,8088" {
		t.Errorf("推荐的端口：%v", got)
	}
	r := &Runner{Screen: ui.New(io.Discard, false, nil), Prompt: ui.NewPrompter(nil, io.Discard), Auto: true,
		Collect: func() (*Target, error) { return tg, nil }}
	if _, err := r.Run(p, &Decisions{}, Options{}); err != nil {
		t.Fatal(err)
	}
}

// Compose 项目在 external 网络里用固定 IP，新服务器上同名网络的网段不同：迁入时不会改用户的
// 配置文件，所以不能提供“自动分配 IP”，--yes 也不能自动处理；跳过这个项目之后，网络里剩下
// 的独立容器照常可以改为自动分配。
func TestComposeFixedIPNotAuto(t *testing.T) {
	p := testPlan()
	p.Containers = []bundle.PlanContainer{
		{Name: "app-web-1", Project: "app", State: "running", Networks: []bundle.PlanNetAddr{{Name: "ext", IP: "172.20.0.2"}}},
		{Name: "solo", State: "running", Networks: []bundle.PlanNetAddr{{Name: "ext", IP: "172.20.0.3"}}},
	}
	p.Networks = []bundle.PlanNetwork{{Name: "ext", Driver: "bridge", Subnets: []string{"172.20.0.0/16"}}}
	tg := testTarget()
	tg.Networks["ext"] = TargetNetwork{Driver: "bridge", Subnets: []string{"172.30.0.0/16"}}
	i := find(Evaluate(p, tg, &Decisions{}, Options{}), "network_mismatch")
	if i == nil || i.Project != "app" {
		t.Fatalf("应该按 Compose 项目报告：%+v", i)
	}
	auto := &Runner{Screen: ui.New(io.Discard, false, nil), Prompt: ui.NewPrompter(nil, io.Discard), Auto: true,
		Collect: func() (*Target, error) { return tg, nil }}
	d := &Decisions{}
	if _, err := auto.Run(p, d, Options{}); err == nil || d.AutoIPFor("app-web-1", "ext") {
		t.Fatalf("--yes 不能替 Compose 项目改为自动分配 IP：%v %+v", err, d)
	}
	d = &Decisions{}
	ask := &Runner{Screen: ui.New(io.Discard, false, nil), Prompt: ui.NewPrompter(strings.NewReader("2\n1\n"), io.Discard),
		Collect: func() (*Target, error) { return tg, nil }}
	if _, err := ask.Run(p, d, Options{}); err != nil || !slices.Contains(d.SkipProjects, "app") || !d.AutoIPFor("solo", "ext") {
		t.Fatalf("跳过项目后，独立容器改为自动分配：%v %+v", err, d)
	}
}

// 单独迁入的容器 web 会替换新服务器上同名的 web，不管那个 web 属不属于某个 Compose 项目（迁入时
// 就是这样做的，见 Counterparts）：它占着的端口会让出来，不算冲突；选择保留它时，和它共用数据卷
// 的 worker 也要处理，不然迁入会写进它正在用的数据。
func TestCounterpartsIgnoreTargetProject(t *testing.T) {
	plan := &bundle.Plan{Containers: []bundle.PlanContainer{
		{Name: "web", State: "running", Ports: []bundle.PlanPort{{HostPort: "8080", ContainerPort: "80", Proto: "tcp"}}},
		{Name: "worker", State: "running", Volumes: []string{"shared"}},
	}, Volumes: []bundle.PlanVolume{{Name: "shared", Driver: "local"}}}
	tg := testTarget()
	tg.Containers["web"] = TargetContainer{State: "running", Project: "existing-project", Volumes: []string{"shared"}}
	tg.DockerPorts = []DockerPort{{Proto: "tcp", Port: "8080", Container: "web"}}
	if i := find(Evaluate(plan, tg, &Decisions{ReplaceContainers: []string{"web"}}, Options{}), "port"); i != nil {
		t.Errorf("被替换的 web 让出端口，不算冲突：%+v", i)
	}
	r := Evaluate(plan, tg, &Decisions{SkipContainers: []string{"web"}}, Options{})
	if i := find(r, "skip_with_data"); i == nil || i.Container != "worker" {
		t.Errorf("保留 web 时，和它共用数据卷的 worker 也要处理：%+v", r.Issues)
	}
}

// 单独迁入的容器 web 和新服务器上 Compose 项目 site 里的容器同名，迁移包里也有 site：已有的 web
// 跟着 site 走，不单独问（以前两个都问，选了“替换 web、保留 site”时，检查按保留算、平白给 web
// 换了端口，迁入却把它改名备份了）。保留 site 时 web 的名字被占着，不迁入，也不检查它的端口；
// 替换 site 时 web 随项目替换，让出端口和固定 IP。
func TestCounterpartsFollowProject(t *testing.T) {
	tg := testTarget()
	tg.Containers["web"] = TargetContainer{State: "running", Project: "site"}
	tg.Containers["site-old-1"] = TargetContainer{State: "running", Project: "site"}
	tg.DockerPorts = []DockerPort{{Proto: "tcp", Port: "80", Container: "web"}}
	tg.Networks["appnet"] = TargetNetwork{Driver: "bridge", Subnets: []string{"172.20.0.0/16"}, IPs: map[string]string{"172.20.0.10": "site-old-1"}}
	if got := kinds(Evaluate(testPlan(), tg, &Decisions{}, Options{}), Ask); strings.Join(got, ",") != "existing_project" {
		t.Errorf("已有的 web 跟着 site 走，只问 site：%v", got)
	}
	r := Evaluate(testPlan(), tg, &Decisions{SkipProjects: []string{"site"}}, Options{})
	i := find(r, "existing_container")
	if len(kinds(r, Ask)) != 0 || r.Containers != 1 || i == nil || i.Level != Info || !strings.Contains(i.Title, "属于保留的 Compose 项目 site") {
		t.Errorf("保留 site 时 web 不迁入、不检查它（迁入 %d 个）：%+v", r.Containers, r.Issues)
	}
	r = Evaluate(testPlan(), tg, &Decisions{ReplaceProjects: []string{"site"}}, Options{})
	if len(r.Issues) != 0 || r.Containers != 3 {
		t.Errorf("替换 site 时 web 随项目替换，端口和固定 IP 都让出来：%+v", r.Issues)
	}
}

// --existing skip 保留下来的已有服务，迁移包里和它对应的部分不迁入：不检查它们的端口等（以前照样
// 检查，同名的服务占着自己的端口就报冲突，项目的端口 --yes 也处理不了，迁入就停下了）。
func TestSkipPolicyChecksOnlyMigrated(t *testing.T) {
	tg := testTarget()
	tg.Containers["web"] = TargetContainer{State: "running"}
	tg.Containers["site-app-1"] = TargetContainer{State: "running", Project: "site"}
	tg.DockerPorts = []DockerPort{{Proto: "tcp", Port: "80", Container: "web"}, {Proto: "tcp", Port: "3000", Container: "site-app-1"}}
	r := Evaluate(testPlan(), tg, &Decisions{}, Options{Existing: "skip"})
	if len(kinds(r, Ask)) != 0 || len(kinds(r, Info)) != 2 || r.Containers != 1 {
		t.Errorf("只迁入、只检查 old（迁入 %d 个）：%+v", r.Containers, r.Issues)
	}
}

// Compose 项目 site 里写了 container_name: nginx 的容器，和新服务器上无关的已有容器 nginx 同名（独立容器，
// 或者属于迁移包里没有的项目）：Compose 创建容器时名字冲突，迁入失败、整体回滚。已有的 nginx 跟着 site 走
// （见 Counterparts）：问 site；替换 site 时它一起替换，让出端口；保留 site、--existing skip 时 site 不迁入，
// 不检查它；--existing fail 时停下（以前这些都发现不了，还把它占着的端口当成冲突）。
func TestCounterpartsFollowNamedProject(t *testing.T) {
	p := testPlan()
	p.Containers = append(p.Containers, bundle.PlanContainer{Name: "nginx", Project: "site", State: "running", Image: "nginx",
		Ports: []bundle.PlanPort{{HostPort: "443", ContainerPort: "443", Proto: "tcp"}}})
	for _, owner := range []string{"", "proxy"} {
		tg := testTarget()
		tg.Containers["nginx"] = TargetContainer{State: "running", Project: owner}
		tg.DockerPorts = []DockerPort{{Proto: "tcp", Port: "443", Container: "nginx"}}
		r := Evaluate(p, tg, &Decisions{}, Options{})
		if i := find(r, "existing_project"); strings.Join(kinds(r, Ask), ",") != "existing_project" || i.Project != "site" || !strings.Contains(i.Title, "容器 nginx") {
			t.Errorf("已有的 nginx（所属项目 %q）跟着 site 走，只问 site：%+v", owner, r.Issues)
		}
		if r := Evaluate(p, tg, &Decisions{ReplaceProjects: []string{"site"}}, Options{}); len(r.Issues) != 0 || r.Containers != 4 {
			t.Errorf("替换 site 时已有的 nginx 一起替换，让出端口（所属项目 %q）：%+v", owner, r.Issues)
		}
		for name, c := range map[string]struct {
			d *Decisions
			o Options
		}{"保留 site": {&Decisions{SkipProjects: []string{"site"}}, Options{}}, "--existing skip": {&Decisions{}, Options{Existing: "skip"}}} {
			if r := Evaluate(p, tg, c.d, c.o); len(kinds(r, Ask)) != 0 || r.Containers != 2 {
				t.Errorf("%s：site 不迁入，不检查它（所属项目 %q，迁入 %d 个）：%+v", name, owner, r.Containers, r.Issues)
			}
		}
		if got := kinds(Evaluate(p, tg, &Decisions{}, Options{Existing: "fail"}), Stop); strings.Join(got, ",") != "existing_project" {
			t.Errorf("--existing fail 时应停下（所属项目 %q）：%v", owner, got)
		}
	}
}

// 已有的 nginx 属于新服务器上的 Compose 项目 proxy，迁移包里也有 proxy：它跟着 proxy 走（见 Counterparts）。
// 替换 proxy 时名字空出来，site 照常迁入；保留 proxy 时名字被占着，site 也不迁入（以前照样迁入，Compose
// 创建容器时名字冲突，整体回滚）。不迁入的 site 在新服务器上的 db 跟着保留下来，单独迁入的 db 名字被占着，
// 也不迁入。
func TestCounterpartsNameHeldByKeptProject(t *testing.T) {
	p := testPlan()
	p.Containers = append(p.Containers, bundle.PlanContainer{Name: "nginx", Project: "site", State: "running"},
		bundle.PlanContainer{Name: "proxy-app-1", Project: "proxy", State: "running"}, bundle.PlanContainer{Name: "db", State: "running"})
	tg := testTarget()
	tg.Containers["nginx"] = TargetContainer{State: "running", Project: "proxy"}
	tg.Containers["db"] = TargetContainer{State: "running", Project: "site"}
	r := Evaluate(p, tg, &Decisions{SkipProjects: []string{"proxy"}}, Options{})
	var infos []string
	for _, i := range r.Issues {
		if i.Kind == "existing_container" && i.Level == Info {
			infos = append(infos, i.Title)
		}
	}
	want := "新服务器上已有同名容器 nginx，它属于保留的 Compose 项目 proxy，不迁入 Compose 项目 site|" +
		"新服务器上已有同名容器 db，它属于保留的 Compose 项目 site，不迁入这个容器"
	if len(kinds(r, Ask)) != 0 || r.Containers != 2 || strings.Join(infos, "|") != want {
		t.Errorf("保留 proxy 时 site、db 都不迁入（迁入 %d 个）：%+v", r.Containers, r.Issues)
	}
	r = Evaluate(p, tg, &Decisions{ReplaceProjects: []string{"proxy", "site"}}, Options{})
	if len(r.Issues) != 0 || r.Containers != 6 {
		t.Errorf("替换 proxy、site 时名字都空出来（迁入 %d 个）：%+v", r.Containers, r.Issues)
	}
}

func TestHasContent(t *testing.T) {
	dir := t.TempDir()
	empty, full, file, link := filepath.Join(dir, "empty"), filepath.Join(dir, "full"), filepath.Join(dir, "file"), filepath.Join(dir, "link")
	os.Mkdir(empty, 0o755)
	os.Mkdir(full, 0o755)
	os.WriteFile(filepath.Join(full, "a"), nil, 0o644)
	os.WriteFile(file, nil, 0o644)
	os.Symlink(empty, link)
	// 读不了的（没有权限进到它所在的目录）也算有东西：宁可多提示一句。
	locked := filepath.Join(dir, "locked")
	os.Mkdir(locked, 0o755)
	os.Mkdir(filepath.Join(locked, "inner"), 0o755)
	os.Chmod(locked, 0)
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	cases := map[string]bool{empty: false, full: true, file: true, link: true, filepath.Join(dir, "none"): false}
	if os.Geteuid() != 0 {
		cases[filepath.Join(locked, "inner")] = true
	}
	for path, want := range cases {
		if got := hasContent(path); got != want {
			t.Errorf("hasContent(%s) = %v", filepath.Base(path), got)
		}
	}
}

// 新服务器上要迁入的目录路径本身是软链接时，在下载之前停下：跟着它写，会整个替换掉它指向的地方（可能是
// 系统目录或者一整块盘）；把它换成普通目录，数据又写到了软链接所在的盘上。这时也不再说“会替换它”。
func TestEvaluateBindIsLink(t *testing.T) {
	p := testPlan()
	p.Containers[0].Binds = []string{"/srv/web"}
	p.Binds = []bundle.PlanBind{{Path: "/srv/web", Bytes: 1 << 20}}
	tg := testTarget()
	tg.HasContent = func(string) bool { return true }
	tg.Link = func(path string) string {
		if path == "/srv/web" {
			return "/etc"
		}
		return ""
	}
	r := Evaluate(p, tg, &Decisions{}, Options{})
	i := find(r, "bind_link")
	if i == nil || i.Level != Stop || !strings.Contains(i.Title, "/srv/web") || !strings.Contains(i.Title, "/etc") {
		t.Fatalf("应停下，并说出软链接指向哪里：%+v", i)
	}
	if i := find(r, "bind_replace"); i != nil {
		t.Errorf("软链接不会被替换，不应再说会替换：%+v", i)
	}
	tg.Link = func(string) string { return "" }
	if i := find(Evaluate(p, tg, &Decisions{}, Options{}), "bind_link"); i != nil {
		t.Errorf("不是软链接时不应停下：%+v", i)
	}
}

// 新服务器上要替换的目录里面还挂着别的磁盘：整个替换时，挂在里面的会跟着挪进备份，提交后删备份
// 会连那块盘上的东西一起删掉（原地换内容时也会碰到）。迁入前停下说明；读不到挂载信息时也停下。
func TestEvaluateNestedMounts(t *testing.T) {
	p := testPlan()
	p.Containers[0].Binds = []string{"/srv/web"}
	p.Binds = []bundle.PlanBind{{Path: "/srv/web", Bytes: 1 << 20}}
	for _, c := range []struct {
		name  string
		inner []string
		err   error
		stop  bool
	}{
		{"里面挂着别的磁盘", []string{"/srv/web/media"}, nil, true},
		{"读不到挂载信息", nil, fmt.Errorf("读不到挂载信息"), true},
		{"里面没有挂别的", nil, nil, false},
	} {
		tg := testTarget()
		tg.MountsUnder = func(path string) ([]string, error) {
			if path == "/srv/web" {
				return c.inner, c.err
			}
			return nil, nil
		}
		i := find(Evaluate(p, tg, &Decisions{}, Options{}), "nested_mount")
		if got := i != nil && i.Level == Stop; got != c.stop {
			t.Errorf("%s：应停下 %v，实际 %+v", c.name, c.stop, i)
		}
	}
}

// 目标机没有同名 Docker 卷，但 local 绑定卷（o=bind, device=/srv/bindvol）的底层目录已是软链接、
// 有既有文件、含嵌套挂载，或与保留容器的直接 bind 挂载重叠时，迁入前检查都要一并发现。
func TestEvaluateLocalBindVolumeBackingDir(t *testing.T) {
	p := testPlan()
	p.Containers[0].Volumes = []string{"bindvol"}
	p.Volumes = append(p.Volumes, bundle.PlanVolume{
		Name: "bindvol", Driver: "local", Bytes: 1 << 20,
		Opts: map[string]string{"type": "none", "o": "bind", "device": "/srv/bindvol"},
	})

	// 1) 已有内容：提示会替换（失败时放回原来的）
	tg := testTarget()
	tg.HasContent = func(path string) bool { return path == "/srv/bindvol" }
	if i := find(Evaluate(p, tg, &Decisions{}, Options{}), "volume_replace"); i == nil || i.Level != Info || !strings.Contains(i.Title, "/srv/bindvol") {
		t.Errorf("绑定卷底层目录已有文件时应提示会替换：%+v", i)
	}

	// 2) 底层目录是软链接：停下
	tg = testTarget()
	tg.Link = func(path string) string {
		if path == "/srv/bindvol" {
			return "/mnt/real"
		}
		return ""
	}
	if i := find(Evaluate(p, tg, &Decisions{}, Options{}), "bind_link"); i == nil || i.Level != Stop {
		t.Errorf("绑定卷底层目录是软链接时应停下：%+v", i)
	}

	// 3) 底层目录里有嵌套挂载：停下
	tg = testTarget()
	tg.MountsUnder = func(path string) ([]string, error) {
		if path == "/srv/bindvol" {
			return []string{"/srv/bindvol/sub"}, nil
		}
		return nil, nil
	}
	if i := find(Evaluate(p, tg, &Decisions{}, Options{}), "nested_mount"); i == nil || i.Level != Stop {
		t.Errorf("绑定卷底层目录含嵌套挂载时应停下：%+v", i)
	}

	// 4) 保留的已有容器直接 bind 挂载同一目录：应报 skip_with_data
	tg = testTarget()
	tg.Containers["old"] = TargetContainer{State: "running", Binds: []string{"/srv/bindvol"}}
	if i := find(Evaluate(p, tg, &Decisions{SkipContainers: []string{"old"}}, Options{}), "skip_with_data"); i == nil || i.Level != Ask {
		t.Errorf("绑定卷底层目录与保留容器的 bind 重叠时应报 skip_with_data：%+v", i)
	}

	// 5) o=rbind 同样受底层目录已有文件检查保护
	pRbind := testPlan()
	pRbind.Containers = append(pRbind.Containers, bundle.PlanContainer{Name: "app2", State: "running", Volumes: []string{"rbindvol"}})
	pRbind.Volumes = append(pRbind.Volumes, bundle.PlanVolume{
		Name: "rbindvol", Driver: "local", Bytes: 1 << 20,
		Opts: map[string]string{"type": "none", "o": "rbind", "device": "/srv/rbindvol"},
	})
	tg = testTarget()
	tg.HasContent = func(path string) bool { return path == "/srv/rbindvol" }
	if i := find(Evaluate(pRbind, tg, &Decisions{}, Options{}), "volume_replace"); i == nil || i.Level != Info || !strings.Contains(i.Title, "/srv/rbindvol") {
		t.Errorf("o=rbind 绑定卷底层目录已有文件时应提示会替换：%+v", i)
	}

	// 6) 本地绑定卷指向系统目录（如 /etc）：直接 Stop 拦下
	pSys := testPlan()
	pSys.Containers = append(pSys.Containers, bundle.PlanContainer{Name: "sysapp", State: "running", Volumes: []string{"sysvol"}})
	pSys.Volumes = append(pSys.Volumes, bundle.PlanVolume{
		Name: "sysvol", Driver: "local", Bytes: 1 << 20,
		Opts: map[string]string{"type": "none", "o": "rbind", "device": "/etc"},
	})
	if i := find(Evaluate(pSys, testTarget(), &Decisions{}, Options{}), "system_bind_volume"); i == nil || i.Level != Stop {
		t.Errorf("指向系统目录的本地绑定卷应直接 Stop：%+v", i)
	}
}

// 源端自定义网络设置了 Internal=true，目标机同名同网段网络却是 Internal=false：
// 必须报 network_isolation，且 --yes 绝不能静默放行，必须人工明确确认或处理。
func TestNetworkIsolationMismatch(t *testing.T) {
	p := testPlan()
	p.Networks = []bundle.PlanNetwork{{Name: "appnet", Driver: "bridge", Internal: true, Subnets: []string{"172.20.0.0/16"}}}
	tg := testTarget()
	tg.Networks["appnet"] = TargetNetwork{Driver: "bridge", Internal: false, Subnets: []string{"172.20.0.0/16"}}
	i := find(Evaluate(p, tg, &Decisions{}, Options{}), "network_isolation")
	if i == nil || i.Level != Ask {
		t.Fatalf("同名网络隔离属性不同必须报 network_isolation：%+v", i)
	}
	auto := &Runner{Screen: ui.New(io.Discard, false, nil), Prompt: ui.NewPrompter(nil, io.Discard), Auto: true,
		Collect: func() (*Target, error) { return tg, nil }}
	d := &Decisions{}
	if _, err := auto.Run(p, d, Options{}); err == nil || d.ReuseExisting("appnet") {
		t.Fatalf("--yes 绝不能静默接受隔离降级：err=%v reuse=%v", err, d.ReuseExisting("appnet"))
	}
	ask := &Runner{Screen: ui.New(io.Discard, false, nil), Prompt: ui.NewPrompter(strings.NewReader("2\n"), io.Discard),
		Collect: func() (*Target, error) { return tg, nil }}
	d = &Decisions{}
	if _, err := ask.Run(p, d, Options{}); err != nil || !d.ReuseExisting("appnet") || !d.AllowIsolationFor("appnet") {
		t.Fatalf("用户明确选择沿用后才允许继续：err=%v reuse=%v allowIso=%v", err, d.ReuseExisting("appnet"), d.AllowIsolationFor("appnet"))
	}
}

// R-02 / R-03 / DH-06：
// 1) 目标机已有同名 local 绑定卷时同样检查软链接和嵌套挂载点；
// 2) Compose 所属网络在目标机已存在同名且隔离或驱动不同时必须拦截；
// 3) 多轮重采期间容器换 ID 或网络隔离属性改变时，绝不沿用上一轮旧批准。
func TestPreflightHardeningExistingBindComposeNetAndRevalidation(t *testing.T) {
	t.Run("已有同名 local 绑定卷同样检查软链接和嵌套挂载", func(t *testing.T) {
		p := testPlan()
		p.Containers = append(p.Containers, bundle.PlanContainer{Name: "db", State: "running", Volumes: []string{"bindvol"}})
		p.Volumes = append(p.Volumes, bundle.PlanVolume{
			Name: "bindvol", Driver: "local", Bytes: 1 << 20,
			Opts: map[string]string{"type": "none", "o": "bind", "device": "/srv/dbdata"},
		})
		tg := testTarget()
		tg.Volumes["bindvol"] = &docker.Volume{Name: "bindvol", Driver: "local", Options: map[string]string{"type": "none", "o": "bind", "device": "/srv/dbdata"}}
		tg.Link = func(path string) string {
			if path == "/srv/dbdata" {
				return "/mnt/other"
			}
			return ""
		}
		if i := find(Evaluate(p, tg, &Decisions{}, Options{}), "bind_link"); i == nil || i.Level != Stop {
			t.Fatalf("已有同名 local 绑定卷的软链接必须 Stop：%+v", i)
		}
		tg.Link = func(string) string { return "" }
		tg.MountsUnder = func(path string) ([]string, error) {
			if path == "/srv/dbdata" {
				return []string{"/srv/dbdata/subdisk"}, nil
			}
			return nil, nil
		}
		if i := find(Evaluate(p, tg, &Decisions{}, Options{}), "nested_mount"); i == nil || i.Level != Stop {
			t.Fatalf("已有同名 local 绑定卷的嵌套挂载必须 Stop：%+v", i)
		}
	})

	t.Run("Compose 网络在目标机已存在且隔离或驱动不同时必须拦截", func(t *testing.T) {
		p := testPlan()
		p.Containers = []bundle.PlanContainer{{Name: "site-web-1", Project: "site", State: "running", Image: "nginx:1", Networks: []bundle.PlanNetAddr{{Name: "site_internal"}}}}
		p.Projects = []bundle.PlanProject{{Name: "site", WorkingDir: "/srv/site", Services: []string{"web"}}}
		p.Networks = []bundle.PlanNetwork{{Name: "site_internal", Driver: "bridge", Internal: true, Compose: true, Project: "site", Subnets: []string{"172.20.0.0/16"}}}

		tg := testTarget()
		tg.Networks["site_internal"] = TargetNetwork{Driver: "bridge", Internal: false, Subnets: []string{"172.22.0.0/16"}}
		if i := find(Evaluate(p, tg, &Decisions{}, Options{}), "network_isolation"); i == nil || i.Level != Ask || i.Project != "site" {
			t.Fatalf("Compose 同名网络隔离不一致必须报 network_isolation：%+v", i)
		}
		auto := &Runner{Screen: ui.New(io.Discard, false, nil), Prompt: ui.NewPrompter(nil, io.Discard), Auto: true,
			Collect: func() (*Target, error) { return tg, nil }}
		if _, err := auto.Run(p, &Decisions{}, Options{}); err == nil {
			t.Fatal("--yes 绝不能静默放行 Compose 网络隔离降级")
		}
		// 隔离与驱动都一致时，仅自动网段不同不应误报拦截
		tg.Networks["site_internal"] = TargetNetwork{Driver: "bridge", Internal: true, Subnets: []string{"172.22.0.0/16"}}
		if i := find(Evaluate(p, tg, &Decisions{}, Options{}), "network_mismatch"); i != nil {
			t.Fatalf("同驱动同隔离的已有 Compose 网络不应误报网段冲突：%+v", i)
		}
	})

	t.Run("多轮预检期间容器换 ID 或网络隔离改变时吊销旧批准", func(t *testing.T) {
		p := testPlan()
		p.Containers = []bundle.PlanContainer{{Name: "web", State: "running", Image: "nginx:1", Networks: []bundle.PlanNetAddr{{Name: "appnet"}}}}
		p.Networks = []bundle.PlanNetwork{{Name: "appnet", Driver: "bridge", Internal: true, Subnets: []string{"172.20.0.0/16"}}}

		rounds := 0
		r1 := &Runner{Screen: ui.New(io.Discard, false, nil), Prompt: ui.NewPrompter(strings.NewReader("1\n"), io.Discard),
			Collect: func() (*Target, error) {
				rounds++
				tg := testTarget()
				id := "id-A"
				if rounds > 1 {
					id = "id-B"
				}
				tg.Containers["web"] = TargetContainer{ID: id, State: "running"}
				return tg, nil
			}}
		if _, err := r1.Run(p, &Decisions{}, Options{}); err == nil {
			t.Fatal("首轮确认替换 id-A 后次轮变成 id-B 时必须重新确认而非直接通过")
		}

		netRounds := 0
		r2 := &Runner{Screen: ui.New(io.Discard, false, nil), Prompt: ui.NewPrompter(nil, io.Discard), Auto: true,
			Collect: func() (*Target, error) {
				netRounds++
				tg := testTarget()
				tg.Networks["appnet"] = TargetNetwork{Driver: "bridge", Internal: netRounds == 1, Subnets: []string{"172.22.0.0/16"}}
				return tg, nil
			}}
		if _, err := r2.Run(p, &Decisions{}, Options{}); err == nil {
			t.Fatal("首轮自动同意普通网段复用后次轮隔离变 false 时，--yes 必须拦截")
		}
	})
}

// 远端/外部共享卷（如 NFS）：--yes 绝不能静默放行，只有用户人工明确选择“仅挂载原存储、不写回旧快照”后才进入 AttachVolumes。
func TestRemoteVolumeManualOnly(t *testing.T) {
	p := testPlan()
	p.Containers[0].Volumes = []string{"nfsvol"}
	p.Volumes = []bundle.PlanVolume{{Name: "nfsvol", Driver: "local", Opts: map[string]string{"type": "nfs", "o": "addr=10.0.0.1,rw", "device": ":/export/orders"}}}
	tg := testTarget()
	auto := &Runner{Screen: ui.New(io.Discard, false, nil), Prompt: ui.NewPrompter(nil, io.Discard), Auto: true,
		Collect: func() (*Target, error) { return tg, nil }}
	d := &Decisions{}
	if _, err := auto.Run(p, d, Options{}); err == nil || d.AttachVolume("nfsvol") {
		t.Fatalf("--yes 绝不能静默放行远端共享卷：err=%v attach=%v", err, d.AttachVolume("nfsvol"))
	}
	ask := &Runner{Screen: ui.New(io.Discard, false, nil), Prompt: ui.NewPrompter(strings.NewReader("2\n"), io.Discard),
		Collect: func() (*Target, error) { return tg, nil }}
	d = &Decisions{}
	if _, err := ask.Run(p, d, Options{}); err != nil || !d.AttachVolume("nfsvol") {
		t.Fatalf("用户明确选择仅挂载原存储后应记入 AttachVolumes：err=%v attach=%v", err, d.AttachVolume("nfsvol"))
	}
}

// 默认工作目录所在盘空间不足时，Runner.AutoWorkdir 应静默切换到大盘并重新检查通过：不弹窗、不报警告。
func TestRunnerAutoWorkdirSwitchesSilently(t *testing.T) {
	p := testPlan()
	p.Sizes.Bundle = 1 << 30
	p.Sizes.Volumes = 1 << 30
	tg := testTarget()
	tg.DockerRoot = "/mnt/nvme0n1-4/docker"
	tg.Disk = func(path string) (host.Disk, error) {
		if strings.HasPrefix(path, "/mnt/nvme0n1-4") {
			return host.Disk{Path: "/mnt/nvme0n1-4", Dev: 2, Total: 500 << 30, Free: 200 << 30}, nil
		}
		return host.Disk{Path: "/root/.dockhop", Dev: 1, Total: 2 << 30, Free: 500 << 20}, nil
	}
	var out bytes.Buffer
	runner := &Runner{
		Screen:  ui.New(&out, false, nil),
		Prompt:  ui.NewPrompter(nil, io.Discard), // 非交互：若弹窗提问会直接失败
		Collect: func() (*Target, error) { return tg, nil },
		AutoWorkdir: func(*bundle.Plan, *Target, *Result) string {
			return "/mnt/nvme0n1-4/.dockhop-work"
		},
	}
	d := &Decisions{}
	if _, err := runner.Run(p, d, Options{BaseDir: "/root/.dockhop/work", Home: "/root/.dockhop"}); err != nil {
		t.Fatalf("自动切大盘后应静默通过预检：%v", err)
	}
	if d.Workdir != "/mnt/nvme0n1-4/.dockhop-work" {
		t.Fatalf("Decisions.Workdir = %q，应为 /mnt/nvme0n1-4/.dockhop-work", d.Workdir)
	}
	if runner.Raised() || out.Len() != 0 {
		t.Fatalf("静默换盘不应产生屏幕警告或提醒：raised=%v out=%q", runner.Raised(), out.String())
	}
	if HasHomeClash(&bundle.Plan{Binds: []bundle.PlanBind{{Path: "/mnt/nvme0n1-4/hermes"}}}, "/mnt/nvme0n1-4/.dockhop-work") {
		t.Fatal("同盘兄弟目录 .dockhop-work 不应判定为冲突")
	}
	if !HasHomeClash(&bundle.Plan{Binds: []bundle.PlanBind{{Path: "/mnt/nvme0n1-4"}}}, "/mnt/nvme0n1-4/.dockhop-work") {
		t.Fatal("挂载目录包含 .dockhop-work 时必须判定为冲突")
	}
}

// 手动更换下载目录时：拒绝根目录、系统目录前缀、与迁入目录重叠及无归属标记的 .dockhop-work，
// 接受安全父目录并规范为 <dir>/.dockhop-work（避免重复嵌套）。
func TestManualCustomWorkdirValidation(t *testing.T) {
	unownedParent := t.TempDir()
	if err := os.Mkdir(filepath.Join(unownedParent, ".dockhop-work"), 0o700); err != nil {
		t.Fatal(err)
	}
	safeParent := t.TempDir()

	p := testPlan()
	p.Binds = []bundle.PlanBind{{Path: "/opt/site", Bytes: 10 << 20}}
	p.Sizes.Bundle = 1 << 30
	tg := testTarget()
	tg.Disk = func(path string) (host.Disk, error) {
		if strings.HasPrefix(path, "/root/.dockhop") {
			return host.Disk{Path: "/root/.dockhop", Dev: 1, Total: 2 << 30, Free: 100 << 20}, nil
		}
		return host.Disk{Path: path, Dev: 2, Total: 100 << 30, Free: 50 << 30}, nil
	}

	// 依次输入：选 2（换目录）→ 无效路径 / → 系统前缀 /var/lib/docker → 重叠目录 /opt/site → 无归属目录 → 安全目录
	input := strings.Join([]string{"2", "/", "/var/lib/docker", "/opt/site", unownedParent, safeParent}, "\n") + "\n"
	runner := &Runner{
		Screen:  ui.New(io.Discard, false, nil),
		Prompt:  ui.NewPrompter(strings.NewReader(input), io.Discard),
		Collect: func() (*Target, error) { return tg, nil },
	}
	d := &Decisions{}
	if _, err := runner.Run(p, d, Options{BaseDir: "/root/.dockhop/work", Home: "/root/.dockhop"}); err != nil {
		t.Fatalf("输入安全目录后应通过预检：%v", err)
	}
	want := filepath.Join(safeParent, ".dockhop-work")
	if d.Workdir != want {
		t.Fatalf("Decisions.Workdir = %q，应为 %q", d.Workdir, want)
	}
}

// DH-02 综合边界测试：单盘放得下/放不下、分盘独立检查、多挂载不简单翻倍、跳过服务仍计解包不计目标副本、
// 已有卷回滚备份叠加峰值、未知容量磁盘不误报、以及自动换盘共用同一峰值计算。
func TestDiskBudgetPerDevicePeakScenarios(t *testing.T) {
	const gib = 1 << 30
	basePlan := func() *bundle.Plan {
		return &bundle.Plan{
			Source: testPlan().Source,
			Containers: []bundle.PlanContainer{{
				Name: "web", State: "running", Image: "nginx", Binds: []string{"/opt/site/uploads"},
			}},
			Images: []bundle.ImageFile{{File: "image-1", Bytes: 100 << 20, Size: 200 << 20}},
			Binds:  []bundle.PlanBind{{Path: "/opt/site/uploads", Bytes: 8 * gib}},
			Sizes:  bundle.PlanSizes{Binds: 8 * gib, Bundle: 2 * gib, Images: 200 << 20, ImageFiles: 100 << 20},
		}
	}
	opts := Options{Home: "/root/.dockhop", BaseDir: "/root/.dockhop/work"}

	// 1. 同盘 32 GiB 足够时通过。
	t.Run("same-disk-32g-ok", func(t *testing.T) {
		tg := testTarget()
		tg.Disk = func(string) (host.Disk, error) { return host.Disk{Path: "/", Dev: 1, Free: 32 * gib}, nil }
		res := Evaluate(basePlan(), tg, &Decisions{}, opts)
		if find(res, "disk_base") != nil || find(res, "disk_bind") != nil {
			t.Fatalf("32 GiB 同盘应当通过：%+v", res.Issues)
		}
	})

	// 2. 下载盘与目标盘分离：各自足够时通过；各自不足时精准指出对应磁盘。
	t.Run("split-disks", func(t *testing.T) {
		mkTarget := func(baseFree, dockerFree, bindFree uint64) *Target {
			tg := testTarget()
			tg.Disk = func(p string) (host.Disk, error) {
				switch {
				case strings.HasPrefix(p, "/opt/site"):
					return host.Disk{Path: "/data", Dev: 3, Free: bindFree}, nil
				case p == "/var/lib/docker":
					return host.Disk{Path: "/var/lib/docker", Dev: 2, Free: dockerFree}, nil
				default:
					return host.Disk{Path: "/", Dev: 1, Free: baseFree}, nil
				}
			}
			return tg
		}
		// 下载盘 12 GiB（需 10.1 GiB）、Docker 盘 1 GiB（需 200 MiB）、目标盘 9 GiB（需 8 GiB）→ 全通过。
		if res := Evaluate(basePlan(), mkTarget(12*gib, 1*gib, 9*gib), &Decisions{}, opts); len(res.Issues) != 0 {
			t.Fatalf("分盘各自充足时不应告警：%+v", res.Issues)
		}
		// 仅目标盘不足（6 GiB < 8 GiB）→ 只报 disk_bind。
		resBind := Evaluate(basePlan(), mkTarget(12*gib, 1*gib, 6*gib), &Decisions{}, opts)
		if find(resBind, "disk_bind") == nil || find(resBind, "disk_base") != nil {
			t.Fatalf("仅目标盘不足时应报 disk_bind：%+v", resBind.Issues)
		}
		// 仅下载盘不足（9 GiB < 10.1 GiB）→ 只报 disk_base。
		resBase := Evaluate(basePlan(), mkTarget(9*gib, 1*gib, 9*gib), &Decisions{}, opts)
		if find(resBase, "disk_base") == nil || find(resBase, "disk_bind") != nil {
			t.Fatalf("仅下载盘不足时应报 disk_base：%+v", resBase.Issues)
		}
	})

	// 3. 多个不同大小挂载目录同盘分批恢复：前一个分段释放后再解下一个，不统一乘二。
	t.Run("multi-binds-sequential-release", func(t *testing.T) {
		p := &bundle.Plan{
			Source: testPlan().Source,
			Containers: []bundle.PlanContainer{{
				Name: "web", State: "running", Image: "nginx", Binds: []string{"/opt/a", "/opt/b"},
			}},
			Binds: []bundle.PlanBind{
				{Path: "/opt/a", Bytes: 3 * gib},
				{Path: "/opt/b", Bytes: 7 * gib},
			},
			Sizes: bundle.PlanSizes{Bundle: 2 * gib, Binds: 10 * gib},
		}
		// 同盘峰值 = 2(bundle) + 10(unpacked) + max(3, 7) = 19 GiB，而不是 2 + 20 = 22 GiB。
		tg := testTarget()
		tg.Disk = func(string) (host.Disk, error) { return host.Disk{Path: "/", Dev: 1, Free: 20 * gib}, nil }
		if res := Evaluate(p, tg, &Decisions{}, opts); find(res, "disk_base") != nil {
			t.Fatalf("分批释放分段后 20 GiB 应足够（不应统一乘二算成 22 GiB）：need=%d issues=%+v", res.NeedBytes, res.Issues)
		}
		tg.Disk = func(string) (host.Disk, error) { return host.Disk{Path: "/", Dev: 1, Free: 18 * gib}, nil }
		if res := Evaluate(p, tg, &Decisions{}, opts); find(res, "disk_base") == nil {
			t.Fatalf("18 GiB 小于 19 GiB 峰值应报空间不足：need=%d", res.NeedBytes)
		}
	})

	// 4. 跳过部分服务：跳过目录不计目标副本，但迁移包内解开的分段仍占下载盘。
	t.Run("skip-service-bind", func(t *testing.T) {
		p := &bundle.Plan{
			Source: testPlan().Source,
			Containers: []bundle.PlanContainer{
				{Name: "big", State: "running", Image: "nginx", Binds: []string{"/opt/big"}},
				{Name: "small", State: "running", Image: "nginx", Binds: []string{"/opt/small"}},
			},
			Binds: []bundle.PlanBind{
				{Path: "/opt/big", Bytes: 6 * gib},
				{Path: "/opt/small", Bytes: 2 * gib},
			},
			Sizes: bundle.PlanSizes{Bundle: 2 * gib, Binds: 8 * gib},
		}
		tg := testTarget()
		tg.Disk = func(string) (host.Disk, error) { return host.Disk{Path: "/", Dev: 1, Free: 13 * gib}, nil }
		// 跳过 big：解包仍占 2+8=10 GiB，但只写 small(+2 GiB)=12 GiB ≤ 13 GiB（不跳过则需 16 GiB）。
		if res := Evaluate(p, tg, &Decisions{SkipContainers: []string{"big"}}, opts); find(res, "disk_base") != nil {
			t.Fatalf("跳过大目录后 13 GiB 应足够（需 12 GiB）：need=%d issues=%+v", res.NeedBytes, res.Issues)
		}
		// 若下载盘只剩 9 GiB，即使跳过全部写入目录，解开迁移包本身（10 GiB）仍会报 disk_base。
		tg.Disk = func(string) (host.Disk, error) { return host.Disk{Path: "/", Dev: 1, Free: 9 * gib}, nil }
		if res := Evaluate(p, tg, &Decisions{SkipContainers: []string{"big"}}, opts); find(res, "disk_base") == nil {
			t.Fatalf("包内仍会解开 10 GiB，9 GiB 必须报空间不足：need=%d", res.NeedBytes)
		}
	})

	// 5. 同盘叠加已有卷回滚备份 + 大目录恢复峰值。
	t.Run("volume-backup-plus-bind-peak", func(t *testing.T) {
		p := basePlan()
		p.Containers[0].Volumes = []string{"dbdata"}
		p.Volumes = []bundle.PlanVolume{{Name: "dbdata", Driver: "local", Bytes: 1 * gib}}
		p.Sizes.Volumes = 1 * gib
		tg := testTarget()
		tg.Volumes["dbdata"] = &docker.Volume{Name: "dbdata", Driver: "local"}
		tg.VolumeBytes = func(string) int64 { return 5 * gib }
		// 单盘：bundle(2) + unpacked(1+8) + image(0.2) + 卷备份留到提交(5) + 大目录恢复并发(8) = 24.2 GiB。
		tg.Disk = func(string) (host.Disk, error) { return host.Disk{Path: "/", Dev: 1, Free: 22 * gib}, nil }
		if res := Evaluate(p, tg, &Decisions{}, opts); find(res, "disk_base") == nil {
			t.Fatalf("叠加 5 GiB 卷回滚备份后 22 GiB 不足：need=%d", res.NeedBytes)
		}
		// WorkdirNeed 应与 Evaluate.NeedBytes 完全一致。
		if got := WorkdirNeed(p, tg, &Decisions{}, opts); got != Evaluate(p, tg, &Decisions{}, opts).NeedBytes {
			t.Fatalf("WorkdirNeed=%d 与 Evaluate.NeedBytes 不一致", got)
		}
	})

	// 6. 未知容量磁盘不误报空间不足；换盘可解决同盘空间不足。
	t.Run("unknown-disk-and-switch-workdir", func(t *testing.T) {
		tg := testTarget()
		tg.Disk = func(string) (host.Disk, error) { return host.Disk{}, fmt.Errorf("ramfs") }
		if res := Evaluate(basePlan(), tg, &Decisions{}, opts); find(res, "disk_base") != nil || find(res, "disk_bind") != nil {
			t.Fatalf("不报容量的文件系统不应误报空间不足：%+v", res.Issues)
		}
		// 同盘 14 GiB 不够，但换下载目录到 20 GiB 的二号盘后（原盘仅需 8.2 GiB，二号盘仅需 10.1 GiB）应通过。
		tg2 := testTarget()
		tg2.Disk = func(p string) (host.Disk, error) {
			if strings.HasPrefix(p, "/mnt/extra") {
				return host.Disk{Path: "/mnt/extra", Dev: 2, Free: 20 * gib}, nil
			}
			return host.Disk{Path: "/", Dev: 1, Free: 14 * gib}, nil
		}
		runner := &Runner{
			Screen:      ui.New(io.Discard, false, nil),
			Prompt:      ui.NewPrompter(nil, io.Discard),
			Collect:     func() (*Target, error) { return tg2, nil },
			AutoWorkdir: func(*bundle.Plan, *Target, *Result) string { return "/mnt/extra/.dockhop-work" },
		}
		d := &Decisions{}
		if _, err := runner.Run(basePlan(), d, opts); err != nil {
			t.Fatalf("自动换到第二块盘后应当通过：err=%v", err)
		}
		if d.Workdir != "/mnt/extra/.dockhop-work" {
			t.Fatalf("Workdir=%q", d.Workdir)
		}
	})
}

// R-05：宿主机挂载在 NFS/CIFS 等网络共享存储上的目录、local 绑定卷与 Compose 项目目录必须拦截：
//   - bind_remote / volume_remote 绝不由 --yes 自动覆盖，人工选“保留”时从 WritesOf 移除；
//   - project_remote 直接 Stop，防止把多机共享的项目目录覆写成旧快照。
func TestRemoteHostMountProtection(t *testing.T) {
	t.Run("bind-on-nfs-blocks-auto-and-manual-keep-skips-write", func(t *testing.T) {
		p := testPlan()
		p.Containers = []bundle.PlanContainer{{Name: "media", State: "running", Binds: []string{"/mnt/nas/media"}}}
		p.Binds = []bundle.PlanBind{{Path: "/mnt/nas/media", Bytes: 1024}}
		tg := testTarget()
		tg.RemoteMount = func(path string) (string, string) {
			if strings.HasPrefix(path, "/mnt/nas") {
				return "nfs4", "/mnt/nas"
			}
			return "", ""
		}
		res := Evaluate(p, tg, &Decisions{}, Options{})
		i := find(res, "bind_remote")
		if i == nil || i.Level != Ask || i.Path != "/mnt/nas/media" {
			t.Fatalf("NFS 挂载目录应报 bind_remote Ask：%+v", res.Issues)
		}
		auto := &Runner{Screen: ui.New(io.Discard, false, nil), Prompt: ui.NewPrompter(nil, io.Discard), Auto: true,
			Collect: func() (*Target, error) { return tg, nil }}
		if _, err := auto.Run(p, &Decisions{}, Options{}); err == nil {
			t.Fatal("--yes 绝不能自动覆盖 NFS 挂载目录")
		}
		d := &Decisions{}
		ask := &Runner{Screen: ui.New(io.Discard, false, nil), Prompt: ui.NewPrompter(strings.NewReader("2\n"), io.Discard),
			Collect: func() (*Target, error) { return tg, nil }}
		if _, err := ask.Run(p, d, Options{}); err != nil {
			t.Fatalf("人工选保留共享目录应放行：%v", err)
		}
		if !d.KeepBind("/mnt/nas/media") {
			t.Fatalf("人工选保留后应记录 KeepBinds：%+v", d.KeepBinds)
		}
		if w := WritesOf(p, d, p.Containers); slices.Contains(w.Binds, "/mnt/nas/media") {
			t.Fatalf("KeepBinds 中的目录不应出现在 WritesOf.Binds：%+v", w.Binds)
		}
	})

	t.Run("local-bind-volume-on-cifs-and-project-on-nfs", func(t *testing.T) {
		p := testPlan()
		p.Containers = []bundle.PlanContainer{{Name: "site-web-1", Project: "site", State: "running", Volumes: []string{"shared"}}}
		p.Volumes = []bundle.PlanVolume{{Name: "shared", Driver: "local", Opts: map[string]string{"type": "none", "o": "bind", "device": "/mnt/smb/vol"}}}
		p.Projects = []bundle.PlanProject{{Name: "site", WorkingDir: "/mnt/nas/site"}}
		tg := testTarget()
		tg.RemoteMount = func(path string) (string, string) {
			switch {
			case strings.HasPrefix(path, "/mnt/smb"):
				return "cifs", "/mnt/smb"
			case strings.HasPrefix(path, "/mnt/nas"):
				return "nfs", "/mnt/nas"
			}
			return "", ""
		}
		res := Evaluate(p, tg, &Decisions{}, Options{})
		if vi := find(res, "volume_remote"); vi == nil || vi.Level != Ask || vi.Volume != "shared" {
			t.Fatalf("CIFS 上的 local 绑定卷应报 volume_remote Ask：%+v", res.Issues)
		}
		if pi := find(res, "project_remote"); pi == nil || pi.Level != Stop || pi.Project != "site" {
			t.Fatalf("NFS 上的 Compose 项目目录应报 project_remote Stop：%+v", res.Issues)
		}
	})
}

// R-12：Docker /system/df 对 local 绑定卷返回 0/缺失时，volumeBytes 回退扫描本地目录真实占用；
// 同时新建 local 绑定卷命中已存在的宿主机 device 目录时，磁盘估算计入 PathBytes 回滚备份空间。
func TestTargetLocalBindVolumeDiskBackupEstimate(t *testing.T) {
	const gib = 1 << 30
	dir := t.TempDir()
	dataFile := filepath.Join(dir, "payload.bin")
	if err := os.WriteFile(dataFile, make([]byte, 64<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := localDirBytes(context.Background(), dir); got <= 0 {
		t.Fatalf("localDirBytes 应统计非空本地目录大小，实际 %d", got)
	}

	p := &bundle.Plan{
		Source:     testPlan().Source,
		Containers: []bundle.PlanContainer{{Name: "db", State: "running", Image: "postgres", Volumes: []string{"pgbind"}}},
		Volumes:    []bundle.PlanVolume{{Name: "pgbind", Driver: "local", Opts: map[string]string{"type": "none", "o": "bind", "device": "/srv/pgbind"}, Bytes: 1 * gib}},
		Sizes:      bundle.PlanSizes{Bundle: 1 * gib, Volumes: 1 * gib},
	}
	tg := testTarget()
	tg.Exists = func(path string) bool { return path == "/srv/pgbind" }
	tg.HasContent = func(path string) bool { return path == "/srv/pgbind" }
	tg.PathBytes = func(path string) int64 {
		if path == "/srv/pgbind" {
			return 6 * gib
		}
		return -1
	}
	// 同盘需计入：bundle(1) + unpacked(1) + 已有 device 回滚备份(6) + 卷恢复并发(1) = 9 GiB，给 7 GiB 必须报空间不足。
	tg.Disk = func(string) (host.Disk, error) { return host.Disk{Path: "/", Dev: 1, Free: 7 * gib}, nil }
	res := Evaluate(p, tg, &Decisions{}, Options{Home: "/root/.dockhop", BaseDir: "/root/.dockhop/work"})
	if find(res, "disk_base") == nil {
		t.Fatalf("新建 local 绑定卷覆盖已有 device 目录时应计入 6 GiB 回滚备份预算：need=%d issues=%+v", res.NeedBytes, res.Issues)
	}
}
