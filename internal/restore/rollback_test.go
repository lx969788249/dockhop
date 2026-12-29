package restore

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/docker/dockertest"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/ui"
)

// snapshotTree 记下目录里每个文件的类型、内容和权限，用来比较还原前后是否完全一样。
func snapshotTree(t *testing.T, root string) string {
	t.Helper()
	var lines []string
	filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		line := rel + " " + info.Mode().String()
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			l, _ := os.Readlink(p)
			line += " -> " + l
		case info.Mode().IsRegular():
			b, _ := os.ReadFile(p)
			line += " " + string(b)
		}
		lines = append(lines, line)
		return nil
	})
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// 文件、目录、软链接的改动按日志倒着还原后，和改动前完全一样。
func TestFileChangesRollBack(t *testing.T) {
	root := t.TempDir()
	world := filepath.Join(root, "world")
	os.MkdirAll(filepath.Join(world, "srv", "data", "old-sub"), 0o755)
	os.WriteFile(filepath.Join(world, "srv", "data", "keep.txt"), []byte("old data"), 0o600)
	os.MkdirAll(filepath.Join(world, "proj"), 0o755)
	os.WriteFile(filepath.Join(world, "proj", "compose.yml"), []byte("old compose"), 0o644)
	os.WriteFile(filepath.Join(world, "proj", "local-only.txt"), []byte("not in bundle"), 0o644)
	before := snapshotTree(t, world)

	var out bytes.Buffer
	r := testMigrate(t, Deps{Screen: ui.New(&out, false, nil), Home: filepath.Join(root, "home")}, Options{})
	j, err := openJournal(filepath.Join(root, "rb"))
	if err != nil {
		t.Fatal(err)
	}
	r.j = j

	// 目录整体替换。
	staged := filepath.Join(world, "srv", ".stage")
	os.MkdirAll(filepath.Join(staged, "new-sub"), 0o700)
	os.WriteFile(filepath.Join(staged, "new.txt"), []byte("migrated"), 0o640)
	if err := r.replaceDir(staged, filepath.Join(world, "srv", "data")); err != nil {
		t.Fatal(err)
	}
	// 新建的目录和软链接。
	if err := r.mkdirAll(filepath.Join(world, "opt", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r.restoreLink(filepath.Join(world, "opt", "app", "data"), filepath.Join(world, "srv", "data")); err != nil {
		t.Fatal(err)
	}
	// Compose 项目文件合并安装：覆盖已有的、新增没有的、不动包里没有的。
	stage := filepath.Join(root, "stage")
	os.MkdirAll(filepath.Join(stage, "web"), 0o755)
	os.WriteFile(filepath.Join(stage, "compose.yml"), []byte("new compose"), 0o644)
	os.WriteFile(filepath.Join(stage, ".env"), []byte("A=1"), 0o600)
	os.WriteFile(filepath.Join(stage, "web", "index.html"), []byte("hi"), 0o644)
	if _, err := r.installTree(stage, filepath.Join(world, "proj"), nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(world, "proj", "compose.yml")); string(b) != "new compose" {
		t.Fatalf("应覆盖：%s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(world, "proj", "local-only.txt")); string(b) != "not in bundle" {
		t.Fatal("包里没有的文件不应被动")
	}
	if b, _ := os.ReadFile(filepath.Join(world, "opt", "app", "data", "new.txt")); string(b) != "migrated" {
		t.Fatal("软链接应指向迁移过来的目录")
	}
	r.j.close()

	entries, err := readJournal(filepath.Join(root, "rb"))
	if err != nil {
		t.Fatal(err)
	}
	u := testUndo(t, nil, r.Screen)
	if problems := u.rollback(context.Background(), entries); len(problems) > 0 {
		t.Fatalf("还原有问题：%v", problems)
	}
	if after := snapshotTree(t, world); after != before {
		t.Fatalf("还原后和原来不一样：\n原来：\n%s\n现在：\n%s", before, after)
	}
	// 再还原一次也没问题（中断后下次运行会从头再还原一遍）。
	if problems := u.rollback(context.Background(), entries); len(problems) > 0 {
		t.Fatalf("重复还原：%v", problems)
	}
	if after := snapshotTree(t, world); after != before {
		t.Fatal("重复还原后不一样了")
	}
}

// bindStream 把 files（相对挂载目录 dst 的路径 → 内容；以 / 结尾的是目录）写成迁移包里一个挂载目录
// 的数据（编号 b1），返回放数据的目录。mode 是 dst 本身的权限。
func bindStream(t *testing.T, dst string, mode int64, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	base := strings.TrimPrefix(dst, "/")
	tw.WriteHeader(&tar.Header{Name: base + "/", Typeflag: tar.TypeDir, Mode: mode, ModTime: migratedTime})
	for _, n := range slices.Sorted(maps.Keys(files)) {
		if strings.HasSuffix(n, "/") {
			tw.WriteHeader(&tar.Header{Name: base + "/" + n, Typeflag: tar.TypeDir, Mode: 0o755})
			continue
		}
		tw.WriteHeader(&tar.Header{Name: base + "/" + n, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(files[n]))})
		io.WriteString(tw, files[n])
	}
	tw.Close()
	dir := t.TempDir()
	part := filepath.Join(dir, filepath.FromSlash(bundle.PartName("binds/b1", 1)))
	os.MkdirAll(filepath.Dir(part), 0o755)
	os.WriteFile(part, buf.Bytes(), 0o600)
	return dir
}

// migratedTime、originalTime 是迁移过来的目录、新服务器上原来的目录本身的修改时间。
var migratedTime, originalTime = time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC), time.Date(2019, 5, 6, 7, 8, 9, 0, time.UTC)

func dirNames(dir string) []string {
	var names []string
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func bindRun(t *testing.T, root, dataDir string) *migrate {
	t.Helper()
	r := testMigrate(t, Deps{Home: filepath.Join(root, "home"),
		MountPoint: noMounts}, Options{})
	r.pkg.dataDir = dataDir
	j, err := openJournal(filepath.Join(root, "rb"))
	if err != nil {
		t.Fatal(err)
	}
	r.j = j
	return r
}

// 解压用的临时目录在动手之前记进日志：程序被强制结束时它会留下来（在挂载目录旁边、隐藏的，可能
// 很大），下次回滚时要删掉它。
func TestRestoreBindJournalsStage(t *testing.T) {
	root := t.TempDir()
	dst := filepath.Join(root, "world", "data")
	os.MkdirAll(dst, 0o755)
	r := bindRun(t, root, bindStream(t, dst, 0o755, map[string]string{"new.txt": "migrated"}))
	if err := r.restoreBind(context.Background(), bundle.Bind{ID: "b1", Path: dst, Dir: true, Parts: 1}); err != nil {
		t.Fatal(err)
	}
	r.j.close()
	entries, err := readJournal(filepath.Join(root, "rb"))
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	for _, e := range entries {
		ops = append(ops, string(e.Op))
	}
	if strings.Join(ops, ",") != "start,stage,bind" || entries[1].Path != siblingName(dst, "stage") {
		t.Fatalf("日志：%+v", entries)
	}
}

// 判断不了目录是不是单独挂载的（读不到挂载信息）时停下说明，不动这个目录：猜错了，挂载点整个
// 改名会报“设备忙”，普通目录也不该在里面换内容。
func TestRestoreBindStopsWhenMountUnknown(t *testing.T) {
	root := t.TempDir()
	dst := filepath.Join(root, "world", "data")
	os.MkdirAll(dst, 0o755)
	os.WriteFile(filepath.Join(dst, "keep.txt"), []byte("old"), 0o600)
	r := bindRun(t, root, bindStream(t, dst, 0o755, map[string]string{"new.txt": "migrated"}))
	unknown := errors.New("读不到挂载信息")
	r.MountPoint = func(string) (bool, error) { return false, unknown }
	err := r.restoreBind(context.Background(), bundle.Bind{ID: "b1", Path: dst, Dir: true, Parts: 1})
	if !errors.Is(err, unknown) {
		t.Fatalf("应停下说明：%v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "keep.txt")); string(b) != "old" || len(dirNames(filepath.Dir(dst))) != 1 {
		t.Errorf("不应动这个目录：%v", dirNames(filepath.Dir(dst)))
	}
}

// 新服务器上要写的目录路径本身是软链接时不迁入：不跟着它去整个替换它指向的地方（可能是系统目录或者
// 一整块盘），也不把它换成普通目录（数据就写到软链接所在的盘上了）。迁入前检查已经停下，这里是动手
// 之前最后再看一次（检查之后才被换成软链接的情况）：什么都不改，也不记进日志。
func TestRestoreBindRefusesLink(t *testing.T) {
	root := t.TempDir()
	world := filepath.Join(root, "world")
	disk := filepath.Join(world, "disk")
	os.MkdirAll(disk, 0o755)
	os.WriteFile(filepath.Join(disk, "keep.txt"), []byte("old data"), 0o600)
	dst := filepath.Join(world, "data")
	os.Symlink(disk, dst)
	before := snapshotTree(t, world)
	r := bindRun(t, root, bindStream(t, dst, 0o755, map[string]string{"new.txt": "migrated"}))
	err := r.restoreBind(context.Background(), bundle.Bind{ID: "b1", Path: dst, Dir: true, Parts: 1})
	if !errors.Is(err, errLinked) || !strings.Contains(err.Error(), disk) {
		t.Fatalf("应拒绝，并说出软链接指向哪里：%v", err)
	}
	if after := snapshotTree(t, world); after != before {
		t.Fatalf("不应改动任何东西：\n原来：\n%s\n现在：\n%s", before, after)
	}
	r.j.close()
	entries, err := readJournal(filepath.Join(root, "rb"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Op != opStart {
			t.Errorf("不应记进日志：%+v", e)
		}
	}
}

// 新服务器上已经有指向迁移过来的目录的软链接：目录的路径经过软链接（例如 /srv 指向数据盘）时
// 也算指对了。以前拿解析后的路径和原来的写法比，报“指向不对”，迁入停下。
// 要放 Compose 项目文件的地方在新服务器上是软链接时不放：迁入前检查已经停下（见 preflight.LinkedProject），
// 这里是动手之前最后再看一次，检查之后才被换成软链接的同样不放。
func TestInstallProjectRefusesLink(t *testing.T) {
	root := t.TempDir()
	world := filepath.Join(root, "world")
	disk := filepath.Join(world, "disk")
	os.MkdirAll(disk, 0o755)
	dst := filepath.Join(world, "site")
	os.Symlink(disk, dst)
	before := snapshotTree(t, world)
	r := bindRun(t, root, filepath.Join(root, "data"))
	r.pkg.workdir = filepath.Join(root, "work")
	for _, p := range []bundle.Project{
		{Name: "site", WorkingDir: dst, DirParts: 1},
		{Name: "site", WorkingDir: filepath.Join(world, "plain"), Outside: []string{dst}, OutParts: 1},
	} {
		if err := r.installProject(p); !errors.Is(err, errLinked) || !strings.Contains(err.Error(), disk) {
			t.Errorf("应拒绝，并说出软链接指向哪里：%+v %v", p, err)
		}
	}
	if after := snapshotTree(t, world); after != before {
		t.Fatalf("不应改动任何东西：\n原来：\n%s\n现在：\n%s", before, after)
	}
}

func TestRestoreLinkTargetThroughLink(t *testing.T) {
	root := t.TempDir()
	world := filepath.Join(root, "world")
	os.MkdirAll(filepath.Join(world, "disk", "data"), 0o755)
	os.Symlink(filepath.Join(world, "disk"), filepath.Join(world, "srv"))
	target := filepath.Join(world, "srv", "data")
	link := filepath.Join(world, "app-data")
	os.Symlink(target, link)
	r := bindRun(t, root, "")
	if err := r.restoreLink(link, target); err != nil {
		t.Fatal(err)
	}
}

// 留下来的临时目录：回滚时删掉，提交后清理回滚资料时也删掉。
func TestStageRemoved(t *testing.T) {
	for _, commit := range []bool{false, true} {
		stage := filepath.Join(t.TempDir(), ".data.dockhop-stage-x")
		os.MkdirAll(filepath.Join(stage, "srv", "data"), 0o700)
		os.WriteFile(filepath.Join(stage, "srv", "data", "big"), []byte("big"), 0o600)
		u := testUndo(t, nil, nil)
		entries := []Entry{{Op: opStage, Path: stage}}
		if commit {
			if left := u.cleanupCommitted(context.Background(), entries); len(left) > 0 {
				t.Fatal(left)
			}
		} else if problems := u.rollback(context.Background(), entries); len(problems) > 0 {
			t.Fatal(problems)
		}
		if _, err := os.Lstat(stage); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("提交=%v：临时目录应删掉", commit)
		}
	}
}

// 挂载目录本身是单独挂载的磁盘时不能改名（Linux 会报“设备忙”），在原地换内容：迁移过来的解在
// 它里面（同一块盘上），原来的挪进它里面的备份目录，目录本身的权限换成迁移过来的。回滚后和
// 原来完全一样，再回滚一次也一样。
func TestRestoreBindIntoMountPoint(t *testing.T) {
	root := t.TempDir()
	world := filepath.Join(root, "world")
	dst := filepath.Join(world, "data")
	os.MkdirAll(filepath.Join(dst, "old-sub"), 0o755)
	os.WriteFile(filepath.Join(dst, "keep.txt"), []byte("old data"), 0o600)
	os.WriteFile(filepath.Join(dst, "same.txt"), []byte("old same"), 0o600)
	os.Chmod(dst, 0o750)
	os.Chtimes(dst, originalTime, originalTime)
	before := snapshotTree(t, world)
	mounted := func(p string) (bool, error) { return p == dst, nil }
	r := bindRun(t, root, bindStream(t, dst, 0o700, map[string]string{"same.txt": "migrated", "new-sub/": ""}))
	r.MountPoint = mounted
	if err := r.restoreBind(context.Background(), bundle.Bind{ID: "b1", Path: dst, Dir: true, Parts: 1}); err != nil {
		t.Fatal(err)
	}
	backups, _ := filepath.Glob(filepath.Join(dst, ".dockhop-old-*"))
	b, _ := os.ReadFile(filepath.Join(dst, "same.txt"))
	st, _ := os.Stat(dst)
	if len(backups) != 1 || len(dirNames(dst)) != 3 || string(b) != "migrated" || st.Mode().Perm() != 0o700 {
		t.Fatalf("应在原地换内容：%v，same.txt=%q，权限 %v", dirNames(dst), b, st.Mode())
	}
	if kept := dirNames(backups[0]); strings.Join(kept, ",") != "keep.txt,old-sub,same.txt" {
		t.Fatalf("原来的内容应挪进备份目录：%v", kept)
	}
	if st.ModTime().UTC() != migratedTime {
		t.Errorf("目录本身的修改时间应是迁移过来的：%v", st.ModTime().UTC())
	}
	r.j.close()
	entries, err := readJournal(filepath.Join(root, "rb"))
	if err != nil {
		t.Fatal(err)
	}
	u := testUndo(t, nil, r.Screen)
	u.mountPoint = mounted
	for i := 1; i <= 2; i++ {
		if problems := u.rollback(context.Background(), entries); len(problems) > 0 {
			t.Fatalf("第 %d 次回滚：%v", i, problems)
		}
		if after := snapshotTree(t, world); after != before {
			t.Fatalf("第 %d 次回滚后和原来不一样：\n原来：\n%s\n现在：\n%s", i, before, after)
		}
		if st, _ := os.Stat(dst); st.ModTime().UTC() != originalTime {
			t.Errorf("第 %d 次回滚后目录本身的修改时间应是原来的：%v", i, st.ModTime().UTC())
		}
	}
}

// 原地换内容做到一半、或者回滚做到一半被打断时，再回滚也分得清哪些是原来的：日志里记着原来有
// 哪些东西，名字不在里面的、或者原来的那个已经挪进备份的，才是迁移过来的。
func TestUndoContentsResumes(t *testing.T) {
	want := map[string]string{"a": "old a", "same": "old same"}
	for _, c := range []struct {
		name            string
		inDst, inBackup map[string]string
	}{
		{"原来的挪了一半", map[string]string{"a": "old a"}, map[string]string{"same": "old same"}},
		{"迁移过来的放了一半", map[string]string{"same": "new same", "c": "new c"}, map[string]string{"a": "old a", "same": "old same"}},
		{"备份目录刚建好", want, map[string]string{}},
		{"已经放回去了", want, nil},
	} {
		dst := filepath.Join(t.TempDir(), "data")
		backup := filepath.Join(dst, ".dockhop-old-x")
		os.MkdirAll(dst, 0o700)
		for n, s := range c.inDst {
			os.WriteFile(filepath.Join(dst, n), []byte(s), 0o600)
		}
		if c.inBackup != nil {
			os.Mkdir(backup, 0o700)
			for n, s := range c.inBackup {
				os.WriteFile(filepath.Join(backup, n), []byte(s), 0o600)
			}
		}
		u := testUndo(t, nil, nil)
		u.mountPoint = func(p string) (bool, error) { return p == dst, nil }
		e := Entry{Op: opContents, Path: dst, Backup: backup, Names: []string{"a", "same"},
			Meta: &FileMeta{Mode: 0o750, UID: os.Getuid(), GID: os.Getgid(), MTime: originalTime.UnixNano()}}
		for i := 1; i <= 2; i++ {
			if problems := u.rollback(context.Background(), []Entry{e}); len(problems) > 0 {
				t.Fatalf("%s，第 %d 次回滚：%v", c.name, i, problems)
			}
		}
		got := map[string]string{}
		for _, n := range dirNames(dst) {
			b, _ := os.ReadFile(filepath.Join(dst, n))
			got[n] = string(b)
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s：回滚后是 %v", c.name, got)
		}
		if st, _ := os.Stat(dst); c.inBackup != nil && (st.Mode().Perm() != 0o750 || st.ModTime().UTC() != originalTime) {
			t.Errorf("%s：目录本身的权限、修改时间应改回原来的：%v %v", c.name, st.Mode(), st.ModTime().UTC())
		}
	}
}

// 原地换过内容的目录，回滚时备份目录不在：可能是已经放回去了，也可能是数据盘没挂上（备份在盘上）。
// 目录不是挂载点了就是没挂上：停下说明，保留回滚资料，不能当成已经放回（原来的服务会起在空目录上）。
func TestUndoContentsDiskNotMounted(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "data")
	os.MkdirAll(dst, 0o755)
	e := Entry{Op: opContents, Path: dst, Backup: filepath.Join(dst, ".dockhop-old-x"), Names: []string{"a"},
		Meta: &FileMeta{Mode: 0o750, UID: os.Getuid(), GID: os.Getgid()}}
	for _, mounted := range []bool{true, false} {
		u := testUndo(t, nil, nil)
		u.mountPoint = func(string) (bool, error) { return mounted, nil }
		problems := u.rollback(context.Background(), []Entry{e})
		if mounted && len(problems) > 0 {
			t.Errorf("还挂着、备份已经放回去了：不应有问题：%v", problems)
		}
		if !mounted && (len(problems) == 0 || !strings.Contains(strings.Join(problems, "；"), "没挂上")) {
			t.Errorf("数据盘没挂上时应停下说明：%v", problems)
		}
	}
}

// 单独挂载的目录原地换内容时（见 replaceContents），目录本身的扩展属性和属主、权限一样换成迁移过来的（例如给
// 容器用户开权限的 ACL）；回滚时改回原来的：迁移过来的删掉，原来的放回去。扩展属性是二进制的，经过日志要
// 原样读回。
func TestContentsSwapDirXattrs(t *testing.T) {
	root := t.TempDir()
	dst, staged := filepath.Join(root, "data"), filepath.Join(root, "staged")
	os.MkdirAll(dst, 0o755)
	os.MkdirAll(staged, 0o750)
	os.WriteFile(filepath.Join(staged, "a"), []byte("new"), 0o644)
	orig := []byte{0xff, 0, 1}
	if err := unix.Lsetxattr(dst, "user.orig", orig, 0); err != nil {
		t.Skipf("文件系统不支持扩展属性：%v", err)
	}
	if err := unix.Lsetxattr(staged, "user.migrated", []byte("m"), 0); err != nil {
		t.Fatal(err)
	}
	attrs := func() map[string][]byte {
		t.Helper()
		got, err := host.Xattrs(dst)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	r := testMigrate(t, Deps{}, Options{})
	r.j = testJournal(t)
	e, err := r.recordContents(dst)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.replaceContents(e, filepath.Join(root, "stage"), staged); err != nil {
		t.Fatal(err)
	}
	if got := attrs(); !maps.EqualFunc(got, map[string][]byte{"user.migrated": []byte("m")}, bytes.Equal) {
		t.Errorf("目录本身的扩展属性应换成迁移过来的：%q", got)
	}
	entries, err := readJournal(r.j.dir)
	if err != nil {
		t.Fatal(err)
	}
	u := testUndo(t, nil, nil)
	u.mountPoint = func(p string) (bool, error) { return p == dst, nil }
	if problems := u.rollback(context.Background(), entries); len(problems) > 0 {
		t.Fatal(problems)
	}
	if got := attrs(); !maps.EqualFunc(got, map[string][]byte{"user.orig": orig}, bytes.Equal) {
		t.Errorf("回滚后目录本身的扩展属性应改回原来的：%q", got)
	}
}

// 回滚时 Docker 出错、没法确认新建的容器已经删掉：不能接着动数据（它可能还在写）。
func TestRollbackStopsWhenDockerErrors(t *testing.T) {
	fake := dockertest.New(t, func(http.ResponseWriter, *http.Request) bool { return false })
	dc, calls := fake.Client(), fake.Calls
	root := t.TempDir()
	dir, backup := filepath.Join(root, "data"), filepath.Join(root, ".data.old")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "new.txt"), []byte("migrated"), 0o644)
	os.MkdirAll(backup, 0o755)
	os.WriteFile(filepath.Join(backup, "old.txt"), []byte("original"), 0o644)
	var out bytes.Buffer
	u := testUndo(t, dc, ui.New(&out, false, nil))
	problems := u.rollback(context.Background(), []Entry{
		{Op: opStart},
		{Op: opBind, Path: dir, Existed: true, Backup: backup},
		{Op: opContainer, Name: "web"},
	})
	if len(problems) == 0 || !strings.Contains(strings.Join(problems, "；"), "没法确认") {
		t.Fatalf("应报告没法确认新容器已删除：%v", problems)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "new.txt")); string(b) != "migrated" {
		t.Error("不应动数据")
	}
	if _, err := os.Stat(filepath.Join(backup, "old.txt")); err != nil {
		t.Error("备份应保留")
	}
	for _, c := range calls() {
		if strings.HasPrefix(c, "DELETE") {
			t.Errorf("不应删除任何东西：%s", c)
		}
	}
}

