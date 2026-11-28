package bundle

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/lx969788249/dockhop/internal/crypto"
)

func TestWriteExtractRoundTrip(t *testing.T) {
	link, _ := crypto.NewLink("1.2.3.4", 8080)
	big := make([]byte, PartSize*2+12345) // 跨三段
	rand.Read(big)
	var sealed bytes.Buffer
	w, err := NewWriter(&sealed, link)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.AddJSON("containers/web.json", []byte(`{"raw":true}`)); err != nil {
		t.Fatal(err)
	}
	parts, n, err := w.AddStream("volumes/data", bytes.NewReader(big))
	if err != nil || parts != 3 || n != int64(len(big)) {
		t.Fatalf("AddStream = %d 段 %d 字节 %v", parts, n, err)
	}
	if parts, _, _ := w.AddStream("volumes/empty", bytes.NewReader(nil)); parts != 0 {
		t.Fatalf("空的数据流应写 0 段，实际 %d", parts)
	}
	m := Manifest{Format: Format, Version: Version, Volumes: []Volume{{Name: "data", Parts: 3, Bytes: n}}}
	if err := w.AddJSON("manifest.json", m); err != nil {
		t.Fatal(err)
	}
	if err := w.AddBytes("manifest.json", nil); err == nil {
		t.Fatal("重复的文件名应报错")
	}
	if err := w.AddBytes("../evil", nil); err == nil {
		t.Fatal("不合规的文件名应报错")
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if sealed.Len() >= len(big) {
		t.Logf("随机数据压不小（%d → %d），正常", len(big), sealed.Len())
	}

	dst := t.TempDir()
	var counted countWriter
	parsed, _ := crypto.ParseLink(link.String())
	if err := Extract(bytes.NewReader(sealed.Bytes()), parsed, dst, &counted); err != nil {
		t.Fatal(err)
	}
	if int(counted) != sealed.Len() {
		t.Errorf("进度应统计全部密文：%d / %d", counted, sealed.Len())
	}
	got, err := ReadManifest(dst)
	if err != nil || got.Volumes[0].Parts != 3 {
		t.Fatalf("ReadManifest：%+v %v", got, err)
	}
	rc := OpenStream(dst, "volumes/data", got.Volumes[0].Parts)
	back, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || !bytes.Equal(back, big) {
		t.Fatalf("分段拼回的数据不一致：%v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "containers", "web.json")); string(b) != `{"raw":true}` {
		t.Fatalf("原始 JSON 应原样保存：%s", b)
	}
	if _, err := io.ReadAll(OpenStream(dst, "volumes/data", 4)); err == nil || !strings.Contains(err.Error(), "缺少") {
		t.Fatalf("缺段时应报错：%v", err)
	}

	tampered := append([]byte(nil), sealed.Bytes()...)
	tampered[len(tampered)/2] ^= 0xff
	if err := Extract(bytes.NewReader(tampered), link, t.TempDir(), nil); !errors.Is(err, crypto.ErrCorrupted) {
		t.Fatalf("被改动的迁移包应报 ErrCorrupted：%v", err)
	}
	other, _ := crypto.NewLink("1.2.3.4", 8080)
	if err := Extract(bytes.NewReader(sealed.Bytes()), other, t.TempDir(), nil); !errors.Is(err, crypto.ErrWrongKey) {
		t.Fatalf("密钥不对应报 ErrWrongKey：%v", err)
	}
}

type countWriter int64

func (c *countWriter) Write(p []byte) (int, error) { *c += countWriter(len(p)); return len(p), nil }

// 即使有人伪造了能解开的迁移包（拿到了密钥），解开时也不会写到目标目录以外。
func TestExtractRejectsUnsafeEntries(t *testing.T) {
	link, _ := crypto.NewLink("1.2.3.4", 8080)
	for _, h := range []*tar.Header{
		{Name: "../escape", Typeflag: tar.TypeReg, Size: 1, Mode: 0o600},
		{Name: "/etc/passwd", Typeflag: tar.TypeReg, Size: 1, Mode: 0o600},
		{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc", Mode: 0o777},
		{Name: "dir", Typeflag: tar.TypeDir, Mode: 0o755},
	} {
		var sealed bytes.Buffer
		enc, _ := link.Encrypt(&sealed)
		zw, _ := zstd.NewWriter(enc)
		tw := tar.NewWriter(zw)
		tw.WriteHeader(h)
		if h.Size > 0 {
			tw.Write([]byte("x"))
		}
		tw.Close()
		zw.Close()
		enc.Close()
		dst := t.TempDir()
		if err := Extract(&sealed, link, dst, nil); !errors.Is(err, ErrUnsafe) {
			t.Errorf("%q 应被拒绝：%v", h.Name, err)
		}
	}
}

func TestReadManifestVersion(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"format":"dockhop-bundle","version":99}`), 0o600)
	if _, err := ReadManifest(dir); err == nil || !strings.Contains(err.Error(), "更新版本的 DockHop") {
		t.Fatalf("新格式应提示更新：%v", err)
	}
	os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"format":"other"}`), 0o600)
	if _, err := ReadManifest(dir); err == nil {
		t.Fatal("不是 DockHop 的迁移包应报错")
	}
}

