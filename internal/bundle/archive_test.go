package bundle

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lx969788249/dockhop/internal/host/hosttest"
)

type member struct {
	name, link, body string
	typ              byte
	mode             int64
}

func archive(t *testing.T, ms ...member) *bytes.Reader {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, m := range ms {
		h := &tar.Header{Name: m.name, Typeflag: m.typ, Linkname: m.link, Mode: m.mode, Size: int64(len(m.body)), ModTime: time.Unix(1700000000, 0)}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if m.typ != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if m.typ == tar.TypeReg {
			tw.Write([]byte(m.body))
		}
	}
	tw.Close()
	return bytes.NewReader(buf.Bytes())
}

func TestScanArchive(t *testing.T) {
	ok := []member{
		{name: "srv/data/", typ: tar.TypeDir, mode: 0o755},
		{name: "srv/data/a.txt", typ: tar.TypeReg, body: "a"},
		{name: "srv/data/outside", typ: tar.TypeSymlink, link: "/etc/passwd"}, // 指向外面的软链接原样保留
		{name: "srv/data/loop", typ: tar.TypeSymlink, link: "loop"},
		{name: "srv/data/hard", typ: tar.TypeLink, link: "srv/data/a.txt"},
		{name: "srv/data/fifo", typ: tar.TypeFifo, mode: 0o600},
		{name: "srv/data/hard-fifo", typ: tar.TypeLink, link: "srv/data/fifo"},
		{name: "srv/data/hard-sym", typ: tar.TypeLink, link: "srv/data/outside"},
	}
	if err := ScanArchive(archive(t, ok...), "srv/data"); err != nil {
		t.Fatalf("正常的归档被拒绝：%v", err)
	}
	bad := map[string][]member{
		"通过软链接写到外面": {
			{name: "srv/data/", typ: tar.TypeDir},
			{name: "srv/data/etc", typ: tar.TypeSymlink, link: "/etc"},
			{name: "srv/data/etc/passwd", typ: tar.TypeReg, body: "x"},
		},
		"不在目录下面":  {{name: "srv/data/", typ: tar.TypeDir}, {name: "srv/other/x", typ: tar.TypeReg}},
		"路径里有 ..": {{name: "srv/data/", typ: tar.TypeDir}, {name: "srv/data/../../etc/x", typ: tar.TypeReg}},
		"绝对路径":    {{name: "/etc/x", typ: tar.TypeReg}},
		"硬链接指向外面": {{name: "srv/data/", typ: tar.TypeDir}, {name: "srv/data/h", typ: tar.TypeLink, link: "etc/shadow"}},
		"重复的文件": {
			{name: "srv/data/", typ: tar.TypeDir},
			{name: "srv/data/a", typ: tar.TypeReg}, {name: "srv/data/a", typ: tar.TypeSymlink, link: "/x"},
		},
		"缺少根目录": {{name: "srv/data/a", typ: tar.TypeReg}},
	}
	for what, ms := range bad {
		if err := ScanArchive(archive(t, ms...), "srv/data"); !errors.Is(err, ErrUnsafe) {
			t.Errorf("%s：应拒绝，实际 %v", what, err)
		}
	}
	// 没有限制目录时（Compose 项目目录），相对路径都可以。
	if err := ScanArchive(archive(t, member{name: "compose.yml", typ: tar.TypeReg}, member{name: "web/index.html", typ: tar.TypeReg})); err != nil {
		t.Errorf("项目目录：%v", err)
	}
	// 多个根（项目目录外的文件）。
	if err := ScanArchive(archive(t, member{name: "etc/app.env", typ: tar.TypeReg}, member{name: "opt/ctx/", typ: tar.TypeDir}, member{name: "opt/ctx/Dockerfile", typ: tar.TypeReg}),
		"/etc/app.env", "/opt/ctx"); err != nil {
		t.Errorf("多个根：%v", err)
	}
}

func TestExtractTree(t *testing.T) {
	dst := t.TempDir()
	_, err := ExtractTree(archive(t,
		member{name: "data/", typ: tar.TypeDir, mode: 0o750},
		member{name: "data/a.txt", typ: tar.TypeReg, body: "hello", mode: 0o640},
		member{name: "data/link", typ: tar.TypeSymlink, link: "/nonexistent/target"},
		member{name: "data/hard", typ: tar.TypeLink, link: "data/a.txt"},
		member{name: "data/fifo", typ: tar.TypeFifo, mode: 0o600},
	), dst)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dst, "data", "a.txt"))
	st, _ := os.Stat(filepath.Join(dst, "data", "a.txt"))
	if string(b) != "hello" || st.Mode().Perm() != 0o640 || !st.ModTime().Equal(time.Unix(1700000000, 0)) {
		t.Errorf("文件内容、权限或修改时间不对：%q %v %v", b, st.Mode(), st.ModTime())
	}
	if l, _ := os.Readlink(filepath.Join(dst, "data", "link")); l != "/nonexistent/target" {
		t.Errorf("悬空的软链接应原样保留：%q", l)
	}
	if hs, _ := os.Stat(filepath.Join(dst, "data", "hard")); !os.SameFile(hs, st) {
		t.Error("硬链接应指向同一个文件")
	}
	if fs, err := os.Lstat(filepath.Join(dst, "data", "fifo")); err != nil || fs.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("FIFO 应保留：%v", err)
	}
	if ds, _ := os.Stat(filepath.Join(dst, "data")); ds.Mode().Perm() != 0o750 {
		t.Errorf("目录权限：%v", ds.Mode())
	}
}

