// Package host 读取本机信息：系统、磁盘空间、挂载点、路径的真实位置、正在监听的端口。
// 只读系统文件和系统调用，不依赖 ss、df 等外部命令。
package host

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// OSName 返回发行版名称，例如“Debian GNU/Linux 12 (bookworm)”。
func OSName() string {
	b, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return runtime.GOOS
	}
	name := ""
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.Trim(v, `"'`)
		switch k {
		case "PRETTY_NAME":
			return v
		case "NAME":
			name = v
		}
	}
	if name == "" {
		return runtime.GOOS
	}
	return name
}

// Kernel 返回内核版本和 CPU 架构，例如“Linux 6.1.0-18-amd64 x86_64”。
func Kernel() string {
	var u unix.Utsname
	if err := unix.Uname(&u); err != nil {
		return runtime.GOOS + " " + runtime.GOARCH
	}
	return fmt.Sprintf("%s %s %s", unix.ByteSliceToString(u.Sysname[:]),
		unix.ByteSliceToString(u.Release[:]), unix.ByteSliceToString(u.Machine[:]))
}

// Disk 是一个目录所在磁盘的空间。
type Disk struct {
	Path  string // 实际统计的目录（目录不存在时向上找到的第一个存在的父目录）
	Total uint64
	Free  uint64 // 普通用户可用的空间
	Dev   uint64 // 设备号，用来判断两个目录是否在同一块磁盘上
}

// DiskOf 返回目录所在磁盘的空间。目录还不存在时（例如即将创建的工作目录），
// 统计它最近的已存在的父目录。文件系统不报告容量时（总容量是 0：ramfs、没实现容量查询的 FUSE）
// 返回错误：还剩多少不知道，不能当成一点不剩。检查空间的地方读不到就不检查。
func DiskOf(path string) (Disk, error) {
	p, err := filepath.Abs(path)
	if err != nil {
		return Disk{}, err
	}
	for {
		if _, err := os.Stat(p); err == nil {
			break
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	var st unix.Statfs_t
	if err := unix.Statfs(p, &st); err != nil {
		return Disk{}, err
	}
	if st.Blocks == 0 {
		return Disk{}, fmt.Errorf("%s 所在的文件系统不报告容量", p)
	}
	var fi unix.Stat_t
	if err := unix.Stat(p, &fi); err != nil {
		return Disk{}, err
	}
	bs := uint64(st.Bsize)
	return Disk{Path: p, Total: uint64(st.Blocks) * bs, Free: uint64(st.Bavail) * bs, Dev: uint64(fi.Dev)}, nil
}

// WorkdirChoice 是默认磁盘空间不足时自动选出的本地大盘临时工作目录（<挂载点或父目录>/.dockhop-work）。
type WorkdirChoice struct {
	Dir  string
	Disk Disk
}

// PickWorkdir 在默认磁盘（excludeDev）空间不够时，静默寻找一块空间满足 needFor(disk) 的本地可写大盘，
// 返回其下的 .dockhop-work 目录。优先考虑 Docker 数据目录同盘的父目录（不放在 dockerRoot 内部），
// 其次在 /proc/self/mountinfo 的本地可写磁盘中选剩余空间最大的一块；reject 返回 true 的候选会跳过。
func PickWorkdir(dockerRoot string, excludeDev uint64, needFor func(Disk) uint64, reject func(dir string) bool) (WorkdirChoice, bool) {
	return pickWorkdir(dockerRoot, excludeDev, LocalDiskMounts(), DiskOf, CheckWritable, needFor, reject)
}

type workdirProbe struct {
	dockerRoot    string
	excludeDev    uint64
	diskOf        func(string) (Disk, error)
	checkWritable func(string) error
	needFor       func(Disk) uint64
	reject        func(string) bool
}

func (p workdirProbe) tryBase(base string) (WorkdirChoice, bool) {
	if !isSafeWorkMount(base) || withinPath(base, p.dockerRoot) {
		return WorkdirChoice{}, false
	}
	d, err := p.diskOf(base)
	if err != nil || (p.excludeDev != 0 && d.Dev == p.excludeDev) || d.Free < p.needFor(d) {
		return WorkdirChoice{}, false
	}
	if p.checkWritable(base) != nil {
		return WorkdirChoice{}, false
	}
	dir := filepath.Join(base, ".dockhop-work")
	if st, err := os.Lstat(dir); err == nil && (st.Mode()&os.ModeSymlink != 0 || !st.IsDir()) {
		return WorkdirChoice{}, false
	}
	if p.reject != nil && p.reject(dir) {
		return WorkdirChoice{}, false
	}
	return WorkdirChoice{Dir: dir, Disk: d}, true
}

func (p workdirProbe) dockerParent() string {
	if p.dockerRoot == "" {
		return ""
	}
	parent := filepath.Dir(p.dockerRoot)
	rd, err := p.diskOf(p.dockerRoot)
	if err != nil {
		return ""
	}
	pd, err := p.diskOf(parent)
	if err != nil || pd.Dev != rd.Dev {
		return ""
	}
	return parent
}

func pickWorkdir(
	dockerRoot string,
	excludeDev uint64,
	mounts []string,
	diskOf func(string) (Disk, error),
	checkWritable func(string) error,
	needFor func(Disk) uint64,
	reject func(string) bool,
) (WorkdirChoice, bool) {
	cleanRoot := ""
	if dockerRoot != "" {
		cleanRoot = filepath.Clean(dockerRoot)
	}
	probe := workdirProbe{cleanRoot, excludeDev, diskOf, checkWritable, needFor, reject}
	if parent := probe.dockerParent(); parent != "" {
		if ch, ok := probe.tryBase(parent); ok {
			return ch, true
		}
	}
	sorted := append([]string(nil), mounts...)
	sort.Slice(sorted, func(i, j int) bool {
		if len(sorted[i]) != len(sorted[j]) {
			return len(sorted[i]) < len(sorted[j])
		}
		return sorted[i] < sorted[j]
	})
	var best WorkdirChoice
	found := false
	seenDev := map[uint64]bool{}
	if excludeDev != 0 {
		seenDev[excludeDev] = true
	}
	for _, mp := range sorted {
		ch, ok := probe.tryBase(mp)
		if !ok || seenDev[ch.Disk.Dev] {
			continue
		}
		seenDev[ch.Disk.Dev] = true
		if !found || ch.Disk.Free > best.Disk.Free {
			best, found = ch, true
		}
	}
	return best, found
}

// LocalDiskMounts 返回 /proc/self/mountinfo 中所有本地可写磁盘挂载点（排除根分区、系统目录、
// 虚拟文件系统、内存盘与网络文件系统）。
func LocalDiskMounts() []string {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil
	}
	defer f.Close()
	return localDiskMounts(f)
}

func localDiskMounts(r io.Reader) []string {
	var out []string
	seen := map[string]bool{}
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadString('\n')
		if mp, ok := parseLocalDiskMount(line); ok && !seen[mp] {
			seen[mp] = true
			out = append(out, mp)
		}
		if err != nil {
			return out
		}
	}
}

