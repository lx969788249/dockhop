package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/docker/dockertest"
	"github.com/lx969788249/dockhop/internal/ui"
)

// menuInventory 是菜单测试用的服务：单独的容器 web（在运行）、cache（已停止），Compose 项目 site（两个容器），
// 面板自身 panel；不能迁移的 dockhop-helper。
func menuInventory() *inventory {
	mk := func(name string, running bool) *item {
		c := &docker.Container{Name: "/" + name}
		c.State.Running = running
		return &item{c: c}
	}
	web, cache, app, db, panel := mk("web", true), mk("cache", false), mk("site-app-1", true), mk("site-db-1", true), mk("panel", true)
	inv := &inventory{
		units: []*unit{{items: []*item{web}}, {items: []*item{cache}}, {project: "site", items: []*item{app, db}},
			{items: []*item{panel}, panel: true}},
		unitOf: map[*item]*unit{}, byName: map[string]*item{}, notMoving: []string{"dockhop-helper（DockHop 自己的临时容器）"},
	}
	for _, u := range inv.units {
		for _, it := range u.items {
			inv.unitOf[it] = u
			inv.byName[it.name()] = it
		}
	}
	return inv
}

func labelsOf(units []*unit) string {
	var out []string
	for _, u := range units {
		out = append(out, u.label())
	}
	return strings.Join(out, ",")
}

// --include 按容器名选：Compose 项目里的容器整个项目一起迁移（说一声，只说一次）；找不到的、不能迁移的停下。
func TestChooseUnitsByName(t *testing.T) {
	inv := menuInventory()
	var out bytes.Buffer
	chosen, err := chooseUnits(inv, []string{"site-db-1", "web", "site-app-1"}, ui.New(&out, false, nil), ui.NewPrompter(nil, &out))
	if err != nil || labelsOf(chosen) != "site,web" || strings.Count(out.String(), "一起迁移") != 1 {
		t.Errorf("选到 %s（%v）\n%s", labelsOf(chosen), err, out.String())
	}
	inv.byName["orphan"] = &item{c: &docker.Container{Name: "/orphan"}}
	for _, name := range []string{"nope", "orphan"} {
		if _, err := chooseUnits(inv, []string{name}, ui.New(&out, false, nil), nil); err == nil {
			t.Errorf("%s 应停下", name)
		}
	}
}

// 菜单：单独的容器和 Compose 项目分开列，后面 [ ] 里写补充说明，不能迁移的单独列出；序号可以用逗号、中文逗号、
// 顿号、空格分开，重复的只算一次，写错了说明后重新问；直接回车是除了面板自身的全部。
func TestChooseUnitsFromMenu(t *testing.T) {
	for _, c := range []struct{ input, want string }{
		{"\n", "web,cache,site"},
		{"3，1、3 2\n", "site,web,cache"},
		{"0\nx\n,\n4\n", "panel"},
	} {
		var out bytes.Buffer
		chosen, err := chooseUnits(menuInventory(), nil, ui.New(&out, false, nil), ui.NewPrompter(strings.NewReader(c.input), &out))
		if err != nil || labelsOf(chosen) != c.want {
			t.Errorf("输入 %q：选到 %s（%v），应为 %s\n%s", c.input, labelsOf(chosen), err, c.want, out.String())
		}
	}
	var out bytes.Buffer
	chooseUnits(menuInventory(), nil, ui.New(&out, false, nil), ui.NewPrompter(strings.NewReader("0\nx\n,\n4\n"), &out))
	want := "  单独的容器：\n    1. web\n    2. cache  [已停止]\n    4. panel  [面板自身，回车时不包含]\n" +
		"  Compose 项目（项目里的容器一起迁移）：\n    3. site  [2 个容器]\n" +
		"  不能迁移：\n    · dockhop-helper（DockHop 自己的临时容器）\n" +
		"\n请输入要迁移的序号，多个用逗号隔开（例如 1,3），直接回车迁移全部（不含面板自身）：序号 0 不对，请输入 1 到 4 之间的数字\n"
	if !strings.HasPrefix(out.String(), want) || strings.Count(out.String(), "请输入要迁移的序号") != 4 ||
		!strings.Contains(out.String(), "序号 x 不对") || !strings.Contains(out.String(), "请至少选择一项") {
		t.Errorf("菜单：\n%s", out.String())
	}
	inv := menuInventory()
	inv.units = inv.units[3:] // 只剩面板自身
	if chosen, err := chooseUnits(inv, nil, ui.New(&out, false, nil), ui.NewPrompter(strings.NewReader("\n1\n"), &out)); err != nil ||
		labelsOf(chosen) != "panel" || !strings.Contains(out.String(), "除了面板自身没有别的容器了") {
		t.Errorf("只有面板自身时直接回车应重新问：%s（%v）", labelsOf(chosen), err)
	}
	if _, err := chooseUnits(menuInventory(), nil, ui.New(&out, false, nil), ui.NewPrompter(nil, &out)); err == nil {
		t.Error("不能提问时应停下")
	}
}

