package spec

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lx969788249/dockhop/internal/docker"
)

func TestIsSystemPath(t *testing.T) {
	yes := []string{
		"/etc/localtime", "/proc/1/fd", "/var/run/docker.sock", "/run/user/1000", "/", "/opt", "/etc/",
		"/home/user/.docker/run/docker.sock", "/etc/ssh/sshd_config", "/etc/sudoers.d/app", "/etc/cron.d/job",
		"/var/spool/cron/crontabs/root", "/root/.ssh/authorized_keys", "/usr/local/bin/evil", "/etc/ld.so.preload",
	}
	no := []string{"/opt/app", "/srv/data", "/etc/nginx", "/etc/letsencrypt", "/home/user/data", "/var/lib/mysql", "/runner", "/procfs"}
	for _, p := range yes {
		if !IsSystemPath(p) {
			t.Errorf("%s 应算宿主机系统路径", p)
		}
	}
	for _, p := range no {
		if IsSystemPath(p) {
			t.Errorf("%s 不应算宿主机系统路径", p)
		}
	}
	if IsSystemPrefix("/root") || IsSystemPrefix("/opt") {
		t.Error("精确匹配的大目录不应算系统敏感前缀（允许共享项目目录模式）")
	}
	if !IsSystemPrefix("/etc/cron.d/job") || !IsSystemPrefix("/root/.ssh") {
		t.Error("高危系统安全前缀必须被 IsSystemPrefix 拦截")
	}
}

