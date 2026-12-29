package host

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// 文件除了内容、属主、权限、修改时间以外，迁移时还要保持原样的：几个名字是不是同一个文件（硬链接）、
// 扩展属性、空洞（稀疏文件）。打包、解开、迁入时复制文件都用这里的，规则只有一份。

// SetModTime 尽量把 path 本身（是软链接时不跟过去）的修改时间设成 t。设不上不算失败：有的网络盘、FUSE
// 不让改，有的文件系统不能给软链接设；修改时间不影响数据，也不影响程序能不能用，不值得为它让整次迁入失败。
func SetModTime(path string, t time.Time) {
	ts := unix.NsecToTimespec(t.UnixNano())
	_ = unix.UtimesNanoAt(unix.AT_FDCWD, path, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW)
}

// FileID 是文件在本机上的身份（设备号和 inode 号）：同一个文件的几个名字（硬链接）身份相同。
type FileID struct{ Dev, Ino uint64 }

// HardLinked 返回普通文件 info 的身份；它只有一个名字、或者不是普通文件时返回 false。
func HardLinked(info fs.FileInfo) (FileID, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || st.Nlink < 2 {
		return FileID{}, false
	}
	return FileID{Dev: uint64(st.Dev), Ino: st.Ino}, true
}

// Sparse 说明普通文件 info 有空洞：占的磁盘比它的大小少，例如虚拟机的磁盘镜像、下载到一半的文件。迁过去
// 也要留成空洞，不然会被写成实心的、占满它的大小。和 GNU tar、cp 一样按占的块数判断；压缩的文件系统上
// 被压缩了的文件也算进来，对它们只是全零的块不写。
func Sparse(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode().IsRegular() && int64(st.Blocks)*512 < info.Size()
}

// DataSize 是普通文件 path 迁过去要占的磁盘：有空洞的（见 Sparse）只算有数据的部分，其余按大小算。
// 文件系统找不了空洞时也按大小算，宁多不少。
func DataSize(path string, info fs.FileInfo) int64 {
	size := info.Size()
	if !Sparse(info) {
		return size
	}
	f, err := os.Open(path)
	if err != nil {
		return size
	}
	defer f.Close()
	var n int64
	for off := int64(0); off < size; {
		data, err := f.Seek(off, unix.SEEK_DATA)
		if errors.Is(err, unix.ENXIO) {
			break // 后面都是空洞
		}
		if err != nil {
			return size
		}
		if data >= size {
			break // 统计的时候文件变长了，只算原来那么长
		}
		hole, err := f.Seek(data, unix.SEEK_HOLE)
		if err != nil || hole <= data {
			return size
		}
		n += min(hole, size) - data
		off = hole
	}
	return n
}

// sparseBlock 是判断空洞的单位：全零的这么大一块不写，和常见文件系统的块一样大。
const sparseBlock = 4096

var zeroBlock [sparseBlock]byte

// WriteSparse 把 r 的内容写进刚建的空文件 f，全零的块不写，留成空洞（有空洞的文件迁过去还是稀疏的，
// 见 Sparse）。
func WriteSparse(f *os.File, r io.Reader) error {
	buf := make([]byte, 64*sparseBlock)
	var off int64
	for {
		n, err := io.ReadFull(r, buf)
		if werr := writeData(f, buf[:n], off); werr != nil {
			return werr
		}
		off += int64(n)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return f.Truncate(off) // 以空洞结尾时，大小要另外设
		}
		if err != nil {
			return err
		}
	}
}

// writeData 把 b 里不是全零的块写到 f 的 off 处，连着的几块一起写。
func writeData(f *os.File, b []byte, off int64) error {
	start := -1 // 连着的一段数据从哪里开始，-1 表示眼下没有
	for i := 0; i < len(b); i += sparseBlock {
		end := min(i+sparseBlock, len(b))
		if !bytes.Equal(b[i:end], zeroBlock[:end-i]) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			if _, err := f.WriteAt(b[start:i], off+int64(start)); err != nil {
				return err
			}
			start = -1
		}
	}
	if start >= 0 {
		_, err := f.WriteAt(b[start:], off+int64(start))
		return err
	}
	return nil
}

// migratedXattr 说明扩展属性 name 要不要迁移：程序自己记的（user.*）、setcap 给的文件能力、POSIX ACL。
// SELinux 标签、IMA 签名、trusted.*（overlayfs 这类内核里的服务用）跟着本机的安全策略和内核走，搬到另一台
// 服务器上没有意义，还可能出错，不迁移（Docker 迁移数据卷时也只带文件能力）。
func migratedXattr(name string) bool {
	switch name {
	case "security.capability", "system.posix_acl_access", "system.posix_acl_default":
		return true
	}
	return strings.HasPrefix(name, "user.")
}

// Xattrs 读出 path 本身（是软链接时不跟过去）要迁移的扩展属性（见 migratedXattr）：名字 → 值（ACL、文件能力
// 是二进制的）。没有时是空的（不是 nil），文件系统或节点类型不支持扩展属性时当作没有。
func Xattrs(path string) (map[string][]byte, error) {
	return readXattrs(
		path,
		func(b []byte) (int, error) { return unix.Llistxattr(path, b) },
		func(name string, b []byte) (int, error) { return unix.Lgetxattr(path, name, b) },
	)
}

// xattrReadUnsupported 表示文件系统或节点类型（如软链接、设备文件、FUSE/CIFS/网盘挂载、非特权容器）
// 不支持或不允许读取扩展属性；目录访问拒绝（EACCES）、文件消失（ENOENT）和磁盘 I/O 错误不在此列。
func xattrReadUnsupported(err error) bool {
	return errors.Is(err, errors.ErrUnsupported) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EINVAL)
}

