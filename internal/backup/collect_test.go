package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/lx969788249/dockhop/internal/compose"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/docker/dockertest"
	"github.com/lx969788249/dockhop/internal/ui"
)

func TestDriftReason(t *testing.T) {
	str := func(s string) *string { return &s }
	var c docker.Container
	c.Config.Image = "nginx:1.27"
	c.Config.Env = []string{"PATH=/usr/bin", "MODE=prod", "FROM_FILE=yes"}
	same := compose.Service{Image: "nginx:1.27", Environment: map[string]*string{"MODE": str("prod"), "FROM_FILE": str("yes"), "PASSTHROUGH": nil}}
	if why := driftReason(same, &c); why != "" {
		t.Errorf("没有改动时不应报告：%s", why)
	}
	changed := compose.Service{Image: "nginx:1.27", Environment: map[string]*string{"MODE": str("dev"), "NEW": str("1")}}
	if why := driftReason(changed, &c); why != "环境变量 MODE、NEW" {
		t.Errorf("环境变量不同应报告：%q", why)
	}
	if why := driftReason(compose.Service{Image: "nginx:1.29"}, &c); why != "镜像 nginx:1.27 → nginx:1.29" {
		t.Errorf("镜像不同应报告：%q", why)
	}
	// 运行容器挂着匿名卷或卷 A，而 Compose 文件已改为挂外部命名卷或卷 B：必须报挂载漂移。
	anon := strings.Repeat("a", 64)
	c.Mounts = []docker.Mount{
		{Type: "volume", Name: anon, Destination: "/state"},
		{Type: "volume", Name: "proj_vol_a", Destination: "/data"},
	}
	sameMounts := compose.Service{
		Image: "nginx:1.27",
		Volumes: []compose.VolumeMount{
			{Type: "volume", Target: "/state"},
			{Type: "volume", Source: "vol_a", Volume: "proj_vol_a", Target: "/data"},
		},
	}
	if why := driftReason(sameMounts, &c); why != "" {
		t.Errorf("挂载一致时不应报告：%q", why)
	}
	anonToNamed := compose.Service{
		Image:   "nginx:1.27",
		Volumes: []compose.VolumeMount{{Type: "volume", Source: "ext", Volume: "audit-existing-data", Target: "/state"}},
	}
	if why := driftReason(anonToNamed, &c); !strings.Contains(why, "/state") || !strings.Contains(why, "audit-existing-data") {
		t.Errorf("匿名卷改外部命名卷必须报漂移：%q", why)
	}
	volAToB := compose.Service{
		Image:   "nginx:1.27",
		Volumes: []compose.VolumeMount{{Type: "volume", Source: "vol_b", Volume: "proj_vol_b", Target: "/data"}},
	}
	if why := driftReason(volAToB, &c); !strings.Contains(why, "/data") || !strings.Contains(why, "proj_vol_b") {
		t.Errorf("命名卷 A 改 B 必须报漂移：%q", why)
	}
}

// 菜单里不能选的容器也要算进共用数据的检查：docker compose run 的临时容器正在写选中的
// 容器的卷时，打包时要一起临时停止；Swarm 服务的容器停不住（会被马上重新创建），只能取消。
func TestSharedWritersIncludeUnlisted(t *testing.T) {
	for label, want := range map[string]string{`"com.docker.compose.oneoff":"True"`: "停止", `"com.docker.swarm.service.id":"s1","com.docker.swarm.service.name":"jobs"`: "取消"} {
		fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
			switch r.URL.Path {
			case "/containers/json":
				io.WriteString(w, `[{"Id":"web-id","Names":["/web"]},{"Id":"writer-id","Names":["/writer"]}]`)
			case "/containers/web-id/json":
				io.WriteString(w, `{"Id":"web-id","Name":"/web","Image":"sha256:img","Config":{"Image":"alpine"},"State":{"Running":true},"Mounts":[{"Type":"volume","Name":"data","Destination":"/data","RW":true}]}`)
			case "/containers/writer-id/json":
				io.WriteString(w, `{"Id":"writer-id","Name":"/writer","Image":"sha256:img","Config":{"Image":"alpine","Labels":{`+label+`}},"State":{"Running":true},"Mounts":[{"Type":"volume","Name":"data","Destination":"/data","RW":true}]}`)
			case "/system/df":
				io.WriteString(w, `{"Volumes":[{"Name":"data","UsageData":{"Size":10}}]}`)
			case "/images/sha256:img/json":
				io.WriteString(w, `{"Id":"sha256:img","Size":100}`)
			case "/volumes":
				io.WriteString(w, `{"Volumes":[{"Name":"data","Driver":"local"}]}`)
			case "/volumes/data":
				io.WriteString(w, `{"Name":"data","Driver":"local"}`)
			default:
				http.NotFound(w, r)
			}
			return true
		})
		dc := fake.Client()
		var out bytes.Buffer
		s := ui.New(&out, false, nil)
		inv, err := buildInventory(context.Background(), dc, s)
		if err != nil {
			t.Fatal(err)
		}
		col, err := collect(context.Background(), dc, nil, inv, &selection{units: inv.units, items: inv.units[0].items}, "", s)
		switch {
		case want == "停止" && (err != nil || len(col.shared) != 1 || col.shared[0].name() != "writer"):
			t.Errorf("临时容器应一起停止：%v", err)
		case want == "取消" && (!errors.Is(err, errUnstoppable) || !strings.Contains(ui.HintOf(err), "docker service scale jobs=0")):
			t.Errorf("Swarm 服务的容器应取消，建议里给出缩到 0 的命令：%v（建议：%s）", err, ui.HintOf(err))
		}
	}
}