// sharedWriters 模拟提交时恢复临时停下的、共用数据的容器：b 恢复成功（又在运行了），
// a 恢复失败，于是整体回滚。stopOK 决定回滚时能不能把 b 停下。
func sharedWriters(t *testing.T, stopOK bool) (r *migrate, dataReplacedWhileRunning func() bool, dst string) {
	root := t.TempDir()
	dst, backup := filepath.Join(root, "data"), filepath.Join(root, "backup")
	os.Mkdir(dst, 0o700)
	os.Mkdir(backup, 0o700)
	os.WriteFile(filepath.Join(dst, "state"), []byte("new"), 0o600)
	os.WriteFile(filepath.Join(backup, "state"), []byte("old"), 0o600)
	var mu sync.Mutex
	runningB, replaced, replacedWhileRunning := false, false, false
	fake := dockertest.New(t, func(w http.ResponseWriter, q *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		// 数据是在两次请求之间被换掉的：第一次看到旧数据时，b 的状态就是换数据那一刻的状态。
		if b, _ := os.ReadFile(filepath.Join(dst, "state")); string(b) == "old" && !replaced {
			replaced, replacedWhileRunning = true, runningB
		}
		switch {
		case strings.HasSuffix(q.URL.Path, "/containers/b/json"):
			w.Write([]byte(`{"Id":"b","Name":"/b","State":{"Status":"running","Running":` + strconv.FormatBool(runningB) + `}}`))
		case strings.HasSuffix(q.URL.Path, "/containers/a/json"):
			w.Write([]byte(`{"Id":"a","Name":"/a","State":{"Status":"exited","Running":false}}`))
		case strings.HasSuffix(q.URL.Path, "/containers/b/start"):
			runningB = true
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(q.URL.Path, "/containers/b/stop") && stopOK:
			runningB = false
			w.WriteHeader(http.StatusNoContent)
		default:
			return false // a 启动失败；stopOK 为 false 时 b 停不下
		}
		return true
	})
	dc := fake.Client()
	var out bytes.Buffer
	screen := ui.New(&out, false, nil)
	rb := filepath.Join(root, "rb")
	j, err := openJournal(rb)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(j.close)
	shared := []Entry{{Op: opStop, Name: "a", ID: "a", State: "running"}, {Op: opStop, Name: "b", ID: "b", State: "running"}}
	for _, e := range append(shared, Entry{Op: opBind, Path: dst, Existed: true, Backup: backup}) {
		if err := j.add(e); err != nil {
			t.Fatal(err)
		}
	}
	r = testMigrate(t, Deps{Docker: dc, Screen: screen}, Options{})
	r.j = j
	r.rbDir = rb
	r.shared = shared
	r.undo = testUndo(t, dc, screen)
	if err := r.commit(context.Background()); err == nil {
		t.Fatal("a 恢复失败时提交应失败")
	}
	return r, func() bool { mu.Lock(); defer mu.Unlock(); return replacedWhileRunning }, dst
}

