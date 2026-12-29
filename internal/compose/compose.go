// Package compose 调用服务器上已安装的 docker compose：算配置摘要、找出配置引用的
// 文件、启动项目。Compose 的配置规则复杂，自己解析容易出错，所以一律交给它本身。
package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"sort"
	"strings"
	"time"
)

// Tool 是一个可用的 Compose 命令。host 固定它连接的 Docker 引擎地址，避免被外部 Docker CLI context 带偏。
type Tool struct {
	cmd     []string // 例如 ["docker", "compose"] 或 ["docker-compose"]
	host    string
	Version string
}

// ErrNotFound 表示服务器上没有安装 Compose。
var ErrNotFound = errors.New("没有找到 docker compose")

// Detect 找出服务器上的 Compose：优先用 docker compose 插件，其次是独立的 docker-compose。
// host 是 Go Docker 客户端实际连接的引擎地址；非空时会通过 DOCKER_HOST 固定到同一引擎并清除 DOCKER_CONTEXT。
func Detect(ctx context.Context, host string) (*Tool, error) {
	for _, cmd := range [][]string{{"docker", "compose"}, {"docker-compose"}} {
		if _, err := exec.LookPath(cmd[0]); err != nil {
			continue
		}
		out, err := run(ctx, "", host, append(append([]string{}, cmd...), "version", "--short"))
		if err != nil {
			continue
		}
		return &Tool{cmd: cmd, host: host, Version: strings.TrimPrefix(strings.TrimSpace(out), "v")}, nil
	}
	return nil, ErrNotFound
}

// Legacy 表示是老的 Python 版 docker-compose（1.x），它不支持部分新功能。
func (t *Tool) Legacy() bool { return strings.HasPrefix(t.Version, "1.") }

// PullMissing 是 up 只在本机没有镜像时才去拉的选项。迁入时镜像已经就位（和旧服务器上的
// 一模一样），配置里写了 pull_policy: always 的服务也不能被换成仓库里的新版本，连不上镜像
// 仓库时更不能因此失败。这个选项会盖过配置里的 pull_policy；Compose 太老、没有它时返回空。
func (t *Tool) PullMissing(ctx context.Context) []string {
	out, err := run(ctx, "", t.host, append(append([]string{}, t.cmd...), "up", "--help"))
	if err != nil || !strings.Contains(out, "--pull") {
		return nil
	}
	return []string{"--pull", "missing"}
}

// String 返回命令名，用于日志和提示。
func (t *Tool) String() string { return strings.Join(t.cmd, " ") + " " + t.Version }

// Project 是一个 Compose 项目的位置。
type Project struct {
	Name       string
	WorkingDir string
	Files      []string // 启动时用的配置文件（绝对路径，或相对于项目目录）
	EnvFiles   []string // 启动时 --env-file 指定的文件（可为空）
}

func (t *Tool) args(p Project, withDir bool, extra ...string) []string {
	a := append([]string{}, t.cmd...)
	a = append(a, "-p", p.Name)
	if withDir {
		a = append(a, "--project-directory", p.WorkingDir)
	}
	for _, f := range p.Files {
		a = append(a, "-f", f)
	}
	for _, f := range p.EnvFiles {
		a = append(a, "--env-file", f)
	}
	return append(a, extra...)
}

// VolumeMount 是 Compose 配置里一个服务的挂载声明（由 docker compose config --format json 展开）。
type VolumeMount struct {
	Type      string `json:"type"`      // volume、bind、tmpfs 等
	Source    string `json:"source"`    // 卷键名或宿主机路径；匿名卷为空
	Target    string `json:"target"`    // 容器内挂载路径
	ReadOnly  bool   `json:"read_only"` // 只读挂载
	VolumeOpt *struct {
		Subpath string `json:"subpath"`
	} `json:"volume"`
	Volume string `json:"-"` // type=="volume" 时解析后的实际 Docker 卷名；匿名卷为空
}

// Subpath 返回卷内子路径（去掉多余斜杠和前导斜杠）；未指定时为空。
func (v VolumeMount) Subpath() string {
	if v.VolumeOpt == nil || v.VolumeOpt.Subpath == "" {
		return ""
	}
	s := strings.TrimPrefix(path.Clean(strings.ReplaceAll(v.VolumeOpt.Subpath, "\\", "/")), "/")
	if s == "." {
		return ""
	}
	return s
}