func TestPathsOverlap(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"/srv/app", "/srv/app/data", true},
		{"/srv/app/", "/srv/app", true},
		{"/srv/app", "/srv/application", false},
		{"/srv/a", "/srv/b", false},
		{"/", "/x", true},
	}
	for _, c := range cases {
		if got := PathsOverlap(c.a, c.b); got != c.want {
			t.Errorf("PathsOverlap(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

func TestDependencies(t *testing.T) {
	var c docker.Container
	c.HostConfig.NetworkMode = "container:vpn"
	c.HostConfig.PidMode = "host"
	c.HostConfig.IpcMode = "container:0123456789ab"
	c.HostConfig.Links = []string{"/db:/web/database"}
	c.HostConfig.VolumesFrom = []string{"data:ro", "cache"}
	want := []string{"vpn", "0123456789ab", "db", "data", "cache"}
	if got := Dependencies(&c); !reflect.DeepEqual(got, want) {
		t.Fatalf("Dependencies = %v，期望 %v", got, want)
	}
}

func TestLayerChanges(t *testing.T) {
	// 只有父目录因为子项变化被标记、运行时目录、Docker 管理的文件、挂载点：不算改动。
	quiet := []docker.Change{
		{Path: "/var", Kind: 0}, {Path: "/var/run", Kind: 0}, {Path: "/var/run/nginx.pid", Kind: 1},
		{Path: "/tmp/x", Kind: 1}, {Path: "/root/.cache/pip", Kind: 1}, {Path: "/etc", Kind: 0}, {Path: "/etc/hosts", Kind: 0},
		{Path: "/srv", Kind: 1}, {Path: "/srv/data", Kind: 1}, // 新版 Docker 为挂载 /srv/data 创建的目录
	}
	if WritableChanged(quiet, []string{"/srv/data"}) {
		t.Error("只有运行时文件和挂载点时不应算改动")
	}
	keep, deleted := LayerChanges(append(quiet,
		docker.Change{Path: "/etc/app.conf", Kind: 0},
		docker.Change{Path: "/opt/tool", Kind: 1}, docker.Change{Path: "/opt/tool/bin", Kind: 1}, docker.Change{Path: "/opt/tool/bin/x", Kind: 1},
		docker.Change{Path: "/srv/notes.txt", Kind: 1},
		docker.Change{Path: "/usr/share/doc", Kind: 2}, docker.Change{Path: "/usr/share/doc/a", Kind: 2},
	), []string{"/srv/data"})
	if strings.Join(keep, ",") != "/etc/app.conf,/opt/tool,/srv/notes.txt" {
		t.Errorf("新增和修改：%v", keep)
	}
	if strings.Join(deleted, ",") != "/usr/share/doc" {
		t.Errorf("删除：%v", deleted)
	}
	// 镜像里本来没有 /sbin：--init 时 Docker 新建了 /sbin 来放 docker-init（实测 cdt-monitor）。
	if WritableChanged([]docker.Change{{Path: "/sbin", Kind: 1}, {Path: "/sbin/docker-init", Kind: 1}}, nil) {
		t.Error("为 docker-init 新建的 /sbin 不算改动")
	}
	keep, _ = LayerChanges([]docker.Change{{Path: "/sbin", Kind: 1}, {Path: "/sbin/docker-init", Kind: 1}, {Path: "/sbin/mytool", Kind: 1}}, nil)
	if strings.Join(keep, ",") != "/sbin/mytool" {
		t.Errorf("/sbin 里用户自己加的文件仍要迁移：%v", keep)
	}
	// 普通业务目录名以 /proc、/sys、/dev 开头（例如 /processing、/system-data）不能被误判成内核伪文件系统。
	// 同时验证 topmost 在 ASCII 中 '-' < '/' 场景下（/orders、/orders-cache、/orders/record）不重复打包子路径。
	keep, _ = LayerChanges([]docker.Change{
		{Path: "/proc/1/fd", Kind: 1},
		{Path: "/sys/fs/cgroup", Kind: 1},
		{Path: "/processing/order.json", Kind: 1},
		{Path: "/system-data/state.db", Kind: 1},
		{Path: "/orders", Kind: 1},
		{Path: "/orders-cache", Kind: 1},
		{Path: "/orders/record", Kind: 1},
		{Path: "/orders/sub/item", Kind: 1},
	}, nil)
	if want := "/orders,/orders-cache,/processing/order.json,/system-data/state.db"; strings.Join(keep, ",") != want {
		t.Errorf("业务目录和祖先去重结果不对：%v，期望 %s", keep, want)
	}
}

func TestPanelAndSwarm(t *testing.T) {
	var c docker.Container
	c.Config.Image = "moelin/1Panel:latest"
	if !IsPanelContainer(&c) {
		t.Error("1Panel 镜像应识别为面板容器")
	}
	// 1Panel 商店装的应用（如 1panel/openresty、挂载 /opt/1panel/apps/...）是用户业务容器，不是面板自身。
	for _, tc := range []struct {
		name, img, mount string
		want             bool
	}{
		{"1panel/1panel", "1panel/1panel:v1", "", true},
		{"1panel/openresty", "1panel/openresty:1.21", "", false},
		{"1panel/php", "1panel/php:8.2", "", false},
		{"挂载 /opt/1panel/apps", "halo:2", "/opt/1panel/apps/halo/data", false},
		{"挂载 /opt/1panel/www", "nginx:1.27", "/opt/1panel/www/sites", false},
		{"挂载 /opt/1panel/db", "alpine", "/opt/1panel/db/1Panel.db", true},
		{"宝塔面板", "btpanel/baota:latest", "", true},
	} {
		var x docker.Container
		x.Config.Image = tc.img
		if tc.mount != "" {
			x.Mounts = []docker.Mount{{Source: tc.mount}}
		}
		if got := IsPanelContainer(&x); got != tc.want {
			t.Errorf("%s：IsPanelContainer = %v，应为 %v", tc.name, got, tc.want)
		}
	}
	if !IsSwarmTask(map[string]string{"com.docker.swarm.service.id": "x"}) || IsSwarmTask(nil) {
		t.Error("Swarm 标签识别不对")
	}
	if !IsAnonymousVolume("3977206abb71f8aa4677d89b605e71e99ae3db6773688b6f62e61fbbadf9c34c") || IsAnonymousVolume("site_data") {
		t.Error("匿名卷识别不对")
	}
}

// 迁出、迁入共用的“谁在用这些数据”。迁出看谁在打包期间还可能改动数据：只读挂载的改不了，不算（以前也
// 要停下，挂着上级目录的 --rm 容器会让整次迁出被拒）；挂着 /srv 这种系统目录、而要打包的就在里面的，
// 照样能写进去，要算（以前跳过）。迁入看谁在用要被换掉的数据：只读的也在用。
func TestWritesAndUsesData(t *testing.T) {
	var c docker.Container
	c.Mounts = []docker.Mount{
		{Type: "volume", Name: "rw-vol", RW: true},
		{Type: "volume", Name: "ro-vol"},
		{Type: "bind", Source: "/srv", RW: true},
		{Type: "bind", Source: "/opt/apps"},
	}
	for _, x := range []struct {
		name          string
		vols          map[string]bool
		paths         []string
		writes, using bool
	}{
		{"可写的数据卷", map[string]bool{"rw-vol": true}, nil, true, true},
		{"只读的数据卷", map[string]bool{"ro-vol": true}, nil, false, true},
		{"可写地挂着系统目录，要打包的在里面", nil, []string{"/srv/app"}, true, true},
		{"只读地挂着上级目录", nil, []string{"/opt/apps/blog"}, false, true},
		{"不相干", map[string]bool{"other": true}, []string{"/data/x"}, false, false},
	} {
		if got := WritesData(&c, x.vols, x.paths, nil); got != x.writes {
			t.Errorf("%s：WritesData = %v", x.name, got)
		}
		if got := UsesData(&c, x.vols, x.paths, nil); got != x.using {
			t.Errorf("%s：UsesData = %v", x.name, got)
		}
	}

	// 本地绑定卷（o=bind 与 o=rbind）与直接 bind 挂载同一目录时，双向都要识别为共用数据。
	volPaths := LocalBindPaths([]docker.VolumeSummary{
		{Name: "bind-vol", Driver: "local", Options: map[string]string{"type": "none", "o": "bind", "device": "/srv/shared"}},
		{Name: "rbind-vol", Driver: "local", Options: map[string]string{"type": "none", "o": "ro,rbind", "device": "/srv/rshared"}},
	})
	viaBindVol := docker.Container{Mounts: []docker.Mount{{Type: "volume", Name: "bind-vol", RW: true}}}
	if !WritesData(&viaBindVol, nil, []string{"/srv/shared/sub"}, volPaths) {
		t.Error("容器通过 local 绑定卷挂载与目标目录重叠时，WritesData 应返回 true")
	}
	if !UsesData(&viaBindVol, nil, []string{"/srv/shared"}, volPaths) {
		t.Error("容器通过 local 绑定卷挂载与目标目录重叠时，UsesData 应返回 true")
	}
	viaRbindVol := docker.Container{Mounts: []docker.Mount{{Type: "volume", Name: "rbind-vol", RW: true}}}
	if !WritesData(&viaRbindVol, nil, []string{"/srv/rshared/data"}, volPaths) {
		t.Error("容器通过 o=rbind 本地绑定卷挂载与目标目录重叠时，WritesData 应返回 true")
	}
}

func TestIsRemoteVolumeAndLayerParentDirs(t *testing.T) {
	if IsRemoteVolume("local", nil) {
		t.Error("普通本地卷不应判定为远端共享卷")
	}
	if IsRemoteVolume("local", map[string]string{"type": "none", "o": "bind", "device": "/srv/data"}) {
		t.Error("本地 bind 卷不应判定为远端共享卷")
	}
	if !IsRemoteVolume("local", map[string]string{"type": "nfs", "o": "addr=10.0.0.1,rw", "device": ":/export"}) {
		t.Error("local NFS 卷应判定为远端共享卷")
	}
	if !IsRemoteVolume("ceph", nil) {
		t.Error("非 local 插件卷应判定为远端共享卷")
	}

	changes := []docker.Change{
		{Path: "/app", Kind: 0},
		{Path: "/app/data", Kind: 0},
		{Path: "/app/data/order.json", Kind: 1},
		{Path: "/tmp/scratch", Kind: 1},
	}
	keep, _ := LayerChanges(changes, nil)
	if strings.Join(keep, ",") != "/app/data/order.json" {
		t.Fatalf("keep=%v", keep)
	}
	dirs := LayerParentDirs(changes, nil)
	if strings.Join(dirs, ",") != "/app/data,/app" {
		t.Fatalf("LayerParentDirs 应按深层优先返回被跳过的 Kind=0 父目录，实际：%v", dirs)
	}
}