// 提交时已经重新启动的、共用数据的容器，回滚放回旧数据之前要再停下：不然它会在数据被换掉时继续读写。
func TestRollbackRestopsRestartedSharedWriter(t *testing.T) {
	r, replacedWhileRunning, dst := sharedWriters(t, true)
	r.rollback(context.Background())
	if replacedWhileRunning() {
		t.Error("放回旧数据时共用数据的容器 b 还在运行")
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "state")); string(b) != "old" {
		t.Errorf("应放回旧数据，实际：%q", b)
	}
}

// 停不下那个容器时，不能动数据，回滚资料全部保留。
func TestRollbackKeepsDataWhenWriterWontStop(t *testing.T) {
	r, replacedWhileRunning, dst := sharedWriters(t, false)
	r.rollback(context.Background())
	if replacedWhileRunning() {
		t.Error("容器停不下时不应动数据")
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "state")); string(b) != "new" {
		t.Errorf("数据不应被动过，实际：%q", b)
	}
	if issues := strings.Join(r.out.rollbackIssues, "；"); !strings.Contains(issues, "没能停下") || !strings.Contains(issues, "没有动数据") {
		t.Errorf("应说明为什么没动数据：%s", issues)
	}
}

// 上次回滚已经重建、启动了原来的 Compose 容器（新的 ID），但没记下来（例如网络没接好），之后
// 又中断了。再次回滚时，要先按名字找到它、停下，再放回数据；停不下来时不能动数据。
func TestRollbackStopsRebuiltOldCompose(t *testing.T) {
	for _, stopOK := range []bool{true, false} {
		running, rebuiltStarted, clearedWhileRunning, cleared := true, false, false, false
		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			p := req.URL.Path
			switch {
			case p == "/volumes/data":
				io.WriteString(w, `{"Name":"data","Driver":"local"}`)
			case p == "/containers/old-app/json":
				http.Error(w, `{"message":"No such container"}`, 404)
			case p == "/containers/stack-app-1/json":
				io.WriteString(w, `{"Id":"rebuilt-app","Name":"/stack-app-1","Image":"sha256:original","Config":{"Labels":{"com.docker.compose.project":"stack"}},"State":{"Running":`+strconv.FormatBool(running)+`}}`)
			case p == "/containers/rebuilt-app/stop":
				if !stopOK {
					return false
				}
				running = false
				w.WriteHeader(204)
			case strings.HasPrefix(p, "/images/"):
				io.WriteString(w, `{"Id":"sha256:original"}`)
			case p == "/containers/create":
				if strings.HasPrefix(req.URL.Query().Get("name"), "dockhop-helper-") {
					io.WriteString(w, `{"Id":"helper"}`)
				} else {
					io.WriteString(w, `{"Id":"rebuilt-again"}`)
				}
			case p == "/containers/helper/start":
				cleared = true
				clearedWhileRunning = clearedWhileRunning || running
				w.WriteHeader(204)
			case p == "/containers/helper/wait":
				io.WriteString(w, `{"StatusCode":0}`)
			case p == "/containers/helper/archive":
				io.Copy(io.Discard, req.Body)
			case p == "/containers/rebuilt-again/json":
				io.WriteString(w, `{"Id":"rebuilt-again","State":{"Status":"running","Running":`+strconv.FormatBool(rebuiltStarted)+`}}`)
			case p == "/containers/rebuilt-again/start":
				rebuiltStarted = true
				w.WriteHeader(204)
			case req.Method == "DELETE":
				w.WriteHeader(204)
			default:
				return false
			}
			return true
		})
		dc := fake.Client()
		backup := filepath.Join(t.TempDir(), "data.tar")
		f, _ := os.Create(backup)
		tw := tar.NewWriter(f)
		tw.WriteHeader(&tar.Header{Name: "dockhop-data/", Typeflag: tar.TypeDir, Mode: 0o755})
		tw.Close()
		f.Close()
		var out bytes.Buffer
		u := testUndo(t, dc, ui.New(&out, false, nil))
		u.record = func(Entry) error { return nil }
		u.vio = &volumeIO{dc: dc, image: "alpine", helperBin: "/unused"}
		problems := u.rollback(context.Background(), []Entry{
			{Op: opComposeOld, Name: "stack", Old: []OldContainer{{ID: "old-app", Name: "stack-app-1", State: "running",
				Raw: json.RawMessage(`{"Id":"old-app","Name":"/stack-app-1","Image":"sha256:original","Config":{"Image":"alpine"},"HostConfig":{}}`)}}},
			{Op: opVolume, Name: "data", Existed: true, Backup: backup},
		})
		switch {
		case clearedWhileRunning:
			t.Fatalf("stopOK=%v：重建过的原容器还在运行，就放回了数据卷", stopOK)
		case stopOK && (len(problems) > 0 || !cleared):
			t.Fatalf("应该停下它、放回数据、再重建：%v", problems)
		case !stopOK && (cleared || len(problems) == 0):
			t.Fatalf("停不下来时不能动数据，要报告：cleared=%v %v", cleared, problems)
		}
	}
}

// 回滚重建、启动了原来的 Compose 容器之后，还没删除回滚资料就被结束（比如断电）。下次再回滚
// 要认得重建的容器：它就是原来的服务，这期间可能已经运行、写过东西，不能当成这次迁入的新容器
// 删掉再重建。
func TestRollbackAgainKeepsRebuiltOldCompose(t *testing.T) {
	type ctr struct {
		name    string
		running bool
	}
	var mu sync.Mutex
	ctrs := map[string]*ctr{"new-app": {name: "stack-app-1", running: true}} // 这次迁入的新容器
	var removed, created []string
	find := func(ref string) (string, *ctr) {
		for id, c := range ctrs {
			if id == ref || c.name == ref {
				return id, c
			}
		}
		return "", nil
	}
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		p := req.URL.Path
		ref, _, _ := strings.Cut(strings.TrimPrefix(p, "/containers/"), "/")
		switch {
		case p == "/containers/json": // 按 Compose 项目列出：这里的容器都是这个项目的
			var list []map[string]any
			for id, c := range ctrs {
				list = append(list, map[string]any{"Id": id, "Names": []string{"/" + c.name}})
			}
			json.NewEncoder(w).Encode(list)
		case p == "/containers/create":
			id := fmt.Sprintf("rebuilt-%d", len(created)+1)
			created = append(created, req.URL.Query().Get("name"))
			ctrs[id] = &ctr{name: req.URL.Query().Get("name")}
			fmt.Fprintf(w, `{"Id":%q}`, id)
		case strings.HasPrefix(p, "/containers/"):
			id, c := find(ref)
			switch {
			case c == nil:
				http.Error(w, `{"message":"No such container"}`, 404)
			case req.Method == "GET":
				fmt.Fprintf(w, `{"Id":%q,"Name":"/%s","State":{"Running":%v}}`, id, c.name, c.running)
			case req.Method == "DELETE":
				removed = append(removed, id)
				delete(ctrs, id)
				w.WriteHeader(204)
			default: // start、stop
				c.running = strings.HasSuffix(p, "/start")
				w.WriteHeader(204)
			}
		case strings.HasPrefix(p, "/images/"):
			io.WriteString(w, `{"Id":"sha256:original"}`)
		case p == "/networks":
			io.WriteString(w, `[]`)
		default:
			return false
		}
		return true
	})
	dc := fake.Client()
	j, err := openJournal(filepath.Join(t.TempDir(), "rb"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []Entry{
		{Op: opComposeOld, Name: "stack", Old: []OldContainer{{ID: "old-app", Name: "stack-app-1", State: "running",
			Raw: json.RawMessage(`{"Id":"old-app","Name":"/stack-app-1","Image":"sha256:original","Config":{"Image":"alpine"},"HostConfig":{}}`)}}},
		{Op: opOldImages, Name: "stack"},
		{Op: opComposeUp, Name: "stack"},
		{Op: opCreated, Name: "stack-app-1", ID: "new-app", Names: []string{"stack"}},
	} {
		j.add(e)
	}
	j.close()
	var out bytes.Buffer
	u := testUndo(t, dc, ui.New(&out, false, nil))
	u.record = func(e Entry) error { return appendJournal(j.dir, e) }
	for i := 1; i <= 2; i++ { // 第二次：上次回滚做完了，回滚资料还没删
		entries, err := readJournal(j.dir)
		if err != nil {
			t.Fatal(err)
		}
		if problems := u.rollback(context.Background(), entries); len(problems) > 0 {
			t.Fatalf("第 %d 次回滚：%v", i, problems)
		}
	}
	id, c := find("stack-app-1")
	if strings.Join(removed, ",") != "new-app" || len(created) != 1 || c == nil || !c.running {
		t.Fatalf("删掉了 %v，重建了 %v，现在的 stack-app-1：%s %+v", removed, created, id, c)
	}
}

// 重建的原来的 Compose 容器没能记进事务日志（比如磁盘满了），不算回滚失败：原来的服务已经回来了。
// 算失败的话回滚资料会留下，下次运行又回滚一遍，反而会把它删掉重建。
func TestRollbackRebuiltNotRecorded(t *testing.T) {
	started := false
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		p := req.URL.Path
		switch {
		case p == "/containers/old-app/json", p == "/containers/stack-app-1/json":
			http.Error(w, `{"message":"No such container"}`, 404)
		case strings.HasPrefix(p, "/images/"):
			io.WriteString(w, `{"Id":"sha256:original"}`)
		case p == "/containers/create":
			io.WriteString(w, `{"Id":"rebuilt"}`)
		case p == "/containers/rebuilt/json":
			io.WriteString(w, `{"Id":"rebuilt","State":{"Status":"running","Running":`+strconv.FormatBool(started)+`}}`)
		case p == "/containers/rebuilt/start":
			started = true
			w.WriteHeader(204)
		default:
			return false
		}
		return true
	})
	dc := fake.Client()
	var out bytes.Buffer
	u := testUndo(t, dc, ui.New(&out, false, nil))
	u.record = func(Entry) error { return errors.New("磁盘满了") }
	problems := u.rollback(context.Background(), []Entry{{Op: opComposeOld, Name: "stack", Old: []OldContainer{{ID: "old-app", Name: "stack-app-1", State: "running",
		Raw: json.RawMessage(`{"Id":"old-app","Name":"/stack-app-1","Image":"sha256:original","Config":{"Image":"alpine"},"HostConfig":{}}`)}}}})
	if len(problems) > 0 {
		t.Fatalf("原来的服务已经回来了，不该算回滚失败：%v", problems)
	}
}

