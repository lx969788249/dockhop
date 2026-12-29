package restore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/docker/dockertest"
	"github.com/lx969788249/dockhop/internal/logging"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 有关联的服务分在同一组，互不相干的分开；临时停止的已有容器跟着它用到的数据走。
func TestBuildGroups(t *testing.T) {
	mk := func(name, project, js string) *citem {
		var c docker.Container
		if err := json.Unmarshal([]byte(js), &c); err != nil {
			t.Fatal(err)
		}
		c.Name = "/" + name
		return &citem{m: bundle.Container{Name: name, Project: project}, c: &c}
	}
	r := testMigrate(t, Deps{}, Options{})
	r.pkg.m = &bundle.Manifest{
		Binds:    []bundle.Bind{{Path: "/srv/shared"}, {Path: "/srv/blog"}, {Path: "/var/run/docker.sock"}},
		Volumes:  []bundle.Volume{{Name: "dbdata"}, {Name: "cache"}},
		Projects: []bundle.Project{{Name: "blog", WorkingDir: "/srv/blog/app"}},
	}
	r.sc.projects = r.pkg.m.Projects
	// 迁移计划里记的和迁移包里的一致（见 preflight.WritesOf）。
	r.chk.plan = &bundle.Plan{
		Containers: []bundle.PlanContainer{
			{Name: "web", Binds: []string{"/srv/shared"}}, {Name: "nginx", Binds: []string{"/srv/shared", "/var/run/docker.sock"}},
			{Name: "blog-app-1", Project: "blog"}, {Name: "blog-db-1", Project: "blog", Volumes: []string{"dbdata"}},
			{Name: "files", Binds: []string{"/srv/blog"}}, {Name: "redis", Volumes: []string{"cache"}}, {Name: "exporter"},
			{Name: "alone", Binds: []string{"/var/run/docker.sock"}},
		},
		Projects: []bundle.PlanProject{{Name: "blog", WorkingDir: "/srv/blog/app"}},
		Volumes:  []bundle.PlanVolume{{Name: "dbdata"}, {Name: "cache"}},
		Binds:    []bundle.PlanBind{{Path: "/srv/shared"}, {Path: "/srv/blog"}, {Path: "/var/run/docker.sock"}},
	}
	r.sc.items = []*citem{
		mk("web", "", `{"Mounts":[{"Type":"bind","Source":"/srv/shared/html"}],"NetworkSettings":{"Networks":{"bridge":{}}}}`),
		mk("nginx", "", `{"Mounts":[{"Type":"bind","Source":"/srv/shared"},{"Type":"bind","Source":"/var/run/docker.sock"}]}`),
		mk("blog-app-1", "blog", `{"NetworkSettings":{"Networks":{"blog_default":{}}}}`),
		mk("blog-db-1", "blog", `{"Mounts":[{"Type":"volume","Name":"dbdata"}]}`),
		mk("files", "", `{"Mounts":[{"Type":"bind","Source":"/srv/blog/uploads"}]}`),
		mk("redis", "", `{"Mounts":[{"Type":"volume","Name":"cache"}],"NetworkSettings":{"Networks":{"bridge":{}}}}`),
		mk("exporter", "", `{"HostConfig":{"NetworkMode":"container:redis"}}`),
		mk("alone", "", `{"Mounts":[{"Type":"bind","Source":"/var/run/docker.sock"}]}`),
	}
	var w docker.Container
	json.Unmarshal([]byte(`{"Mounts":[{"Type":"volume","Name":"cache"}]}`), &w)
	r.sc.writers = []writer{{summary: docker.ContainerSummary{Names: []string{"/backup"}}, full: &w}}
	r.sc.buildGroups(r.chk, r.pkg, t.Logf)

	var got []string
	for _, g := range r.sc.groups {
		got = append(got, g.label())
	}
	want := []string{"web、nginx", "Compose 项目 blog、files", "redis、exporter", "alone"}
	if strings.Join(got, " | ") != strings.Join(want, " | ") {
		t.Fatalf("分组不对：\n现在：%v\n应该：%v", got, want)
	}
	if r.sc.groupOf["v:dbdata"] != r.sc.groupOf["p:blog"] || r.sc.groupOf["b:/srv/blog"] != r.sc.groupOf["p:blog"] {
		t.Error("项目用到的卷、项目目录所在的挂载目录应和项目同组")
	}
	if r.sc.groupOf["w:backup"] != r.sc.groupOf["c:redis"] {
		t.Error("临时停止的容器应和用同一个卷的服务同组")
	}
	if _, ok := r.sc.groupOf["b:/var/run/docker.sock"]; ok {
		t.Error("宿主机系统路径不应把服务连到一起")
	}
}

