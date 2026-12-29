package restore

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/spec"
)

// 宿主机文件操作：目录整体替换、Compose 项目文件逐个安装，以及它们的回滚。

// readMeta 读出 path 本身（是软链接时不跟过去）的属主、权限、修改时间和扩展属性。
func readMeta(path string) (FileMeta, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return FileMeta{}, err
	}
	return fileMeta(path, info)
}

// fileMeta 和 readMeta 一样，info 是已经读到的 path 本身的信息。
func fileMeta(path string, info fs.FileInfo) (FileMeta, error) {
	m := FileMeta{Mode: info.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky), MTime: info.ModTime().UnixNano(),
		Link: info.Mode()&fs.ModeSymlink != 0}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		m.UID, m.GID = int(st.Uid), int(st.Gid)
	}
	var err error
	m.Xattrs, err = host.Xattrs(path)
	return m, err
}

// applyMeta 把 path 本身（是软链接时不跟过去）的属主、权限、扩展属性和修改时间改成 m：属主只有 root 能改成
// 别人；改属主会清掉 setuid 位和文件能力，所以权限、扩展属性放在属主之后设置，软链接没有自己的权限；修改
// 时间最后设置，设不上不算失败（见 host.SetModTime）。扩展属性设不上时返回 *host.XattrsUnsupported，别的
// 都已经设好。
func applyMeta(path string, m FileMeta) error {
	if os.Geteuid() == 0 {
		if err := os.Lchown(path, m.UID, m.GID); err != nil {
			return err
		}
	}
	if !m.Link {
		if err := os.Chmod(path, m.Mode); err != nil {
			return err
		}
	}
	err := host.SetXattrs(path, m.Xattrs)
	host.SetModTime(path, time.Unix(0, m.MTime))
	return err
}

// siblingName 是 path 旁边的一个临时名字，例如 /srv/.data.dockhop-old-ab12cd。
func siblingName(path, kind string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".dockhop-"+kind+"-"+runID)
}

// innerName 是目录 path 里面的一个临时名字，例如 /data/.dockhop-old-ab12cd（见 replaceContents）。
func innerName(path, kind string) string {
	return filepath.Join(path, ".dockhop-"+kind+"-"+runID)
}

// runID 区分不同次的迁入，临时文件名里用到。使用随机字节避免被同机普通用户预测。
var runID = newRunID()

func newRunID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%d", os.Getpid())
}

// lstatExists 检查路径是否存在：仅明确命中 fs.ErrNotExist 才返回 exists=false；
// 权限不足、I/O 错误等非不存在错误原样返回，避免误按“原本不存在”记账或回滚删掉原件。
func lstatExists(path string) (os.FileInfo, bool, error) {
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return st, true, nil
}