// 放回数据卷之后备份就删掉：上次回滚放回了数据、还没删除回滚资料就被结束时，再回滚不会把这之后
// 写进卷里的数据又改回去。
func TestRollbackRestoresVolumeOnce(t *testing.T) {
	writes := 0
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		p := req.URL.Path
		switch {
		case p == "/volumes/data":
			io.WriteString(w, `{"Name":"data","Driver":"local"}`)
		case p == "/containers/create":
			io.WriteString(w, `{"Id":"helper"}`)
		case p == "/containers/helper/wait":
			io.WriteString(w, `{"StatusCode":0}`)
		case p == "/containers/helper/archive":
			writes++
			io.Copy(io.Discard, req.Body)
		case req.Method == "DELETE", p == "/containers/helper/start":
			w.WriteHeader(204)
		default:
			return false
		}
		return true
	})
	dc := fake.Client()
	backup := filepath.Join(t.TempDir(), "volume-0001")
	f, _ := os.Create(backup)
	tw := tar.NewWriter(f)
	tw.WriteHeader(&tar.Header{Name: "dockhop-data/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.Close()
	f.Close()
	var out bytes.Buffer
	u := testUndo(t, dc, ui.New(&out, false, nil))
	u.vio = &volumeIO{dc: dc, image: "alpine", helperBin: "/unused"}
	for i := 1; i <= 2; i++ {
		if problems := u.rollback(context.Background(), []Entry{{Op: opVolume, Name: "data", Existed: true, Backup: backup}}); len(problems) > 0 {
			t.Fatalf("第 %d 次回滚：%v", i, problems)
		}
	}
	if writes != 1 {
		t.Fatalf("数据卷放回了 %d 次", writes)
	}
}

// 原来的 Compose 项目里，sidecar 借用 vpn 的网络（container:<vpn 的 ID>）。两个都删除后
// 回滚重建：vpn 要先建，sidecar 要改为按名字引用它（旧 ID 已经不存在了）。
func TestRollbackOldComposeNamespace(t *testing.T) {
	vpnID, sideID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	var created []string
	sideMode := ""
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		p := req.URL.Path
		switch {
		case strings.HasPrefix(p, "/images/"):
			io.WriteString(w, `{"Id":"sha256:original"}`)
		case req.Method == "GET" && strings.HasPrefix(p, "/containers/"):
			http.Error(w, `{"message":"No such container"}`, 404)
		case p == "/containers/create":
			var body struct{ HostConfig struct{ NetworkMode string } }
			json.NewDecoder(req.Body).Decode(&body)
			name := req.URL.Query().Get("name")
			created = append(created, name)
			if name == "stack-sidecar-1" {
				sideMode = body.HostConfig.NetworkMode
			}
			io.WriteString(w, `{"Id":"new-`+name+`"}`)
		default:
			return false
		}
		return true
	})
	dc := fake.Client()
	raw := func(id, name, mode string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"Id": id, "Name": "/" + name, "Image": "sha256:original",
			"Config": map[string]any{"Image": "alpine"}, "HostConfig": map[string]any{"NetworkMode": mode}})
		return b
	}
	var out bytes.Buffer
	u := testUndo(t, dc, ui.New(&out, false, nil))
	u.record = func(Entry) error { return nil }
	// 原来是停着的：只重建，不启动。sidecar 排在前面，检查重建的顺序。
	u.rollback(context.Background(), []Entry{{Op: opComposeOld, Name: "stack", Old: []OldContainer{
		{ID: sideID, Name: "stack-sidecar-1", State: "exited", Raw: raw(sideID, "stack-sidecar-1", "container:"+vpnID)},
		{ID: vpnID, Name: "stack-vpn-1", State: "exited", Raw: raw(vpnID, "stack-vpn-1", "bridge")},
	}}})
	if strings.Join(created, ",") != "stack-vpn-1,stack-sidecar-1" || sideMode != "container:stack-vpn-1" {
		t.Fatalf("重建顺序 %v，sidecar 的网络 %q", created, sideMode)
	}
}

// 回滚把改名备份的旧容器改回原名后、接回网络前被中断：再回滚一次时它已经叫回原名了，
// 也要把网络（和固定 IP）接回去。记下了还没改名的，网络本来就在，不用重复接。
func TestUndoRenameResumes(t *testing.T) {
	for _, connected := range []bool{false, true} {
		isConn := connected
		var connects []string
		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			p := req.URL.Path
			switch {
			case p == "/containers/web.dockhop-backup-x/json":
				http.Error(w, `{"message":"No such container"}`, 404)
			case p == "/containers/web/json", p == "/containers/old-web/json":
				nets := `{}`
				if isConn {
					nets = `{"front":{}}`
				}
				io.WriteString(w, `{"Id":"old-web","Name":"/web","NetworkSettings":{"Networks":`+nets+`}}`)
			case strings.HasSuffix(p, "/connect"):
				b, _ := io.ReadAll(req.Body)
				connects = append(connects, p+" "+string(b))
				isConn = true
				w.WriteHeader(200)
			default:
				return false
			}
			return true
		})
		dc := fake.Client()
		var out bytes.Buffer
		u := testUndo(t, dc, ui.New(&out, false, nil))
		problems := u.rollback(context.Background(), []Entry{{Op: opRename, Name: "web", ID: "old-web", Backup: "web.dockhop-backup-x",
			Networks: json.RawMessage(`{"front":{"IPAMConfig":{"IPv4Address":"172.30.9.10"},"Aliases":["web"]}}`)}})
		if len(problems) > 0 {
			t.Fatalf("回滚有问题：%v", problems)
		}
		switch {
		case connected && len(connects) > 0:
			t.Errorf("已经接着的网络不用重复接：%v", connects)
		case !connected && (len(connects) != 1 || !strings.Contains(connects[0], "172.30.9.10")):
			t.Errorf("应把网络和固定 IP 接回去：%v", connects)
		}
	}
}

// 回滚时镜像名改回迁入前指向的镜像，原来没有的名字删掉；迁入进来、已经没有名字也没有容器在
// 用的镜像跟着删掉。
func TestUndoTag(t *testing.T) {
	var tagged, removed []string
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		p := req.URL.Path
		switch {
		case req.Method == "GET" && p == "/images/nginx:1.27/json":
			io.WriteString(w, `{"Id":"sha256:migrated"}`)
		case req.Method == "GET" && p == "/images/app:dev/json":
			io.WriteString(w, `{"Id":"sha256:migrated-app"}`)
		case req.Method == "GET" && p == "/images/same:1/json":
			io.WriteString(w, `{"Id":"sha256:same"}`)
		case req.Method == "GET" && p == "/images/sha256:migrated/json":
			io.WriteString(w, `{"Id":"sha256:migrated","RepoTags":[]}`) // 名字改回去之后，它没有名字了
		case req.Method == "POST" && strings.HasSuffix(p, "/tag"):
			tagged = append(tagged, p+"?"+req.URL.RawQuery)
			w.WriteHeader(201)
		case req.Method == "DELETE":
			removed = append(removed, p)
			io.WriteString(w, `[]`)
		default:
			return false
		}
		return true
	})
	dc := fake.Client()
	var out bytes.Buffer
	u := testUndo(t, dc, ui.New(&out, false, nil))
	problems := u.rollback(context.Background(), []Entry{
		{Op: opTag, Name: "nginx:1.27", ID: "sha256:original"}, // 原来指向别的镜像
		{Op: opTag, Name: "app:dev"},                           // 原来没有这个名字
		{Op: opTag, Name: "same:1", ID: "sha256:same"},         // 没来得及改
	})
	if len(problems) > 0 {
		t.Fatalf("回滚有问题：%v", problems)
	}
	if strings.Join(tagged, ",") != "/images/sha256:original/tag?repo=nginx&tag=1.27" {
		t.Errorf("改回原来的镜像：%v", tagged)
	}
	if strings.Join(removed, ",") != "/images/app:dev,/images/sha256:migrated" {
		t.Errorf("删掉的：%v", removed)
	}
}

// 原来的两个 Compose 项目：zside 的 sidecar 借用 avpn 的 vpn 的网络。回滚时不管它们在日志里谁先
// 谁后，都要先重建、启动 vpn，再重建、启动 sidecar：Docker 要求被借用网络的容器先存在、先在运行。
func TestRollbackRestoresAcrossProjects(t *testing.T) {
	vpnID, sideID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	raw := func(id, name, mode string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"Id": id, "Name": "/" + name, "Image": "sha256:original",
			"Config": map[string]any{"Image": "alpine"}, "HostConfig": map[string]any{"NetworkMode": mode}})
		return b
	}
	old := map[string]OldContainer{
		"avpn":  {ID: vpnID, Name: "avpn-vpn-1", State: "running", Raw: raw(vpnID, "avpn-vpn-1", "bridge")},
		"zside": {ID: sideID, Name: "zside-sidecar-1", State: "running", Raw: raw(sideID, "zside-sidecar-1", "container:"+vpnID)},
	}
	for _, order := range [][]string{{"avpn", "zside"}, {"zside", "avpn"}} {
		t.Run(strings.Join(order, "-"), func(t *testing.T) {
			type box struct {
				mode    string
				running bool
			}
			live := map[string]*box{} // 名字 → 新服务器上的容器
			var events []string
			fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
				p := req.URL.Path
				ref := strings.Split(strings.TrimPrefix(p, "/containers/"), "/")[0]
				switch {
				case strings.HasPrefix(p, "/images/"):
					io.WriteString(w, `{"Id":"sha256:original"}`)
				case p == "/containers/create":
					var body struct{ HostConfig struct{ NetworkMode string } }
					json.NewDecoder(req.Body).Decode(&body)
					if peer, ok := strings.CutPrefix(body.HostConfig.NetworkMode, "container:"); ok && live[peer] == nil {
						http.Error(w, `{"message":"No such container: `+peer+`"}`, 404)
						return true
					}
					name := req.URL.Query().Get("name")
					live[name] = &box{mode: body.HostConfig.NetworkMode}
					events = append(events, "建 "+name)
					io.WriteString(w, `{"Id":"`+name+`"}`)
				case live[ref] == nil:
					http.Error(w, `{"message":"No such container"}`, 404)
				case req.Method == "GET":
					fmt.Fprintf(w, `{"Id":%q,"Name":"/%s","State":{"Running":%t}}`, ref, ref, live[ref].running)
				case strings.HasSuffix(p, "/start"):
					if peer, ok := strings.CutPrefix(live[ref].mode, "container:"); ok && (live[peer] == nil || !live[peer].running) {
						http.Error(w, `{"message":"cannot join network of a non running container"}`, http.StatusConflict)
						return true
					}
					live[ref].running = true
					events = append(events, "启动 "+ref)
					w.WriteHeader(http.StatusNoContent)
				default:
					return false
				}
				return true
			})
			dc := fake.Client()
			var entries []Entry
			for _, p := range order {
				entries = append(entries, Entry{Op: opComposeOld, Name: p, Old: []OldContainer{old[p]}})
			}
			var out bytes.Buffer
			u := testUndo(t, dc, ui.New(&out, false, nil))
			u.record = func(Entry) error { return nil }
			problems := u.rollback(context.Background(), entries)
			if len(problems) > 0 || strings.Join(events, "，") != "建 avpn-vpn-1，建 zside-sidecar-1，启动 avpn-vpn-1，启动 zside-sidecar-1" {
				t.Fatalf("顺序：%v；问题：%v", events, problems)
			}
		})
	}
}

