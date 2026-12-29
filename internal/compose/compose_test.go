package compose

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestDeclaredFiles(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	for _, d := range []string{proj, filepath.Join(proj, "web"), filepath.Join(root, "ctx"), filepath.Join(root, "etc")} {
		os.MkdirAll(d, 0o755)
	}
	for _, f := range []string{"shared.env", "api.env", "etc/site.conf", "extra.yml"} {
		os.WriteFile(filepath.Join(root, f), []byte("x"), 0o644)
	}
	os.WriteFile(filepath.Join(proj, "local.env"), []byte("x"), 0o644)
	main := filepath.Join(proj, "compose.yml")
	os.WriteFile(main, []byte(`
include: ["../extra.yml"]
services:
  web:
    env_file: ../shared.env
    build: ./web
  api:
    env_file:
      - path: `+filepath.Join(root, "api.env")+`
        required: true
      - ./local.env
      - ${MISSING}/x.env
    build: {context: ../ctx}
  db:
    env_file: [../does-not-exist.env]
configs:
  nginx: {file: ../etc/site.conf}
secrets:
  pw: {file: ./local.env}
`), 0o644)
	got, unknown := DeclaredFiles(Project{Name: "p", WorkingDir: proj, Files: []string{main}})
	want := []string{
		filepath.Join(root, "api.env"), filepath.Join(root, "ctx"), filepath.Join(root, "etc", "site.conf"),
		filepath.Join(root, "extra.yml"), filepath.Join(root, "shared.env"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("项目目录以外写到的文件：\n实际 %v\n期望 %v", got, want)
	}
	if !reflect.DeepEqual(unknown, []string{"${MISSING}/x.env"}) {
		t.Errorf("带变量的路径要单独列出来提醒用户：%v", unknown)
	}
}

// -f 指定的、项目目录以外的配置文件本身也要迁移；include 要一层层读下去，被包含的文件里
// 的相对路径从它自己的目录算起；extends 引用的文件同样。
func TestDeclaredFilesFollowsReferences(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) string {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
		return p
	}
	main := write("app/compose.yml", "include:\n  - ../common/compose.yml\n  - path: ./sub/compose.yml\n    project_directory: ../lib\nservices:\n  web: {image: alpine}\n")
	prod := write("config/prod.yml", "services:\n  web: {env_file: ../app/prod.env}\n")
	write("app/prod.env", "MODE=prod\n")
	common := write("common/compose.yml", "include: [../nested/compose.yml]\nservices:\n  db: {image: alpine, env_file: ./service.env}\n")
	env := write("common/service.env", "X=1\n")
	commonDotEnv := write("common/.env", "TAG=1\n")
	nested := write("nested/compose.yml", "services:\n  worker:\n    extends: {file: ../base/svc.yml, service: base}\n")
	base := write("base/svc.yml", "services:\n  base: {image: alpine, env_file: ./base.env}\n")
	baseEnv := write("base/base.env", "Y=1\n")
	write("app/sub/compose.yml", "services:\n  lib: {image: alpine, env_file: ./lib.env}\n")
	libEnv := write("lib/lib.env", "Z=1\n")
	got, _ := DeclaredFiles(Project{Name: "app", WorkingDir: filepath.Join(root, "app"), Files: []string{main, prod}})
	want := []string{baseEnv, base, common, commonDotEnv, env, prod, libEnv, nested}
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("要一起迁移的文件：\n实际 %v\n期望 %v", got, want)
	}
}

// include 的 project_directory 用变量写时，不知道被包含的文件里的相对路径从哪里算起，那些
// 文件可能没找全：和别的带变量的路径一样列出来，让用户知道要自己确认。
func TestDeclaredFilesUnknownProjectDirectory(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) string {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
		return p
	}
	main := write("app/compose.yml", "include:\n  - path: ../common/compose.yml\n    project_directory: ${SHARED_DIR}\nservices:\n  web: {image: alpine}\n")
	common := write("common/compose.yml", "services:\n  job: {image: alpine, env_file: ./service.env}\n")
	write("runtime/service.env", "MODE=x\n")
	files, unknown := DeclaredFiles(Project{Name: "app", WorkingDir: filepath.Join(root, "app"), Files: []string{main}})
	if !reflect.DeepEqual(files, []string{common}) || !reflect.DeepEqual(unknown, []string{"${SHARED_DIR}"}) {
		t.Fatalf("要一起迁移的：%v；没法确定的：%v", files, unknown)
	}
}