// 打包 Compose 项目目录和项目目录外的文件时，没选中、正在运行、挂载着它们的容器也要一起临时停止：
// 以前只比较数据卷和挂载目录，它们在打包的时候还在写，迁过去的数据前后对不上。
func TestSharedWritersIncludeProjectFiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "app")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "compose.yml"), []byte("services:\n  web:\n    image: alpine\n    env_file: ../shared.env\n"), 0o644)
	os.WriteFile(filepath.Join(root, "shared.env"), []byte("A=1\n"), 0o644)
	os.MkdirAll(filepath.Join(root, "elsewhere"), 0o755)
	labels := `{"com.docker.compose.project":"app","com.docker.compose.service":"web","com.docker.compose.project.working_dir":` +
		strconv.Quote(dir) + `,"com.docker.compose.project.config_files":` + strconv.Quote(filepath.Join(dir, "compose.yml")) + `}`
	bind := func(src string) string {
		return `"Mounts":[{"Type":"bind","Source":` + strconv.Quote(src) + `,"Destination":"/x","RW":true}]`
	}
	containers := map[string]string{
		"web":       `"Config":{"Image":"alpine","Labels":` + labels + `}`,
		"sidecar":   `"Config":{"Image":"alpine"},` + bind(dir),
		"envreader": `"Config":{"Image":"alpine"},` + bind(filepath.Join(root, "shared.env")),
		"other":     `"Config":{"Image":"alpine"},` + bind(filepath.Join(root, "elsewhere")),
		// 只读地挂着项目的上级目录（例如监控）：改不了数据，不用停。
		"monitor": `"Config":{"Image":"alpine"},"Mounts":[{"Type":"bind","Source":` + strconv.Quote(root) + `,"Destination":"/host","RW":false}]`,
	}
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		p := r.URL.Path
		switch {
		case p == "/containers/json":
			var list []string
			for name := range containers {
				list = append(list, `{"Id":"`+name+`-id","Names":["/`+name+`"]}`)
			}
			io.WriteString(w, "["+strings.Join(list, ",")+"]")
		case strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "-id/json"):
			name := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "-id/json")
			io.WriteString(w, `{"Id":"`+name+`-id","Name":"/`+name+`","Image":"sha256:img","State":{"Running":true},`+containers[name]+`}`)
		case p == "/system/df":
			io.WriteString(w, `{}`)
		case p == "/images/sha256:img/json":
			io.WriteString(w, `{"Id":"sha256:img","Size":100}`)
		case p == "/volumes":
			io.WriteString(w, `{"Volumes":[]}`)
		default:
			http.NotFound(w, r)
		}
		return true
	})
	dc := fake.Client()
	var out bytes.Buffer
	s := ui.New(&out, false, nil)
	inv, err := buildInventory(context.Background(), dc, s)
	if err != nil {
		t.Fatal(err)
	}
	var app *unit
	for _, u := range inv.units {
		if u.project == "app" {
			app = u
		}
	}
	if app == nil {
		t.Fatalf("没认出 Compose 项目：%+v", inv.units)
	}
	col, err := collect(context.Background(), dc, nil, inv, &selection{units: []*unit{app}, items: app.items}, "", s)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	var names []string
	for _, it := range col.shared {
		names = append(names, it.name())
	}
	slices.Sort(names)
	if got := strings.Join(names, " "); got != "envreader sidecar" {
		t.Errorf("要一起停的：%q，应为挂载着项目目录和项目外的文件的 envreader sidecar", got)
	}
}

