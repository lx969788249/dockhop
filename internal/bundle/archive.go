package bundle

import (
	"archive/tar"
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lx969788249/dockhop/internal/host"
)

// 迁移包里卷、目录、Compose 项目的数据都是 tar。迁入时先完整检查一遍（ScanArchive），
// 没问题才开始改动新服务器；解开时只解到一个全新的临时目录（ExtractTree），
// 再整体换到目标位置。

// 宿主机上的文件在 tar 里怎么记（打包用 FileHeader，解开见 ExtractTree）：除了 tar 本来就记的属主、权限、
// 修改时间、软链接、硬链接，要迁移的扩展属性（见 host.Xattrs）按 tar 的惯例写成 PAX 记录 SCHILY.xattr.名字；
// 有空洞的文件（见 host.Sparse）多记一条 DOCKHOP.sparse，内容照常是完整的（空洞读出来是 0），解开时全零的
// 块不写，留成空洞。tar 会跳过不认识的 PAX 记录，新旧版本打的包互相都解得开。
const (
	paxXattr  = "SCHILY.xattr."
	paxSparse = "DOCKHOP.sparse"
)

// FileHeader 是宿主机上的文件 path 在 tar 里的头，名字由调用的地方填。info 是它自己的信息（是软链接时不跟
// 过去），link 是软链接指向哪里。只记数字属主：两台服务器上同一个用户名的编号可能不一样，容器认的是编号。
func FileHeader(path string, info fs.FileInfo, link string) (*tar.Header, error) {
	hdr, err := tar.FileInfoHeader(info, link)
	if err != nil {
		return nil, err
	}
	hdr.Format = tar.FormatPAX
	hdr.Uname, hdr.Gname = "", ""
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		hdr.Uid, hdr.Gid = int(st.Uid), int(st.Gid)
	}
	attrs, err := host.Xattrs(path)
	if err != nil {
		return nil, err
	}
	records := map[string]string{}
	for name, v := range attrs {
		records[paxXattr+name] = string(v)
	}
	if host.Sparse(info) {
		records[paxSparse] = "1"
	}
	if len(records) > 0 {
		hdr.PAXRecords = records
	}
	return hdr, nil
}

// ArchiveStats 是单个 tar 数据流（数据卷或宿主机挂载目录）的清点摘要：
// 源端边打包边统计记入清单，目标端在扫描与写入/解压同一份流时零额外磁盘重读地核对一致。
type ArchiveStats struct {
	Entries   int64  `json:"entries,omitempty"`    // 全部 tar 成员数（目录、文件、链接等）
	Files     int64  `json:"files,omitempty"`      // 普通文件数
	FileBytes int64  `json:"file_bytes,omitempty"` // 普通文件总字节数
	Digest    string `json:"digest,omitempty"`     // 完整 tar 流 SHA-256（十六进制）
}

// Equal 比较两份归档清点摘要是否完全一致（仅在两方均带 Digest 时比对 Digest）。
func (s ArchiveStats) Equal(other ArchiveStats) bool {
	if s.Entries != other.Entries || s.Files != other.Files || s.FileBytes != other.FileBytes {
		return false
	}
	return s.Digest == "" || other.Digest == "" || s.Digest == other.Digest
}

// ScanArchive 检查一个 tar 里的每个成员，在改动任何数据之前发现不安全的内容：
//   - 路径必须是相对路径，不能有 ..，必须在某个 roots 下面（没有给 roots 时不限制）；
//   - 不能通过软链接或普通文件“穿过去”写到别处（例如先放一个指向 /etc 的软链接 a，
//     再放 a/passwd）；
//   - 硬链接只能指向包里的普通文件；同一个路径不能出现两次（目录除外）。
//
// 软链接本身原样保留，指向哪里（外部、悬空、循环）都不跟随。
func ScanArchive(r io.Reader, roots ...string) error {
	_, err := scan(r, roots, nil, true)
	return err
}

// ScanArchiveWithStats 执行与 ScanArchive 完全相同的安全与完整性检查，同时返回清点摘要与流 SHA-256。
func ScanArchiveWithStats(r io.Reader, roots ...string) (ArchiveStats, error) {
	return scan(r, roots, nil, true)
}

// ScanChanges 和 ScanArchive 一样，只是不要求每个根都在包里、也允许根是软链接
// （容器里改动的路径：打包时可能已经被删掉，也可能本身就是软链接）。
func ScanChanges(r io.Reader, roots ...string) error {
	_, err := scan(r, roots, nil, false)
	return err
}

