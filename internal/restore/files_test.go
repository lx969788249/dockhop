package restore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/docker/dockertest"
	"github.com/lx969788249/dockhop/internal/host/hosttest"
	"github.com/lx969788249/dockhop/internal/preflight"
	"github.com/lx969788249/dockhop/internal/ui"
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

// 项目目录本身是软链接且随挂载目录一起迁移（DirParts == 0）时，restoreBind 已经建好指向真实目录
// 的软链接；installProject 不能因为 os.Lstat 看到它是软链接就报“已存在，但不是目录”。
func TestInstallProjectSymlinkedWorkingDirInBind(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "data", "app")
	linkDir := filepath.Join(root, "app")
	os.MkdirAll(realDir, 0o755)
	os.Symlink(realDir, linkDir)

	r := testMigrate(t, Deps{}, Options{})
	r.j = testJournal(t)
	r.pkg.workdir = t.TempDir()
	p := bundle.Project{Name: "app", WorkingDir: linkDir, DirParts: 0}
	if err := r.installProject(p); err != nil {
		t.Fatalf("指向真实目录的软链接 workingDir 应放行：%v", err)
	}
}

// local 驱动绑定卷（o=bind, device=/path）在新服务器上 device 目录还不存在时，
// restoreData 要在创建卷和写入数据之前先建好该目录（并记进事务日志，失败时能清理）。
func TestRestoreDataCreatesLocalBindVolumeDevice(t *testing.T) {
	root := t.TempDir()
	device := filepath.Join(root, "bind-device", "pgdata")
	dataDir := t.TempDir()
	os.MkdirAll(filepath.Join(dataDir, "volumes", "bindvol"), 0o700)
	meta, _ := json.Marshal(map[string]any{
		"Driver":  "local",
		"Options": map[string]string{"type": "none", "o": "bind", "device": device},
	})
	os.WriteFile(filepath.Join(dataDir, "volumes", "bindvol.json"), meta, 0o600)
	os.WriteFile(filepath.Join(dataDir, "volumes", "bindvol", "part-000001"), nil, 0o600)

	var dirExistedAtCreate bool
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/volumes/bindvol":
			http.NotFound(w, req)
		case req.Method == http.MethodPost && req.URL.Path == "/volumes/create":
			st, err := os.Stat(device)
			dirExistedAtCreate = err == nil && st.IsDir()
			io.WriteString(w, `{"Name":"bindvol","Driver":"local"}`)
		case req.Method == http.MethodPost && req.URL.Path == "/containers/create":
			io.WriteString(w, `{"Id":"tmp-1"}`)
		case req.Method == http.MethodPut && req.URL.Path == "/containers/tmp-1/archive":
			_, _ = io.Copy(io.Discard, req.Body)
			w.WriteHeader(200)
		case req.Method == http.MethodDelete && req.URL.Path == "/containers/tmp-1":
			w.WriteHeader(204)
		default:
			return false
		}
		return true
	})
	var out bytes.Buffer
	r := testMigrate(t, Deps{Docker: fake.Client(), Screen: ui.New(&out, false, nil)}, Options{})
	r.j = testJournal(t)
	r.vio = &volumeIO{dc: fake.Client(), image: "alpine"}
	r.pkg.dataDir = dataDir
	r.pkg.m = &bundle.Manifest{Volumes: []bundle.Volume{{Name: "bindvol", Driver: "local", Parts: 1}}}
	r.chk.plan = &bundle.Plan{
		Containers: []bundle.PlanContainer{{Name: "db", Volumes: []string{"bindvol"}}},
		Volumes:    []bundle.PlanVolume{{Name: "bindvol", Driver: "local"}},
	}
	r.chk.d = preflight.Decisions{}
	r.sc.items = []*citem{{m: bundle.Container{Name: "db"}}}
	r.sc.groupOf = map[string]string{"v:bindvol": "1"}
	if err := r.restoreData(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !dirExistedAtCreate {
		t.Error("创建 local bind 卷之前应先建好 device 目录")
	}
}

// 目录本身是只读权限（如 0555）时，installTree 和 copyTree 要先建目录、写完里面的文件再应用
// 目录的权限和修改时间，否则非 root 写文件会报 permission denied，且子文件会冲掉目录的 mtime。
func TestInstallAndCopyTreeReadOnlySubdir(t *testing.T) {
	src := t.TempDir()
	sub := filepath.Join(src, "ro")
	os.MkdirAll(sub, 0o755)
	os.WriteFile(filepath.Join(sub, "data.txt"), []byte("hello"), 0o644)
	past := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	os.Chtimes(sub, past, past)
	os.Chmod(sub, 0o555)
	t.Cleanup(func() { os.Chmod(sub, 0o755) })

	dstInstall := filepath.Join(t.TempDir(), "install")
	r := testMigrate(t, Deps{}, Options{})
	r.j = testJournal(t)
	if _, err := r.installTree(src, dstInstall, nil); err != nil {
		t.Fatalf("installTree 应支持只读子目录：%v", err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(dstInstall, "ro"), 0o755) })
	st, err := os.Stat(filepath.Join(dstInstall, "ro"))
	if err != nil || st.Mode().Perm() != 0o555 || !st.ModTime().Equal(past) {
		t.Errorf("installTree 只读目录属性未保留：mode=%o mtime=%v (want 555 %v) err=%v", st.Mode().Perm(), st.ModTime(), past, err)
	}

	dstCopy := filepath.Join(t.TempDir(), "copy")
	if err := copyTree(src, dstCopy); err != nil {
		t.Fatalf("copyTree 应支持只读子目录：%v", err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(dstCopy, "ro"), 0o755) })
	st2, err := os.Stat(filepath.Join(dstCopy, "ro"))
	if err != nil || st2.Mode().Perm() != 0o555 || !st2.ModTime().Equal(past) {
		t.Errorf("copyTree 只读目录属性未保留：mode=%o mtime=%v (want 555 %v) err=%v", st2.Mode().Perm(), st2.ModTime(), past, err)
	}
}