// 项目目录在共享/系统目录（如 /root）时，只打包配置声明的文件（不打包 .ssh 等无关文件），
// hostRoots / hostPaths 也只含这些文件，不会牵连同目录下挂载其他子目录的容器。
func TestCollectProjectSharedDirOnlyPacksDeclared(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, ".ssh"), 0o700)
	os.WriteFile(filepath.Join(dir, ".ssh", "authorized_keys"), []byte("ssh-ed25519 AAAA\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "compose.yml"), []byte("services:\n  web:\n    image: alpine\n    env_file: ./app.env\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "app.env"), []byte("K=1\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "unrelated.bin"), bytes.Repeat([]byte("z"), 4096), 0o644)

	u := &unit{project: "app", workingDir: dir, files: []string{filepath.Join(dir, "compose.yml")}}
	var out bytes.Buffer
	s := ui.New(&out, false, nil)
	p := &projectInfo{u: u}
	cp := compose.Project{Name: u.project, WorkingDir: dir, Files: u.files}
	if err := collectSharedProjectFiles(context.Background(), p, cp, dir, nil, s); err != nil {
		t.Fatal(err)
	}
	if !p.sharedDir {
		t.Fatal("应标记为 sharedDir")
	}
	col := &collected{projects: []*projectInfo{p}}
	roots := col.hostRoots()
	if len(roots) != 1 {
		t.Fatalf("hostRoots 应有 1 项：%+v", roots)
	}
	want := []string{filepath.Join(dir, "app.env"), filepath.Join(dir, "compose.yml")}
	if !slices.Equal(roots[0].paths, want) {
		t.Errorf("只应打包项目声明的文件：\n实际 %v\n期望 %v", roots[0].paths, want)
	}
	if p.dirBytes >= 4096 {
		t.Errorf("估算大小不应包含无关文件：%d", p.dirBytes)
	}
	if !strings.Contains(out.String(), "只打包配置里用到的文件") {
		t.Errorf("应提醒用户只打包配置里用到的文件：\n%s", out.String())
	}
}

// 容器直接挂载宿主机上的自定义 Unix socket（如 php-fpm.sock）时，不能当普通绑定文件打包：
// hostTar 会跳过 socket、产出空 tar 被迁入校验拒绝。应归为只重建挂载不迁内容（systemOnly）。
func TestCollectSkipsUnixSocketBind(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "app.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/containers/json":
			io.WriteString(w, `[{"Id":"web-id","Names":["/web"]}]`)
		case "/containers/web-id/json":
			io.WriteString(w, `{"Id":"web-id","Name":"/web","Image":"sha256:img","Config":{"Image":"alpine"},"State":{"Running":true},"Mounts":[{"Type":"bind","Source":`+strconv.Quote(sock)+`,"Destination":"/run/app.sock","RW":true}]}`)
		case "/system/df":
			io.WriteString(w, `{}`)
		case "/images/sha256:img/json":
			io.WriteString(w, `{"Id":"sha256:img","Size":100}`)
		case "/volumes":
			io.WriteString(w, `{"Volumes":[]}`)
		default:
			http.NotFound(w, r)
		}
		return true
	})
	var out bytes.Buffer
	s := ui.New(&out, false, nil)
	inv, err := buildInventory(context.Background(), fake.Client(), s)
	if err != nil {
		t.Fatal(err)
	}
	col, err := collect(context.Background(), fake.Client(), nil, inv, &selection{units: inv.units, items: inv.units[0].items}, "", s)
	if err != nil {
		t.Fatal(err)
	}
	if len(col.binds) != 0 || !slices.Contains(col.systemOnly, sock) {
		t.Errorf("Unix socket 挂载应跳过打包、放进 systemOnly：binds=%+v systemOnly=%v", col.binds, col.systemOnly)
	}
}