// mkdirAll 逐级创建目录，新建的每一级非系统目录都记进日志（回滚时删掉空的）。
// 若目标机本身缺少受保护的顶层目录（如裸机缺少 /srv、/opt），允许创建它但不记 opMkdir
// （回滚绝不删系统顶层目录，也避免写出被 safeJournalPaths 拒读的记录）；系统敏感前缀一律拒绝。
func (r *migrate) mkdirAll(dir string, mode os.FileMode) error {
	clean := filepath.Clean(dir)
	st, existed, err := lstatExists(clean)
	if err != nil {
		return fmt.Errorf("检查目录 %s 失败：%w", clean, err)
	}
	if existed {
		if st.IsDir() {
			return nil
		}
		return fmt.Errorf("%s 已存在，但不是目录", clean)
	}
	if spec.IsSystemPrefix(clean) {
		return fmt.Errorf("目录 %s 属于系统敏感路径，为了安全拒绝创建", clean)
	}
	if parent := filepath.Dir(clean); parent != clean {
		if err := r.mkdirAll(parent, 0o755); err != nil {
			return err
		}
	}
	if !spec.IsSystemPath(clean) {
		if err := r.j.add(Entry{Op: opMkdir, Path: clean}); err != nil {
			return err
		}
	}
	if err := os.Mkdir(clean, mode); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

type dirMeta struct {
	path string
	meta FileMeta
}

// installTree 把 staging 里的文件逐个放到 dest 下（合并，不删除 dest 里原有的其他文件），硬链接、扩展属性、
// 空洞都保持原样（见 links.copy）。覆盖的文件先备份到回滚资料目录；skip 返回 true 的路径不动。dest 所在的
// 文件系统不支持的扩展属性跳过，返回跳过了哪些。新建目录的权限和修改时间在子项写完后从里往外设置，
// 避免只读目录无法写入子项或子项冲掉目录修改时间。
func (r *migrate) installTree(staging, dest string, skip func(string) bool) (host.LostXattrs, error) {
	lost, copied := host.LostXattrs{}, links{}
	var dirs []dirMeta
	err := filepath.WalkDir(staging, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(staging, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if rel == "." {
			return r.mkdirAll(target, 0o755)
		}
		if skip != nil && skip(target) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		cur, existed, cerr := lstatExists(target)
		if cerr != nil {
			return fmt.Errorf("检查目标路径 %s 失败：%w", target, cerr)
		}
		if d.IsDir() {
			if existed && cur.IsDir() {
				return nil // 已有的目录保持原样
			}
			if existed {
				if err := r.preserve(target); err != nil {
					return err
				}
			}
			if err := r.mkdirAll(target, 0o700); err != nil {
				return err
			}
			m, err := fileMeta(p, info)
			if err != nil {
				return err
			}
			dirs = append(dirs, dirMeta{path: target, meta: m})
			return nil
		}
		if existed {
			if cur.IsDir() {
				return fmt.Errorf("%s 在新服务器上是目录，迁移过来的是文件，没法覆盖", target)
			}
			if err := r.preserve(target); err != nil {
				return err
			}
		} else if err := r.j.add(Entry{Op: opFile, Path: target}); err != nil {
			return err
		}
		if err := r.mkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return lost.Note(copied.copy(p, target, info))
	})
	if err != nil {
		return lost, err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := lost.Note(applyMeta(dirs[i].path, dirs[i].meta)); err != nil {
			return lost, err
		}
	}
	return lost, nil
}

// preserve 把将被覆盖的文件挪到回滚资料目录，并记进日志。
func (r *migrate) preserve(target string) error {
	backup := r.j.file("file")
	if err := r.j.add(Entry{Op: opFile, Path: target, Existed: true, Backup: backup}); err != nil {
		return err
	}
	return moveOrCopy(target, backup)
}

// undoFile 删除这次写入的文件（见 installTree），原来有的（见 preserve）放回去。
func undoFile(e Entry, note func(string, ...any)) {
	if e.Existed {
		_, existed, err := lstatExists(e.Backup)
		if err != nil {
			note("读不到文件 %s 的备份 %s：%v", e.Path, e.Backup, err)
			return
		}
		if !existed {
			return // 备份已经放回去了（之前撤销过），或者还没来得及挪走原来的文件
		}
	}
	if err := os.RemoveAll(e.Path); err != nil {
		note("没能删除 %s：%v", e.Path, err)
		return
	}
	if e.Existed {
		if err := moveOrCopy(e.Backup, e.Path); err != nil {
			note("文件 %s 没能放回原来的：%v", e.Path, err)
		}
	}
}

// moveOrCopy 移动文件或目录；不在同一块磁盘上时复制过去再删除原来的（见 copyAcross）。
func moveOrCopy(src, dst string) error {
	err := os.Rename(src, dst)
	if err == nil || !errors.Is(err, syscall.EXDEV) {
		return err
	}
	return copyAcross(src, dst)
}

// copyAcross 把 src 复制到另一块磁盘上的 dst，再删除 src。复制先写到 dst 旁边的临时名字，完整写完才
// 改名成 dst：回滚只看 dst 在不在，复制到一半失败或被强制结束时，不能留下一个看起来像完整备份、
// 实际只有一半的 dst，否则回滚会拿它覆盖完整的原件。
func copyAcross(src, dst string) error {
	tmpDir, err := os.MkdirTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".dockhop-partial-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	tmp := filepath.Join(tmpDir, "item")
	if err := copyTree(src, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	// 复制出来的这一份要先确实写到磁盘，才能删掉原来的。
	if err := host.SyncDir(filepath.Dir(dst)); err != nil {
		return err
	}
	return os.RemoveAll(src)
}

// copyTree 复制文件或目录，保留属主、权限、修改时间、软链接、硬链接、扩展属性和空洞。用来跨磁盘挪动回滚资料：
// 不能缺东西，扩展属性设不上（文件系统不支持）也算失败。目录属性在子项写完后从里往外设置。
func copyTree(src, dst string) error {
	var dirs []dirMeta
	copied := links{}
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
			m, err := fileMeta(p, info)
			if err != nil {
				return err
			}
			dirs = append(dirs, dirMeta{path: target, meta: m})
			return nil
		}
		return copied.copy(p, target, info)
	})
	if err != nil {
		return err
	}
	// 子项写完后从里往外恢复目录属性并刷盘：避免只读目录拦住写入、子项冲掉目录修改时间。
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := applyMeta(dirs[i].path, dirs[i].meta); err != nil {
			return err
		}
		if err := host.SyncDir(dirs[i].path); err != nil {
			return err
		}
	}
	return nil
}