// 同一个目录既是 build 上下文、里面的文件又被 env_file 写到时，只列出目录：
// 否则打包时同一个文件出现两次，迁入时整个包会被拒绝。
func TestDeclaredFilesNoOverlap(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "app"), 0o755)
	os.MkdirAll(filepath.Join(root, "shared"), 0o755)
	os.WriteFile(filepath.Join(root, "shared", "app.env"), []byte("x"), 0o644)
	main := filepath.Join(root, "app", "compose.yml")
	os.WriteFile(main, []byte("services:\n  web: {build: ../shared, env_file: ../shared/app.env}\n"), 0o644)
	got, _ := DeclaredFiles(Project{Name: "app", WorkingDir: filepath.Join(root, "app"), Files: []string{main}})
	if want := []string{filepath.Join(root, "shared")}; !reflect.DeepEqual(got, want) {
		t.Fatalf("实际 %v，期望 %v", got, want)
	}
}

func TestKeyLines(t *testing.T) {
	// 老的 docker-compose 报错后面跟着整段配置内容，要留住说明错误的那一行。
	text := "Creating network\nInvalid interpolation format for \"environment\" option in service \"waline\": \"{%- set x = r/^[0-9]+$/g -%}\n{%- if a -%}\n  b\n{%- endif -%}\""
	got := keyLines(text)
	if !strings.HasPrefix(got, "Invalid interpolation format") || strings.Count(got, "\n") != 2 {
		t.Errorf("应从报错那一行开始、最多 3 行：%q", got)
	}
	if got := keyLines("a\nb\nc\nd"); got != "b\nc\nd" {
		t.Errorf("没有报错字样时取最后 3 行：%q", got)
	}
}

// 副本个数从 docker compose config 的输出里读：deploy.replicas、scale，都没写时是 1。
// 依赖的服务也从这里读。
func TestServiceReplicas(t *testing.T) {
	var cfg struct {
		Services map[string]Service `json:"services"`
	}
	raw := `{"services":{"a":{"image":"x"},"b":{"deploy":{"replicas":3},"depends_on":{"c":{"condition":"service_healthy"},"a":{}}},"c":{"scale":2,"depends_on":["a"]},"d":{"deploy":{"resources":{}}}}}`
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	for svc, want := range map[string]int{"a": 1, "b": 3, "c": 2, "d": 1} {
		if got := cfg.Services[svc].Replicas(); got != want {
			t.Errorf("%s：%d，应为 %d", svc, got, want)
		}
	}
	// depends_on 两种写法都要认得。
	if got := cfg.Services["b"].Needs(); !reflect.DeepEqual(got, []string{"a", "c"}) {
		t.Errorf("b 依赖：%v", got)
	}
	if got := cfg.Services["c"].Needs(); !reflect.DeepEqual(got, []string{"a"}) {
		t.Errorf("c 依赖：%v", got)
	}
}

// up 有 --pull 选项时用 --pull missing（盖过配置里的 pull_policy: always）；老版本没有时不加。
func TestPullMissing(t *testing.T) {
	dir := t.TempDir()
	newer := filepath.Join(dir, "newer")
	older := filepath.Join(dir, "older")
	os.WriteFile(newer, []byte("#!/bin/sh\necho '      --pull string   Pull image before running'\n"), 0o755)
	os.WriteFile(older, []byte("#!/bin/sh\necho '      --no-start   Do not start the services'\n"), 0o755)
	if got := (&Tool{cmd: []string{newer}}).PullMissing(t.Context()); strings.Join(got, " ") != "--pull missing" {
		t.Errorf("有 --pull 时：%v", got)
	}
	if got := (&Tool{cmd: []string{older}}).PullMissing(t.Context()); got != nil {
		t.Errorf("没有 --pull 时不应加：%v", got)
	}
}