// 从读容器到停机，中间可能隔了好一会儿（选菜单、回答问题）。这期间和这次迁出有关的容器启动、停下、
// 暂停、被重建，或者新建了共用数据的容器，就不能按读的时候的样子停机打包：新启动的共用数据的容器
// 没停下，打包时它还在写；已经停下的容器打包完会被启动起来。停机之前再看一次，有变化就停下，什么都
// 不动；和这次迁出无关的容器怎么变都不管。
func TestRecheckBeforeStop(t *testing.T) {
	vol := `,"Mounts":[{"Type":"volume","Name":"data","Destination":"/data","RW":true}]`
	type ctr struct{ id, state, mounts string }
	before := map[string]ctr{
		"web":    {"web-id", "running", vol},
		"writer": {"writer-id", "exited", vol},
		"reader": {"reader-id", "running", vol},
		"other":  {"other-id", "running", ""},
	}
	for _, c := range []struct {
		name   string
		change func(map[string]ctr)
		want   string // 报错里要提到的容器；为空表示可以停机
	}{
		{"没有变化", func(map[string]ctr) {}, ""},
		{"无关的容器停了", func(m map[string]ctr) { m["other"] = ctr{"other-id", "exited", ""} }, ""},
		{"共用数据的容器启动了", func(m map[string]ctr) { m["writer"] = ctr{"writer-id", "running", vol} }, "writer"},
		{"共用数据的容器停了", func(m map[string]ctr) { m["reader"] = ctr{"reader-id", "exited", vol} }, "reader"},
		{"选中的容器停了", func(m map[string]ctr) { m["web"] = ctr{"web-id", "exited", vol} }, "web"},
		{"选中的容器暂停了", func(m map[string]ctr) { m["web"] = ctr{"web-id", "paused", vol} }, "web"},
		{"选中的容器被重建了", func(m map[string]ctr) { m["web"] = ctr{"web-new", "running", vol} }, "web"},
		{"新建了共用数据的容器", func(m map[string]ctr) { m["late"] = ctr{"late-id", "running", vol} }, "late"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var mu sync.Mutex
			cur := maps.Clone(before)
			fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
				mu.Lock()
				defer mu.Unlock()
				p := r.URL.Path
				switch {
				case p == "/containers/json":
					var list []string
					for name, x := range cur {
						list = append(list, `{"Id":"`+x.id+`","Names":["/`+name+`"],"State":"`+x.state+`"}`)
					}
					io.WriteString(w, "["+strings.Join(list, ",")+"]")
				case strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/json"):
					id := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/json")
					for name, x := range cur {
						if x.id == id {
							running := x.state == "running" || x.state == "paused"
							fmt.Fprintf(w, `{"Id":%q,"Name":"/%s","Image":"sha256:img","Config":{"Image":"alpine"},"State":{"Status":%q,"Running":%t,"Paused":%t}%s}`,
								x.id, name, x.state, running, x.state == "paused", x.mounts)
							return true
						}
					}
					http.NotFound(w, r)
				case p == "/system/df":
					io.WriteString(w, `{"Volumes":[{"Name":"data","UsageData":{"Size":10}}]}`)
				case p == "/images/sha256:img/json":
					io.WriteString(w, `{"Id":"sha256:img","Size":100}`)
				case p == "/volumes":
					io.WriteString(w, `{"Volumes":[{"Name":"data","Driver":"local"}]}`)
				case p == "/volumes/data":
					io.WriteString(w, `{"Name":"data","Driver":"local"}`)
				default:
					http.NotFound(w, r)
				}
				return true
			})
			dc := fake.Client()
			var out bytes.Buffer
			s := ui.New(&out, false, nil)
			inv, err := buildInventory(context.Background(), dc, s)
			if err != nil {
				t.Fatal(err)
			}
			var web *unit
			for _, u := range inv.units {
				if u.items[0].name() == "web" {
					web = u
				}
			}
			col, err := collect(context.Background(), dc, nil, inv, &selection{units: []*unit{web}, items: web.items}, "", s)
			if err != nil || len(col.shared) != 1 || col.shared[0].name() != "reader" {
				t.Fatalf("读的时候要一起停的应是 reader：%v %v", col.shared, err)
			}
			mu.Lock()
			c.change(cur)
			mu.Unlock()
			r := testRun(t, Deps{Docker: dc, Screen: s}, Options{})
			err = r.recheck(context.Background(), col)
			switch {
			case c.want == "" && err != nil:
				t.Errorf("没有相关的变化，应能停机：%v\n%s", err, out.String())
			case c.want != "" && (!errors.Is(err, errChanged) || !strings.Contains(err.Error(), c.want)):
				t.Errorf("应停下并说出 %s：%v", c.want, err)
			}
		})
	}
}

// 列出数据卷（GET /volumes）返回 403/500 时，不能当作“没有本地绑定卷”悄悄放行，必须明确报错停下。
func TestCollectFailsClosedWhenVolumesListFails(t *testing.T) {
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/containers/json":
			io.WriteString(w, `[{"Id":"web-id","Names":["/web"]}]`)
		case "/containers/web-id/json":
			io.WriteString(w, `{"Id":"web-id","Name":"/web","Image":"sha256:img","Config":{"Image":"alpine"},"State":{"Running":true}}`)
		case "/system/df":
			io.WriteString(w, `{}`)
		case "/images/sha256:img/json":
			io.WriteString(w, `{"Id":"sha256:img","Size":100}`)
		case "/volumes":
			http.Error(w, `{"message":"forbidden"}`, http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
		return true
	})
	var out bytes.Buffer
	s := ui.New(&out, false, nil)
	inv, err := buildInventory(context.Background(), fake.Client(), s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := collect(context.Background(), fake.Client(), nil, inv, &selection{units: inv.units, items: inv.units[0].items}, "", s); err == nil {
		t.Fatal("GET /volumes 返回 403 时 collect 必须报错")
	}
}