// 多个无关服务共用同一个自定义网络（例如 1Panel 的 1panel-network 或代理网络 proxy）时，
// 不能因为共用网络把它们绑成一个原子组：一个起不来时其他服务仍应独立成功并可保留；
// 但接在另一个迁入 Compose 项目所建网络上的服务仍必须和那个项目同组（网络随项目建删）。
func TestBuildGroupsSharedCustomNetwork(t *testing.T) {
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "networks"), 0o700)
	os.WriteFile(filepath.Join(data, "networks", "1panel-network.json"),
		[]byte(`{"Name":"1panel-network","Driver":"bridge"}`), 0o600)
	os.WriteFile(filepath.Join(data, "networks", "proxy_net.json"),
		[]byte(`{"Name":"proxy_net","Driver":"bridge","Labels":{"com.docker.compose.project":"zproxy","com.docker.compose.network":"net"}}`), 0o600)

	mk := func(name, proj, net string, extra string) *citem {
		var c docker.Container
		_ = json.Unmarshal([]byte(`{"Name":"/`+name+`",`+extra+`"NetworkSettings":{"Networks":{"`+net+`":{"Aliases":["`+proj+`"]}}}}`), &c)
		return &citem{m: bundle.Container{Name: name, Project: proj}, c: &c}
	}
	projects := []bundle.Project{
		{Name: "halo", WorkingDir: "/srv/halo"},
		{Name: "postgresql", WorkingDir: "/srv/postgresql"},
		{Name: "npm", WorkingDir: "/srv/npm"},
		{Name: "zproxy", WorkingDir: "/srv/zproxy"},
	}
	r := testMigrate(t, Deps{}, Options{})
	r.pkg.dataDir = data
	r.pkg.m = &bundle.Manifest{Projects: projects, Networks: []string{"1panel-network", "proxy_net"}}
	r.sc.projects = projects
	r.sc.items = []*citem{
		mk("halo-1", "halo", "1panel-network", `"Config":{"Cmd":["--url=postgres://postgresql:5432/halo"]},`),
		mk("pg-1", "postgresql", "1panel-network", ""),
		mk("npm-1", "npm", "1panel-network", ""),
		mk("zproxy-1", "zproxy", "proxy_net", ""),
		mk("web", "", "proxy_net", ""),
		mk("solo", "", "solo-net", ""),
	}
	r.sc.buildGroups(r.chk, r.pkg, t.Logf)

	if r.sc.groupOf["p:halo"] != r.sc.groupOf["p:postgresql"] {
		t.Fatalf("共用网络且配置里引用了数据库的两个项目应同组：%v", r.sc.groupOf)
	}
	if r.sc.groupOf["p:halo"] == r.sc.groupOf["p:npm"] {
		t.Fatalf("共用独立网络 1panel-network 但互不引用的两个项目不应合到同一组：%v", r.sc.groupOf)
	}
	if r.sc.groupOf["n:1panel-network"] != "" {
		t.Errorf("多组共用的独立网络应记为共享（空组号）：%q", r.sc.groupOf["n:1panel-network"])
	}
	if r.sc.groupOf["c:web"] != r.sc.groupOf["p:zproxy"] {
		t.Errorf("接在 Compose 项目 zproxy 所建网络上的容器应和 zproxy 同组：%v", r.sc.groupOf)
	}
	if r.sc.groupOf["n:solo-net"] != r.sc.groupOf["c:solo"] || r.sc.groupOf["n:solo-net"] == "" {
		t.Errorf("单组独占的网络应归属该组：%q", r.sc.groupOf["n:solo-net"])
	}
}