// images 是一个按 Docker 的规则管镜像名的假 Docker：按 ID 删镜像时，它只剩一个名字就连名字一起删，
// 有几个名字就拒绝；按名字删时去掉这个名字，镜像没有名字了就一起删。
type images struct {
	mu      sync.Mutex
	tags    map[string]string // 名字 → 镜像 ID
	ids     map[string]bool
	deleted []string
}

func (d *images) docker(t *testing.T) *docker.Client {
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		ref, ok := strings.CutPrefix(req.URL.Path, "/images/")
		if !ok {
			return false
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		namesOf := func(id string) []string {
			var out []string
			for name, x := range d.tags {
				if x == id {
					out = append(out, name)
				}
			}
			return out
		}
		switch {
		case req.Method == "GET" && ref == "json":
			var list []map[string]string
			for id := range d.ids {
				list = append(list, map[string]string{"Id": id})
			}
			b, _ := json.Marshal(list)
			w.Write(b)
		case req.Method == "GET":
			ref = dockerName(strings.TrimSuffix(ref, "/json"))
			id := d.tags[ref]
			if id == "" && d.ids[ref] {
				id = ref
			}
			if id == "" {
				http.Error(w, `{"message":"No such image"}`, 404)
				return true
			}
			b, _ := json.Marshal(map[string]any{"Id": id, "RepoTags": namesOf(id)})
			w.Write(b)
		case req.Method == "POST" && strings.HasSuffix(ref, "/tag"):
			id := strings.TrimSuffix(ref, "/tag")
			if !d.ids[id] {
				http.Error(w, `{"message":"No such image"}`, 404)
				return true
			}
			d.tags[req.URL.Query().Get("repo")+":"+req.URL.Query().Get("tag")] = id
			w.WriteHeader(201)
		case req.Method == "DELETE" && d.ids[ref]:
			if len(namesOf(ref)) > 1 {
				http.Error(w, `{"message":"conflict: image is referenced in multiple repositories"}`, http.StatusConflict)
				return true
			}
			for _, name := range namesOf(ref) {
				delete(d.tags, name)
			}
			delete(d.ids, ref)
			d.deleted = append(d.deleted, ref)
		case req.Method == "DELETE" && d.tags[dockerName(ref)] != "":
			id := d.tags[dockerName(ref)]
			delete(d.tags, dockerName(ref))
			if len(namesOf(id)) == 0 {
				delete(d.ids, id)
				d.deleted = append(d.deleted, id)
			}
		default:
			return false
		}
		return true
	})
	dc := fake.Client()
	return dc
}

// dockerName 是 Docker 认的镜像名：没写标签的就是 latest，app 和 app:latest 是同一个名字。
func dockerName(ref string) string {
	if strings.Contains(ref, "@") || strings.Contains(ref[strings.LastIndex(ref, "/")+1:], ":") {
		return ref
	}
	return ref + ":latest"
}

// 回滚时镜像名改回迁入前的样子，只删这次迁入带来的镜像。迁入的镜像和这台服务器上原有的一模
// 一样（例如原来就拉过、另有名字指向它），或者两个镜像名互相换了指向，都不能删原有的镜像：
// 以前改回一个名字就按 ID 删它原来指向的镜像，会删掉原有的镜像，后面的名字也改不回去了。
// 删掉镜像最后一个名字时 Docker 会连镜像一起删，所以原来没有的名字也一样：先删它会删掉后面
// 要改回去的名字正要用的镜像；它是原有的、本来没有名字的镜像仅剩的名字时，删了镜像就没了。
func TestRollbackKeepsImagesThatWereThere(t *testing.T) {
	cases := []struct {
		name    string
		had     []string          // 加载镜像之前已有的镜像
		now     map[string]string // 回滚开始时的镜像名
		entries []Entry
		want    map[string]string
		deleted string
	}{
		{"迁入的镜像原来就有", []string{"sha256:old", "sha256:cached"},
			map[string]string{"app:1": "sha256:cached", "cache:stable": "sha256:cached"},
			[]Entry{{Op: opTag, Name: "app:1", ID: "sha256:old"}},
			map[string]string{"app:1": "sha256:old", "cache:stable": "sha256:cached"}, ""},
		{"两个名字换了指向", []string{"sha256:A", "sha256:B"},
			map[string]string{"a:1": "sha256:B", "b:1": "sha256:A"},
			[]Entry{{Op: opTag, Name: "a:1", ID: "sha256:A"}, {Op: opTag, Name: "b:1", ID: "sha256:B"}},
			map[string]string{"a:1": "sha256:A", "b:1": "sha256:B"}, ""},
		{"迁入带来的镜像", []string{"sha256:old"},
			map[string]string{"app:1": "sha256:new", "app:latest": "sha256:new"},
			[]Entry{{Op: opTag, Name: "app:1", ID: "sha256:old"}, {Op: opTag, Name: "app:latest"}},
			map[string]string{"app:1": "sha256:old"}, "sha256:new"},
		{"新名字加在要改回去的镜像上", []string{"sha256:Y"},
			map[string]string{"a:1": "sha256:Y", "c:1": "sha256:Z"},
			[]Entry{{Op: opTag, Name: "c:1", ID: "sha256:Y"}, {Op: opTag, Name: "a:1"}},
			map[string]string{"c:1": "sha256:Y"}, "sha256:Z"},
		{"原有的镜像本来没有名字", []string{"sha256:cached"},
			map[string]string{"app:1": "sha256:cached"},
			[]Entry{{Op: opTag, Name: "app:1"}},
			map[string]string{"app:1": "sha256:cached"}, ""},
		{"原有的镜像另有名字", []string{"sha256:cached"},
			map[string]string{"app:1": "sha256:cached", "cache:stable": "sha256:cached"},
			[]Entry{{Op: opTag, Name: "app:1"}},
			map[string]string{"cache:stable": "sha256:cached"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := &images{tags: c.now, ids: map[string]bool{}}
			for _, id := range append(slices.Clone(c.had), slices.Collect(maps.Values(c.now))...) {
				d.ids[id] = true
			}
			var out bytes.Buffer
			u := testUndo(t, d.docker(t), ui.New(&out, false, nil))
			problems := u.rollback(context.Background(), append([]Entry{{Op: opImages, Names: c.had}}, c.entries...))
			if len(problems) > 0 || !maps.Equal(d.tags, c.want) || strings.Join(d.deleted, ",") != c.deleted {
				t.Fatalf("镜像名 %v，删掉的 %v，问题 %v", d.tags, d.deleted, problems)
			}
		})
	}
}

// 提交之后，被替换的旧容器连同它的匿名卷一起删掉，原有 Compose 容器为了回滚留着的匿名卷也删掉：
// 以前留着，成了没人用的卷。还挂在别的容器上的卷不是没人用的，不删，也不算没删掉的回滚资料。
func TestCleanupRemovesOldAnonymousVolumes(t *testing.T) {
	var deleted []string
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != "DELETE" {
			return false
		}
		p := req.URL.Path
		if req.URL.RawQuery != "" {
			p += "?" + req.URL.RawQuery
		}
		deleted = append(deleted, p)
		if p == "/volumes/shared" {
			http.Error(w, `{"message":"remove shared: volume is in use - [other]"}`, http.StatusConflict)
			return true
		}
		w.WriteHeader(204)
		return true
	})
	dc := fake.Client()
	u := testUndo(t, dc, nil)
	entries := []Entry{
		{Op: opRename, Name: "web", ID: "old-web", Backup: "web.dockhop-backup-1"},
		{Op: opComposeOld, Name: "stack", Old: []OldContainer{
			{ID: "old-app", Name: "stack-app-1", Volumes: map[string]string{"/data": "anon1"}},
			{ID: "old-db", Name: "stack-db-1", Volumes: map[string]string{"/var/lib/db": "shared"}}}},
		{Op: opOldImages, Name: "stack", Images: map[string]string{"old-app": "dockhop-rollback:1"}},
	}
	if left := u.cleanupCommitted(context.Background(), entries); len(left) > 0 {
		t.Fatalf("不应有没删掉的：%v", left)
	}
	want := "/containers/old-web?force=1&v=1 /volumes/anon1 /volumes/shared /images/dockhop-rollback:1?noprune=0"
	if got := strings.Join(deleted, " "); got != want {
		t.Fatalf("删掉了：%s\n应为：%s", got, want)
	}
}

// 回滚时不管日志里怎么记的，都绝不整个删除一个挂载点（单独挂载的磁盘）：挂载点要是被记成了整个替换
// （例如写错了记录），先删再挪回的做法会把整块盘上的东西删掉。
func TestUndoBindNeverRemovesMountPoint(t *testing.T) {
	root := t.TempDir()
	dst, old := filepath.Join(root, "data"), filepath.Join(root, ".data.dockhop-old-x")
	for _, e := range []Entry{
		{Op: opBind, Path: dst, Existed: true, Backup: old}, // 整个改名的记录
		{Op: opBind, Path: dst},                             // 新建的目录
	} {
		os.MkdirAll(dst, 0o755)
		os.WriteFile(filepath.Join(dst, "on-disk.txt"), []byte("disk data"), 0o644)
		os.MkdirAll(old, 0o755)
		u := testUndo(t, nil, nil)
		u.mountPoint = func(p string) (bool, error) { return p == dst, nil }
		problems := u.rollback(context.Background(), []Entry{e})
		if b, _ := os.ReadFile(filepath.Join(dst, "on-disk.txt")); string(b) != "disk data" || len(problems) == 0 {
			t.Errorf("%+v：挂载点不能整个删除，要说明：%v", e, problems)
		}
	}
}