// 源端 Compose 挂载漂移双向检测：覆盖删掉原命名卷、删掉非 Dockerfile 匿名卷（同时不误报 Dockerfile VOLUME）、
// 同卷 subpath 变更（tenant-a → tenant-b）。
func TestMountDriftRemovedAndSubpath(t *testing.T) {
	anon := strings.Repeat("a", 64)
	c := docker.Container{
		Mounts: []docker.Mount{
			{Type: "volume", Name: "shared", Source: "/var/lib/docker/volumes/shared/_data/tenant-a", Destination: "/records", RW: true},
			{Type: "volume", Name: anon, Destination: "/var/lib/postgresql/data", RW: true},
		},
	}
	imgVols := map[string]struct{}{"/var/lib/postgresql/data": {}}

	// 1. YAML 删掉 /records 命名卷挂载：必须检测为“已移除挂载”
	if why := driftReasonWithImage(compose.Service{}, &c, imgVols); !strings.Contains(why, "/records") || !strings.Contains(why, "已移除") {
		t.Fatalf("删掉命名卷挂载必须报漂移：%q", why)
	}
	// 2. YAML 保留 /records 且 subpath 一致；Dockerfile VOLUME /var/lib/postgresql/data 未写在 YAML 里不应误报
	same := compose.Service{Volumes: []compose.VolumeMount{{
		Type: "volume", Source: "shared", Volume: "shared", Target: "/records",
		VolumeOpt: &struct {
			Subpath string `json:"subpath"`
		}{Subpath: "tenant-a"},
	}}}
	if why := driftReasonWithImage(same, &c, imgVols); why != "" {
		t.Fatalf("一致挂载（含 Dockerfile 匿名卷）不应误报漂移：%q", why)
	}
	// 3. YAML 将同一命名卷 subpath 改为 tenant-b：必须检测出漂移
	diffSub := compose.Service{Volumes: []compose.VolumeMount{{
		Type: "volume", Source: "shared", Volume: "shared", Target: "/records",
		VolumeOpt: &struct {
			Subpath string `json:"subpath"`
		}{Subpath: "tenant-b"},
	}}}
	if why := driftReasonWithImage(diffSub, &c, imgVols); !strings.Contains(why, "tenant-b") {
		t.Fatalf("subpath 变更必须报漂移：%q", why)
	}
	// 4. 若匿名卷不在镜像 Config.Volumes 中（来自原 YAML 后被删除），也必须检测出漂移
	if why := driftReasonWithImage(same, &c, map[string]struct{}{}); !strings.Contains(why, "/var/lib/postgresql/data") {
		t.Fatalf("非镜像声明的匿名卷被从 YAML 删除必须报漂移：%q", why)
	}
}

// 等待确认期间对已选容器执行 docker update（内存/重启策略）或 docker network connect（ID 不变）：
// recheck 必须重新 inspect 并返回 errChanged，避免用过期配置打包。
func TestRecheckDetectsLiveContainerMutation(t *testing.T) {
	var mutated bool
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/containers/json":
			io.WriteString(w, `[{"Id":"web-1","Names":["/web"],"State":"running"}]`)
		case "/containers/web-1/json":
			if !mutated {
				io.WriteString(w, `{"Id":"web-1","Name":"/web","Image":"sha256:img","Config":{"Image":"alpine"},"HostConfig":{"Memory":134217728,"RestartPolicy":{"Name":"no"}},"State":{"Status":"running","Running":true},"NetworkSettings":{"Networks":{}}}`)
			} else {
				io.WriteString(w, `{"Id":"web-1","Name":"/web","Image":"sha256:img","Config":{"Image":"alpine"},"HostConfig":{"Memory":268435456,"RestartPolicy":{"Name":"always"}},"State":{"Status":"running","Running":true},"NetworkSettings":{"Networks":{"backend":{}}}}`)
			}
		case "/system/df":
			io.WriteString(w, `{}`)
		case "/images/sha256:img/json":
			io.WriteString(w, `{"Id":"sha256:img","Size":10}`)
		case "/volumes":
			io.WriteString(w, `{"Volumes":[]}`)
		default:
			http.NotFound(w, r)
		}
		return true
	})
	var out bytes.Buffer
	s := ui.New(&out, false, nil)
	dc := fake.Client()
	inv, err := buildInventory(context.Background(), dc, s)
	if err != nil {
		t.Fatal(err)
	}
	col, err := collect(context.Background(), dc, nil, inv, &selection{units: inv.units, items: inv.units[0].items}, "", s)
	if err != nil {
		t.Fatal(err)
	}
	mutated = true
	r := testRun(t, Deps{Docker: dc, Screen: s}, Options{})
	if err := r.recheck(context.Background(), col); !errors.Is(err, errChanged) || !strings.Contains(err.Error(), "web") {
		t.Fatalf("同 ID 在线修改内存/重启策略/网络时 recheck 必须返回 errChanged：%v", err)
	}
}