func readXattrs(path string, listFn func([]byte) (int, error), getFn func(string, []byte) (int, error)) (map[string][]byte, error) {
	attrs := map[string][]byte{}
	list, err := readXattr(listFn)
	if xattrReadUnsupported(err) {
		return attrs, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取 %s 的扩展属性失败：%w", path, err)
	}
	for _, name := range strings.Split(strings.TrimSuffix(string(list), "\x00"), "\x00") {
		if !migratedXattr(name) {
			continue
		}
		v, err := readXattr(func(b []byte) (int, error) { return getFn(name, b) })
		if errors.Is(err, unix.ENODATA) || xattrReadUnsupported(err) {
			continue // 列出来之后刚被删掉，或文件系统/节点类型不允许读取该项
		}
		if err != nil {
			return nil, fmt.Errorf("读取 %s 的扩展属性 %s 失败：%w", path, name, err)
		}
		attrs[name] = v
	}
	return attrs, nil
}

// readXattr 先问多大再读；两次之间变大了（ERANGE）重来。
func readXattr(read func([]byte) (int, error)) ([]byte, error) {
	for {
		n, err := read(nil)
		if err != nil || n == 0 {
			return []byte{}, err
		}
		b := make([]byte, n)
		n, err = read(b)
		if errors.Is(err, unix.ERANGE) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return b[:n], nil
	}
}

// SetXattrs 把 path 本身（是软链接时不跟过去）要迁移的扩展属性（见 migratedXattr）改成正好是 attrs：缺的设上，
// 多的删掉（例如新建时从上级目录继承来的 ACL），和 cp -a、rsync -A 一样。要在改属主、权限之后设：改属主会清掉
// 文件能力，ACL 和权限是联动的。文件系统不支持的属性（例如没开 ACL 的 ZFS、ramfs、NFS）跳过，其余照设，
// 最后返回 *XattrsUnsupported。
func SetXattrs(path string, attrs map[string][]byte) error {
	cur, err := Xattrs(path)
	if err != nil {
		return err
	}
	for name := range cur {
		if _, keep := attrs[name]; keep {
			continue
		}
		if err := unix.Lremovexattr(path, name); err != nil && !errors.Is(err, unix.ENODATA) {
			return fmt.Errorf("删除 %s 的扩展属性 %s 失败：%w", path, name, err)
		}
	}
	var unsupported []string
	for _, name := range slices.Sorted(maps.Keys(attrs)) {
		if v, ok := cur[name]; !migratedXattr(name) || ok && bytes.Equal(v, attrs[name]) {
			continue
		}
		err := unix.Lsetxattr(path, name, attrs[name], 0)
		if errors.Is(err, errors.ErrUnsupported) {
			unsupported = append(unsupported, name)
			continue
		}
		if err != nil {
			return fmt.Errorf("设置 %s 的扩展属性 %s 失败：%w", path, name, err)
		}
	}
	if len(unsupported) > 0 {
		return &XattrsUnsupported{Path: path, Names: unsupported}
	}
	return nil
}

// XattrsUnsupported 是 SetXattrs 因为文件系统不支持而没能设上的扩展属性，别的都已经设好了。算不算失败由
// 调用的地方定：迁过去的数据缺了它们，提醒一句照常迁入（见 LostXattrs）；备份新服务器上原有的文件时不能缺，
// 算失败。
type XattrsUnsupported struct {
	Path  string
	Names []string
}

func (e *XattrsUnsupported) Error() string {
	return e.Path + " 所在的文件系统不支持扩展属性 " + strings.Join(e.Names, "、")
}

// LostXattrs 记着因为文件系统不支持没能设上的扩展属性：名字 → 几个文件。
type LostXattrs map[string]int

// Note 把 err 里没能设上的扩展属性（见 XattrsUnsupported）记下来，返回剩下的错误。
func (l LostXattrs) Note(err error) error {
	var u *XattrsUnsupported
	if !errors.As(err, &u) {
		return err
	}
	for _, n := range u.Names {
		l[n]++
	}
	return nil
}

// Add 把 other 记的加进来。
func (l LostXattrs) Add(other LostXattrs) {
	for n, c := range other {
		l[n] += c
	}
}

// CheckHomeDir 检查 DockHop 工作目录的安全性：已存在时不能是软链接或非目录；
// 以 root 运行时，已存在的目录必须归 root 所有且不能允许组/其他用户写入（含 sticky 的 /tmp 等共享目录），
// 避免多用户机器上被低权限用户预置软链接或篡改事务日志与工作文件。
func CheckHomeDir(dir string) error {
	st, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读不到工作目录 %s：%v", dir, err)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("工作目录 %s 是软链接，存在安全风险，请直接指定真实目录", dir)
	}
	if !st.IsDir() {
		return fmt.Errorf("工作目录 %s 不是目录", dir)
	}
	if os.Geteuid() != 0 {
		return nil
	}
	if stat, ok := st.Sys().(*syscall.Stat_t); ok && stat.Uid != 0 {
		return fmt.Errorf("以 root 运行时工作目录 %s 必须属于 root（当前属主 uid=%d）", dir, stat.Uid)
	}
	if st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("工作目录 %s 允许其他用户写入（权限 %04o），存在安全风险，请收紧权限（如 chmod 700）或换用独立子目录（如 /var/tmp/dockhop）", dir, st.Mode().Perm())
	}
	return nil
}

// String 例如“system.posix_acl_access（3 个文件）、user.note（1 个文件）”。
func (l LostXattrs) String() string {
	var parts []string
	for _, n := range slices.Sorted(maps.Keys(l)) {
		parts = append(parts, fmt.Sprintf("%s（%d 个文件）", n, l[n]))
	}
	return strings.Join(parts, "、")
}