// 写到同一处的项目必须分在同一组：只删除没启动的那组时，不能删掉或换回保留下来的项目还在用的文件。
func TestBuildGroupsSharedPaths(t *testing.T) {
	cases := []struct {
		name     string
		projects []bundle.Project
		together bool
	}{
		{"同一个目录", []bundle.Project{{Name: "a", WorkingDir: "/srv/app"}, {Name: "b", WorkingDir: "/srv/app"}}, true},
		{"一个在另一个里面", []bundle.Project{{Name: "a", WorkingDir: "/srv/app"}, {Name: "b", WorkingDir: "/srv/app/admin"}}, true},
		{"目录外的文件在另一个项目里", []bundle.Project{{Name: "a", WorkingDir: "/srv/a", Outside: []string{"/srv/b/.env"}}, {Name: "b", WorkingDir: "/srv/b"}}, true},
		{"共用目录外的同一个文件", []bundle.Project{{Name: "a", WorkingDir: "/srv/a", Outside: []string{"/etc/app.env"}}, {Name: "b", WorkingDir: "/srv/b", Outside: []string{"/etc/app.env"}}}, true},
		{"互不相干", []bundle.Project{{Name: "a", WorkingDir: "/srv/a"}, {Name: "b", WorkingDir: "/srv/ab"}}, false},
		{"都在共享目录但各自用不同文件", []bundle.Project{
			{Name: "a", WorkingDir: "/root", DirFiles: []string{"/root/a.yml"}},
			{Name: "b", WorkingDir: "/root", DirFiles: []string{"/root/b.yml"}},
		}, false},
		{"都在共享目录且共用同一个 .env", []bundle.Project{
			{Name: "a", WorkingDir: "/root", DirFiles: []string{"/root/a.yml", "/root/.env"}},
			{Name: "b", WorkingDir: "/root", DirFiles: []string{"/root/b.yml", "/root/.env"}},
		}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := testMigrate(t, Deps{}, Options{})
			r.pkg.m = &bundle.Manifest{Projects: c.projects}
			r.sc.projects = c.projects
			for _, p := range c.projects {
				r.sc.items = append(r.sc.items, &citem{m: bundle.Container{Name: p.Name + "-web-1", Project: p.Name}, c: &docker.Container{}})
			}
			r.sc.buildGroups(r.chk, r.pkg, t.Logf)
			if together := r.sc.groupOf["p:a"] == r.sc.groupOf["p:b"]; together != c.together {
				t.Errorf("同组：%v，应该：%v（%d 组）", together, c.together, len(r.sc.groups))
			}
		})
	}
}

// 父目录是软链接时，写法不同的两个路径可能是同一处（还不存在的末级目录、文件也一样），
// 要按实际位置分到同一组。
func TestBuildGroupsSymlinkParent(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "real"), 0o755)
	os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "alias"))
	for name, projects := range map[string][]bundle.Project{
		"项目目录": {{Name: "a", WorkingDir: filepath.Join(root, "alias", "app")}, {Name: "b", WorkingDir: filepath.Join(root, "real", "app")}},
		"目录外的文件": {{Name: "a", WorkingDir: filepath.Join(root, "a"), Outside: []string{filepath.Join(root, "alias", "shared.env")}},
			{Name: "b", WorkingDir: filepath.Join(root, "b"), Outside: []string{filepath.Join(root, "real", "shared.env")}}},
	} {
		r := testMigrate(t, Deps{}, Options{})
		r.pkg.m = &bundle.Manifest{Projects: projects}
		r.sc.projects = projects
		for _, p := range projects {
			r.sc.items = append(r.sc.items, &citem{m: bundle.Container{Name: p.Name + "-web-1", Project: p.Name}, c: &docker.Container{}})
		}
		r.sc.buildGroups(r.chk, r.pkg, t.Logf)
		if r.sc.groupOf["p:a"] != r.sc.groupOf["p:b"] {
			t.Errorf("%s：经过软链接写到同一处，应在同一组", name)
		}
	}
}