// ScanChangesWithDirs 在 ScanChanges 基础上，额外允许 exactDirs 中精确匹配的目录头（仅限 TypeDir），
// 用来放行仅保留父目录权限/属主元数据的目录项，绝不放行这些父目录下的任意未声明文件。
func ScanChangesWithDirs(r io.Reader, roots, exactDirs []string) error {
	_, err := scan(r, roots, exactDirs, false)
	return err
}

// TarEOFChecker 跟踪 tar 底层读取的字节数和最后 512 字节：Go 的 tar.NewReader 在成员边界提前
// 遇到 io.EOF 时也会安静地返回 io.EOF，靠它核验流确实读到了至少一个全零结束块，避免截断归档蒙混过关。
type TarEOFChecker struct {
	r       io.Reader
	n       int64
	tail    [512]byte
	tailLen int
}

// NewTarEOFChecker 返回一个带全零结束块校验的 tar 底层包装读取器。
func NewTarEOFChecker(r io.Reader) *TarEOFChecker { return &TarEOFChecker{r: r} }

// BytesRead 返回已从底层流读取的总字节数。
func (c *TarEOFChecker) BytesRead() int64 { return c.n }

func (c *TarEOFChecker) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.n += int64(n)
		if n >= len(c.tail) {
			copy(c.tail[:], p[n-len(c.tail):n])
			c.tailLen = len(c.tail)
		} else {
			keep := min(c.tailLen, len(c.tail)-n)
			copy(c.tail[:keep], c.tail[c.tailLen-keep:c.tailLen])
			copy(c.tail[keep:], p[:n])
			c.tailLen = keep + n
		}
	}
	return n, err
}

// EndedWithZeroBlock 判断最后一个成员数据块之后是否至少存在一个全零的 512 字节结束块。
func (c *TarEOFChecker) EndedWithZeroBlock(afterData int64) bool {
	if c.n-afterData < 512 || c.tailLen < 512 {
		return false
	}
	for _, b := range c.tail {
		if b != 0 {
			return false
		}
	}
	return true
}

func cleanRoots(list []string) []string {
	out := make([]string, len(list))
	for i, root := range list {
		out[i] = strings.Trim(path.Clean("/"+root), "/")
	}
	return out
}

func allowedMember(name string, typeflag byte, roots, exactDirs []string) bool {
	if len(roots) == 0 && len(exactDirs) == 0 {
		return true
	}
	if underAny(name, roots) {
		return true
	}
	return typeflag == tar.TypeDir && slices.Contains(exactDirs, name)
}

func scan(r io.Reader, roots, exactDirs []string, rootsMustExist bool) (ArchiveStats, error) {
	roots = cleanRoots(roots)
	exactDirs = cleanRoots(exactDirs)
	kinds := map[string]byte{}
	links := map[string]string{}
	sum := sha256.New()
	trk := NewTarEOFChecker(io.TeeReader(bufio.NewReaderSize(r, 256<<10), sum))
	tr := tar.NewReader(trk)
	var afterData int64
	var stats ArchiveStats
	for {
		h, err := tr.Next()
		if err == io.EOF {
			if !trk.EndedWithZeroBlock(afterData) {
				return ArchiveStats{}, fmt.Errorf("%w：归档提前结束（缺少 tar 结束标记）", ErrUnsafe)
			}
			_, _ = io.Copy(io.Discard, trk)
			break
		}
		if err != nil {
			return ArchiveStats{}, fmt.Errorf("%w：数据读不了（%v）", ErrUnsafe, err)
		}
		afterData = trk.BytesRead() + ((h.Size + 511) / 512 * 512)
		name, err := memberPath(h.Name)
		if err != nil {
			return ArchiveStats{}, err
		}
		if !allowedMember(name, h.Typeflag, roots, exactDirs) {
			return ArchiveStats{}, fmt.Errorf("%w：%q 不在 %s 下面", ErrUnsafe, h.Name, strings.Join(roots, "、"))
		}
		if name == "" && h.Typeflag != tar.TypeDir {
			return ArchiveStats{}, fmt.Errorf("%w：根目录必须是目录", ErrUnsafe)
		}
		stats.Entries++
		var kind byte
		switch h.Typeflag {
		case tar.TypeDir:
			kind = 'd'
		case tar.TypeReg:
			kind = 'f'
			stats.Files++
			stats.FileBytes += h.Size
		case tar.TypeSymlink:
			if h.Linkname == "" || strings.ContainsRune(h.Linkname, 0) {
				return ArchiveStats{}, fmt.Errorf("%w：软链接 %q 的目标为空", ErrUnsafe, h.Name)
			}
			kind = 'l'
		case tar.TypeLink:
			target, err := memberPath(h.Linkname)
			if err != nil {
				return ArchiveStats{}, err
			}
			kind = 'h'
			links[name] = target
		case tar.TypeFifo, tar.TypeChar, tar.TypeBlock:
			kind = 's'
		default:
			return ArchiveStats{}, fmt.Errorf("%w：不支持的成员类型 %q（%s）", ErrUnsafe, h.Typeflag, h.Name)
		}
		if old, ok := kinds[name]; ok && !(old == 'd' && kind == 'd') {
			return ArchiveStats{}, fmt.Errorf("%w：%q 出现了两次", ErrUnsafe, h.Name)
		}
		kinds[name] = kind
	}
	if err := checkScanGraph(kinds, links, roots, rootsMustExist); err != nil {
		return ArchiveStats{}, err
	}
	stats.Digest = hex.EncodeToString(sum.Sum(nil))
	return stats, nil
}