// FileObjectRef 是 Compose 服务里引用的单个 secret 或 config 项（短写法字符串或 {source, target} 对象）。
type FileObjectRef struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

func (r *FileObjectRef) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		r.Source = s
		return nil
	}
	var obj struct {
		Source string `json:"source"`
		Target string `json:"target"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	r.Source, r.Target = obj.Source, obj.Target
	return nil
}

// Service 是按现在的文件算出来的一个服务的配置（只取用到的部分）。
type Service struct {
	Image       string             `json:"image"`
	Environment map[string]*string `json:"environment"`
	Volumes     []VolumeMount      `json:"volumes"`
	Secrets     []FileObjectRef    `json:"secrets"`
	Configs     []FileObjectRef    `json:"configs"`
	FileMounts  []VolumeMount      `json:"-"` // 顶层文件型 secrets / configs 解析出的只读 bind 挂载
	Scale       *int               `json:"scale"`
	Deploy      *struct {
		Replicas *int `json:"replicas"`
	} `json:"deploy"`
	DependsOn any `json:"depends_on"` // 名字: {condition…}，或者名字的列表
}

// Mounts 返回服务声明的全部挂载：按 Docker Compose 优先级排列（文件型 configs → secrets → 显式 volumes），
// 同目标路径出现冲突时由后面的显式 volumes 覆盖前面的 secrets / configs。
func (s Service) Mounts() []VolumeMount {
	if len(s.FileMounts) == 0 {
		return s.Volumes
	}
	out := make([]VolumeMount, 0, len(s.FileMounts)+len(s.Volumes))
	out = append(out, s.FileMounts...)
	out = append(out, s.Volumes...)
	return out
}

// Needs 是服务依赖（depends_on）的其他服务，按名字排好。
func (s Service) Needs() []string {
	var out []string
	switch v := s.DependsOn.(type) {
	case map[string]any:
		for name := range v {
			out = append(out, name)
		}
	case []any:
		for _, name := range v {
			if n, ok := name.(string); ok {
				out = append(out, n)
			}
		}
	}
	sort.Strings(out)
	return out
}

// NeedsHealthy 返回 depends_on 里明确要求 condition: service_healthy 的依赖服务名（按名字排好）。
func (s Service) NeedsHealthy() []string {
	m, ok := s.DependsOn.(map[string]any)
	if !ok {
		return nil
	}
	var out []string
	for name, raw := range m {
		cfg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if cond, _ := cfg["condition"].(string); cond == "service_healthy" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// Replicas 是配置文件里写的副本个数（deploy.replicas 或 scale），没写时是 1。
func (s Service) Replicas() int {
	switch {
	case s.Deploy != nil && s.Deploy.Replicas != nil:
		return *s.Deploy.Replicas
	case s.Scale != nil:
		return *s.Scale
	}
	return 1
}

// Services 按现在的文件（含 .env、env_file 和当前的环境变量）算出每个服务最终的
// 镜像和环境变量，用来和正在运行的容器核对。老的 docker-compose 1.x 输出的不是
// JSON，返回空。
//
// 不用 config --hash：服务用了 env_file 时，它算出的摘要和启动时记在容器上的不一样，
// 即使文件完全没改过（第 0 阶段之后在 Compose v5 上实测）。
func (t *Tool) Services(ctx context.Context, p Project) (map[string]Service, error) {
	if t.Legacy() {
		return nil, nil
	}
	out, err := run(ctx, p.WorkingDir, t.host, t.args(p, true, "--profile", "*", "config", "--format", "json"))
	if err != nil {
		return nil, err
	}
	return parseServicesJSON([]byte(out))
}

type fileObjectDef struct {
	File        string `json:"file"`
	Environment string `json:"environment"`
	Content     string `json:"content"`
	External    any    `json:"external"`
}

func (d fileObjectDef) isFileMount() bool {
	if d.File == "" || d.Environment != "" || d.Content != "" {
		return false
	}
	switch v := d.External.(type) {
	case bool:
		return !v
	case map[string]any:
		return false
	default:
		return true
	}
}

func parseServicesJSON(raw []byte) (map[string]Service, error) {
	var cfg struct {
		Services map[string]Service `json:"services"`
		Volumes  map[string]struct {
			Name string `json:"name"`
		} `json:"volumes"`
		Configs map[string]fileObjectDef `json:"configs"`
		Secrets map[string]fileObjectDef `json:"secrets"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("读不懂 docker compose config 的输出：%v", err)
	}
	for name, svc := range cfg.Services {
		for i := range svc.Volumes {
			v := &svc.Volumes[i]
			if v.Type != "volume" || v.Source == "" {
				continue
			}
			if top, ok := cfg.Volumes[v.Source]; ok && top.Name != "" {
				v.Volume = top.Name
			} else {
				v.Volume = v.Source
			}
		}
		svc.FileMounts = append(
			resolveFileMounts(svc.Configs, cfg.Configs, "/"),
			resolveFileMounts(svc.Secrets, cfg.Secrets, "/run/secrets")...,
		)
		cfg.Services[name] = svc
	}
	return cfg.Services, nil
}