// 分在不同组的项目互不影响：只删除一组时，另一组的文件原样保留。
func TestPartialRollbackKeepsOtherGroup(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, "stage")
	os.Mkdir(stage, 0o700)
	os.WriteFile(filepath.Join(stage, "compose.yml"), []byte("services: {}"), 0o600)
	projects := []bundle.Project{{Name: "a", WorkingDir: filepath.Join(root, "a")}, {Name: "b", WorkingDir: filepath.Join(root, "b")}}
	var out bytes.Buffer
	r := testMigrate(t, Deps{Screen: ui.New(&out, false, nil)}, Options{})
	r.pkg.m = &bundle.Manifest{Projects: projects}
	r.sc.projects = projects
	for _, p := range projects {
		r.sc.items = append(r.sc.items, &citem{m: bundle.Container{Name: p.Name + "-web-1", Project: p.Name}, c: &docker.Container{}})
	}
	r.sc.buildGroups(r.chk, r.pkg, t.Logf)
	j, err := openJournal(filepath.Join(root, "rb"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	r.j = j
	for _, p := range projects {
		r.in("p:" + p.Name)
		if _, err := r.installTree(stage, p.WorkingDir, nil); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := readJournal(j.dir)
	if err != nil {
		t.Fatal(err)
	}
	var drop []Entry
	for _, e := range entries {
		if e.Group == r.sc.groupOf["p:a"] {
			drop = append(drop, e)
		}
	}
	u := testUndo(t, nil, r.Screen)
	if problems := u.rollback(context.Background(), drop); len(problems) > 0 {
		t.Fatal(problems)
	}
	if _, err := os.Stat(filepath.Join(root, "a", "compose.yml")); !os.IsNotExist(err) {
		t.Errorf("删除的那组应删掉：%v", err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "b", "compose.yml")); err != nil || string(b) != "services: {}" {
		t.Errorf("保留的那组应原样保留：%q %v", b, err)
	}
}

// 只保留一部分服务时，只有没保留的那组用到的镜像，名字也要改回去、迁入带来的镜像删掉；
// 几组都用的镜像名留着。
func TestPartialRollbackRestoresImageNames(t *testing.T) {
	var out bytes.Buffer
	r := testMigrate(t, Deps{Screen: ui.New(&out, false, nil)}, Options{})
	r.pkg.m = &bundle.Manifest{}
	for _, name := range []string{"good", "bad"} {
		r.sc.items = append(r.sc.items, &citem{m: bundle.Container{Name: name, ImageID: "sha256:src-" + name}, c: &docker.Container{}})
	}
	r.sc.items[0].c.Config.Image, r.sc.items[1].c.Config.Image = "base:1", "base:1" // 两组都用 base:1
	r.sc.buildGroups(r.chk, r.pkg, t.Logf)
	if r.imageKey("sha256:src-bad", "bad:1") != "c:bad" || r.imageKey("sha256:src-base", "base:1") != "" {
		t.Fatal("只有一组用的镜像跟着那一组，两组都用的算共用")
	}
	d := &images{tags: map[string]string{"good:1": "sha256:new-good", "bad:1": "sha256:new-bad", "base:1": "sha256:new-base"},
		ids: map[string]bool{"sha256:old-bad": true, "sha256:new-good": true, "sha256:new-bad": true, "sha256:new-base": true}}
	r.undo = testUndo(t, d.docker(t), r.Screen)
	j, err := openJournal(filepath.Join(t.TempDir(), "rb"))
	if err != nil {
		t.Fatal(err)
	}
	r.j, r.rbDir = j, j.dir
	for _, e := range []Entry{{Op: opStart}, {Op: opImages, Names: []string{"sha256:old-bad"}}} {
		j.add(e)
	}
	for _, x := range []struct{ id, ref, was string }{{"sha256:src-good", "good:1", ""}, {"sha256:src-bad", "bad:1", "sha256:old-bad"}, {"sha256:src-base", "base:1", ""}} {
		r.in(r.imageKey(x.id, x.ref))
		j.add(Entry{Op: opTag, Name: x.ref, ID: x.was})
	}
	ok, bad := r.sc.groupByID(r.sc.groupOf["c:good"]), r.sc.groupByID(r.sc.groupOf["c:bad"])
	bad.reason = "没能启动"
	r.Home = t.TempDir()
	if err := r.commitPartial(context.Background(), []*group{ok}, []*group{bad}); err != errPartial {
		t.Fatal(err)
	}
	want := map[string]string{"good:1": "sha256:new-good", "bad:1": "sha256:old-bad", "base:1": "sha256:new-base"}
	if !maps.Equal(d.tags, want) || strings.Join(d.deleted, ",") != "sha256:new-bad" {
		t.Fatalf("镜像名 %v，删掉的 %v", d.tags, d.deleted)
	}
}

// 只保留一部分服务时，镜像名按创建容器实际用的名字算是哪组的：app 和 app:latest 是同一个名字，
// 两组都在用就留着；容器用的是旧版本的镜像（OldImage）时，创建它用的是那个旧版本的名字，配置里
// 原来写的名字只算真正用它的那组的，那组没保留就改回去。
func TestPartialRollbackImageNameUsers(t *testing.T) {
	cases := []struct {
		name      string
		good, bad bundle.Container // Image 是容器配置里写的镜像
		files     []bundle.ImageFile
		want      map[string]string // 只保留 good 之后的镜像名
	}{
		{"同一个名字的两种写法",
			bundle.Container{Name: "good", Image: "app", ImageID: "sha256:src"},
			bundle.Container{Name: "bad", Image: "app:latest", ImageID: "sha256:src"},
			[]bundle.ImageFile{{File: "src", ID: "sha256:src", Refs: []string{"app", "app:latest"}}},
			map[string]string{"app:latest": "sha256:src"}},
		{"保留的那组用旧版本的镜像",
			bundle.Container{Name: "good", Image: "app:1", ImageID: "sha256:src-old", OldImage: "dockhop-image:123456789abc"},
			bundle.Container{Name: "bad", Image: "app:1", ImageID: "sha256:src"},
			[]bundle.ImageFile{{File: "old", ID: "sha256:src-old", Refs: []string{"dockhop-image:123456789abc"}},
				{File: "src", ID: "sha256:src", Refs: []string{"app:1"}}},
			map[string]string{"app:1": "sha256:target", "dockhop-image:123456789abc": "sha256:src-old"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// 新服务器上原来就有这个名字，指向另一个镜像。
			d := &images{tags: map[string]string{dockerName(c.bad.Image): "sha256:target"},
				ids: map[string]bool{"sha256:target": true, "sha256:src": true, "sha256:src-old": true}}
			var out bytes.Buffer
			r := testMigrate(t, Deps{Docker: d.docker(t), Screen: ui.New(&out, false, nil), Home: t.TempDir()}, Options{})
			r.pkg.m = &bundle.Manifest{ImageFiles: c.files, Images: bundle.Images{Refs: map[string]string{}}}
			r.chk.images = map[string]imageSource{}
			for _, x := range []bundle.Container{c.good, c.bad} {
				it := &citem{m: x, c: &docker.Container{}}
				it.c.Config.Image = x.Image
				r.sc.items = append(r.sc.items, it)
			}
			r.sc.buildGroups(r.chk, r.pkg, t.Logf)
			for _, f := range c.files {
				for _, ref := range f.Refs {
					r.pkg.m.Images.Refs[ref] = f.ID
				}
				r.chk.images[f.File] = imageSource{local: f.ID} // 本机已经有，只加名字
			}
			r.undo = testUndo(t, r.Docker, r.Screen)
			j, err := openJournal(filepath.Join(t.TempDir(), "rb"))
			if err != nil {
				t.Fatal(err)
			}
			r.j, r.rbDir = j, j.dir
			if err := r.loadImages(context.Background()); err != nil {
				t.Fatalf("%v\n%s", err, out.String())
			}
			ok, bad := r.sc.groupByID(r.sc.groupOf["c:good"]), r.sc.groupByID(r.sc.groupOf["c:bad"])
			bad.reason = "没能启动"
			if err := r.commitPartial(context.Background(), []*group{ok}, []*group{bad}); err != errPartial {
				t.Fatal(err)
			}
			if !maps.Equal(d.tags, c.want) {
				t.Fatalf("镜像名 %v，应为 %v", d.tags, c.want)
			}
		})
	}
}

// partialDirs 准备只保留一部分服务时两组的目录：g1 保留、g2 没启动。每组的目录里是迁移过来的
// （new），旁边的备份是原来的（orig）。返回日志里对应的两条记录。
func partialDirs(t *testing.T) (string, []Entry) {
	root := t.TempDir()
	var entries []Entry
	for _, g := range []string{"g1", "g2"} {
		dir, old := filepath.Join(root, g), filepath.Join(root, "."+g+".old")
		for p, s := range map[string]string{dir: "new " + g, old: "orig " + g} {
			os.MkdirAll(p, 0o755)
			os.WriteFile(filepath.Join(p, "f"), []byte(s), 0o644)
		}
		entries = append(entries, Entry{Op: opBind, Path: dir, Existed: true, Backup: old, Group: g})
	}
	return root, entries
}

// checkPartialDone 确认 g1 留着迁移过来的、备份删掉了，g2 放回了原来的。
func checkPartialDone(t *testing.T, root string) {
	t.Helper()
	for dir, want := range map[string]string{"g1": "new g1", "g2": "orig g2"} {
		if b, _ := os.ReadFile(filepath.Join(root, dir, "f")); string(b) != want {
			t.Errorf("%s 里是 %q，应为 %q", dir, b, want)
		}
		if _, err := os.Lstat(filepath.Join(root, "."+dir+".old")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s 的备份应删掉", dir)
		}
	}
}

// partialRun 是只有空的 Docker 的迁入（没有容器和镜像），回滚资料在 dir。
func partialRun(t *testing.T, dir string) *migrate {
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		if strings.HasSuffix(req.URL.Path, "/containers/json") || strings.HasSuffix(req.URL.Path, "/images/json") {
			io.WriteString(w, "[]")
			return true
		}
		return false
	})
	dc := fake.Client()
	log, err := logging.Open(filepath.Join(t.TempDir(), "logs"), "in", &logging.Redactor{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Finish(logging.Failed, true) })
	r := testMigrate(t, Deps{Docker: dc, Prompt: ui.NewPrompter(nil, io.Discard), Log: log,
		Home: t.TempDir()}, Options{})
	r.rbDir = dir
	r.undo = testUndo(t, dc, r.Screen)
	r.undo.record = func(e Entry) error { return appendJournal(dir, e) }
	return r
}