// 每一种记录都要写明约定（必须有的内容、只提交一部分时归哪边），回滚、提交后清理时也都要有着落：
// 以后新加一种记录、忘了改哪一处，这里会失败，而不是回滚时悄悄跳过它、把改动永远留下。
func TestEveryOpHandled(t *testing.T) {
	dir := t.TempDir()
	examples := map[Op]Entry{ // 每种记录一条完整的
		opStart: {PID: 1}, opStop: {Name: "a", ID: "id-a", State: "running"},
		opRename: {Name: "b", ID: "id-b", Backup: "b.dockhop-backup-1"}, opComposeOld: {Name: "p"},
		opOldImages: {Name: "p"}, opVolume: {Name: "v"}, opStage: {Path: filepath.Join(dir, "stage")},
		opBind:     {Path: filepath.Join(dir, "bind"), Backup: filepath.Join(dir, ".bind.old")},
		opContents: {Path: filepath.Join(dir, "disk"), Backup: filepath.Join(dir, "disk", ".dockhop-old-x"), Meta: &FileMeta{}},
		opLink:     {Path: filepath.Join(dir, "link")},
		opFile:     {Path: filepath.Join(dir, "file")}, opMkdir: {Path: filepath.Join(dir, "mkdir")},
		opNetwork: {Name: "n"}, opNetCreated: {Name: "n", ID: "id-n"}, opNetNotCreated: {Name: "n"}, opContainer: {Name: "c"}, opCreated: {Name: "c", ID: "id-c"}, opNotCreated: {Name: "c"}, opHelper: {Name: "dockhop-helper-x"},
		opImages: {}, opTag: {Name: "app:1"}, opComposeUp: {Name: "p"}, opRebuilt: {Name: "p-app-1", ID: "id-r"},
		opCommit: {}, opPartialCommit: {Names: []string{"1"}},
	}
	var entries []Entry
	for op, rule := range opRules {
		e, ok := examples[op]
		if !ok {
			t.Errorf("%s 没有例子：新加的记录要在这里补一条", op)
			continue
		}
		e.Op = op
		if rule.check == nil || rule.partial == 0 || !rule.check(e) {
			t.Errorf("%s 的约定不完整，或者例子不合约定", op)
		}
		entries = append(entries, e)
	}
	for op := range examples {
		if _, ok := opRules[op]; !ok {
			t.Errorf("%s 没有写在 opRules 里", op)
		}
	}
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		if strings.HasSuffix(req.URL.Path, "/json") && !strings.Contains(req.URL.Path, "/containers/") && !strings.Contains(req.URL.Path, "/images/") ||
			strings.HasSuffix(req.URL.Path, "/containers/json") {
			io.WriteString(w, "[]")
		} else {
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
		}
		return true
	})
	dc := fake.Client()
	u := testUndo(t, dc, nil)
	u.record = func(Entry) error { return nil }
	for _, p := range append(u.rollback(context.Background(), entries), u.cleanupCommitted(context.Background(), entries)...) {
		if strings.Contains(p, "不认识") {
			t.Error(p)
		}
	}
	// 所有记录都必须在 splitPartial 里有明确且独立的预期归属（不以 opRules 自身作期望）。
	wantAlwaysUndo := map[Op]bool{opStart: true, opImages: true, opRebuilt: true}
	wantNoSide := map[Op]bool{opCommit: true, opPartialCommit: true}
	var tagged []Entry
	for _, e := range entries {
		e.Group = "1"
		tagged = append(tagged, e)
	}
	undoKept, keptSide := splitPartial(tagged, []string{"1"})
	undoDrop, dropKeep := splitPartial(tagged, []string{"2"})
	for _, e := range tagged {
		switch {
		case wantAlwaysUndo[e.Op]:
			if !slices.ContainsFunc(undoKept, func(x Entry) bool { return x.Op == e.Op }) ||
				!slices.ContainsFunc(undoDrop, func(x Entry) bool { return x.Op == e.Op }) {
				t.Errorf("%s 无论保留哪组都必须进入 undo", e.Op)
			}
		case wantNoSide[e.Op]:
			if slices.ContainsFunc(keptSide, func(x Entry) bool { return x.Op == e.Op }) ||
				slices.ContainsFunc(undoKept, func(x Entry) bool { return x.Op == e.Op }) {
				t.Errorf("%s 不应进入任何一边", e.Op)
			}
		default:
			if !slices.ContainsFunc(keptSide, func(x Entry) bool { return x.Op == e.Op }) {
				t.Errorf("组 1 保留时 %s 应进入 kept", e.Op)
			}
			if !slices.ContainsFunc(undoDrop, func(x Entry) bool { return x.Op == e.Op }) ||
				slices.ContainsFunc(dropKeep, func(x Entry) bool { return x.Op == e.Op }) {
				t.Errorf("组 1 未保留时 %s 应进入 undo 而非 keep", e.Op)
			}
		}
	}
}

// 事务日志读回时同样必须重跑字段与路径校验：缺必填字段、相对路径或指向根目录 / 的危险记录
// 必须按 ErrJournalDamaged 拒绝，绝不能放进自动回滚。
func TestReadJournalRejectsInvalidAndRootPath(t *testing.T) {
	cases := []string{
		`{"op":"stage","path":"/"}` + "\n",
		`{"op":"bind","path":"relative/dir","backup":"relative/.old"}` + "\n",
		`{"op":"rename","name":"web"}` + "\n", // 缺少 ID 和 Backup
		`{"op":"file","path":"/"}` + "\n",
	}
	for _, line := range cases {
		dir := t.TempDir()
		os.WriteFile(journalPath(dir), []byte(`{"op":"start","pid":1}`+"\n"+line), 0o600)
		if _, err := readJournal(dir); !errors.Is(err, ErrJournalDamaged) {
			t.Errorf("危险或非法日志行 %q 应返回 ErrJournalDamaged，实际：%v", strings.TrimSpace(line), err)
		}
	}
}

// 回滚只删这次迁入建的容器，按建好时记下的 ID 删。按名字删会删错：建的时候名字已经被别的容器占着
// （创建失败），或者中断之后用户自己又建了一个同名的。没记下 ID 的（升级之前的版本写的日志，或者
// 建好了还没来得及记就被强制结束），只删在“要新建”这条记录之后才建的同名容器。
func TestRollbackRemovesOnlyCreatedContainers(t *testing.T) {
	at := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	want := []Entry{{Op: opContainer, Name: "web", Time: at}}
	created := append(slices.Clone(want), Entry{Op: opCreated, Name: "web", ID: "ours", Time: at})
	for _, c := range []struct {
		name    string
		entries []Entry
		web     string // 按名字 web 查到的容器
		deleted string // 应删掉的容器；为空表示一个都不删
	}{
		{"建的时候名字被别人占着", want, `{"Id":"theirs","Name":"/web","Created":"2026-11-10T11:00:00Z"}`, ""},
		{"中断之后用户又建了同名的", created, `{"Id":"theirs","Name":"/web","Created":"2026-11-10T13:00:00Z"}`, "ours"},
		{"建好了还没记下 ID", want, `{"Id":"ours","Name":"/web","Created":"2026-11-10T12:00:01Z"}`, "ours"},
		{"建好了", created, `{"Id":"ours","Name":"/web","Created":"2026-11-10T12:00:01Z"}`, "ours"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var deleted []string
			fake := dockertest.New(t, func(w http.ResponseWriter, q *http.Request) bool {
				p := q.URL.Path
				switch {
				case q.Method == http.MethodGet && p == "/containers/web/json":
					io.WriteString(w, c.web)
				case q.Method == http.MethodDelete && strings.HasPrefix(p, "/containers/"):
					deleted = append(deleted, strings.TrimPrefix(p, "/containers/"))
					w.WriteHeader(http.StatusNoContent)
				default:
					return false
				}
				return true
			})
			dc := fake.Client()
			u := testUndo(t, dc, nil)
			u.record = func(Entry) error { return nil }
			if problems := u.rollback(context.Background(), c.entries); len(problems) > 0 {
				t.Errorf("不应有问题：%v", problems)
			}
			if got := strings.Join(deleted, " "); got != c.deleted {
				t.Errorf("删掉的容器：%q，应为 %q", got, c.deleted)
			}
		})
	}
}

// 新建的容器建好就把 ID 记进日志（回滚按它删）。记不下来时马上删掉它：留着的话，回滚分不清它是不是
// 这次建的。
func TestCreateContainerRecordsID(t *testing.T) {
	for _, journalFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("记不下来=%v", journalFails), func(t *testing.T) {
			var r *migrate
			fake := dockertest.New(t, func(w http.ResponseWriter, q *http.Request) bool {
				p := q.URL.Path
				switch {
				case q.Method == http.MethodGet && strings.HasPrefix(p, "/images/"):
					io.WriteString(w, `{"Id":"sha256:img","Config":{}}`)
				case q.Method == http.MethodPost && p == "/containers/create":
					if journalFails {
						r.j.close() // 建好之后磁盘写不进去了
					}
					w.WriteHeader(http.StatusCreated)
					io.WriteString(w, `{"Id":"new-id"}`)
				case q.Method == http.MethodDelete && p == "/containers/new-id":
					w.WriteHeader(http.StatusNoContent)
				default:
					return false
				}
				return true
			})
			dc, calls := fake.Client(), fake.Calls
			r = testMigrate(t, Deps{Docker: dc}, Options{})
			r.pkg.m = &bundle.Manifest{}
			r.j = testJournal(t)
			raw := json.RawMessage(`{"Name":"/web","Config":{"Image":"alpine"},"HostConfig":{},"NetworkSettings":{"Networks":{}}}`)
			it := &citem{m: bundle.Container{Name: "web"}, raw: raw, c: &docker.Container{}, img: "alpine"}
			err := r.createContainer(context.Background(), it)
			removed := slices.Contains(calls(), "DELETE /containers/new-id")
			if journalFails {
				if err == nil || !removed {
					t.Fatalf("记不下 ID 时应报错并马上删掉新容器：%v %v", err, calls())
				}
				return
			}
			if err != nil || removed {
				t.Fatalf("%v %v", err, calls())
			}
			entries, err := readJournal(r.j.dir)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range entries {
				if e.Op != opStart {
					got = append(got, string(e.Op)+" "+e.Name+" "+e.ID)
				}
			}
			if strings.Join(got, ", ") != "container web , created web new-id" {
				t.Errorf("日志：%q", got)
			}
		})
	}
}

// 目标机原本没有同名 Docker 卷，但 local 绑定卷（o=bind, device=/dir）指向的目录已经存在文件：
// 恢复数据卷前必须先建卷、备份原目录并清空替换，回滚时先还原备份再删除新建的卷，且重复回滚幂等。
func TestRestoreAndRollbackLocalBindVolumeExistingDir(t *testing.T) {
	dir := t.TempDir()
	backing := filepath.Join(dir, "existing-data")
	os.MkdirAll(backing, 0o755)
	os.WriteFile(filepath.Join(backing, "target-only.txt"), []byte("TARGET-ONLY"), 0o644)

	var mu sync.Mutex
	volExists := false
	cleared, restoredTar, removedVol := 0, 0, 0
	// 生成一份包含原目录内容的合法 tar 作为 saveVolume 读出的备份。
	makeTar := func(file, body string) []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&tar.Header{Name: "dockhop-data/", Typeflag: tar.TypeDir, Mode: 0o755})
		tw.WriteHeader(&tar.Header{Name: "dockhop-data/" + file, Typeflag: tar.TypeReg, Size: int64(len(body)), Mode: 0o644})
		tw.Write([]byte(body))
		tw.Close()
		return buf.Bytes()
	}
	origTar := makeTar("target-only.txt", "TARGET-ONLY")
	srcTar := makeTar("source.txt", "SOURCE-SNAPSHOT")

	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		p := req.URL.Path
		switch {
		case req.Method == http.MethodGet && p == "/volumes/bindvol":
			if !volExists {
				http.Error(w, `{"message":"no such volume"}`, 404)
			} else {
				io.WriteString(w, `{"Name":"bindvol","Driver":"local"}`)
			}
		case req.Method == http.MethodPost && p == "/volumes/create":
			volExists = true
			io.WriteString(w, `{"Name":"bindvol","Driver":"local"}`)
		case req.Method == http.MethodDelete && p == "/volumes/bindvol":
			volExists = false
			removedVol++
			w.WriteHeader(204)
		case req.Method == http.MethodPost && p == "/containers/create":
			io.WriteString(w, `{"Id":"helper"}`)
		case req.Method == http.MethodGet && p == "/containers/helper/archive":
			w.Write(origTar)
		case req.Method == http.MethodPut && p == "/containers/helper/archive":
			b, _ := io.ReadAll(req.Body)
			if bytes.Contains(b, []byte("TARGET-ONLY")) {
				restoredTar++
			}
			w.WriteHeader(200)
		case req.Method == http.MethodPost && p == "/containers/helper/start":
			cleared++
			w.WriteHeader(204)
		case req.Method == http.MethodPost && p == "/containers/helper/wait":
			io.WriteString(w, `{"StatusCode":0}`)
		case req.Method == http.MethodDelete && p == "/containers/helper":
			w.WriteHeader(204)
		default:
			return false
		}
		return true
	})

	dc := fake.Client()
	home := t.TempDir()
	dataDir := filepath.Join(home, "data")
	os.MkdirAll(filepath.Join(dataDir, "volumes", "bindvol"), 0o700)
	metaJSON := fmt.Sprintf(`{"Name":"bindvol","Driver":"local","Options":{"type":"none","o":"bind","device":%q}}`, backing)
	os.WriteFile(filepath.Join(dataDir, "volumes", "bindvol.json"), []byte(metaJSON), 0o600)
	os.WriteFile(filepath.Join(dataDir, "volumes", "bindvol", "part-000001"), srcTar, 0o600)

	mg := testMigrate(t, Deps{Docker: dc, Home: home}, Options{})
	mg.j = testJournal(t)
	mg.vio = &volumeIO{dc: dc, image: "alpine", helperBin: "/unused"}
	mg.undo.vio = mg.vio
	mg.pkg.dataDir = dataDir
	mg.pkg.m = &bundle.Manifest{Volumes: []bundle.Volume{{Name: "bindvol", Driver: "local", Parts: 1, Bytes: int64(len(srcTar))}}}
	mg.sc.items = []*citem{{m: bundle.Container{Name: "app"}}}
	mg.chk.plan = &bundle.Plan{
		Containers: []bundle.PlanContainer{{Name: "app", Volumes: []string{"bindvol"}}},
		Volumes:    []bundle.PlanVolume{{Name: "bindvol", Driver: "local", Opts: map[string]string{"type": "none", "o": "bind", "device": backing}}},
	}

	if err := mg.restoreData(context.Background()); err != nil {
		t.Fatalf("restoreData 失败：%v", err)
	}
	if cleared != 1 {
		t.Fatalf("已有底层目录的新建绑定卷写入前必须先清空，cleared=%d", cleared)
	}
	entries, err := readJournal(mg.j.dir)
	if err != nil {
		t.Fatal(err)
	}
	// 连续回滚两次：第一次放回原目录备份并删卷，第二次幂等跳过。
	for i := 1; i <= 2; i++ {
		if problems := mg.undo.rollback(context.Background(), entries); len(problems) > 0 {
			t.Fatalf("第 %d 次回滚不应报错：%v", i, problems)
		}
	}
	if restoredTar != 1 || removedVol != 1 || volExists {
		t.Fatalf("应还原一次备份并删除新建卷：restoredTar=%d removedVol=%d volExists=%v", restoredTar, removedVol, volExists)
	}
}

