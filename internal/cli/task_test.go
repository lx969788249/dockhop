package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lx969788249/dockhop/internal/logging"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 任务结束时：成功、还没改动就取消了，日志删掉，空了的目录和 DockHop 的目录也删掉，服务器上
// 不留东西；失败时日志留着。
func TestFinishLeavesNothing(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		keep bool
	}{{"成功", nil, false}, {"取消", ui.ErrCancelled, false}, {"失败", ui.ErrReported, true}} {
		home := filepath.Join(t.TempDir(), ".dockhop")
		for _, d := range []string{"work", "state", "rollback", "bin", "locks"} {
			os.MkdirAll(filepath.Join(home, d), 0o700)
		}
		log, err := logging.Open(filepath.Join(home, "logs"), "out", nil)
		if err != nil {
			t.Fatal(err)
		}
		tk := &task{env: &Env{Getenv: func(string) string { return "" }}, home: home, ownHome: true, log: log}
		tk.finish(c.err)
		if _, err := os.Stat(log.Path()); (err == nil) != c.keep {
			t.Errorf("%s：日志留着=%v，应为 %v", c.name, err == nil, c.keep)
		}
		left, _ := os.ReadDir(home)
		if c.keep && (len(left) != 1 || left[0].Name() != "logs") {
			t.Errorf("%s：应只剩日志：%v", c.name, left)
		}
		if _, err := os.Stat(home); !c.keep && !os.IsNotExist(err) {
			t.Errorf("%s：DockHop 的目录应删掉：%v", c.name, left)
		}
	}
}

// 用 DOCKHOP_HOME 指定的目录是用户自己的：任务结束时只删 DockHop 在里面建的、空了的子目录，目录本身
// 留着（问题表 D17）。默认的 ~/.dockhop 是 DockHop 自己的，空了才整个删掉（见 TestFinishLeavesNothing）。
func TestFinishKeepsUserHome(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, "work"), 0o700)
	log, err := logging.Open(filepath.Join(home, "logs"), "out", nil)
	if err != nil {
		t.Fatal(err)
	}
	tk := &task{env: &Env{Getenv: func(string) string { return "" }}, home: home, log: log}
	tk.finish(nil)
	if left, err := os.ReadDir(home); err != nil || len(left) != 0 {
		t.Fatalf("用户的目录应留着，里面 DockHop 建的空目录删掉：%v %v", left, err)
	}
}

// 只删 DockHop 自己建的空目录：有内容的、不认识的都不动，这时 DockHop 的目录也留着。
func TestTidyHomeKeepsContent(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".dockhop")
	os.MkdirAll(filepath.Join(home, "work", "in-x"), 0o700)
	os.MkdirAll(filepath.Join(home, "mine"), 0o700)
	os.MkdirAll(filepath.Join(home, "locks"), 0o700)
	tidyHome(home, true)
	for p, keep := range map[string]bool{"work/in-x": true, "mine": true, "locks": false} {
		if _, err := os.Stat(filepath.Join(home, p)); (err == nil) != keep {
			t.Errorf("%s：留着=%v，应为 %v", p, err == nil, keep)
		}
	}
}

// DH-10：自定义 DOCKHOP_HOME 里存在与 DockHop 子目录同名的普通文件或软链接时，tidyHome 绝不能误删。
func TestTidyHomeNeverDeletesRegularFilesOrSymlinks(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"bin", "logs", "state", "work", "rollback"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte("user-file"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(t.TempDir(), "real-dir")
	os.MkdirAll(target, 0o700)
	if err := os.Symlink(target, filepath.Join(home, "locks")); err != nil {
		t.Fatal(err)
	}
	tidyHome(home, false)
	for _, name := range []string{"bin", "logs", "state", "work", "rollback"} {
		if b, err := os.ReadFile(filepath.Join(home, name)); err != nil || string(b) != "user-file" {
			t.Errorf("普通文件 %s 不应被 tidyHome 删除：got=%q err=%v", name, b, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(home, "locks")); err != nil {
		t.Errorf("软链接 locks 不应被 tidyHome 删除：%v", err)
	}
}