func parseLocalDiskMount(line string) (string, bool) {
	f := strings.Fields(line)
	sep := slices.Index(f, "-")
	if sep < 6 || sep+3 >= len(f) {
		return "", false
	}
	if !hasMountOpt(f[5], "rw") || !hasMountOpt(f[sep+3], "rw") || !isLocalDiskFS(f[sep+1]) {
		return "", false
	}
	mp := filepath.Clean(unescapeOctal(f[4]))
	if !isSafeWorkMount(mp) {
		return "", false
	}
	return mp, true
}

func hasMountOpt(opts, want string) bool {
	return slices.Contains(strings.Split(opts, ","), want)
}

func isLocalDiskFS(fsType string) bool {
	switch fsType {
	case "ext4", "ext3", "ext2", "xfs", "btrfs", "zfs", "f2fs", "jfs", "reiserfs", "bcachefs":
		return true
	default:
		return false
	}
}

func isSafeWorkMount(mp string) bool {
	if mp == "" || mp == "/" || !filepath.IsAbs(mp) {
		return false
	}
	for _, bad := range []string{
		"/boot", "/proc", "/sys", "/dev", "/run", "/etc", "/usr",
		"/bin", "/sbin", "/lib", "/lib64", "/tmp", "/snap",
		"/overlay", "/rom", "/var/lib/docker", "/var/lib/containerd",
	} {
		if withinPath(mp, bad) {
			return false
		}
	}
	return true
}

func withinPath(p, base string) bool {
	return base != "" && (p == base || strings.HasPrefix(p, base+"/"))
}

// CheckWritable 检查当前进程能否写入 path（path 还不存在时检查它最近的已存在父目录）。
// root 用户直接返回 nil。
func CheckWritable(path string) error {
	if os.Geteuid() == 0 {
		return nil
	}
	p, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	for {
		if _, err := os.Lstat(p); err == nil {
			break
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	if err := unix.Access(p, unix.W_OK); err != nil {
		return fmt.Errorf("没有权限写入 %s：%w", p, err)
	}
	return nil
}

// IsMountPoint 表示 path 本身是不是挂载点（单独挂载的磁盘、绑定挂载的目录等）。挂载点不能改名、
// 不能删除，只能改它里面的内容。path 的上级目录里有软链接时按真实路径找；path 本身是软链接时
// 不算（改名改的是软链接）。读不到挂载信息时返回错误，不猜：猜错了会选错替换的办法。
func IsMountPoint(path string) (bool, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return false, fmt.Errorf("读不到挂载信息：%w", err)
	}
	defer f.Close()
	return mountedAt(f, filepath.Join(RealPath(filepath.Dir(path)), filepath.Base(path)))
}

// MountsUnder 返回挂在 path 里面（不含 path 本身）的挂载点。path 里有软链接时按真实路径找。
// 读不到挂载信息时返回错误。
func MountsUnder(path string) ([]string, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, fmt.Errorf("读不到挂载信息：%w", err)
	}
	defer f.Close()
	return mountsUnder(f, RealPath(path))
}

