// Package hosttest 是测试用的一组宿主机文件，迁移时容易走样：硬链接、扩展属性、稀疏文件。Make 建，
// Check 核对迁过去之后是不是原样。只给测试用，不编进发布的程序。
package hosttest

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// MaxData 是这组文件实际要占的磁盘的上限：硬链接只算一份，稀疏文件只算有数据的部分（文件系统留得住空洞时，
// 见 Holes）。同一个文件算两份就会超过它。
const MaxData = 1 << 20

const (
	diskSize = 32 << 20 // disk.img 的大小
	diskData = 16 << 20 // disk.img 只在这里写了几个字节，其余都是空洞
)

// acl 是 POSIX ACL 在扩展属性 system.posix_acl_access 里的样子（Linux 内核的格式）：
// user::rw- user:1234:r-- group::r-- mask::r-- other::r--。
var acl = []byte{
	2, 0, 0, 0,
	1, 0, 6, 0, 0xff, 0xff, 0xff, 0xff,
	2, 0, 4, 0, 0xd2, 0x04, 0, 0,
	4, 0, 4, 0, 0xff, 0xff, 0xff, 0xff,
	0x10, 0, 4, 0, 0xff, 0xff, 0xff, 0xff,
	0x20, 0, 4, 0, 0xff, 0xff, 0xff, 0xff,
}

// capability 是 setcap cap_net_bind_service+ep 写进 security.capability 的样子（第 2 版格式）。
var capability = []byte{1, 0, 0, 2, 0, 4, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}

// Files 是 Make 建的那组文件。
type Files struct {
	attrs map[string]map[string]string // 相对路径 → 设上了的扩展属性
	holes bool                         // 文件系统留得住空洞（见 Holes）
}

// Make 在 dir 下建这组文件：
//   - downloads/movie.mkv 和 library/movie.mkv 是同一个文件的两个名字（硬链接：下载工具和媒体库共用文件）；
//   - note.txt 和目录 library 带扩展属性 user.dockhop，note.txt 还带 ACL；用 root 运行时 tool 带文件能力
//     （setcap 给的）。文件系统不支持的属性不设，Check 也不核对；
//   - disk.img 是 32MB 的稀疏文件（虚拟机磁盘镜像这类），只在 16MB 处写了几个字节。
//
// 硬链接下载目录和媒体库里的那个文件有 600KB：算两份就超过 MaxData。
func Make(t *testing.T, dir string) *Files {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "downloads"), 0o755))
	must(os.MkdirAll(filepath.Join(dir, "library"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "downloads", "movie.mkv"), bytes.Repeat([]byte("m"), 600<<10), 0o644))
	must(os.Link(filepath.Join(dir, "downloads", "movie.mkv"), filepath.Join(dir, "library", "movie.mkv")))
	must(os.WriteFile(filepath.Join(dir, "note.txt"), []byte("note"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "tool"), []byte("#!/bin/sh\n"), 0o755))
	f, err := os.Create(filepath.Join(dir, "disk.img"))
	must(err)
	must(f.Truncate(diskSize))
	_, err = f.WriteAt([]byte("data"), diskData)
	must(err)
	must(f.Close())
	st, err := os.Stat(filepath.Join(dir, "disk.img"))
	must(err)

	fl := &Files{attrs: map[string]map[string]string{}, holes: used(st) < diskData}
	if !fl.holes {
		t.Logf("文件系统没有把 disk.img 留成稀疏的（占了 %d 字节），不核对空洞", used(st))
	}
	set := func(rel, name string, value []byte) {
		t.Helper()
		err := unix.Lsetxattr(filepath.Join(dir, rel), name, value, 0)
		if errors.Is(err, errors.ErrUnsupported) {
			t.Logf("文件系统不支持扩展属性 %s，不核对它", name)
			return
		}
		must(err)
		if fl.attrs[rel] == nil {
			fl.attrs[rel] = map[string]string{}
		}
		fl.attrs[rel][name] = string(value)
	}
	set("note.txt", "user.dockhop", []byte("note"))
	set("library", "user.dockhop", []byte("dir"))
	set("note.txt", "system.posix_acl_access", acl)
	if os.Geteuid() == 0 {
		set("tool", "security.capability", capability)
	}
	return fl
}

// Holes 说明这个文件系统留得住空洞：Linux 上的 ext4、xfs、btrfs、tmpfs 都行；macOS 的 APFS 在先扩大文件、
// 再往中间写的时候会把前面补成实心的，这时不核对空洞（发布的程序只在 Linux 上运行）。
func (fl *Files) Holes() bool { return fl.holes }

func used(st os.FileInfo) int64 { return int64(st.Sys().(*syscall.Stat_t).Blocks) * 512 }

// SystemLink 返回一个系统自带、不属于当前用户的软链接（例如 /bin → usr/bin、macOS 的 /var）：改不了它的修改
// 时间，测修改时间设不上时不算失败用。别的都只读不改：软链接没有自己的权限，系统的软链接上也没有要迁移的扩展
// 属性。用 root 运行（什么都改得了）或者找不到时跳过这个测试。
func SystemLink(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root 改得了任何文件的修改时间")
	}
	for _, p := range []string{"/bin", "/sbin", "/lib", "/var", "/tmp", "/etc"} {
		st, err := os.Lstat(p)
		if err == nil && st.Mode()&os.ModeSymlink != 0 && int(st.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
			return p
		}
	}
	t.Skip("找不到系统自带的软链接")
	return ""
}

// Check 核对 dir 里的这组文件（见 Make）是不是原样：硬链接还是同一个文件，扩展属性都在，稀疏文件还是稀疏的。
func (fl *Files) Check(t *testing.T, dir string) {
	t.Helper()
	a, err1 := os.Stat(filepath.Join(dir, "downloads", "movie.mkv"))
	b, err2 := os.Stat(filepath.Join(dir, "library", "movie.mkv"))
	if err := errors.Join(err1, err2); err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(a, b) {
		t.Error("downloads/movie.mkv 和 library/movie.mkv 应还是同一个文件（硬链接），现在是两份")
	}
	for rel, attrs := range fl.attrs {
		for name, want := range attrs {
			buf := make([]byte, 256)
			n, err := unix.Lgetxattr(filepath.Join(dir, rel), name, buf)
			if got := string(buf[:max(n, 0)]); err != nil || got != want {
				t.Errorf("%s 的扩展属性 %s 没有保留：%q（%v）", rel, name, got, err)
			}
		}
	}
	disk := filepath.Join(dir, "disk.img")
	st, err := os.Stat(disk)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() != diskSize || fl.holes && used(st) > MaxData {
		t.Errorf("disk.img 应还是 %d 字节的稀疏文件：大小 %d，占了 %d 字节", diskSize, st.Size(), used(st))
	}
	f, err := os.Open(disk)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got := make([]byte, 8)
	if _, err := f.ReadAt(got, diskData-2); err != nil || string(got) != "\x00\x00data\x00\x00" {
		t.Errorf("disk.img 的内容不对：%q（%v）", got, err)
	}
}