// 同一个 Compose 项目不同容器上的 -f 和 --env-file 标签要合并起来（不能只看第一个容器）；
// 只用了项目目录默认 .env 的不用额外记 --env-file；--env-file 指向的临时文件已经删掉时，
// 项目仍按 Compose 迁移，不降级成独立容器。
func TestBuildInventoryMergesComposeFilesAndEnvFiles(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "app")
	os.MkdirAll(proj, 0o755)
	baseYml := filepath.Join(proj, "compose.yml")
	extraYml := filepath.Join(proj, "compose.override.yml")
	prodEnv := filepath.Join(root, "prod.env")
	dotEnv := filepath.Join(proj, ".env")
	for _, f := range []string{baseYml, extraYml, prodEnv, dotEnv} {
		os.WriteFile(f, []byte("x\n"), 0o644)
	}
	defProj := filepath.Join(root, "def")
	os.MkdirAll(defProj, 0o755)
	defYml := filepath.Join(defProj, "compose.yml")
	defDotEnv := filepath.Join(defProj, ".env")
	os.WriteFile(defYml, []byte("x\n"), 0o644)
	os.WriteFile(defDotEnv, []byte("A=1\n"), 0o644)

	missingEnv := filepath.Join(root, "gone.env")
	inspect := map[string]string{
		"a-web": fmt.Sprintf(`{"Id":"a-web","Name":"/app-web-1","Config":{"Labels":{`+
			`"com.docker.compose.project":"app","com.docker.compose.service":"web",`+
			`"com.docker.compose.project.working_dir":%q,`+
			`"com.docker.compose.project.config_files":%q,`+
			`"com.docker.compose.project.environment_file":%q}}}`, proj, baseYml, prodEnv+","+missingEnv),
		"a-db": fmt.Sprintf(`{"Id":"a-db","Name":"/app-db-1","Config":{"Labels":{`+
			`"com.docker.compose.project":"app","com.docker.compose.service":"db",`+
			`"com.docker.compose.project.working_dir":%q,`+
			`"com.docker.compose.project.config_files":%q,`+
			`"com.docker.compose.project.environment_file":%q}}}`, proj, baseYml+","+extraYml, dotEnv+","+prodEnv),
		"d-web": fmt.Sprintf(`{"Id":"d-web","Name":"/def-web-1","Config":{"Labels":{`+
			`"com.docker.compose.project":"def","com.docker.compose.service":"web",`+
			`"com.docker.compose.project.working_dir":%q,`+
			`"com.docker.compose.project.config_files":%q,`+
			`"com.docker.compose.project.environment_file":%q}}}`, defProj, defYml, defDotEnv),
	}
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Path == "/containers/json":
			io.WriteString(w, `[{"Id":"a-web","Names":["/app-web-1"]},{"Id":"a-db","Names":["/app-db-1"]},{"Id":"d-web","Names":["/def-web-1"]}]`)
		case strings.HasPrefix(r.URL.Path, "/containers/") && strings.HasSuffix(r.URL.Path, "/json"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/containers/"), "/json")
			io.WriteString(w, inspect[id])
		default:
			return false
		}
		return true
	})
	var out bytes.Buffer
	inv, err := buildInventory(context.Background(), fake.Client(), ui.New(&out, false, nil))
	if err != nil {
		t.Fatal(err)
	}
	byProj := map[string]*unit{}
	for _, u := range inv.units {
		if u.project != "" {
			byProj[u.project] = u
		}
	}
	app := byProj["app"]
	if app == nil {
		t.Fatalf("应识别出 app 项目：%+v", inv.units)
	}
	if !slices.Equal(app.files, []string{baseYml, extraYml}) {
		t.Errorf("app 的配置文件应合并两个容器：%v", app.files)
	}
	if !slices.Equal(app.envFiles, []string{prodEnv, dotEnv}) {
		t.Errorf("app 的 envFiles 应合并且去掉不存在的：%v", app.envFiles)
	}
	def := byProj["def"]
	if def == nil || len(def.envFiles) != 0 {
		t.Errorf("只有默认 .env 时不需要额外记 envFiles：%+v", def)
	}
}

// 源服务器上本来就处于“不健康”或“正在重启”的容器，菜单里要标出来提醒用户。
func TestUnitTagsShowUnhealthyAndRestarting(t *testing.T) {
	var unhealthy, restarting docker.Container
	_ = json.Unmarshal([]byte(`{"Name":"/api","State":{"Status":"running","Running":true,"Health":{"Status":"unhealthy"}}}`), &unhealthy)
	_ = json.Unmarshal([]byte(`{"Name":"/worker","State":{"Status":"restarting","Running":true}}`), &restarting)

	if got := strings.Join((&unit{items: []*item{{c: &unhealthy}}}).tags(), ","); got != "不健康" {
		t.Errorf("不健康的独立容器标签：%q", got)
	}
	if got := strings.Join((&unit{items: []*item{{c: &restarting}}}).tags(), ","); got != "正在重启" {
		t.Errorf("正在重启的独立容器标签：%q", got)
	}
	proj := &unit{project: "app", items: []*item{{c: &unhealthy}, {c: &restarting}}}
	if got := strings.Join(proj.tags(), ","); !strings.Contains(got, "有容器正在重启") || !strings.Contains(got, "有容器不健康") {
		t.Errorf("Compose 项目标签应标出异常状态：%q", got)
	}
}