// 崩溃后管理员用原名启动了应急容器（ID 从未出现在本次事务的 opCreated 里）：
// 回滚（含 opRename 与已记录 opCreated 的 opComposeUp/opComposeOld）绝不能停止或删掉应急容器，必须保留它并报告问题。
func TestRollbackPreservesEmergencyContainer(t *testing.T) {
	var deleted, stopped []string
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		p := req.URL.Path
		switch {
		case p == "/containers/json":
			io.WriteString(w, `[]`)
		case req.Method == http.MethodGet && p == "/containers/web.dockhop-backup-1/json":
			io.WriteString(w, `{"Id":"old-web","Name":"/web.dockhop-backup-1","State":{"Running":false}}`)
		case req.Method == http.MethodGet && p == "/containers/web/json":
			io.WriteString(w, `{"Id":"emergency-web","Name":"/web","Image":"sha256:hotfix","State":{"Status":"running","Running":true}}`)
		case req.Method == http.MethodGet && p == "/containers/old-app/json":
			http.Error(w, `{"message":"no such container"}`, 404)
		case req.Method == http.MethodGet && p == "/containers/stack-app-1/json":
			io.WriteString(w, `{"Id":"emergency-app","Name":"/stack-app-1","Image":"sha256:hotfix","State":{"Status":"running","Running":true}}`)
		case req.Method == http.MethodGet && p == "/containers/migrated-app/json":
			http.Error(w, `{"message":"no such container"}`, 404)
		case req.Method == http.MethodPost && strings.HasSuffix(p, "/stop"):
			stopped = append(stopped, p)
			w.WriteHeader(204)
		case req.Method == http.MethodDelete:
			deleted = append(deleted, p)
			w.WriteHeader(204)
		case p == "/networks":
			io.WriteString(w, `[]`)
		default:
			return false
		}
		return true
	})
	dc := fake.Client()
	var out bytes.Buffer
	u := testUndo(t, dc, ui.New(&out, false, nil))
	entries := []Entry{
		{Op: opRename, Name: "web", ID: "old-web", Backup: "web.dockhop-backup-1"},
		{Op: opComposeOld, Name: "stack", Old: []OldContainer{{ID: "old-app", Name: "stack-app-1", State: "running",
			Raw: json.RawMessage(`{"Id":"old-app","Name":"/stack-app-1","Image":"sha256:orig","Config":{"Image":"alpine"},"HostConfig":{}}`)}}},
		{Op: opComposeUp, Name: "stack"},
		{Op: opCreated, Name: "stack-app-1", ID: "migrated-app", Names: []string{"stack"}},
	}
	problems := u.rollback(context.Background(), entries)
	for _, s := range stopped {
		if strings.Contains(s, "emergency") {
			t.Fatalf("回滚误停了运行中的应急容器：%v", stopped)
		}
	}
	for _, d := range deleted {
		if strings.Contains(d, "emergency") {
			t.Fatalf("回滚误删了应急容器：%v", deleted)
		}
	}
	joined := strings.Join(problems, "；")
	if !strings.Contains(joined, "旧容器 web") || !strings.Contains(joined, "原来的容器 stack-app-1") {
		t.Fatalf("遇到应急占位容器应报告问题并保留备份：%v", problems)
	}
}

// 目标端备份原数据卷（saveVolume）时若 Docker 归档流在成员边界提前截断，
// 必须在清空原卷之前当场拒收并清理坏备份文件。
func TestSaveVolumeRejectsTruncatedBackupBeforeWipe(t *testing.T) {
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	tw.WriteHeader(&tar.Header{Name: "dockhop-data/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.WriteHeader(&tar.Header{Name: "dockhop-data/a.txt", Typeflag: tar.TypeReg, Size: 5, Mode: 0o644})
	tw.Write([]byte("hello"))
	tw.Close()
	truncated := tarBuf.Bytes()[:1024] // 成员边界干净 EOF，缺少全零结束块

	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.URL.Path == "/containers/create":
			io.WriteString(w, `{"Id":"reader-helper"}`)
		case req.URL.Path == "/containers/reader-helper/archive" && req.Method == http.MethodGet:
			w.Write(truncated)
		case req.Method == http.MethodDelete:
			w.WriteHeader(204)
		default:
			return false
		}
		return true
	})
	dc := fake.Client()
	mg := testMigrate(t, Deps{Docker: dc}, Options{})
	mg.vio = &volumeIO{dc: dc, image: "alpine"}
	outPath := filepath.Join(t.TempDir(), "vol-backup.tar")
	if err := mg.saveVolume(context.Background(), "data", outPath); err == nil {
		t.Fatal("残缺卷备份必须报错")
	}
	if _, err := os.Stat(outPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("校验失败的残缺备份文件应被删除：%v", err)
	}
}

// 新建本地绑定卷且底层目录已有文件时，若首次回滚写回旧数据遇到一次临时 503 错误，
// 循环处理到较早那条无 Backup 的 opVolume 时绝不能删掉该卷，确保故障解除后二次回滚能成功放回原数据。
func TestRollbackPreservesNewBindVolumeWhenRestoreWriteFails(t *testing.T) {
	backup := filepath.Join(t.TempDir(), "orig.tar")
	f, _ := os.Create(backup)
	tw := tar.NewWriter(f)
	tw.WriteHeader(&tar.Header{Name: "dockhop-data/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.WriteHeader(&tar.Header{Name: "dockhop-data/keep.txt", Typeflag: tar.TypeReg, Size: 4, Mode: 0o644})
	tw.Write([]byte("orig"))
	tw.Close()
	f.Close()

	volExists := true
	writeAttempts := 0
	removedVol := 0
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		p := req.URL.Path
		switch {
		case req.Method == http.MethodGet && p == "/volumes/bindvol":
			if !volExists {
				http.Error(w, `{"message":"no such volume"}`, 404)
				return true
			}
			io.WriteString(w, `{"Name":"bindvol","Driver":"local"}`)
		case req.Method == http.MethodDelete && p == "/volumes/bindvol":
			volExists = false
			removedVol++
			w.WriteHeader(204)
		case p == "/containers/create":
			io.WriteString(w, `{"Id":"helper-1"}`)
		case p == "/containers/helper-1/start":
			w.WriteHeader(204)
		case p == "/containers/helper-1/wait":
			io.WriteString(w, `{"StatusCode":0}`)
		case p == "/containers/helper-1/archive" && req.Method == http.MethodPut:
			io.Copy(io.Discard, req.Body)
			writeAttempts++
			if writeAttempts == 1 {
				http.Error(w, `{"message":"transient 503"}`, http.StatusServiceUnavailable)
				return true
			}
			w.WriteHeader(200)
		case req.Method == http.MethodDelete:
			w.WriteHeader(204)
		default:
			return false
		}
		return true
	})
	dc := fake.Client()
	var out bytes.Buffer
	u := testUndo(t, dc, ui.New(&out, false, nil))
	u.vio = &volumeIO{dc: dc, image: "alpine", helperBin: "/unused"}
	entries := []Entry{
		{Op: opVolume, Name: "bindvol", Existed: false},
		{Op: opVolume, Name: "bindvol", Existed: false, Backup: backup},
	}

	// 第一次回滚：写回旧数据遇 503 失败，必须保留卷和备份文件。
	p1 := u.rollback(context.Background(), entries)
	if len(p1) == 0 || !volExists || removedVol != 0 {
		t.Fatalf("写回失败时绝不能删掉新建绑定卷：problems=%v volExists=%v removedVol=%d", p1, volExists, removedVol)
	}
	if _, err := os.Stat(backup); err != nil {
		t.Fatalf("写回失败后备份文件应保留以供重试：%v", err)
	}

	// 第二次回滚：故障恢复，成功写回旧数据并删除新建卷。
	p2 := u.rollback(context.Background(), entries)
	if len(p2) != 0 || volExists || removedVol != 1 {
		t.Fatalf("第二次重试应成功放回原数据并删卷：problems=%v volExists=%v removedVol=%d", p2, volExists, removedVol)
	}
}

// Compose 回滚覆盖两个关键中断窗口：
//  1. 尚未记下任何 opCreated 时管理员启动了运行中的应急容器：绝不删除也不停止，必须保留并报告；
//  2. 多副本仅持久化了第一个 opCreated：未记下的 created 状态第二副本仍被清除，无静默残留。
func TestRollbackComposePartialAndZeroOpCreated(t *testing.T) {
	t0 := time.Now().Add(-time.Minute)
	tAfter := time.Now().UTC().Format(time.RFC3339Nano)

	t.Run("零opCreated时保留运行中的应急容器并报告", func(t *testing.T) {
		var deleted, stopped []string
		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			switch {
			case req.URL.Path == "/containers/json":
				io.WriteString(w, `[{"Id":"emerg-1","Names":["/proj-web-1"]}]`)
			case req.URL.Path == "/containers/emerg-1/json":
				fmt.Fprintf(w, `{"Id":"emerg-1","Name":"/proj-web-1","Created":%q,"State":{"Status":"running","Running":true}}`, tAfter)
			case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/stop"):
				stopped = append(stopped, req.URL.Path)
				w.WriteHeader(204)
			case req.Method == http.MethodDelete:
				deleted = append(deleted, req.URL.Path)
				w.WriteHeader(204)
			default:
				return false
			}
			return true
		})
		var out bytes.Buffer
		u := testUndo(t, fake.Client(), ui.New(&out, false, nil))
		problems := u.rollback(context.Background(), []Entry{{Op: opComposeUp, Time: t0, Name: "proj"}})
		if len(deleted) != 0 || len(stopped) != 0 {
			t.Fatalf("绝不能删除或停止运行中的应急容器：deleted=%v stopped=%v", deleted, stopped)
		}
		if len(problems) == 0 || !strings.Contains(strings.Join(problems, "；"), "已保留") {
			t.Fatalf("应明确报告保留了未知运行中容器：%v", problems)
		}
	})

	t.Run("部分opCreated时未落库的created副本一并清除", func(t *testing.T) {
		live := map[string]bool{"new-1": true, "new-2": true}
		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			p := req.URL.Path
			switch {
			case p == "/containers/json":
				var items []string
				for id := range live {
					items = append(items, fmt.Sprintf(`{"Id":%q,"Names":["/proj-web-%s"]}`, id, id))
				}
				io.WriteString(w, "["+strings.Join(items, ",")+"]")
			case strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/json"):
				id := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/json")
				if !live[id] {
					http.Error(w, `{"message":"no such container"}`, 404)
					return true
				}
				fmt.Fprintf(w, `{"Id":%q,"Name":"/proj-web-%s","Created":%q,"State":{"Status":"created","Running":false}}`, id, id, tAfter)
			case req.Method == http.MethodDelete && strings.HasPrefix(p, "/containers/"):
				id := strings.TrimPrefix(p, "/containers/")
				delete(live, id)
				w.WriteHeader(204)
			case p == "/networks":
				io.WriteString(w, `[]`)
			default:
				return false
			}
			return true
		})
		var out bytes.Buffer
		u := testUndo(t, fake.Client(), ui.New(&out, false, nil))
		entries := []Entry{
			{Op: opComposeUp, Time: t0, Name: "proj"},
			{Op: opCreated, Name: "proj-web-new-1", ID: "new-1", Names: []string{"proj"}},
		}
		problems := u.rollback(context.Background(), entries)
		if len(problems) != 0 || len(live) != 0 {
			t.Fatalf("两个本次新建副本都应被清除：problems=%v live=%v", problems, live)
		}
	})
}

