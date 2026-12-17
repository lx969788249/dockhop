package backup

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lx969788249/dockhop/internal/compose"
	"github.com/lx969788249/dockhop/internal/docker"
)

// 用真实的 Compose 解析配置，模拟 Docker 返回的只读密码文件挂载。无需启动任何容器。
func TestReviewFileSecret(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	config := filepath.Join(dir, "compose.yaml")
	secret := filepath.Join(dir, "db_password.txt")
	const yaml = `services:
  db:
    image: mysql:8
    secrets: [db_password]
secrets:
  db_password:
    file: ./db_password.txt
`
	if err := os.WriteFile(config, []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("test fixture only"), 0600); err != nil {
		t.Fatal(err)
	}
	tool, err := compose.Detect(ctx, "")
	if err != nil || tool.Legacy() {
		t.Skip("需要 Docker Compose v2 或更高版本")
	}
	container := &docker.Container{Name: "/site-db-1", Mounts: []docker.Mount{
		{Type: "bind", Source: secret, Destination: "/run/secrets/db_password", Mode: "ro", RW: false},
	}}
	container.Config.Labels = map[string]string{labelService: "db"}
	container.Config.Image = "mysql:8"
	u := &unit{
		project: "site", workingDir: dir, files: []string{config},
		items: []*item{{c: container}},
	}
	r := testRun(t, Deps{}, Options{})
	p, err := collectProject(ctx, tool, u, []*bindInfo{{path: secret}}, nil, nil, r.Screen)
	if err != nil {
		t.Fatal(err)
	}
	if p.services["db"].Image != "mysql:8" {
		t.Fatal("Compose 没有正确解析测试项目")
	}
	err = r.confirmDrift(&collected{projects: []*projectInfo{p}})
	t.Logf("Compose %s，挂载差异 %v，迁出检查结果 %v", tool.Version, p.mountDrift, err)
	if err != nil {
		t.Error("不应因为配置中已声明的密码文件拒绝迁出")
	}
}
