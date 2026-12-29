package host

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lx969788249/dockhop/internal/host/hosttest"
)

func TestParseHexAddr(t *testing.T) {
	cases := []struct {
		in   string
		addr string
		port int
	}{
		{"0100007F:1F90", "127.0.0.1", 8080},
		{"00000000:0016", "0.0.0.0", 22},
		{"00000000000000000000000000000000:01BB", "::", 443},
		{"0000000000000000FFFF00000100007F:0035", "127.0.0.1", 53},
	}
	for _, c := range cases {
		addr, port, err := parseHexAddr(c.in)
		if err != nil || addr != c.addr || port != c.port {
			t.Errorf("parseHexAddr(%q) = %q %d %v，期望 %q %d", c.in, addr, port, err, c.addr, c.port)
		}
	}
	if _, _, err := parseHexAddr("zz"); err == nil {
		t.Error("格式不对时应报错")
	}
}

func TestParseProcNet(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tcp")
	content := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1 1 0000000000000000 100 0 0 10 0
   1: 0100007F:0035 0100007F:D2A4 01 00000000:00000000 00:00000000 00000000     0        0 2 1 0000000000000000 20 4 30 10 -1
`
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	ls, err := parseProcNet(p, "tcp", "0A")
	if err != nil || len(ls) != 1 || ls[0].Port != 8080 || ls[0].Addr != "0.0.0.0" {
		t.Fatalf("只应读出处于监听状态的 8080：%+v %v", ls, err)
	}
}

func TestDiskOfMissingDir(t *testing.T) {
	d, err := DiskOf(filepath.Join(t.TempDir(), "还", "没有", "创建"))
	if err != nil || d.Total == 0 {
		t.Fatalf("目录不存在时应统计已存在的父目录：%+v %v", d, err)
	}
}

// 不报告容量的文件系统（ramfs、没实现容量查询的 FUSE；/proc 也是）总容量是 0：还剩多少不知道，
// 不能当成一点不剩，不然检查空间时会把它当成满了。
func TestDiskOfUnknownCapacity(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("只有 Linux 上一定有不报告容量的文件系统（/proc）")
	}
	if d, err := DiskOf("/proc"); err == nil {
		t.Fatalf("不报告容量时应报错，不能当成只剩 %d 字节：%+v", d.Free, d)
	}
}

func TestIsUserHome(t *testing.T) {
	passwd := "root:x:0:0:root:/root:/bin/bash\n" +
		"nobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin\n" +
		"sync:x:4:65534:sync:/bin:/bin/sync\n" +
		"ubuntu:x:1000:1000:Ubuntu:/home/ubuntu:/bin/bash\n" +
		"sys:x:3:3:sys:/:/usr/sbin/nologin\n"
	for path, want := range map[string]bool{
		"/root":            true,
		"/home/ubuntu":     true,
		"/home/ubuntu/":    true,
		"/home/ubuntu/app": false,
		"/home/wordpress":  false,
		"/":                false,
		"/nonexistent":     false,
	} {
		if got := isUserHome(strings.NewReader(passwd), path); got != want {
			t.Errorf("isUserHome(%q) = %v，应为 %v", path, got, want)
		}
	}
}

func TestCheckWritable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 对所有目录都有写权限")
	}
	dir := t.TempDir()
	if err := CheckWritable(filepath.Join(dir, "new-sub", "file")); err != nil {
		t.Errorf("可写父目录下不存在的路径应通过：%v", err)
	}
	ro := filepath.Join(dir, "ro")
	os.MkdirAll(ro, 0o555)
	t.Cleanup(func() { os.Chmod(ro, 0o755) })
	if err := CheckWritable(filepath.Join(ro, "child")); err == nil {
		t.Error("只读父目录下的路径应返回不可写错误")
	}
}

func TestInfo(t *testing.T) {
	if OSName() == "" || Kernel() == "" {
		t.Fatal("系统信息不应为空")
	}
	if runtime.GOOS == "linux" {
		if _, err := Listeners(); err != nil {
			t.Fatalf("Linux 上应能读取监听端口：%v", err)
		}
	}
}

// 判断不了一个锁有没有人拿着（打不开锁文件）时，当作有人拿着：宁可留着没用的临时容器，也
// 不能删掉别的任务正在用的。只有锁文件不存在、或者自己能拿到时才算没人拿着。
func TestHeldWhenUnknown(t *testing.T) {
	dir := t.TempDir()
	if Held(filepath.Join(dir, "missing.lock")) {
		t.Error("锁文件不存在：没人拿着")
	}
	free := filepath.Join(dir, "free.lock")
	os.WriteFile(free, nil, 0o600)
	if Held(free) {
		t.Error("自己能拿到：没人拿着")
	}
	if os.Geteuid() == 0 {
		t.Skip("root 读得了任何文件")
	}
	locked := filepath.Join(dir, "unreadable.lock")
	os.WriteFile(locked, nil, 0)
	if !Held(locked) {
		t.Error("打不开锁文件时应当作有人拿着")
	}
}

// 锁文件只在拿着锁的时候存在，放掉后别人能拿到。在上一个拿着它的任务删掉之前打开的那个文件
// 已经不是锁文件了，拿到它的锁不算数。
func TestLockFileOnlyWhileHeld(t *testing.T) {
	p := filepath.Join(t.TempDir(), "locks", "in.lock")
	l, err := TryLock(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryLock(p); !errors.Is(err, ErrLocked) || !Held(p) {
		t.Fatalf("拿着时别人应拿不到：%v", err)
	}
	old, err := os.Open(p) // 在删掉之前打开
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	l.Unlock()
	if _, err := os.Stat(p); !os.IsNotExist(err) || Held(p) {
		t.Fatalf("放掉后锁文件应删掉：%v", err)
	}
	if sameFile(old, p) {
		t.Error("删掉之前打开的不应算作锁文件")
	}
	l2, err := TryLock(p)
	if err != nil || !sameFile(l2.f, p) {
		t.Fatalf("放掉后应能再拿到：%v", err)
	}
	l2.Unlock()
}

func TestWriteFileDurable(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	for _, content := range []string{"first", "second"} {
		if err := WriteFileDurable(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(p); string(b) != content {
			t.Errorf("内容：%q", b)
		}
	}
	if _, err := os.Stat(p + ".tmp"); !os.IsNotExist(err) {
		t.Error("临时文件应已改名")
	}
}

// RealPath 解析掉路径里的软链接（自己或者上级目录），不存在的部分原样接在后面。
func TestRealPath(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir()) // macOS 的临时目录本身经过软链接
	if err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(root, "disk")
	os.MkdirAll(filepath.Join(disk, "app"), 0o755)
	os.Symlink(disk, filepath.Join(root, "data"))
	for _, c := range []struct{ in, want string }{
		{filepath.Join(root, "data", "app"), filepath.Join(disk, "app")},
		{filepath.Join(root, "data", "new", "x.txt"), filepath.Join(disk, "new", "x.txt")},
		{filepath.Join(root, "data") + "/", disk},
		{filepath.Join(root, "plain", "x"), filepath.Join(root, "plain", "x")},
		{"", ""},
	} {
		if got := RealPath(c.in); got != c.want {
			t.Errorf("%q：%q，应为 %q", c.in, got, c.want)
		}
	}
}

// /proc/self/mountinfo 的第 5 列是挂载点，空格之类的字符写成 \040 这样的八进制。
func TestMountedAt(t *testing.T) {
	const mountinfo = `22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
40 22 8:17 / /data rw,relatime shared:20 - ext4 /dev/sdb1 rw
41 22 0:40 / /mnt/my\040disk rw,relatime - tmpfs tmpfs rw
42 22 8:1 /srv/a /opt/app/config rw,relatime - ext4 /dev/sda1 rw
`
	for path, want := range map[string]bool{"/data": true, "/data/app": false, "/mnt/my disk": true, "/mnt/my": false,
		"/opt/app/config": true, "/opt/app": false} {
		if got, err := mountedAt(strings.NewReader(mountinfo), path); err != nil || got != want {
			t.Errorf("mountedAt(%q) = %v %v", path, got, err)
		}
	}
	// Docker 的 overlay 挂载那一行可能很长（lowerdir 列着每一层），后面的挂载点照样要找到。
	long := "50 22 0:60 / /var/lib/docker/overlay2/x/merged rw - overlay overlay rw,lowerdir=" +
		strings.Repeat("/var/lib/docker/overlay2/l/ABCDEFGHIJ:", 3000) + "\n"
	if got, err := mountedAt(strings.NewReader(long+"40 22 8:17 / /data rw - ext4 /dev/sdb1 rw\n"), "/data"); err != nil || !got {
		t.Errorf("很长的一行后面的挂载点也要找到：%v %v", got, err)
	}
	// 读到一半出错时要报错：当成“不是挂载点”会选错替换的办法（整个改名，挂载点会报“设备忙”）。
	broken := io.MultiReader(strings.NewReader("22 1 8:1 / / rw - ext4 /dev/sda1 rw\n"), iotest.ErrReader(errors.New("读到一半出错")))
	if _, err := mountedAt(broken, "/data"); err == nil {
		t.Error("读挂载信息出错时应报错")
	}
}

// 挂在一个目录里面的挂载点（不含它自己）。
func TestMountsUnder(t *testing.T) {
	const mountinfo = `22 1 8:1 / / rw - ext4 /dev/sda1 rw
40 22 8:17 / /srv/app rw - ext4 /dev/sdb1 rw
41 40 0:50 / /srv/app/media rw - nfs host:/media rw
42 22 8:33 / /srv/apples rw - ext4 /dev/sdc1 rw
43 41 0:51 / /srv/app/media/my\040disk rw - tmpfs tmpfs rw
`
	got, err := mountsUnder(strings.NewReader(mountinfo), "/srv/app")
	if err != nil || strings.Join(got, ",") != "/srv/app/media,/srv/app/media/my disk" {
		t.Fatalf("mountsUnder = %v %v", got, err)
	}
}

// SetModTime 设的是路径本身：软链接设它自己，不跟到指向的文件上；设不上时不报错。
func TestSetModTime(t *testing.T) {
	dir := t.TempDir()
	file, link := filepath.Join(dir, "file"), filepath.Join(dir, "link")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	want := time.Date(2020, 1, 2, 3, 4, 5, 6000, time.UTC)
	SetModTime(file, want)
	SetModTime(link, want.Add(time.Hour))
	if st, err := os.Lstat(file); err != nil || !st.ModTime().Equal(want) {
		t.Errorf("文件的修改时间：%v %v", st.ModTime(), err)
	}
	if st, err := os.Lstat(link); err != nil || !st.ModTime().Equal(want.Add(time.Hour)) {
		t.Errorf("软链接自己的修改时间：%v %v", st.ModTime(), err)
	}
	SetModTime(filepath.Join(dir, "missing"), want)
}

// 有几个名字的文件（硬链接）身份相同；只有一个名字的文件、目录不算。
func TestHardLinked(t *testing.T) {
	dir := t.TempDir()
	hosttest.Make(t, dir)
	id := func(rel string) (FileID, bool) {
		t.Helper()
		info, err := os.Lstat(filepath.Join(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		return HardLinked(info)
	}
	a, okA := id("downloads/movie.mkv")
	b, okB := id("library/movie.mkv")
	if !okA || !okB || a != b {
		t.Errorf("同一个文件的两个名字身份应相同：%v %v %v %v", a, okA, b, okB)
	}
	if _, ok := id("note.txt"); ok {
		t.Error("只有一个名字的文件不算硬链接")
	}
	if _, ok := id("library"); ok {
		t.Error("目录不算硬链接")
	}
}

// 稀疏文件迁过去要占的磁盘只算有数据的部分，不是稀疏的按大小算。
func TestDataSize(t *testing.T) {
	dir := t.TempDir()
	files := hosttest.Make(t, dir)
	size := func(rel string) int64 {
		t.Helper()
		p := filepath.Join(dir, rel)
		info, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		return DataSize(p, info)
	}
	if n := size("note.txt"); n != 4 {
		t.Errorf("普通文件按大小算：%d", n)
	}
	if n := size("disk.img"); n > 32<<20 || files.Holes() && n > hosttest.MaxData {
		t.Errorf("稀疏文件只算有数据的部分：%d", n)
	}
}

// 写的时候全零的块不写，留成空洞：开头、中间、结尾都是空洞的文件（见 hosttest），和最后一块不满、
// 每次只读到一半的。内容和大小都要和原来一样。
func TestWriteSparse(t *testing.T) {
	dir := t.TempDir()
	files := hosttest.Make(t, dir)
	disk, err := os.ReadFile(filepath.Join(dir, "disk.img"))
	if err != nil {
		t.Fatal(err)
	}
	odd := make([]byte, 1<<20+100)
	copy(odd[300<<10:], "data")
	for name, body := range map[string][]byte{"disk.img": disk, "odd": odd} {
		p := filepath.Join(t.TempDir(), name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		err = WriteSparse(f, iotest.HalfReader(bytes.NewReader(body)))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, body) {
			t.Errorf("%s 的内容不对：%d 字节（应为 %d）%v", name, len(got), len(body), err)
		}
		st, _ := os.Stat(p)
		if used := st.Sys().(*syscall.Stat_t).Blocks * 512; name == "disk.img" && files.Holes() && used > hosttest.MaxData {
			t.Errorf("全零的块应留成空洞：占了 %d 字节", used)
		}
	}
}

// 只迁移程序自己记的（user.*）、文件能力和 ACL；SELinux 标签、trusted.* 这些跟着本机走，不迁移。
func TestMigratedXattr(t *testing.T) {
	for name, want := range map[string]bool{
		"user.dockhop": true, "security.capability": true, "system.posix_acl_access": true, "system.posix_acl_default": true,
		"security.selinux": false, "security.ima": false, "trusted.overlay.opaque": false, "system.nfs4_acl": false,
		"com.apple.provenance": false,
	} {
		if got := migratedXattr(name); got != want {
			t.Errorf("%s 迁不迁移：%v，应为 %v", name, got, want)
		}
	}
}

// 读出来的扩展属性原样设到另一个文件上：设成正好是这些，多的删掉（例如从上级目录继承来的），不迁移的
// 名字不设也不删（例如 trusted.*：Linux 上不是 root 设不了，设了会报错）。
func TestXattrsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	hosttest.Make(t, dir)
	attrs, err := Xattrs(filepath.Join(dir, "note.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(attrs["user.dockhop"]) != "note" {
		t.Skipf("文件系统不支持扩展属性：%v", attrs)
	}
	dst := filepath.Join(dir, "copy.txt")
	if err := os.WriteFile(dst, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SetXattrs(dst, map[string][]byte{"trusted.dockhop": []byte("x"), "user.extra": []byte("1"), "user.dockhop": []byte("old")}); err != nil {
		t.Fatal(err)
	}
	if err := SetXattrs(dst, attrs); err != nil {
		t.Fatal(err)
	}
	if got, err := Xattrs(dst); err != nil || !maps.EqualFunc(got, attrs, bytes.Equal) {
		t.Errorf("设上的扩展属性：%v（应为 %v）%v", got, attrs, err)
	}
	if _, err := unix.Lgetxattr(dst, "trusted.dockhop", nil); err == nil {
		t.Error("不迁移的扩展属性不该设")
	}
}

// 特殊文件系统（FUSE、CIFS、网盘）或软链接/设备文件上读扩展属性可能返回 EOPNOTSUPP/ENOSYS/EPERM/EINVAL：
// 应视为没有可迁移属性而不中断打包；真正的访问拒绝（EACCES）、文件消失（ENOENT）和 I/O 错误照常返回。
func TestReadXattrsErrorHandling(t *testing.T) {
	noGet := func(string, []byte) (int, error) { return 0, nil }
	for _, err := range []error{unix.EOPNOTSUPP, unix.ENOSYS, unix.EPERM, unix.EINVAL} {
		got, gotErr := readXattrs("/mnt/fuse/file", func([]byte) (int, error) { return 0, err }, noGet)
		if gotErr != nil || len(got) != 0 {
			t.Errorf("Llistxattr 返回 %v 时应视为空属性：got=%v err=%v", err, got, gotErr)
		}
	}
	for _, err := range []error{unix.EACCES, unix.ENOENT, unix.EIO} {
		if _, gotErr := readXattrs("/mnt/fuse/file", func([]byte) (int, error) { return 0, err }, noGet); !errors.Is(gotErr, err) {
			t.Errorf("Llistxattr 返回 %v 时应保留错误，实际：%v", err, gotErr)
		}
	}

	// Lgetxattr 单项遇到 ENODATA / EOPNOTSUPP / EPERM / EINVAL 时跳过该项，保留其他可读属性；EIO 仍报错。
	names := []byte("user.skip\x00user.keep\x00")
	listOK := func(b []byte) (int, error) {
		if b == nil {
			return len(names), nil
		}
		return copy(b, names), nil
	}
	for _, skipErr := range []error{unix.ENODATA, unix.EOPNOTSUPP, unix.EPERM, unix.EINVAL} {
		got, err := readXattrs("/mnt/fuse/file", listOK, func(name string, b []byte) (int, error) {
			if name == "user.skip" {
				return 0, skipErr
			}
			if b == nil {
				return 2, nil
			}
			return copy(b, "ok"), nil
		})
		if err != nil || string(got["user.keep"]) != "ok" || len(got) != 1 {
			t.Errorf("Lgetxattr 返回 %v 时应仅跳过该项：got=%v err=%v", skipErr, got, err)
		}
	}
	if _, err := readXattrs("/mnt/fuse/file", listOK, func(string, []byte) (int, error) { return 0, unix.EIO }); !errors.Is(err, unix.EIO) {
		t.Errorf("Lgetxattr 返回 EIO 必须报错，实际：%v", err)
	}
}

// 设不上的扩展属性按名字数文件个数，给人看；别的错误照常返回。
func TestLostXattrs(t *testing.T) {
	lost := LostXattrs{}
	for _, err := range []error{
		&XattrsUnsupported{Path: "/a", Names: []string{"user.a", "system.posix_acl_access"}},
		fmt.Errorf("复制 /b：%w", &XattrsUnsupported{Path: "/b", Names: []string{"user.a"}}),
		nil,
	} {
		if err := lost.Note(err); err != nil {
			t.Errorf("设不上的扩展属性不算失败：%v", err)
		}
	}
	if err := lost.Note(os.ErrPermission); !errors.Is(err, os.ErrPermission) {
		t.Errorf("别的错误照常返回：%v", err)
	}
	if got := lost.String(); got != "system.posix_acl_access（1 个文件）、user.a（2 个文件）" {
		t.Errorf("说明：%s", got)
	}
}

func TestCheckHomeDir(t *testing.T) {
	dir := t.TempDir()
	if err := CheckHomeDir(filepath.Join(dir, "not-yet-created")); err != nil {
		t.Fatalf("不存在的目录应允许创建：%v", err)
	}
	if err := CheckHomeDir(dir); err != nil {
		t.Fatalf("正常临时目录应通过：%v", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if err := CheckHomeDir(link); err == nil || !strings.Contains(err.Error(), "软链接") {
		t.Fatalf("软链接工作目录应被拒绝：%v", err)
	}
	file := filepath.Join(dir, "plain")
	os.WriteFile(file, []byte("x"), 0o600)
	if err := CheckHomeDir(file); err == nil || !strings.Contains(err.Error(), "不是目录") {
		t.Fatalf("普通文件工作目录应被拒绝：%v", err)
	}
	if os.Geteuid() == 0 {
		sticky := filepath.Join(dir, "sticky")
		if err := os.Mkdir(sticky, 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(sticky, 0o777|os.ModeSticky); err != nil {
			t.Fatal(err)
		}
		if err := CheckHomeDir(sticky); err == nil || !strings.Contains(err.Error(), "所有人可写") {
			t.Fatalf("root 下设置了 sticky 的所有人可写目录（如 /tmp）也必须拒绝：%v", err)
		}
	}
}

// R-05：准确识别宿主机网络/集群共享文件系统挂载点（NFS/CIFS/Ceph 等），同时排除本地盘、嵌套本地子挂载和 9p/virtiofs。
func TestRemoteMountOf(t *testing.T) {
	mi := strings.Join([]string{
		"22 1 8:1 / / rw,relatime - ext4 /dev/sda1 rw",
		"55 22 0:42 / /mnt/nas rw,relatime - nfs4 10.0.0.1:/export rw",
		"56 55 8:2 / /mnt/nas/local-ssd rw,relatime - ext4 /dev/sdb1 rw",
		"57 22 0:43 / /mnt/smb rw,relatime - cifs //10.0.0.2/share rw",
		"58 22 0:44 / /mnt/vmshare rw,relatime - 9p hostshare rw",
		"59 22 0:45 / /mnt/virtio rw,relatime - virtiofs share rw",
	}, "\n")
	cases := []struct {
		path   string
		wantFS string
		wantMP string
	}{
		{"/mnt/nas/app/data", "nfs4", "/mnt/nas"},
		{"/mnt/nas", "nfs4", "/mnt/nas"},
		{"/mnt/nas/local-ssd/db", "", ""},
		{"/mnt/smb/media", "cifs", "/mnt/smb"},
		{"/mnt/vmshare/code", "", ""},
		{"/mnt/virtio/code", "", ""},
		{"/srv/local/app", "", ""},
	}
	for _, tc := range cases {
		fsType, mp, err := remoteMountOf(strings.NewReader(mi), tc.path)
		if err != nil || fsType != tc.wantFS || mp != tc.wantMP {
			t.Errorf("remoteMountOf(%q) = (%q, %q, %v), want (%q, %q, nil)", tc.path, fsType, mp, err, tc.wantFS, tc.wantMP)
		}
	}
}

func TestDockerWorkdir(t *testing.T) {
	disks := map[string]Disk{
		"/":                     {Path: "/", Dev: 1, Total: 2 << 30, Free: 1 << 30},
		"/var/lib":              {Path: "/var/lib", Dev: 1, Total: 2 << 30, Free: 1 << 30},
		"/var/lib/docker":       {Path: "/var/lib/docker", Dev: 2, Total: 100 << 30, Free: 80 << 30},
		"/mnt/nvme0n1-4":        {Path: "/mnt/nvme0n1-4", Dev: 3, Total: 500 << 30, Free: 300 << 30},
		"/mnt/nvme0n1-4/docker": {Path: "/mnt/nvme0n1-4/docker", Dev: 3, Total: 500 << 30, Free: 300 << 30},
	}
	diskOf := func(p string) (Disk, error) {
		if d, ok := disks[filepath.Clean(p)]; ok {
			return d, nil
		}
		return Disk{}, os.ErrNotExist
	}
	okWrite := func(string) error { return nil }

	// Docker 在 /mnt/nvme0n1-4/docker（与父目录同盘、空间充足）：静默返回 /mnt/nvme0n1-4/.dockhop-work。
	if dir, _, ok := dockerWorkdir("/mnt/nvme0n1-4/docker", 1, 10<<30, diskOf, okWrite); !ok || dir != "/mnt/nvme0n1-4/.dockhop-work" {
		t.Fatalf("应选 Docker 数据盘同盘父目录：ok=%v dir=%q", ok, dir)
	}
	// /var/lib/docker 单独挂载、父目录 /var/lib 在小系统盘：不落回 /var/lib。
	if _, _, ok := dockerWorkdir("/var/lib/docker", 1, 10<<30, diskOf, okWrite); ok {
		t.Fatal("父目录不在同一块盘时不应选用")
	}
	// 大盘也不够大时返回 false。
	if _, _, ok := dockerWorkdir("/mnt/nvme0n1-4/docker", 1, 500<<30, diskOf, okWrite); ok {
		t.Fatal("大盘剩余空间不足时不应选用")
	}
}