// 只保留一部分服务时，删除没启动的组的整个过程中，日志里一直记着保留下来的组：中途被强制结束，
// 下次运行还能接着清理它们的回滚资料（以前先把日志改成只剩没启动的组，被结束就再也找不到了）。
func TestPartialCommitKeepsJournal(t *testing.T) {
	root, entries := partialDirs(t)
	j, err := openJournal(filepath.Join(root, "rb"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		j.add(e)
	}
	r := partialRun(t, j.dir)
	r.j = j
	g1 := &group{id: "g1", items: []*citem{{m: bundle.Container{Name: "a"}, c: &docker.Container{}}}}
	g2 := &group{id: "g2", reason: "没能启动", items: []*citem{{m: bundle.Container{Name: "b"}, c: &docker.Container{}}}}
	r.sc.groups = []*group{g1, g2}
	var during []Entry // 删除没启动的组时日志里的内容
	r.undo.fail = func(point string) bool {
		if point == "rollback-data" {
			during, _ = readJournal(r.rbDir)
		}
		return false
	}
	if err := r.commitPartial(context.Background(), []*group{g1}, []*group{g2}); err != errPartial {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(during, func(e Entry) bool { return e.Op == opBind && e.Group == "g1" }) {
		t.Errorf("删除没启动的组时，日志里应还记着保留下来的组：%+v", during)
	}
	checkPartialDone(t, root)
	if _, err := os.Lstat(r.rbDir); !errors.Is(err, os.ErrNotExist) {
		t.Error("做完之后回滚资料目录应删掉")
	}
}

// 只保留一部分服务时被强制结束：下次运行接着删除没启动的组、清理保留下来的组的回滚资料，不再问。
func TestRecoverPartialCommit(t *testing.T) {
	root, entries := partialDirs(t)
	j, err := openJournal(filepath.Join(root, "rb"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range append(entries, Entry{Op: opPartialCommit, Names: []string{"g1"}}) {
		j.add(e)
	}
	j.close()
	r := partialRun(t, j.dir)
	if err := r.recoverInterrupted(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkPartialDone(t, root)
	if !r.changed() {
		t.Error("接着做完了上次的迁入，这次运行改动过这台服务器（之后取消、失败时结果里不能说没有改动）")
	}
	if _, err := os.Lstat(r.rbDir); !errors.Is(err, os.ErrNotExist) {
		t.Error("做完之后回滚资料目录应删掉")
	}
}

// 上次迁入被强制结束、新服务器上一个容器都没有时（例如替换了一个没人用的同名数据卷），恢复数据卷的
// 临时容器也要有镜像可用：从本机的镜像里挑一个有名字的（以前只从现有容器的镜像里挑）。
func TestRecoverPicksHelperImage(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rb")
	j, err := openJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	j.close()
	r := partialRun(t, dir)
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case strings.HasSuffix(req.URL.Path, "/containers/json"):
			io.WriteString(w, "[]")
		case strings.HasSuffix(req.URL.Path, "/images/json"):
			io.WriteString(w, `[{"Id":"sha256:none","RepoTags":["<none>:<none>"]},{"Id":"sha256:abc","RepoTags":["alpine:3.20"]}]`)
		default:
			return false
		}
		return true
	})
	dc := fake.Client()
	r.Docker, r.undo.dc = dc, dc
	if err := r.recoverInterrupted(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.undo.vio == nil || r.undo.vio.image != "alpine:3.20" {
		t.Fatalf("应从本机镜像里挑一个有名字的：%+v", r.undo.vio)
	}
}

// 两个独立容器分别使用不同卷名的 local bind/rbind 卷，但底层指向同一个宿主机目录时，
// 必须合到同一个原子组，防止部分回滚时失败组的备份覆盖存活组正在写入的数据。
func TestBuildGroupsMergesDistinctBindVolumesSharingHostDir(t *testing.T) {
	sharedDir := filepath.Join(t.TempDir(), "shared")
	sc := &scope{
		items: []*citem{
			{m: bundle.Container{Name: "app-a"}, c: &docker.Container{Mounts: []docker.Mount{{Type: "volume", Name: "vol-a"}}}},
			{m: bundle.Container{Name: "app-b"}, c: &docker.Container{Mounts: []docker.Mount{{Type: "volume", Name: "vol-b"}}}},
		},
	}
	chk := &checked{
		plan: &bundle.Plan{
			Containers: []bundle.PlanContainer{
				{Name: "app-a", Volumes: []string{"vol-a"}},
				{Name: "app-b", Volumes: []string{"vol-b"}},
			},
			Volumes: []bundle.PlanVolume{
				{Name: "vol-a", Driver: "local", Opts: map[string]string{"type": "none", "o": "bind", "device": sharedDir}},
				{Name: "vol-b", Driver: "local", Opts: map[string]string{"type": "none", "o": "rbind", "device": sharedDir}},
			},
		},
	}
	pkg := &bundleFiles{m: &bundle.Manifest{}}
	sc.buildGroups(chk, pkg, t.Logf)
	if len(sc.groups) != 1 || sc.groupOf["c:app-a"] != sc.groupOf["c:app-b"] {
		t.Fatalf("共用底层宿主机目录的不同卷名必须合入同一组：groups=%d groupOf=%v", len(sc.groups), sc.groupOf)
	}
}

// 事务日志绑定了 Docker 引擎 ID 后，若下次运行连接到了另一台 Docker 引擎，
// recoverInterrupted 必须当场中止，绝不对错误引擎发任何删除/写入请求。
func TestRecoverInterruptedRejectsWrongEngineID(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rb")
	j, err := openJournalFor(dir, "ENGINE-A-UUID")
	if err != nil {
		t.Fatal(err)
	}
	if err := j.add(Entry{Op: opVolume, Name: "shared-vol", Existed: false}); err != nil {
		t.Fatal(err)
	}
	j.close()

	var writes []string
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != http.MethodGet {
			writes = append(writes, req.Method+" "+req.URL.Path)
			w.WriteHeader(204)
			return true
		}
		if req.URL.Path == "/info" {
			io.WriteString(w, `{"ID":"ENGINE-B-UUID","ServerVersion":"27.5.1"}`)
			return true
		}
		return false
	})
	dc := fake.Client()
	r := partialRun(t, dir)
	r.Docker, r.undo.dc = dc, dc
	err = r.recoverInterrupted(context.Background())
	if err == nil || !strings.Contains(err.Error(), "另一台 Docker 引擎") {
		t.Fatalf("跨引擎恢复必须被拦截，实际：%v", err)
	}
	if len(writes) != 0 {
		t.Fatalf("跨引擎被拒时绝不能对错误引擎发任何写请求：%v", writes)
	}
}

// 事务日志绑定了引擎 ID 但读不到当前引擎 ID（Info 失败或返回空 ID）时，必须 fail-closed 中止恢复。
func TestCheckJournalEngineFailClosed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rb")
	j, err := openJournalFor(dir, "ENGINE-A-UUID")
	if err != nil {
		t.Fatal(err)
	}
	_ = j.add(Entry{Op: opVolume, Name: "vol"})
	j.close()

	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path == "/info" {
			http.Error(w, `{"message":"daemon busy"}`, http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	dc := fake.Client()
	r := partialRun(t, dir)
	r.Docker, r.undo.dc = dc, dc
	if err := r.recoverInterrupted(context.Background()); err == nil || !strings.Contains(err.Error(), "读不到当前 Docker 的引擎 ID") {
		t.Fatalf("读不到引擎 ID 时必须 fail-closed 中止：%v", err)
	}
}

// 部分提交在 opPartialCommit 落盘后、写完 doneState 前被中断：
// 下次运行 resumePartial 清理日志前必须先幂等重建重试跳过清单，防止同链接 --existing replace 重试停掉已保留服务。
func TestPartialCommitResumeRebuildsDoneState(t *testing.T) {
	home := t.TempDir()
	rbDir := filepath.Join(home, "rollback", "current")
	j, err := openJournalFor(rbDir, "ENG-1")
	if err != nil {
		t.Fatal(err)
	}
	_ = j.add(Entry{Op: opCreated, Name: "good", ID: "id-good", Group: "1"})
	_ = j.add(Entry{Op: opCreated, Name: "bad", ID: "id-bad", Group: "2"})
	_ = j.add(Entry{
		Op:    opPartialCommit,
		Names: []string{"1"},
		Token: "tok123",
		Done:  []doneContainer{{Name: "good", ID: "id-good"}},
	})
	j.close()

	var deleted []string
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.URL.Path == "/info":
			io.WriteString(w, `{"ID":"ENG-1"}`)
		case req.Method == http.MethodDelete && strings.HasPrefix(req.URL.Path, "/containers/"):
			deleted = append(deleted, req.URL.Path)
			w.WriteHeader(204)
		case req.Method == http.MethodGet && req.URL.Path == "/containers/id-good/json":
			io.WriteString(w, `{"Id":"id-good","Name":"/good","State":{"Status":"running","Running":true}}`)
		default:
			http.NotFound(w, req)
		}
		return true
	})
	dc := fake.Client()
	r := testRun(t, Deps{Docker: dc, Home: home}, Options{})
	r.opts.Link.Token = "tok123"
	r.engineID = "ENG-1"
	if err := r.recoverInterrupted(context.Background()); err != nil {
		t.Fatalf("resumePartial 应成功：%v", err)
	}
	if strings.Join(deleted, ",") != "/containers/id-bad" {
		t.Fatalf("只应删除失败组容器，实际删除：%v", deleted)
	}
	if _, err := os.Stat(rbDir); !os.IsNotExist(err) {
		t.Fatal("清理完成后应删除回滚目录")
	}
	// 用同一链接重试：skipDone 必须认出已保留的 good 并跳过。
	chk := &checked{}
	if err := r.skipDone(context.Background(), chk); err != nil {
		t.Fatalf("skipDone 失败：%v", err)
	}
	if !slices.Contains(chk.d.SkipContainers, "good") {
		t.Fatalf("恢复后重试跳过清单应包含已保留容器 good：%v", chk.d.SkipContainers)
	}
	// 换一台引擎（ENG-2）时，readDone 必须忽略旧引擎的清单。
	r.engineID = "ENG-2"
	if st, err := r.readDone(); err != nil || len(st.Containers) != 0 {
		t.Fatalf("不同引擎不应复用旧引擎的重试跳过清单：%+v err=%v", st, err)
	}
}