// 项目目录随挂载目录一起迁移时，迁入前检查只拿得到单独打包的配置文件：-f 的文件、项目的
// .env，以及配置里写到的、在项目目录里面的 env_file、include、extends、configs、secrets 文件。
// 目录（build 上下文）不要，项目目录以外的另外迁移。
func TestCheckFiles(t *testing.T) {
	proj := t.TempDir()
	for _, d := range []string{"web", "conf", "parts"} {
		os.MkdirAll(filepath.Join(proj, d), 0o755)
	}
	for _, f := range []string{".env", "conf/app.env", "conf/site.conf", "parts/base.yml", "parts/.env", "unused.txt"} {
		os.WriteFile(filepath.Join(proj, f), []byte("x"), 0o644)
	}
	os.WriteFile(filepath.Join(proj, "parts", "db.yml"), []byte("services:\n  db:\n    env_file: ../conf/app.env\n"), 0o644)
	main := filepath.Join(proj, "compose.yml")
	os.WriteFile(main, []byte(`
include: [parts/db.yml]
services:
  web:
    env_file: conf/app.env
    build: ./web
    extends: {file: parts/base.yml, service: base}
configs:
  site: {file: conf/site.conf}
`), 0o644)
	got := CheckFiles(Project{Name: "p", WorkingDir: proj, Files: []string{main}})
	var rel []string
	for _, f := range got {
		r, _ := filepath.Rel(proj, f)
		rel = append(rel, r)
	}
	want := ".env compose.yml conf/app.env conf/site.conf parts/.env parts/base.yml parts/db.yml"
	if strings.Join(rel, " ") != want {
		t.Errorf("检查用的配置文件：\n实际 %s\n期望 %s", strings.Join(rel, " "), want)
	}
}

// 启动时 --env-file 指定的文件：在项目目录外的随 DeclaredFiles 一起迁移，在项目目录里的进 CheckFiles；
// 调用 docker compose config / Exec 时原样带上 --env-file。
func TestEnvFilesDeclaredCheckedAndPassed(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "app")
	os.MkdirAll(proj, 0o755)
	main := filepath.Join(proj, "compose.yml")
	inEnv := filepath.Join(proj, "prod.env")
	outEnv := filepath.Join(root, "shared.env")
	os.WriteFile(main, []byte("services:\n  web: {image: alpine}\n"), 0o644)
	os.WriteFile(inEnv, []byte("A=1\n"), 0o644)
	os.WriteFile(outEnv, []byte("B=2\n"), 0o644)

	p := Project{Name: "app", WorkingDir: proj, Files: []string{main}, EnvFiles: []string{inEnv, outEnv}}
	outside, _ := DeclaredFiles(p)
	if !reflect.DeepEqual(outside, []string{outEnv}) {
		t.Errorf("项目外的 --env-file 应进入 DeclaredFiles：%v", outside)
	}
	check := CheckFiles(p)
	if !reflect.DeepEqual(check, []string{main, inEnv}) {
		t.Errorf("项目内的 --env-file 应进入 CheckFiles：%v", check)
	}

	bin := filepath.Join(root, "fake-compose")
	logPath := filepath.Join(root, "argv.log")
	os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+logPath+"\necho '{\"services\":{}}'\n"), 0o755)
	tool := &Tool{cmd: []string{bin}, Version: "2.38.0"}
	if _, err := tool.Services(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if err := tool.Exec(t.Context(), p, func(string, ...any) {}, "up", "--no-start"); err != nil {
		t.Fatal(err)
	}
	logged, _ := os.ReadFile(logPath)
	wantFlag := "--env-file " + inEnv + " --env-file " + outEnv
	if strings.Count(string(logged), wantFlag) != 2 {
		t.Errorf("Services 和 Exec 都应带上 %q：\n%s", wantFlag, logged)
	}
	if !strings.Contains(string(logged), "--profile * config --format json") {
		t.Errorf("Services 应带上 --profile * 才能读出带 profiles 的服务：\n%s", logged)
	}
}