func TestPlanRoundTrip(t *testing.T) {
	link, _ := crypto.NewLink("1.2.3.4", 8080)
	p := &Plan{Version: PlanVersion, Containers: []PlanContainer{{Name: "web", Ports: []PlanPort{{HostPort: "8080", ContainerPort: "80", Proto: "tcp"}}}}}
	var buf bytes.Buffer
	if err := EncryptPlan(&buf, link, p); err != nil {
		t.Fatal(err)
	}
	got, err := DecryptPlan(&buf, link)
	if err != nil || got.Containers[0].Ports[0].HostPort != "8080" {
		t.Fatalf("迁移计划：%+v %v", got, err)
	}
}

// 迁入前检查和迁入都按迁移计划算要写到哪些地方（见 PlanVersion）：版本不一样的迁移计划不能用。旧的要在
// 旧服务器上用新版本重新迁出，新的要用新版本迁入。
func TestDecryptPlanVersion(t *testing.T) {
	link, _ := crypto.NewLink("1.2.3.4", 8080)
	for v, want := range map[int]error{PlanVersion - 1: ErrPlanOlder, PlanVersion: nil, PlanVersion + 1: ErrPlanNewer} {
		var buf bytes.Buffer
		if err := EncryptPlan(&buf, link, &Plan{Version: v}); err != nil {
			t.Fatal(err)
		}
		if _, err := DecryptPlan(&buf, link); !errors.Is(err, want) {
			t.Errorf("版本 %d：%v，应为 %v", v, err, want)
		}
	}
}

func TestValidName(t *testing.T) {
	ok := []string{"manifest.json", "volumes/site_data/part-000001", "networks/my-net.json", "compose/app/dir/part-000001",
		"volumes/3977206abb71f8aa4677d89b605e71e99ae3db6773688b6f62e61fbbadf9c34c.json"}
	bad := []string{"", "/abs", "a/../b", "..", ".hidden", "a//b", "a/", "空格 名字", "a\\b"}
	for _, n := range ok {
		if !ValidName(n) {
			t.Errorf("%q 应合规", n)
		}
	}
	for _, n := range bad {
		if ValidName(n) {
			t.Errorf("%q 不应合规", n)
		}
	}
}

// 分段一个一个打开：能同时打开的文件数很少时，上千个分段的流也能读完。
func TestOpenStreamFewFiles(t *testing.T) {
	dir := t.TempDir()
	const parts = 300
	var want bytes.Buffer
	for i := 1; i <= parts; i++ {
		p := filepath.Join(dir, filepath.FromSlash(PartName("volumes/big", i)))
		os.MkdirAll(filepath.Dir(p), 0o755)
		data := []byte(fmt.Sprintf("part %d\n", i))
		want.Write(data)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var old syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &old); err != nil {
		t.Skip(err)
	}
	low := old
	low.Cur = 64
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &low); err != nil {
		t.Skip(err)
	}
	defer syscall.Setrlimit(syscall.RLIMIT_NOFILE, &old)
	rc := OpenStream(dir, "volumes/big", parts)
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("读到 %d 字节：%v", len(got), err)
	}
	// 缺了一段：开始读之前就报出来，说的是缺少，不是别的错误。
	os.Remove(filepath.Join(dir, filepath.FromSlash(PartName("volumes/big", parts))))
	if _, err := io.ReadAll(OpenStream(dir, "volumes/big", parts)); err == nil || !strings.Contains(err.Error(), "缺少") {
		t.Fatalf("应报告缺少分段：%v", err)
	}
}

type brokenStream struct {
	data []byte
	pos  int
	err  error
}

func (b *brokenStream) Read(p []byte) (int, error) {
	if b.pos < len(b.data) {
		n := copy(p, b.data[b.pos:])
		b.pos += n
		return n, nil
	}
	return 0, b.err
}

// 上游流中途异常断开返回 io.ErrUnexpectedEOF 时，AddStream 绝不能和合法短尾混淆而当成成功。
func TestAddStreamRejectsUnexpectedEOF(t *testing.T) {
	link, _ := crypto.NewLink("1.2.3.4", 8080)
	var sealed bytes.Buffer
	w, err := NewWriter(&sealed, link)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = w.AddStream("volumes/cut", &brokenStream{data: []byte("partial-tar-data"), err: io.ErrUnexpectedEOF})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("上游返回 ErrUnexpectedEOF 时必须报错，实际：%v", err)
	}
}