// 部分提交中断恢复两处边界保护：
//  1. state/in-*.json 写入失败时，必须阻塞进入新事务并保留 rollback/current 原日志（且 begin() 拒绝清空残留日志）；
//  2. 清单保存成功但有删不掉的清理残留时，必须走 parkLeftovers 移入 rollback/leftover-*，不能被紧随其后的 begin() 误删。
func TestResumePartialMergeDoneFailureBlocksAndLeftoversParked(t *testing.T) {
	t.Run("跳过清单写不进磁盘时阻止新事务并保住日志", func(t *testing.T) {
		home := t.TempDir()
		// 用普通文件占住 state 路径，让 mergeDone 确定写入失败。
		if err := os.WriteFile(filepath.Join(home, "state"), []byte("blocker"), 0o600); err != nil {
			t.Fatal(err)
		}
		rbDir := filepath.Join(home, "rollback", "current")
		j, err := openJournalFor(rbDir, "ENG-1")
		if err != nil {
			t.Fatal(err)
		}
		_ = j.add(Entry{Op: opCreated, Name: "good", ID: "id-good", Group: "1"})
		_ = j.add(Entry{Op: opPartialCommit, Names: []string{"1"}, Token: "tok1", Done: []doneContainer{{Name: "good", ID: "id-good"}}})
		j.close()

		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			if req.URL.Path == "/info" {
				io.WriteString(w, `{"ID":"ENG-1"}`)
				return true
			}
			w.WriteHeader(204)
			return true
		})
		r := testRun(t, Deps{Docker: fake.Client(), Home: home}, Options{})
		r.engineID = "ENG-1"
		if err := r.recoverInterrupted(context.Background()); err == nil {
			t.Fatal("mergeDone 持久化失败时 recoverInterrupted 必须返回阻塞错误")
		}
		if _, err := os.Stat(filepath.Join(rbDir, "journal.jsonl")); err != nil {
			t.Fatal("持久化失败时绝不能删除原事务日志")
		}
		if _, err := r.begin(nil, &checked{}, &bundleFiles{}, &scope{}); err == nil {
			t.Fatal("残留未处理事务日志时 begin() 必须拒绝清空并报错")
		}
	})

	t.Run("部分提交恢复仍有清理残留时挪到 leftover 不被 begin 误删", func(t *testing.T) {
		home := t.TempDir()
		rbDir := filepath.Join(home, "rollback", "current")
		j, err := openJournalFor(rbDir, "ENG-1")
		if err != nil {
			t.Fatal(err)
		}
		_ = j.add(Entry{Op: opRename, Name: "good", ID: "old-good", Backup: "good.dockhop-backup-1", Group: "1"})
		_ = j.add(Entry{Op: opCreated, Name: "good", ID: "id-good", Group: "1"})
		_ = j.add(Entry{Op: opPartialCommit, Names: []string{"1"}, Token: "tok2", Done: []doneContainer{{Name: "good", ID: "id-good"}}})
		j.close()

		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			switch {
			case req.URL.Path == "/info":
				io.WriteString(w, `{"ID":"ENG-1"}`)
			case req.Method == http.MethodDelete && strings.Contains(req.URL.Path, "old-good"):
				http.Error(w, `{"message":"busy"}`, http.StatusInternalServerError)
			default:
				w.WriteHeader(204)
			}
			return true
		})
		r := testRun(t, Deps{Docker: fake.Client(), Home: home}, Options{})
		r.engineID = "ENG-1"
		if err := r.recoverInterrupted(context.Background()); err != nil {
			t.Fatalf("仅剩清理残留时应挪到 leftover 并允许继续：%v", err)
		}
		leftovers, _ := filepath.Glob(filepath.Join(home, "rollback", "leftover-*"))
		if len(leftovers) != 1 {
			t.Fatalf("应已挪入 1 个 leftover 目录，实际：%v", leftovers)
		}
		// 紧接着 begin() 开始新事务，leftover 必须完整保留。
		mg, err := r.begin(nil, &checked{}, &bundleFiles{}, &scope{})
		if err != nil {
			t.Fatalf("挪走残留后 begin() 应成功：%v", err)
		}
		mg.j.close()
		if _, err := os.Stat(filepath.Join(leftovers[0], "journal.jsonl")); err != nil {
			t.Fatal("begin() 不应删除已挪开的 leftover 清理记录")
		}
	})
}