// resolveFileMounts 按 Docker Compose 的挂载规则，把文件型 configs（默认 /<source>）和
// secrets（默认 /run/secrets/<source>）转成只读 bind 挂载；非文件型（environment、content、external）跳过。
func resolveFileMounts(refs []FileObjectRef, defs map[string]fileObjectDef, defaultDir string) []VolumeMount {
	var out []VolumeMount
	for _, ref := range refs {
		if ref.Source == "" {
			continue
		}
		def, ok := defs[ref.Source]
		if !ok || !def.isFileMount() {
			continue
		}
		target := ref.Target
		switch {
		case target == "":
			target = path.Join(defaultDir, ref.Source)
		case !strings.HasPrefix(target, "/"):
			target = path.Join(defaultDir, target)
		default:
			target = path.Clean(target)
		}
		out = append(out, VolumeMount{
			Type:     "bind",
			Source:   def.File,
			Target:   target,
			ReadOnly: true,
		})
	}
	return out
}

// ExecError 表示 Compose 子命令执行失败：Cmd 不含配置内容，Detail 为节选的原始报错行（仅本地显示与记录）。
type ExecError struct {
	Cmd    string
	Detail string
}

func (e *ExecError) Error() string {
	if e.Detail == "" {
		return e.Cmd + " 失败"
	}
	return e.Cmd + " 失败：" + e.Detail
}

// Exec 在项目目录里执行一条 compose 命令（例如 up --no-start），输出写进日志。
// 失败时返回 *ExecError，调用方可分离安全摘要与仅本地展示的原始报错行。
func (t *Tool) Exec(ctx context.Context, p Project, logf func(string, ...any), args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	argv := t.args(p, true, args...)
	logf("$ %s", strings.Join(argv, " "))
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = p.WorkingDir
	pinHost(cmd, t.host)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if text != "" {
		logf("%s", text)
	}
	if err != nil {
		return &ExecError{Cmd: strings.Join(args[:min(len(args), 2)], " "), Detail: keyLines(text)}
	}
	return nil
}

// keyLines 从 Compose 的输出里挑出说明错误的那几行：从第一行写着 error、invalid 之类的
// 行开始（报错后面常跟着很长的配置内容），最多 3 行，每行最多 200 个字符。
func keyLines(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	start := len(lines) - 3
	for i, l := range lines {
		low := strings.ToLower(l)
		if strings.Contains(low, "error") || strings.Contains(low, "invalid") || strings.Contains(low, "unsupported") ||
			strings.Contains(low, "not found") || strings.Contains(low, "no such") || strings.Contains(low, "failed") {
			start = i
			break
		}
	}
	start = max(start, 0)
	out := lines[start:min(start+3, len(lines))]
	for i, l := range out {
		if r := []rune(strings.TrimSpace(l)); len(r) > 200 {
			out[i] = string(r[:200]) + "…"
		}
	}
	return strings.Join(out, "\n")
}

func run(ctx context.Context, dir, host string, argv []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	pinHost(cmd, host)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("%s：%s", strings.Join(argv[:min(len(argv), 2)], " "), msg)
	}
	return stdout.String(), nil
}

// pinHost 把子进程的 DOCKER_HOST 固定为 host 并清除 DOCKER_CONTEXT，避免活动 Docker CLI context
// 让 Compose 连到另一个引擎，也避免 DOCKER_HOST 与 DOCKER_CONTEXT 同时存在时报错。
func pinHost(cmd *exec.Cmd, host string) {
	if host == "" {
		return
	}
	var env []string
	for _, kv := range cmd.Environ() {
		if strings.HasPrefix(kv, "DOCKER_HOST=") || strings.HasPrefix(kv, "DOCKER_CONTEXT=") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env, "DOCKER_HOST="+host)
}