// 项目目录是 /root 这类共享目录时，ProjectFiles 只挑出项目声明的文件和子目录，
// 跳过无关文件，去掉嵌套重复，build: . 指向目录本身时跳过并告知调用方。
func TestProjectFiles(t *testing.T) {
	proj := t.TempDir()
	for _, d := range []string{".ssh", "sub"} {
		os.MkdirAll(filepath.Join(proj, d), 0o755)
	}
	for _, f := range []string{".ssh/authorized_keys", ".env", "prod.env", "sub/Dockerfile", "sub/app.env", "unrelated.txt"} {
		os.WriteFile(filepath.Join(proj, f), []byte("x"), 0o644)
	}
	main := filepath.Join(proj, "compose.yml")
	os.WriteFile(main, []byte(`
services:
  web:
    build: .
    env_file: ./sub/app.env
  api:
    build: ./sub
`), 0o644)
	got, skippedSelf := ProjectFiles(Project{Name: "p", WorkingDir: proj, Files: []string{main}, EnvFiles: []string{filepath.Join(proj, "prod.env")}})
	if !skippedSelf {
		t.Error("build: . 指向项目目录本身时应标记 skippedSelf")
	}
	var rel []string
	for _, f := range got {
		r, _ := filepath.Rel(proj, f)
		rel = append(rel, r)
	}
	want := ".env compose.yml prod.env sub"
	if strings.Join(rel, " ") != want {
		t.Errorf("ProjectFiles：\n实际 %s\n期望 %s", strings.Join(rel, " "), want)
	}
}

// Detect 固定 DOCKER_HOST 并清除 DOCKER_CONTEXT，确保外部 docker compose 命令和 Go 客户端连向同一个引擎。
func TestDetectPinsDockerHostAndStripsContext(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o700)
	envLog := filepath.Join(dir, "env.log")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_CONTEXT", "remote-ctx")
	t.Setenv("DOCKER_HOST", "tcp://wrong:2375")
	t.Setenv("FAKE_ENV_LOG", envLog)
	os.WriteFile(filepath.Join(bin, "docker"), []byte(`#!/bin/sh
printf 'HOST=%s CTX=%s ARGS=%s\n' "$DOCKER_HOST" "$DOCKER_CONTEXT" "$*" >> "$FAKE_ENV_LOG"
case " $* " in
 *" version "*) echo 2.38.0 ;;
 *" config "*) echo '{"services":{"web":{"image":"alpine"}}}' ;;
esac
`), 0o700)

	const wantHost = "unix:///tmp/pinned-docker.sock"
	tool, err := Detect(context.Background(), wantHost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Services(context.Background(), Project{Name: "p", WorkingDir: dir}); err != nil {
		t.Fatal(err)
	}
	if err := tool.Exec(context.Background(), Project{Name: "p", WorkingDir: dir}, func(string, ...any) {}, "up", "--no-start"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(envLog)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) < 3 {
		t.Fatalf("应记录 Detect/Services/Exec 三次调用：%s", raw)
	}
	for _, line := range lines {
		if !strings.HasPrefix(line, "HOST="+wantHost+" CTX= ") {
			t.Errorf("每次 compose 调用都必须固定 DOCKER_HOST 且清空 DOCKER_CONTEXT，实际：%q", line)
		}
	}
}