func checkScanGraph(kinds map[string]byte, links map[string]string, roots []string, rootsMustExist bool) error {
	for name := range kinds {
		for p := path.Dir(name); p != "." && p != "/"; p = path.Dir(p) {
			if k, ok := kinds[p]; ok && k != 'd' {
				return fmt.Errorf("%w：%q 要通过软链接或文件 %q 写入", ErrUnsafe, name, p)
			}
		}
	}
	for name, target := range links {
		seen := map[string]bool{}
		for kinds[target] == 'h' && !seen[target] {
			seen[target] = true
			target = links[target]
		}
		if k := kinds[target]; k != 'f' && k != 'l' && k != 's' {
			return fmt.Errorf("%w：硬链接 %q 必须指向包里的非目录文件", ErrUnsafe, name)
		}
	}
	for _, root := range roots {
		if !rootsMustExist {
			break
		}
		if k := kinds[root]; k != 'd' && k != 'f' {
			return fmt.Errorf("%w：缺少 %s 本身，或者它不是普通文件或目录", ErrUnsafe, root)
		}
	}
	return nil
}

func underAny(name string, roots []string) bool {
	for _, root := range roots {
		if root == "" || name == root || strings.HasPrefix(name, root+"/") {
			return true
		}
	}
	return false
}

func memberPath(raw string) (string, error) {
	if strings.HasPrefix(raw, "/") || strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("%w：%q 是绝对路径", ErrUnsafe, raw)
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w：%q 里有“..”", ErrUnsafe, raw)
		}
	}
	p := path.Clean("/" + raw)
	return strings.TrimPrefix(p, "/"), nil
}

// ExtractTree 把检查过的 tar 解到 dst（必须是新建的空目录）下，保留属主、权限、修改时间、软链接、硬链接、
// 特殊文件、扩展属性和空洞（见 FileHeader）。不是 root 时没法改属主，按当前用户保存。dst 所在的文件系统
// 不支持的扩展属性跳过，返回跳过了哪些。
func ExtractTree(r io.Reader, dst string) (host.LostXattrs, error) {
	lost, _, err := ExtractTreeWithStats(r, dst)
	return lost, err
}