// 部分提交（endPartial）时若回滚因 panic 等原因未完成（rollbackDone=false），
// 结果摘要绝不能误报“没有迁入（已删除）”。
func TestPartialReportDoesNotClaimDeletedWhenRollbackInterrupted(t *testing.T) {
	r := testRun(t, Deps{}, Options{})
	r.out.committed, r.out.partial, r.out.rollbackDone = true, true, false
	ok := []*group{{id: "1", items: []*citem{{m: bundle.Container{Name: "web"}}}}}
	failed := []*group{{id: "2", items: []*citem{{m: bundle.Container{Name: "db"}}}}}
	lines := strings.Join(r.partialReportLines(ok, failed, nil), "\n")
	if strings.Contains(lines, "没有迁入（已删除）") {
		t.Fatalf("rollbackDone=false 时不能误报已删除：\n%s", lines)
	}
	if !strings.Contains(lines, "删除过程被意外中断") {
		t.Fatalf("应明确提示删除过程被意外中断：\n%s", lines)
	}
}

// runSteps 遇到未预料 panic 时必须 recover 并转成 *ui.Failure，不让外层回滚逻辑被跳过。
func TestRunStepsRecoversPanic(t *testing.T) {
	r := testRun(t, Deps{Docker: nil}, Options{})
	err := r.runSteps(context.Background())
	if err == nil || !strings.Contains(err.Error(), "内部错误") {
		t.Fatalf("runSteps 应捕获 panic 并返回内部错误，实际：%v", err)
	}
}

// 独立容器创建遇 409 同名冲突（记录 opNotCreated）以及写 opCreated 前崩溃后出现运行中/异镜像同名容器时，
// 回滚绝不能误删对方的容器；仅从未启动且镜像匹配的半成品才允许清理。
func TestRollback409NotCreatedAndUnrecordedGuards(t *testing.T) {
	t0 := time.Now().Add(-time.Minute)
	tAfter := time.Now().Format(time.RFC3339Nano)

	t.Run("409 冲突记录 opNotCreated 后回滚零删除", func(t *testing.T) {
		var deleted []string
		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			switch {
			case req.Method == http.MethodGet && req.URL.Path == "/images/alpine:3.20/json":
				io.WriteString(w, `{"Id":"sha256:want"}`)
			case req.Method == http.MethodPost && req.URL.Path == "/containers/create":
				http.Error(w, `{"message":"Conflict. The container name \"/web\" is already in use"}`, http.StatusConflict)
			case req.Method == http.MethodGet && req.URL.Path == "/containers/web/json":
				fmt.Fprintf(w, `{"Id":"foreign-live","Name":"/web","Image":"sha256:want","Created":%q,"State":{"Status":"running","Running":true}}`, tAfter)
			case req.Method == http.MethodDelete:
				deleted = append(deleted, req.URL.Path)
				w.WriteHeader(204)
			default:
				return false
			}
			return true
		})
		dc := fake.Client()
		mg := testMigrate(t, Deps{Docker: dc}, Options{})
		mg.pkg.m = &bundle.Manifest{}
		j, err := openJournal(mg.rbDir)
		if err != nil {
			t.Fatal(err)
		}
		mg.j = j
		t.Cleanup(func() { j.close() })
		it := &citem{
			m:   bundle.Container{Name: "web", Image: "alpine:3.20"},
			img: "alpine:3.20",
			raw: json.RawMessage(`{"Name":"/web","Config":{"Image":"alpine:3.20"},"HostConfig":{},"NetworkSettings":{"Networks":{}}}`),
			c:   &docker.Container{Name: "/web"},
		}
		if err := mg.createContainer(context.Background(), it); err == nil {
			t.Fatal("409 冲突时创建应失败")
		}
		mg.rollback(context.Background())
		if len(deleted) != 0 {
			t.Fatalf("409 冲突被拒后回滚绝不能删同名容器，却发出了删除：%v", deleted)
		}
	})

	t.Run("崩溃窗口出现运行中应急容器或不同镜像容器时保留并报告", func(t *testing.T) {
		for _, tc := range []struct {
			name, status, img string
			running, wantDel  bool
		}{
			{"运行中应急容器", "running", "sha256:want", true, false},
			{"不同镜像的 created 容器", "created", "sha256:other", false, false},
			{"同镜像未启动半成品", "created", "sha256:want", false, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var deleted []string
				fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
					switch {
					case req.Method == http.MethodGet && req.URL.Path == "/containers/web/json":
						fmt.Fprintf(w, `{"Id":"cid","Name":"/web","Image":%q,"Created":%q,"State":{"Status":%q,"Running":%v}}`,
							tc.img, tAfter, tc.status, tc.running)
					case req.Method == http.MethodDelete:
						deleted = append(deleted, req.URL.Path)
						w.WriteHeader(204)
					default:
						return false
					}
					return true
				})
				var out bytes.Buffer
				u := testUndo(t, fake.Client(), ui.New(&out, false, nil))
				problems := u.rollback(context.Background(), []Entry{{Op: opContainer, Time: t0, Name: "web", Image: "sha256:want"}})
				if tc.wantDel && (len(deleted) != 1 || len(problems) != 0) {
					t.Fatalf("半成品应清理：deleted=%v problems=%v", deleted, problems)
				}
				if !tc.wantDel && (len(deleted) != 0 || len(problems) == 0) {
					t.Fatalf("外部容器必须保留并报告：deleted=%v problems=%v", deleted, problems)
				}
			})
		}
	})
}

// 批准替换同名独立容器时绑定不可变 ID：若在 recheck 与 prepare 之间该名称被外部部署工具重建为新 ID，
// prepare 必须中止且绝不停止、改名或删除新部署的容器。
func TestPrepareRejectsSwappedTargetContainer(t *testing.T) {
	var touchedDeployed []string
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		p := req.URL.Path
		switch {
		case p == "/containers/json":
			io.WriteString(w, `[{"Id":"approved-id","Names":["/web"],"State":"running"}]`)
		case p == "/volumes":
			io.WriteString(w, `{"Volumes":[]}`)
		case p == "/containers/approved-id/json":
			// 模拟 recheck 刚过，approved-id 已被外部部署移除替换成 deployed-id
			http.Error(w, `{"message":"No such container: approved-id"}`, http.StatusNotFound)
		case strings.Contains(p, "deployed-id") || strings.Contains(p, "/containers/web/"):
			touchedDeployed = append(touchedDeployed, req.Method+" "+p)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, req)
		}
		return true
	})
	var out bytes.Buffer
	mg := testMigrate(t, Deps{Docker: fake.Client(), Screen: ui.New(&out, false, nil)}, Options{})
	mg.chk.plan = &bundle.Plan{Containers: []bundle.PlanContainer{{Name: "web"}}}
	mg.j = testJournal(t)
	mg.sc.items = []*citem{{m: bundle.Container{Name: "web"}, c: &docker.Container{Name: "/web"}}}
	mg.sc.targets = map[string]string{"web": "approved-id"}
	mg.sc.seen = []string{"web approved-id running"}

	err := mg.prepare(context.Background())
	if !errors.Is(err, errChanged) {
		t.Fatalf("目标容器在窗口期被替换时应返回 errChanged，实际：%v", err)
	}
	if len(touchedDeployed) != 0 {
		t.Fatalf("绝不能对新部署的同名容器或按名发出修改请求：%v", touchedDeployed)
	}
}

// 回滚重连旧容器业务网络时遇到临时 Docker 503：绝不能静默跳过导致删日志，必须报告问题保留日志，
// 下一次重试 Docker 恢复后能连回原网络并验证成员关系。
func TestRollbackReconnectDoesNotSwallowInspectError(t *testing.T) {
	var failInspect = true
	var connected bool
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.URL.Path == "/containers/web.dockhop-backup-x/json":
			http.Error(w, `{"message":"No such container"}`, http.StatusNotFound)
		case req.URL.Path == "/containers/web/json":
			io.WriteString(w, `{"Id":"old-web","Name":"/web"}`)
		case req.URL.Path == "/containers/old-web/json":
			if failInspect {
				http.Error(w, `{"message":"daemon busy"}`, http.StatusServiceUnavailable)
				return true
			}
			nets := `{}`
			if connected {
				nets = `{"backend":{}}`
			}
			io.WriteString(w, `{"Id":"old-web","Name":"/web","NetworkSettings":{"Networks":`+nets+`}}`)
		case req.URL.Path == "/networks/backend/connect":
			connected = true
			w.WriteHeader(http.StatusOK)
		default:
			return false
		}
		return true
	})
	var out bytes.Buffer
	u := testUndo(t, fake.Client(), ui.New(&out, false, nil))
	entry := Entry{
		Op:       opRename,
		Name:     "web",
		ID:       "old-web",
		Backup:   "web.dockhop-backup-x",
		Networks: json.RawMessage(`{"backend":{"IPAMConfig":{"IPv4Address":"172.30.9.10"}}}`),
	}
	if problems := u.rollback(context.Background(), []Entry{entry}); len(problems) == 0 {
		t.Fatal("接网前读取容器状态 503 必须报告回滚问题并保留事务日志")
	}
	if connected {
		t.Fatal("读取失败时不应误标已连接")
	}
	// Docker 恢复后重试：应连回 backend 并确认成员关系，零问题。
	failInspect = false
	if problems := u.rollback(context.Background(), []Entry{entry}); len(problems) != 0 || !connected {
		t.Fatalf("重试后应成功接回网络：problems=%v connected=%v", problems, connected)
	}
}

// safeJournalPaths 必须拦截精确系统目录（如 /etc、/root、/usr），同时允许 /root 下的具体 Compose 文件。
func TestSafeJournalPathsRejectsExactSystemDirs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rollback", "current")
	for _, bad := range []Entry{
		{Op: opBind, Path: "/etc", Existed: true, Backup: "/etc.bak"},
		{Op: opContents, Path: "/root", Backup: "/root/.bak"},
		{Op: opMkdir, Path: "/usr"},
		{Op: opFile, Path: "/etc"},
	} {
		if safeJournalPaths(bad, dir) {
			t.Errorf("应拒绝精确系统目录记录：%+v", bad)
		}
	}
	if !safeJournalPaths(Entry{Op: opFile, Path: "/root/compose.yml"}, dir) {
		t.Error("应允许 /root 下的普通项目文件记录")
	}
}