// 解开时按 PAX 记录设扩展属性（tar 的惯例 SCHILY.xattr.名字），只设要迁移的那几种（见 host.Xattrs）；记着
// DOCKHOP.sparse 的文件全零的块不写，留成空洞，没记的照原样写（可能是特意预先占好的空间）。这两种记录的
// 名字是迁移包格式的一部分，改了以后旧版本打的包就解不对了。
func TestExtractTreeXattrsAndHoles(t *testing.T) {
	zeros := make([]byte, 1<<20)
	disk := make([]byte, 4<<20)
	copy(disk[2<<20:], "data")
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, m := range []struct {
		name    string
		body    []byte
		records map[string]string
	}{
		{"note.txt", []byte("note"), map[string]string{"SCHILY.xattr.user.keep": "1", "SCHILY.xattr.trusted.drop": "x"}},
		{"disk.img", disk, map[string]string{"DOCKHOP.sparse": "1"}},
		{"zeros.bin", zeros, nil},
	} {
		h := &tar.Header{Name: m.name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(m.body)), Format: tar.FormatPAX, PAXRecords: m.records}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		tw.Write(m.body)
	}
	tw.Close()
	dst := t.TempDir()
	lost, err := ExtractTree(&buf, dst)
	if err != nil {
		t.Fatal(err)
	}
	note, v := filepath.Join(dst, "note.txt"), make([]byte, 16)
	if lost["user.keep"] > 0 {
		t.Logf("文件系统不支持扩展属性，不核对：%s", lost)
	} else if n, err := unix.Lgetxattr(note, "user.keep", v); err != nil || string(v[:n]) != "1" {
		t.Errorf("扩展属性 user.keep 没有设上：%v", err)
	}
	if _, err := unix.Lgetxattr(note, "trusted.drop", v); err == nil {
		t.Error("不迁移的扩展属性 trusted.drop 不该设")
	}
	holes := hosttest.Make(t, t.TempDir()).Holes()
	for name, body := range map[string][]byte{"disk.img": disk, "zeros.bin": zeros} {
		p := filepath.Join(dst, name)
		got, err := os.ReadFile(p)
		st, _ := os.Stat(p)
		used := st.Sys().(*syscall.Stat_t).Blocks * 512
		switch {
		case err != nil || !bytes.Equal(got, body):
			t.Errorf("%s 的内容不对：%v", name, err)
		case name == "disk.img" && holes && used > 64<<10:
			t.Errorf("记着有空洞的文件，全零的块应留成空洞：占了 %d 字节", used)
		case name == "zeros.bin" && used < int64(len(body)):
			t.Errorf("没记有空洞的文件照原样写：占了 %d 字节", used)
		}
	}
}

// 解开迁移包时修改时间设不上也不算失败，和迁入时复制文件一样（见 host.SetModTime）。这里让设修改时间
// 这一步失败：不改属主，软链接不改权限，系统的软链接上没有要迁移的扩展属性，只剩修改时间改不了。
func TestApplyMetaModTimeBestEffort(t *testing.T) {
	link := hosttest.SystemLink(t)
	if err := applyMeta(link, &tar.Header{Typeflag: tar.TypeSymlink, ModTime: time.Now()}, false); err != nil {
		t.Fatalf("修改时间设不上不应算失败：%v", err)
	}
}

// 归档刚好在两个完整成员之间被截断（连 tar 结尾全零块都丢了），即使上游返回干净的 io.EOF，
// ScanArchive 也必须拒绝，避免静默丢掉后面的文件。
func TestScanArchiveRejectsTruncatedAtEntryBoundary(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, m := range []member{
		{name: "dockhop-data/", typ: tar.TypeDir, mode: 0o755},
		{name: "dockhop-data/a.txt", typ: tar.TypeReg, body: "first", mode: 0o644},
		{name: "dockhop-data/b.txt", typ: tar.TypeReg, body: "second", mode: 0o644},
	} {
		h := &tar.Header{Name: m.name, Typeflag: m.typ, Mode: m.mode, Size: int64(len(m.body)), ModTime: time.Unix(1700000000, 0)}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if m.typ == tar.TypeReg {
			tw.Write([]byte(m.body))
		}
	}
	tw.Close()
	// 完整 tar：dir header (512) + a header (512) + a data (512) = 1536 字节刚好截断在 b 之前。
	raw := buf.Bytes()
	if err := ScanArchive(bytes.NewReader(raw), "dockhop-data"); err != nil {
		t.Fatalf("完整归档应通过：%v", err)
	}
	if err := ScanArchive(bytes.NewReader(raw[:1536]), "dockhop-data"); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("成员边界截断的归档必须被拒绝：%v", err)
	}
}

