package restore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lx969788249/dockhop/internal/host/hosttest"
)

// 跨磁盘移动（复制过去再删除原来的）时复制到一半失败：不能留下一个看起来完整的备份，原件也不能动。
// 否则回滚只看备份在不在，会拿半份备份覆盖完整的原件。
func TestCopyAcrossPartialFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 能读没有权限的文件，模拟不了复制失败")
	}
	root := t.TempDir()
	src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "a.txt"), bytes.Repeat([]byte("a"), 16<<10), 0o644)
	os.WriteFile(filepath.Join(src, "b.txt"), []byte("b"), 0o000) // 读不了：复制到这里失败
	if err := copyAcross(src, dst); err == nil {
		t.Fatal("应失败")
	}
	if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("失败时不能留下备份：%v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(root, "*partial*")); len(left) > 0 {
		t.Errorf("临时文件没删：%v", left)
	}
	if b, _ := os.ReadFile(filepath.Join(src, "a.txt")); len(b) != 16<<10 {
		t.Fatal("原件不能动")
	}
	// 能读的时候：完整复制过去，删掉原来的。
	os.Chmod(filepath.Join(src, "b.txt"), 0o644)
	if err := copyAcross(src, dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "a.txt")); len(b) != 16<<10 {
		t.Fatal("备份不完整")
	}
	if _, err := os.Lstat(src); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("原来的应删除")
	}
}

// Compose 项目的文件逐个放到新服务器上（installTree）、跨磁盘挪动备份（copyTree）时，硬链接、扩展属性、
// 稀疏文件都要保持原样（见 hosttest）。
func TestCopyKeepsLinksXattrsHoles(t *testing.T) {
	src := t.TempDir()
	files := hosttest.Make(t, src)
	t.Run("installTree", func(t *testing.T) {
		r := testMigrate(t, Deps{}, Options{})
		r.j = testJournal(t)
		dst := filepath.Join(t.TempDir(), "app")
		if lost, err := r.installTree(src, dst, nil); err != nil || len(lost) > 0 {
			t.Fatal(lost, err)
		}
		files.Check(t, dst)
	})
	t.Run("copyTree", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "copy")
		if err := copyTree(src, dst); err != nil {
			t.Fatal(err)
		}
		files.Check(t, dst)
	})
}

// 修改时间设不上不算失败（有的网络盘、FUSE 不让改）：它不影响数据，也不影响程序能不能用。这里让设修改
// 时间这一步失败：不是 root 时不改属主，软链接不改权限，系统的软链接上没有要迁移的扩展属性，只剩修改时间
// 改不了。
func TestApplyMetaModTimeBestEffort(t *testing.T) {
	link := hosttest.SystemLink(t)
	if err := applyMeta(link, FileMeta{Link: true, MTime: time.Now().UnixNano()}); err != nil {
		t.Fatalf("修改时间设不上不应算失败：%v", err)
	}
}