// IsUserHome 表示 path 是否是 /etc/passwd 里某个用户的家目录（如 /root、/home/ubuntu）。
// 排除 "/" 和 "/nonexistent" 这类系统账号的占位目录。
func IsUserHome(path string) bool {
	f, err := os.Open("/etc/passwd")
	if err != nil {
		return false
	}
	defer f.Close()
	return isUserHome(f, RealPath(path))
}

func isUserHome(r io.Reader, path string) bool {
	target := filepath.Clean(path)
	if target == "" || target == "/" || target == "/nonexistent" {
		return false
	}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		fields := strings.Split(sc.Text(), ":")
		if len(fields) < 6 {
			continue
		}
		home := filepath.Clean(fields[5])
		if home != "" && home != "/" && home != "/nonexistent" && home == target {
			return true
		}
	}
	return false
}

// RealPath 是 p 在本机的真实位置：解析掉路径里的软链接（自己或者上级目录），不存在的部分原样
// 接在后面。判断两个路径是不是同一处、是不是互相包含都按它：经过软链接指过来的也是同一处。
// 要求路径必须存在、读不到要报错的地方直接用 filepath.EvalSymlinks。
func RealPath(p string) string {
	if p == "" {
		return ""
	}
	p = filepath.Clean(p)
	rest := ""
	for cur := p; ; {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

func mountedAt(r io.Reader, path string) (bool, error) {
	found := false
	err := eachMount(r, func(mp string) bool {
		found = mp == path
		return found
	})
	return found, err
}

func mountsUnder(r io.Reader, path string) ([]string, error) {
	var out []string
	err := eachMount(r, func(mp string) bool {
		if strings.HasPrefix(mp, path+"/") {
			out = append(out, mp)
		}
		return false
	})
	return out, err
}

// eachMount 把 /proc/self/mountinfo 里的每个挂载点交给 fn，fn 返回 true 时停下：第 5 列是挂载点，
// 空格、制表符、换行和反斜杠写成 \040 这样的三位八进制。一行可能很长（overlay 的 lowerdir 列着
// 每一层），不限长度。读到一半出错时返回错误。
func eachMount(r io.Reader, fn func(mountPoint string) bool) error {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadString('\n')
		if f := strings.Fields(line); len(f) > 4 && fn(unescapeOctal(f[4])) {
			return nil
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("读挂载信息失败：%w", err)
		}
	}
}

func unescapeOctal(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// Listener 是一个正在监听的端口。
type Listener struct {
	Proto string // tcp 或 udp
	Addr  string // 监听地址，0.0.0.0 和 :: 表示所有地址
	Port  int
}

// ErrUnsupported 表示当前系统不支持读取这项信息（只有 Linux 支持）。
var ErrUnsupported = errors.New("当前系统不支持")

// Listeners 从 /proc/net 读取正在监听的 TCP 端口和已绑定的 UDP 端口。
func Listeners() ([]Listener, error) {
	if runtime.GOOS != "linux" {
		return nil, ErrUnsupported
	}
	var out []Listener
	files := []struct {
		path, proto, state string
	}{
		{"/proc/net/tcp", "tcp", "0A"}, {"/proc/net/tcp6", "tcp", "0A"},
		{"/proc/net/udp", "udp", "07"}, {"/proc/net/udp6", "udp", "07"},
	}
	read := 0
	for _, f := range files {
		ls, err := parseProcNet(f.path, f.proto, f.state)
		if err != nil {
			continue
		}
		read++
		out = append(out, ls...)
	}
	if read == 0 {
		return nil, ErrUnsupported
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		return out[i].Proto < out[j].Proto
	})
	return out, nil
}

func parseProcNet(path, proto, wantState string) ([]Listener, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Listener
	sc := bufio.NewScanner(f)
	sc.Scan() // 表头
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 4 || fields[3] != wantState {
			continue
		}
		addr, port, err := parseHexAddr(fields[1])
		if err != nil {
			continue
		}
		out = append(out, Listener{Proto: proto, Addr: addr, Port: port})
	}
	return out, sc.Err()
}

// parseHexAddr 解析 /proc/net 里“0100007F:1F90”这样的地址：IP 按 32 位小端分组存放。
func parseHexAddr(s string) (string, int, error) {
	h, p, ok := strings.Cut(s, ":")
	if !ok {
		return "", 0, errors.New("格式不对")
	}
	port, err := strconv.ParseUint(p, 16, 16)
	if err != nil {
		return "", 0, err
	}
	raw, err := hex.DecodeString(h)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return "", 0, errors.New("地址格式不对")
	}
	ip := make(net.IP, len(raw))
	for i := 0; i < len(raw); i += 4 {
		ip[i], ip[i+1], ip[i+2], ip[i+3] = raw[i+3], raw[i+2], raw[i+1], raw[i]
	}
	return ip.String(), int(port), nil
}