// 源端 confirmDrift 与目标端挂载硬校验保持同一口径：
// 1. 存在挂载漂移（卷 A → 卷 B）时，无论交互（即使用户选第 2 项）还是非交互都必须在停机前直接拦截；
// 2. 仅镜像或环境变量漂移时，仍允许用户确认按现在的文件启动（非交互警告后继续）。
func TestConfirmDriftBlocksMountDriftAllowsConfigDrift(t *testing.T) {
	mountCol := &collected{projects: []*projectInfo{{
		u:          &unit{project: "demo", workingDir: "/opt/demo"},
		mountDrift: []string{"app（/data：由数据卷 vol_a 变为数据卷 vol_b）"},
	}}}
	// 非交互：直接拦截
	rNonInt := testRun(t, Deps{}, Options{})
	if err := rNonInt.confirmDrift(mountCol); err == nil || !strings.Contains(err.Error(), "vol_b") {
		t.Fatalf("非交互模式遇到挂载漂移必须直接拦截：%v", err)
	}
	// 交互（输入 "2\n" 试图选择继续）：仍直接拦截且绝不询问
	var out bytes.Buffer
	rInt := testRun(t, Deps{
		Screen: ui.New(&out, false, nil),
		Prompt: ui.NewPrompter(strings.NewReader("2\n"), &out),
	}, Options{})
	if err := rInt.confirmDrift(mountCol); err == nil || !strings.Contains(err.Error(), "vol_b") {
		t.Fatalf("交互模式遇到挂载漂移必须直接拦截而非提供不可兑现的选择：%v", err)
	}
	if strings.Contains(out.String(), "仍然迁移") {
		t.Fatalf("挂载漂移不应再展示“仍然迁移”选项：%s", out.String())
	}

	// 仅镜像/环境变量漂移：非交互警告并放行，交互选 2 放行
	cfgCol := &collected{projects: []*projectInfo{{
		u:     &unit{project: "demo", workingDir: "/opt/demo"},
		drift: []string{"app（镜像不一致）"},
	}}}
	if err := rNonInt.confirmDrift(cfgCol); err != nil {
		t.Fatalf("仅镜像/环境变量漂移在非交互模式应警告并继续：%v", err)
	}
	out.Reset()
	rInt2 := testRun(t, Deps{
		Screen: ui.New(&out, false, nil),
		Prompt: ui.NewPrompter(strings.NewReader("2\n"), &out),
	}, Options{})
	if err := rInt2.confirmDrift(cfgCol); err != nil {
		t.Fatalf("仅镜像/环境变量漂移在用户选择继续时应放行：%v", err)
	}
}

