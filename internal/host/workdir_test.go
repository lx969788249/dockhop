package host

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorkspaceRootNoDoubleNesting(t *testing.T) {
	if got := WorkspaceRoot("/data/dockhop"); got != "/data/dockhop/.dockhop-work" {
		t.Fatalf("got %q", got)
	}
	if got := WorkspaceRoot("/data/dockhop/.dockhop-work"); got != "/data/dockhop/.dockhop-work" {
		t.Fatalf("不应重复套用 .dockhop-work：%q", got)
	}
	if got := WorkspaceRoot("/mnt/nvme/.dockhop-work/"); got != "/mnt/nvme/.dockhop-work" {
		t.Fatalf("尾部斜杠不应重复套用：%q", got)
	}
}

func TestOwnedWorkdirLifecycleAndSafety(t *testing.T) {
	parent := t.TempDir()
	ws, err := PrepareOwnedWorkdir(parent)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(parent, WorkdirName)
	if ws != want {
		t.Fatalf("ws = %q, want %q", ws, want)
	}
	if !IsOwnedWorkdir(ws) {
		t.Fatal("新创建的工作区应带归属标记")
	}
	// 再次调用（无论是父目录还是工作区自身）都应直接复用且不嵌套。
	if ws2, err := PrepareOwnedWorkdir(ws); err != nil || ws2 != ws {
		t.Fatalf("复用工作区失败：ws2=%q err=%v", ws2, err)
	}
	// 目录内还有任务文件时，RemoveOwnedWorkdirIfEmpty 绝不删除。
	task := filepath.Join(ws, "in-abc")
	if err := os.Mkdir(task, 0o700); err != nil {
		t.Fatal(err)
	}
	RemoveOwnedWorkdirIfEmpty(ws)
	if _, err := os.Stat(task); err != nil {
		t.Fatalf("非空工作区不应被删：%v", err)
	}
	// 任务清空后只删除 .dockhop-work 自身，绝不删除父目录。
	if err := os.RemoveAll(task); err != nil {
		t.Fatal(err)
	}
	RemoveOwnedWorkdirIfEmpty(ws)
	if _, err := os.Stat(ws); !os.IsNotExist(err) {
		t.Fatalf("空归属工作区应被清理：err=%v", err)
	}
	if _, err := os.Stat(parent); err != nil {
		t.Fatalf("父目录绝不能被删除：%v", err)
	}
}

func TestOwnedWorkdirRejectsUnownedAndSymlink(t *testing.T) {
	// 1. 已存在但无归属标记的 .dockhop-work：必须拒绝并保留原文件。
	parent := t.TempDir()
	unowned := filepath.Join(parent, WorkdirName)
	if err := os.Mkdir(unowned, 0o700); err != nil {
		t.Fatal(err)
	}
	keepFile := filepath.Join(unowned, "in-user.txt")
	if err := os.WriteFile(keepFile, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareOwnedWorkdir(parent); err == nil {
		t.Fatal("无归属标记的已有 .dockhop-work 必须被拒绝")
	}
	RemoveOwnedWorkdirIfEmpty(unowned)
	if data, err := os.ReadFile(keepFile); err != nil || string(data) != "precious" {
		t.Fatalf("拒绝后原内容必须完好：data=%q err=%v", data, err)
	}

	// 2. 符号链接指向外部目录：必须拒绝且不触碰目标。
	parent2 := t.TempDir()
	target := t.TempDir()
	link := filepath.Join(parent2, WorkdirName)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareOwnedWorkdir(parent2); err == nil {
		t.Fatal("符号链接 .dockhop-work 必须被拒绝")
	}
	if IsOwnedWorkdir(link) {
		t.Fatal("符号链接不能被判定为归属工作区")
	}

	// 3. DockerWorkdir 自动选盘遇到无归属的 .dockhop-work 也必须跳过。
	dockerRoot := filepath.Join(parent, "docker")
	if err := os.Mkdir(dockerRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	diskOf := func(p string) (Disk, error) {
		return Disk{Path: p, Dev: 3, Total: 500 << 30, Free: 300 << 30}, nil
	}
	if _, _, ok := dockerWorkdir(dockerRoot, 1, 10<<30, diskOf, func(string) error { return nil }); ok {
		t.Fatal("自动选盘遇到无归属 .dockhop-work 时不应选用")
	}
}