// links 记着复制时碰到过的、有几个名字的文件（硬链接）复制到了哪里：同一个文件再碰到时在目标里建硬链接，
// 不再复制一份。
type links map[host.FileID]string

// copy 把 src（不是目录）复制到 dst（见 copyEntry），同一个文件的另一个名字建成指向第一次复制出来的那个的硬链接。
func (l links) copy(src, dst string, info fs.FileInfo) error {
	id, linked := host.HardLinked(info)
	if first, ok := l[id]; linked && ok {
		_ = os.Remove(dst)
		return os.Link(first, dst)
	}
	err := copyEntry(src, dst, info)
	if linked {
		l[id] = dst
	}
	return err
}

// copyEntry 复制一个非目录的文件（普通文件、软链接、FIFO）和它本身的属主、权限、扩展属性、修改时间。扩展属性
// 设不上时返回 *host.XattrsUnsupported，别的都已经复制好。
func copyEntry(src, dst string, info fs.FileInfo) error {
	_ = os.Remove(dst)
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		link, err := os.Readlink(src)
		if err != nil {
			return err
		}
		if err := os.Symlink(link, dst); err != nil {
			return err
		}
	case info.Mode()&fs.ModeNamedPipe != 0:
		if err := unix.Mkfifo(dst, uint32(info.Mode().Perm())); err != nil {
			return err
		}
	case info.Mode().IsRegular():
		if err := copyData(src, dst, info); err != nil {
			return err
		}
	default:
		return nil // 设备文件、socket 不复制
	}
	m, err := fileMeta(src, info)
	if err != nil {
		return err
	}
	return applyMeta(dst, m)
}

// copyData 把普通文件 src 的内容复制到新建的 dst 并写到磁盘；有空洞的（见 host.Sparse）全零的块不写。
func copyData(src, dst string, info fs.FileInfo) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if host.Sparse(info) {
		err = host.WriteSparse(out, in)
	} else {
		_, err = io.Copy(out, in)
	}
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// clearDir 删除目录里的全部内容（保留目录本身）。在临时容器里运行，用来清空数据卷。
func clearDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// Helper 是在临时容器里运行的内部命令：__clear 目录（清空目录里的内容）、
// __remove 路径……（删除这些路径）。
func Helper(cmd string, args []string) error {
	switch cmd {
	case "__clear":
		if len(args) != 1 {
			return errors.New("用法：__clear 目录")
		}
		return clearDir(args[0])
	case "__remove":
		for _, p := range args {
			if !filepath.IsAbs(p) || filepath.Clean(p) == "/" {
				return fmt.Errorf("拒绝删除 %q", p)
			}
			if err := os.RemoveAll(p); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("不认识的内部命令 %s", cmd)
}