// ExtractTreeWithStats 解压 tar 到 dst，并在同一遍流式读取中统计条目数、普通文件数、文件总字节数与流 SHA-256。
func ExtractTreeWithStats(r io.Reader, dst string) (host.LostXattrs, ArchiveStats, error) {
	root := os.Geteuid() == 0
	lost := host.LostXattrs{}
	type dirMeta struct {
		path  string
		h     *tar.Header
		mtime time.Time
	}
	var dirs []dirMeta
	sum := sha256.New()
	trSrc := io.TeeReader(bufio.NewReaderSize(r, 256<<10), sum)
	tr := tar.NewReader(trSrc)
	var stats ArchiveStats
	var lastParent string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			_, _ = io.Copy(io.Discard, trSrc)
			break
		}
		if err != nil {
			return nil, ArchiveStats{}, wrapCorrupt(err)
		}
		name, err := memberPath(h.Name)
		if err != nil {
			return nil, ArchiveStats{}, err
		}
		stats.Entries++
		p := filepath.Join(dst, filepath.FromSlash(name))
		if name != "" {
			if parent := filepath.Dir(p); parent != lastParent {
				if err := os.MkdirAll(parent, 0o755); err != nil {
					return nil, ArchiveStats{}, err
				}
				lastParent = parent
			}
		}
		mode := os.FileMode(h.Mode & 0o777)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o700); err != nil {
				return nil, ArchiveStats{}, err
			}
			lastParent = p
			dirs = append(dirs, dirMeta{p, h, h.ModTime})
			continue
		case tar.TypeReg:
			stats.Files++
			stats.FileBytes += h.Size
			if err := writeFile(p, h, tr); err != nil {
				return nil, ArchiveStats{}, err
			}
		case tar.TypeSymlink:
			if err := os.Symlink(h.Linkname, p); err != nil {
				return nil, ArchiveStats{}, err
			}
		case tar.TypeLink:
			target, _ := memberPath(h.Linkname)
			if err := os.Link(filepath.Join(dst, filepath.FromSlash(target)), p); err != nil {
				return nil, ArchiveStats{}, err
			}
			continue
		case tar.TypeFifo:
			if err := unix.Mkfifo(p, uint32(mode)); err != nil {
				return nil, ArchiveStats{}, err
			}
		case tar.TypeChar, tar.TypeBlock:
			if !root {
				continue // 只有 root 能创建设备文件
			}
			typ := uint32(unix.S_IFCHR)
			if h.Typeflag == tar.TypeBlock {
				typ = unix.S_IFBLK
			}
			if err := unix.Mknod(p, typ|uint32(mode), int(unix.Mkdev(uint32(h.Devmajor), uint32(h.Devminor)))); err != nil {
				return nil, ArchiveStats{}, err
			}
		default:
			return nil, ArchiveStats{}, fmt.Errorf("%w：不支持的成员类型（%s）", ErrUnsafe, h.Name)
		}
		if err := lost.Note(applyMeta(p, h, root)); err != nil {
			return nil, ArchiveStats{}, err
		}
	}
	// 目录最后处理：往目录里放文件会改变它的修改时间，权限也可能不允许再写入。
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := lost.Note(applyMeta(dirs[i].path, dirs[i].h, root)); err != nil {
			return nil, ArchiveStats{}, err
		}
	}
	stats.Digest = hex.EncodeToString(sum.Sum(nil))
	return lost, stats, nil
}

// writeFile 写出普通文件 p 的内容：有空洞的（见 FileHeader）全零的块不写。
func writeFile(p string, h *tar.Header, r io.Reader) error {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if h.PAXRecords[paxSparse] != "" {
		err = host.WriteSparse(f, r)
	} else {
		_, err = io.Copy(f, r)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return wrapCorrupt(err)
	}
	return nil
}

// applyMeta 把 h 记的属主、权限、扩展属性和修改时间设到 p 上。改属主会清掉 setuid 位和文件能力，所以权限、
// 扩展属性放在属主之后；修改时间最后设，设不上不算失败。扩展属性设不上时返回 *host.XattrsUnsupported，
// 别的都已经设好。
func applyMeta(p string, h *tar.Header, root bool) error {
	if root {
		if err := os.Lchown(p, h.Uid, h.Gid); err != nil {
			return err
		}
	}
	if h.Typeflag != tar.TypeSymlink {
		// 改属主会清掉 setuid 位，所以权限放在属主之后设置。
		mode := os.FileMode(h.Mode & 0o777)
		if h.Mode&0o4000 != 0 {
			mode |= os.ModeSetuid
		}
		if h.Mode&0o2000 != 0 {
			mode |= os.ModeSetgid
		}
		if h.Mode&0o1000 != 0 {
			mode |= os.ModeSticky
		}
		if err := os.Chmod(p, mode); err != nil {
			return err
		}
	}
	err := host.SetXattrs(p, xattrsOf(h))
	host.SetModTime(p, h.ModTime)
	return err
}

// xattrsOf 是 h 里记的扩展属性（见 FileHeader）。
func xattrsOf(h *tar.Header) map[string][]byte {
	attrs := map[string][]byte{}
	for k, v := range h.PAXRecords {
		if name, ok := strings.CutPrefix(k, paxXattr); ok {
			attrs[name] = []byte(v)
		}
	}
	return attrs
}