// 文件型 secrets / configs 解析成只读 bind 挂载（支持短写法、相对/绝对自定义 target、多服务共享），
// 非文件型（environment、content、external）不生成 bind 挂载。
func TestParseFileSecretsAndConfigs(t *testing.T) {
	raw := `{
		"services": {
			"db": {
				"image": "mysql:8",
				"volumes": [{"type": "volume", "source": "pgdata", "target": "/var/lib/mysql"}],
				"secrets": [
					"short_sec",
					{"source": "db_pass", "target": "rel_pass"},
					{"source": "db_pass", "target": "/etc/mysql/pass.txt"},
					{"source": "env_sec", "target": "/run/secrets/env_sec"},
					{"source": "ext_sec"}
				],
				"configs": [
					{"source": "app_cfg"},
					{"source": "app_cfg", "target": "sub.conf"},
					{"source": "app_cfg", "target": "/etc/app/app.conf"},
					{"source": "inline_cfg"},
					{"source": "ext_cfg"}
				]
			},
			"app": {
				"image": "nginx",
				"secrets": [{"source": "db_pass", "target": "/run/secrets/db_pass"}]
			}
		},
		"volumes": {"pgdata": {"name": "site_pgdata"}},
		"secrets": {
			"short_sec": {"file": "/srv/site/short.txt"},
			"db_pass": {"file": "/srv/site/db_password.txt"},
			"env_sec": {"environment": "SECRET_ENV"},
			"ext_sec": {"external": true}
		},
		"configs": {
			"app_cfg": {"file": "/srv/site/app.conf"},
			"inline_cfg": {"content": "hello"},
			"ext_cfg": {"external": {"name": "global_cfg"}}
		}
	}`
	svcs, err := parseServicesJSON([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	wantDB := []VolumeMount{
		{Type: "bind", Source: "/srv/site/app.conf", Target: "/app_cfg", ReadOnly: true},
		{Type: "bind", Source: "/srv/site/app.conf", Target: "/sub.conf", ReadOnly: true},
		{Type: "bind", Source: "/srv/site/app.conf", Target: "/etc/app/app.conf", ReadOnly: true},
		{Type: "bind", Source: "/srv/site/short.txt", Target: "/run/secrets/short_sec", ReadOnly: true},
		{Type: "bind", Source: "/srv/site/db_password.txt", Target: "/run/secrets/rel_pass", ReadOnly: true},
		{Type: "bind", Source: "/srv/site/db_password.txt", Target: "/etc/mysql/pass.txt", ReadOnly: true},
		{Type: "volume", Source: "pgdata", Target: "/var/lib/mysql", Volume: "site_pgdata"},
	}
	if !reflect.DeepEqual(svcs["db"].Mounts(), wantDB) {
		t.Fatalf("db.Mounts() =\n%+v\nwant\n%+v", svcs["db"].Mounts(), wantDB)
	}
	wantApp := []VolumeMount{
		{Type: "bind", Source: "/srv/site/db_password.txt", Target: "/run/secrets/db_pass", ReadOnly: true},
	}
	if !reflect.DeepEqual(svcs["app"].Mounts(), wantApp) {
		t.Fatalf("app.Mounts() =\n%+v\nwant\n%+v", svcs["app"].Mounts(), wantApp)
	}
}

// R-11：Services() 调用 docker compose config 时必须带上 --project-directory，确保带自定义 -f 时
// 相对路径、默认 .env 与未声明目录基准与 Up() 完全一致。
func TestServicesPassesProjectDirectory(t *testing.T) {
	dir := t.TempDir()
	projDir := filepath.Join(dir, "proj")
	os.MkdirAll(projDir, 0o755)
	argsFile := filepath.Join(dir, "args.txt")
	script := filepath.Join(dir, "fake-docker.sh")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsFile + "\nprintf '%s' '{\"services\":{\"web\":{\"image\":\"nginx\"}}}'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	tool := &Tool{cmd: []string{script, "compose"}}
	svcs, err := tool.Services(context.Background(), Project{
		Name:       "site",
		WorkingDir: projDir,
		Files:      []string{filepath.Join(dir, "external.yml")},
	})
	if err != nil {
		t.Fatalf("Services 失败：%v", err)
	}
	if svcs["web"].Image != "nginx" {
		t.Fatalf("未解析出服务配置：%+v", svcs)
	}
	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawArgs)), "\n")
	found := false
	for i := 0; i+1 < len(lines); i++ {
		if lines[i] == "--project-directory" && lines[i+1] == projDir {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("Services() 未传入 --project-directory %s，实际参数：%v", projDir, lines)
	}
}

// R-13：当 configs / secrets 与显式 volumes 声明同一容器目标路径时，Mounts() 把 volumes 放在后面，
// 保证按后写覆盖前写归一时显式 volumes 优先于 configs/secrets，与 Compose 实际挂载行为一致。
func TestMountPrecedenceVolumesOverSecretsAndConfigs(t *testing.T) {
	raw := `{
		"services": {
			"app": {
				"volumes": [{"type": "bind", "source": "/srv/override.conf", "target": "/etc/app.conf"}],
				"configs": [{"source": "cfg", "target": "/etc/app.conf"}],
				"secrets": [{"source": "sec", "target": "/etc/app.conf"}]
			}
		},
		"configs": {"cfg": {"file": "/srv/cfg.conf"}},
		"secrets": {"sec": {"file": "/srv/sec.conf"}}
	}`
	svcs, err := parseServicesJSON([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	mounts := svcs["app"].Mounts()
	if len(mounts) != 3 || mounts[2].Source != "/srv/override.conf" {
		t.Fatalf("显式 volumes 应排在 configs/secrets 之后以获得最高优先级：%+v", mounts)
	}
}