// 没有命名/匿名数据卷时，collect 不应调用耗时的 GET /system/df；有多个卷时也只调用一次。
func TestCollectLazyVolumeUsage(t *testing.T) {
	bindDir := t.TempDir()
	dfCalls := 0
	withVolumes := false
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/containers/json":
			io.WriteString(w, `[{"Id":"web-id","Names":["/web"]}]`)
		case "/containers/web-id/json":
			mounts := `[{"Type":"bind","Source":` + strconv.Quote(bindDir) + `,"Destination":"/data","RW":true}]`
			if withVolumes {
				mounts = `[{"Type":"volume","Name":"v1","Destination":"/v1","RW":true},{"Type":"volume","Name":"v2","Destination":"/v2","RW":true}]`
			}
			io.WriteString(w, `{"Id":"web-id","Name":"/web","Image":"sha256:img","Config":{"Image":"alpine"},"State":{"Running":true},"Mounts":`+mounts+`}`)
		case "/system/df":
			dfCalls++
			io.WriteString(w, `{"Volumes":[{"Name":"v1","UsageData":{"Size":10}},{"Name":"v2","UsageData":{"Size":20}}]}`)
		case "/images/sha256:img/json":
			io.WriteString(w, `{"Id":"sha256:img","Size":100}`)
		case "/volumes":
			io.WriteString(w, `{"Volumes":[]}`)
		case "/volumes/v1":
			io.WriteString(w, `{"Name":"v1","Driver":"local"}`)
		case "/volumes/v2":
			io.WriteString(w, `{"Name":"v2","Driver":"local"}`)
		default:
			return false
		}
		return true
	})
	dc := fake.Client()
	var out bytes.Buffer
	s := ui.New(&out, false, nil)

	inv, err := buildInventory(context.Background(), dc, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := collect(context.Background(), dc, nil, inv, &selection{units: inv.units, items: inv.units[0].items}, "", s); err != nil {
		t.Fatal(err)
	}
	if dfCalls != 0 {
		t.Fatalf("仅挂载宿主机目录时不应调用 /system/df，实际调用 %d 次", dfCalls)
	}

	withVolumes = true
	inv, err = buildInventory(context.Background(), dc, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := collect(context.Background(), dc, nil, inv, &selection{units: inv.units, items: inv.units[0].items}, "", s); err != nil {
		t.Fatal(err)
	}
	if dfCalls != 1 {
		t.Fatalf("挂载多个卷时 /system/df 应只调用 1 次，实际调用 %d 次", dfCalls)
	}
}

// 文件型 secrets / configs：短写法、自定义目标、相对路径、多服务共用文件均在源端放行；
// 移除声明、更换源文件、变更目标路径或读写模式不匹配时必须报出真实差异，且绝不泄露密码文件内容。
func TestFileSecretAndConfigDriftChecks(t *testing.T) {
	tool, err := compose.Detect(t.Context(), "")
	if err != nil || tool.Legacy() {
		t.Skip("需要 Docker Compose v2 或更高版本")
	}
	root := t.TempDir()
	proj := filepath.Join(root, "site")
	shared := filepath.Join(root, "shared")
	os.MkdirAll(proj, 0o700)
	os.MkdirAll(shared, 0o700)

	const secretBody = "SUPER_SECRET_SENTINEL_VALUE_999"
	secLocal := filepath.Join(proj, "db_password.txt")
	secOther := filepath.Join(proj, "other_password.txt")
	secParent := filepath.Join(shared, "shared.key")
	cfgFile := filepath.Join(proj, "app.conf")
	os.WriteFile(secLocal, []byte(secretBody), 0o600)
	os.WriteFile(secOther, []byte("OTHER_SECRET_VALUE"), 0o600)
	os.WriteFile(secParent, []byte("PARENT_SECRET_VALUE"), 0o600)
	os.WriteFile(cfgFile, []byte("port=8080\n"), 0o600)

	yamlPath := filepath.Join(proj, "compose.yaml")
	writeYAML := func(body string) {
		if err := os.WriteFile(yamlPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeYAML(`services:
  db:
    image: mysql:8
    secrets:
      - db_password
      - source: shared_key
        target: /etc/mysql/shared.key
    configs:
      - app_cfg
      - source: app_cfg
        target: /etc/app/custom.conf
  app:
    image: nginx
    secrets:
      - source: db_password
        target: app_db_pass
secrets:
  db_password:
    file: ./db_password.txt
  shared_key:
    file: ../shared/shared.key
configs:
  app_cfg:
    file: ./app.conf
`)

	dbC := &docker.Container{Name: "/site-db-1", Mounts: []docker.Mount{
		{Type: "bind", Source: secLocal, Destination: "/run/secrets/db_password", Mode: "ro", RW: false},
		{Type: "bind", Source: secParent, Destination: "/etc/mysql/shared.key", Mode: "ro", RW: false},
		{Type: "bind", Source: cfgFile, Destination: "/app_cfg", Mode: "ro", RW: false},
		{Type: "bind", Source: cfgFile, Destination: "/etc/app/custom.conf", Mode: "ro", RW: false},
	}}
	dbC.Config.Labels = map[string]string{labelService: "db"}
	dbC.Config.Image = "mysql:8"

	appC := &docker.Container{Name: "/site-app-1", Mounts: []docker.Mount{
		{Type: "bind", Source: secLocal, Destination: "/run/secrets/app_db_pass", Mode: "ro", RW: false},
	}}
	appC.Config.Labels = map[string]string{labelService: "app"}
	appC.Config.Image = "nginx"

	check := func(items ...*item) (*projectInfo, error) {
		u := &unit{project: "site", workingDir: proj, files: []string{yamlPath}, items: items}
		r := testRun(t, Deps{}, Options{})
		p, err := collectProject(t.Context(), tool, u, []*bindInfo{{path: secLocal}, {path: secParent}, {path: cfgFile}}, nil, nil, r.Screen)
		if err != nil {
			return nil, err
		}
		return p, r.confirmDrift(&collected{projects: []*projectInfo{p}})
	}

	// 1. 全部声明与运行态一致：通过
	if p, err := check(&item{c: dbC}, &item{c: appC}); err != nil || len(p.mountDrift) != 0 {
		t.Fatalf("声明一致时不应报漂移：drift=%v err=%v", p.mountDrift, err)
	}

	// 2. 密码文件来源被换成另一个文件：报真实差异，且绝不输出密码内容
	writeYAML(`services:
  db:
    image: mysql:8
    secrets: [db_password]
secrets:
  db_password:
    file: ./other_password.txt
`)
	dbSingle := &docker.Container{Name: "/site-db-1", Mounts: []docker.Mount{
		{Type: "bind", Source: secLocal, Destination: "/run/secrets/db_password", Mode: "ro", RW: false},
	}}
	dbSingle.Config.Labels = map[string]string{labelService: "db"}
	dbSingle.Config.Image = "mysql:8"
	p, err := check(&item{c: dbSingle})
	if err == nil || !strings.Contains(err.Error(), "other_password.txt") {
		t.Fatalf("来源变更必须报差异：drift=%v err=%v", p.mountDrift, err)
	}
	if strings.Contains(err.Error(), secretBody) {
		t.Fatalf("报错绝不能泄露密码文件内容：%v", err)
	}

	// 3. 密码文件被从 Compose 移除：仍报“已移除原挂载”
	writeYAML("services:\n  db:\n    image: mysql:8\n")
	if _, err := check(&item{c: dbSingle}); err == nil || !strings.Contains(err.Error(), "已移除原挂载") {
		t.Fatalf("移除密码文件声明必须拦截：%v", err)
	}

	// 4. 目标路径改变：报真实差异
	writeYAML(`services:
  db:
    image: mysql:8
    secrets:
      - source: db_password
        target: /run/secrets/renamed_pw
secrets:
  db_password:
    file: ./db_password.txt
`)
	if _, err := check(&item{c: dbSingle}); err == nil || !strings.Contains(err.Error(), "renamed_pw") {
		t.Fatalf("目标路径变更必须报差异：%v", err)
	}
}

// /system/df 漏算或返回 0/-1 时：
//   - 本机 Docker 的 local 绑定卷（o=bind, device=/路径）应回退统计 device 目录大小；
//   - 本机 Docker 的普通 local 卷在 /system/df 缺失或失败时，应回退统计 Mountpoint 大小；
//   - 远端/插件卷与非本机 Docker（tcp://）绝不读本机目录，保持未知（-1）。
func TestCollectLocalVolumeSizeFallback(t *testing.T) {
	bindDev := t.TempDir()
	mountDir := t.TempDir()
	remoteDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(bindDev, "db.bin"), make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mountDir, "data.bin"), make([]byte, 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(remoteDir, "nfs.bin"), make([]byte, 16384), 0o600); err != nil {
		t.Fatal(err)
	}

	handler := func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/containers/json":
			io.WriteString(w, `[{"Id":"web-id","Names":["/web"],"State":"running"}]`)
		case "/containers/web-id/json":
			io.WriteString(w, `{"Id":"web-id","Name":"/web","Image":"sha256:img","Config":{"Image":"alpine"},"State":{"Status":"running","Running":true},`+
				`"Mounts":[{"Type":"volume","Name":"vbind","Destination":"/a","RW":true},`+
				`{"Type":"volume","Name":"vlocal","Destination":"/b","RW":true},`+
				`{"Type":"volume","Name":"vnfs","Destination":"/c","RW":true}]}`)
		case "/system/df":
			// vbind 报 0，vlocal 与 vnfs 缺失（模拟 /system/df 漏算或未返回）
			io.WriteString(w, `{"Volumes":[{"Name":"vbind","UsageData":{"Size":0}}]}`)
		case "/images/sha256:img/json":
			io.WriteString(w, `{"Id":"sha256:img","Size":100}`)
		case "/volumes":
			io.WriteString(w, `{"Volumes":[]}`)
		case "/volumes/vbind":
			fmt.Fprintf(w, `{"Name":"vbind","Driver":"local","Options":{"type":"none","o":"bind","device":%q}}`, bindDev)
		case "/volumes/vlocal":
			fmt.Fprintf(w, `{"Name":"vlocal","Driver":"local","Mountpoint":%q}`, mountDir)
		case "/volumes/vnfs":
			fmt.Fprintf(w, `{"Name":"vnfs","Driver":"local","Mountpoint":%q,"Options":{"type":"nfs","o":"addr=10.0.0.1","device":":/export"}}`, remoteDir)
		default:
			return false
		}
		return true
	}

	// 1. 本机 Docker（unix socket）：vbind 和 vlocal 回退测出真实大小，vnfs 保持 -1。
	localFake := dockertest.New(t, handler, dockertest.Socket())
	var out bytes.Buffer
	s := ui.New(&out, false, nil)
	inv, err := buildInventory(context.Background(), localFake.Client(), s)
	if err != nil {
		t.Fatal(err)
	}
	col, err := collect(context.Background(), localFake.Client(), nil, inv, &selection{units: inv.units, items: inv.units[0].items}, "", s)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, v := range col.volumes {
		got[v.name] = v.bytes
	}
	if got["vbind"] != 4096 {
		t.Errorf("local 绑定卷 /system/df 返回 0 时应回退统计 device 目录：got=%d want=4096", got["vbind"])
	}
	if got["vlocal"] != 8192 {
		t.Errorf("普通 local 卷 /system/df 缺失时应回退统计 Mountpoint：got=%d want=8192", got["vlocal"])
	}
	if got["vnfs"] != -1 {
		t.Errorf("远端共享卷不应读本机目录，应保持 -1：got=%d", got["vnfs"])
	}
	if unk := unknownVolumeNames(col.volumes); strings.Join(unk, ",") != "vnfs" {
		t.Errorf("无法估算大小的卷应只有 vnfs，实际：%v", unk)
	}

	// 2. 远端 Docker（tcp）：绝不读本机目录。
	remoteFake := dockertest.New(t, handler)
	inv2, err := buildInventory(context.Background(), remoteFake.Client(), s)
	if err != nil {
		t.Fatal(err)
	}
	col2, err := collect(context.Background(), remoteFake.Client(), nil, inv2, &selection{units: inv2.units, items: inv2.units[0].items}, "", s)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range col2.volumes {
		if v.name == "vbind" && v.bytes != 0 {
			t.Errorf("非本机 Docker 的 vbind 不应读本机目录：got=%d", v.bytes)
		}
		if v.name == "vlocal" && v.bytes != -1 {
			t.Errorf("非本机 Docker 的 vlocal 不应读本机目录：got=%d", v.bytes)
		}
	}
}