func TestScanChangesWithDirsAllowsExactDirOnly(t *testing.T) {
	makeTar := func(entries []tar.Header) []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for _, h := range entries {
			hh := h
			if err := tw.WriteHeader(&hh); err != nil {
				t.Fatal(err)
			}
			if hh.Typeflag == tar.TypeReg && hh.Size > 0 {
				_, _ = tw.Write(bytes.Repeat([]byte("x"), int(hh.Size)))
			}
		}
		tw.Close()
		return buf.Bytes()
	}
	// 允许 exactDirs 中精确匹配的目录头（如 etc/nginx/conf.d/），配合声明的子文件
	good := makeTar([]tar.Header{
		{Name: "etc/nginx/conf.d/default.conf", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2},
		{Name: "etc/nginx/conf.d/", Typeflag: tar.TypeDir, Mode: 0o755},
	})
	if err := ScanChangesWithDirs(bytes.NewReader(good), []string{"/etc/nginx/conf.d/default.conf"}, []string{"/etc/nginx/conf.d"}); err != nil {
		t.Fatalf("精确目录头与声明子文件应通过校验：%v", err)
	}
	// 不允许借 exactDirs 偷偷夹带未声明的兄弟文件
	sneaky := makeTar([]tar.Header{
		{Name: "etc/nginx/conf.d/default.conf", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2},
		{Name: "etc/nginx/conf.d/evil.conf", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2},
		{Name: "etc/nginx/conf.d/", Typeflag: tar.TypeDir, Mode: 0o755},
	})
	if err := ScanChangesWithDirs(bytes.NewReader(sneaky), []string{"/etc/nginx/conf.d/default.conf"}, []string{"/etc/nginx/conf.d"}); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("exactDirs 绝不能放行未声明的兄弟文件：%v", err)
	}
}

// ScanArchiveWithStats 与 ExtractTreeWithStats 必须对同一份 tar 流（含末尾额外零块填充）产出完全一致的
// 条目数、文件数、文件字节数与流 SHA-256，供源端/目标端零额外磁盘重读地核对数据完整性。
func TestScanAndExtractArchiveWithStats(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range []tar.Header{
		{Name: "dockhop-data/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "dockhop-data/a.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 5},
		{Name: "dockhop-data/sub/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "dockhop-data/sub/b.bin", Typeflag: tar.TypeReg, Mode: 0o644, Size: 7},
		{Name: "dockhop-data/link", Typeflag: tar.TypeSymlink, Linkname: "a.txt", Mode: 0o777},
	} {
		hh := h
		if err := tw.WriteHeader(&hh); err != nil {
			t.Fatal(err)
		}
		if hh.Typeflag == tar.TypeReg {
			if _, err := tw.Write(bytes.Repeat([]byte("z"), int(hh.Size))); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	// 附加 2048 字节全零块模拟 Docker 归档流按 blocking factor 对齐的尾填充。
	padded := append(append([]byte(nil), buf.Bytes()...), make([]byte, 2048)...)

	scanStats, err := ScanArchiveWithStats(bytes.NewReader(padded), "dockhop-data")
	if err != nil {
		t.Fatalf("ScanArchiveWithStats 失败：%v", err)
	}
	_, extractStats, err := ExtractTreeWithStats(bytes.NewReader(padded), t.TempDir())
	if err != nil {
		t.Fatalf("ExtractTreeWithStats 失败：%v", err)
	}
	if scanStats.Entries != 5 || scanStats.Files != 2 || scanStats.FileBytes != 12 || scanStats.Digest == "" {
		t.Fatalf("归档统计不对：%+v", scanStats)
	}
	if !scanStats.Equal(extractStats) || scanStats.Digest != extractStats.Digest {
		t.Fatalf("扫描与解压清点摘要必须完全一致：scan=%+v extract=%+v", scanStats, extractStats)
	}
	badDigest := scanStats
	badDigest.Digest = strings.Repeat("0", 64)
	if scanStats.Equal(badDigest) {
		t.Fatal("Digest 不一致时 Equal 必须返回 false")
	}
	badFiles := scanStats
	badFiles.Files--
	if scanStats.Equal(badFiles) {
		t.Fatal("文件数不一致时 Equal 必须返回 false")
	}
}
