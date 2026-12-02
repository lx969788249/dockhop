package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/compose"
	"github.com/lx969788249/dockhop/internal/docker/dockertest"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/host/hosttest"
)

// slowWriter 每写一段停一下，模拟往压缩、加密的迁移包里写一个很大的文件。
type slowWriter struct{}

func (slowWriter) Write(p []byte) (int, error) {
	time.Sleep(time.Millisecond)
	return len(p), nil
}

// 停机打包一个很大的文件时按 Ctrl+C：马上停下（停着的容器才能尽快恢复），不用等文件读完。
func TestCopyFileStopsOnCancel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.img")
	f, _ := os.Create(path)
	f.Truncate(256 << 20) // 稀疏文件，不占磁盘
	f.Close()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	err := copyFile(ctx, slowWriter{}, path, 256<<20, t.Logf)
	if !errors.Is(err, context.Canceled) || time.Since(start) > 2*time.Second {
		t.Fatalf("应马上停下：%v（用了 %s）", err, time.Since(start))
	}
	// 没取消时照常完整复制。
	small := filepath.Join(t.TempDir(), "small")
	os.WriteFile(small, []byte("hello"), 0o600)
	if err := copyFile(context.Background(), io.Discard, small, 5, t.Logf); err != nil {
		t.Fatal(err)
	}
}

// 旧服务器打包的 Compose 项目外部文件，新服务器要能通过检查：build 上下文目录和它里面
// 被 env_file 写到的文件同时出现时，同一个文件不能打包两次。
func TestOutsideArchiveAccepted(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"app", "shared", "config"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	os.WriteFile(filepath.Join(root, "shared", "app.env"), []byte("MODE=prod\n"), 0o644)
	os.WriteFile(filepath.Join(root, "shared", "Dockerfile"), []byte("FROM alpine\n"), 0o644)
	prod := filepath.Join(root, "config", "prod.yml")
	os.WriteFile(prod, []byte("services:\n  web: {environment: {MODE: prod}}\n"), 0o644)
	main := filepath.Join(root, "app", "compose.yml")
	os.WriteFile(main, []byte("services:\n  web: {build: ../shared, env_file: ../shared/app.env}\n"), 0o644)

	roots, _ := compose.DeclaredFiles(compose.Project{Name: "app", WorkingDir: filepath.Join(root, "app"), Files: []string{main, prod}})
	if want := []string{prod, filepath.Join(root, "shared")}; !slices.Equal(roots, want) {
		t.Fatalf("要一起迁移的文件：%v，应为 %v", roots, want)
	}
	var archive bytes.Buffer
	if err := (hostTar{ctx: context.Background(), roots: roots, base: "/", logf: t.Logf}).write(&archive); err != nil {
		t.Fatal(err)
	}
	trimmed := make([]string, len(roots))
	for i, r := range roots {
		trimmed[i] = strings.TrimPrefix(r, "/")
	}
	if err := bundle.ScanArchive(bytes.NewReader(archive.Bytes()), trimmed...); err != nil {
		t.Fatalf("新服务器不接受打包的文件：%v", err)
	}
}

// 项目目录、项目外的文件本身是软链接时（例如 /root/app 指向数据盘上的 /data/app）：打包、统计的是它
// 指向的内容，名字还是原来的路径。以前项目目录什么都没打包（WalkDir 不进入软链接），项目外的文件只
// 打包了一个指向旧服务器路径的软链接，迁过去起不来。已经作为挂载目录迁移的子目录按真实路径排除。
func TestHostTarFollowsLinkedRoots(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "data", "app")
	os.MkdirAll(filepath.Join(real, "conf"), 0o755)
	os.MkdirAll(filepath.Join(real, "db"), 0o755)
	os.WriteFile(filepath.Join(real, "compose.yml"), []byte("services: {}\n"), 0o644)
	os.WriteFile(filepath.Join(real, "conf", "app.ini"), []byte("x=1\n"), 0o644)
	os.WriteFile(filepath.Join(real, "db", "big"), []byte("mounted separately"), 0o644)
	project := filepath.Join(root, "app")
	os.Symlink(real, project)
	secret := filepath.Join(root, "secrets", "app.env")
	os.MkdirAll(filepath.Dir(secret), 0o755)
	os.WriteFile(secret, []byte("A=1\n"), 0o600)
	env := filepath.Join(root, "etc", "app.env")
	os.MkdirAll(filepath.Dir(env), 0o755)
	os.Symlink(secret, env)
	db, _ := filepath.EvalSymlinks(filepath.Join(real, "db")) // 挂载目录记的是真实路径

	names := func(h hostTar) string {
		var buf bytes.Buffer
		if err := h.write(&buf); err != nil {
			t.Fatal(err)
		}
		var out []string
		tr := tar.NewReader(&buf)
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, hdr.Name+" "+string(hdr.Typeflag))
		}
		return strings.Join(out, ",")
	}
	if got := names(hostTar{ctx: context.Background(), roots: []string{project}, base: project, excludes: []string{db}, logf: t.Logf}); got != "compose.yml 0,conf/ 5,conf/app.ini 0" {
		t.Errorf("项目目录打包了：%s", got)
	}
	if got, want := names(hostTar{ctx: context.Background(), roots: []string{env}, base: "/", logf: t.Logf}), strings.TrimPrefix(env, "/")+" 0"; got != want {
		t.Errorf("项目外的文件打包了：%s，应为 %s", got, want)
	}
	if size, _, err := treeSize(context.Background(), []string{project}, []string{db}, 0); err != nil || size != int64(len("services: {}\n")+len("x=1\n")) {
		t.Errorf("项目目录的大小：%d %v", size, err)
	}
}

// 挂载目录、Compose 项目目录里的硬链接、扩展属性和稀疏文件，打包再解开之后要还是原样（见 hosttest）：
// 同一个文件的几个名字只打包一份；估算的大小也按实际要占的磁盘算，不然迁入前检查会以为空间不够。
func TestHostTarKeepsLinksXattrsHoles(t *testing.T) {
	src := t.TempDir()
	files := hosttest.Make(t, src)
	var buf bytes.Buffer
	if err := (hostTar{ctx: context.Background(), roots: []string{src}, base: src, logf: t.Logf}).write(&buf); err != nil {
		t.Fatal(err)
	}
	var links []string
	tr := tar.NewReader(bytes.NewReader(buf.Bytes()))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeLink {
			links = append(links, h.Name+" → "+h.Linkname)
		}
	}
	if len(links) != 1 {
		t.Errorf("同一个文件的第二个名字应记成硬链接，不再打包一份内容：%v", links)
	}
	dst := t.TempDir()
	if lost, err := bundle.ExtractTree(bytes.NewReader(buf.Bytes()), dst); err != nil || len(lost) > 0 {
		t.Fatal(lost, err)
	}
	files.Check(t, dst)
	if size, _, err := treeSize(context.Background(), []string{src}, nil, 0); err != nil || (files.Holes() && size > hosttest.MaxData) {
		t.Errorf("估算的大小应只算一份硬链接、只算稀疏文件里有数据的部分：%d %v", size, err)
	}
}

// 项目目录本身是软链接时，打包的是它指向的目录：指向系统目录或者它自己的上级目录时不能这样打包
// （会把整个系统目录、或者别的项目和 DockHop 自己的文件一起打进去），要停下说明。
func TestProjectDirLinkGuard(t *testing.T) {
	root := t.TempDir()
	apps := filepath.Join(root, "apps")
	os.MkdirAll(filepath.Join(root, "disk", "app"), 0o755)
	os.MkdirAll(apps, 0o755)
	for name, target := range map[string]string{"ok": filepath.Join(root, "disk", "app"), "parent": apps, "system": "/usr"} {
		link := filepath.Join(apps, name)
		os.Symlink(target, link)
		_, _, err := approveRoot(projectRoot, link, "")
		if (name == "ok") != (err == nil) {
			t.Errorf("%s：%v", name, err)
		}
	}
	if real, _, err := approveRoot(projectRoot, filepath.Join(root, "disk", "app"), ""); err != nil || !strings.HasSuffix(real, filepath.Join("disk", "app")) {
		t.Errorf("普通目录：%s %v", real, err)
	}
	// 不经过软链接的项目目录照原样打包，哪怕它是系统目录（例如 compose.yml 直接放在 /root 下）。
	if real, _, err := approveRoot(projectRoot, "/usr", ""); err != nil || real != "/usr" {
		t.Errorf("普通的系统目录：%s %v", real, err)
	}
}

// DockHop 自己的目录在项目目录（软链接）指向的目录里时，也要排除：按真实路径比较。
func TestOwnDirsThroughLink(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "disk", "app")
	home := filepath.Join(real, ".dockhop")
	os.MkdirAll(filepath.Join(home, "work", "out-1"), 0o755)
	os.WriteFile(filepath.Join(real, "compose.yml"), []byte("services: {}\n"), 0o644)
	link := filepath.Join(root, "app")
	os.Symlink(real, link)
	r := testRun(t, Deps{Home: home}, Options{})
	r.workdir = filepath.Join(home, "work", "out-1")
	var buf bytes.Buffer
	if err := (hostTar{ctx: context.Background(), roots: []string{link}, base: link, excludes: r.ownDirs(link), logf: t.Logf}).write(&buf); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), ".dockhop") {
		t.Errorf("DockHop 自己的目录不应打进迁移包：%v", r.ownDirs(link))
	}
}

// 项目目录外的文件、迁入前检查用的配置文件，经过软链接指向项目目录（或者它自己）的上级目录时不能打包：会把
// 整个项目、连同旁边别的项目一起打进去，用户自己也想不到。直接写的上级目录（例如 build: ..，构建上下文是
// 仓库根目录）是配置里写明要用的，照样打包。是（或者指向）系统路径的不打包：以前检查用的配置文件什么都
// 不查，软链接到系统文件时会把它的内容打进迁移包。
func TestApproveRootAroundProject(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	apps := filepath.Join(root, "apps")
	project := filepath.Join(apps, "blog")
	conf := filepath.Join(root, "conf")
	os.MkdirAll(project, 0o755)
	os.MkdirAll(conf, 0o755)
	os.WriteFile(filepath.Join(conf, "plain.env"), []byte("A=1\n"), 0o644)
	os.Symlink(apps, filepath.Join(conf, "up.env"))
	os.Symlink(conf, filepath.Join(conf, "self.env"))
	os.Symlink("/dev/null", filepath.Join(conf, "sys.env"))
	for _, pol := range []rootPolicy{outsideRoot, checkRoot} {
		for _, c := range []struct {
			path         string
			system, stop bool
		}{
			{filepath.Join(conf, "plain.env"), false, false},
			{apps, false, false},                           // build: ..，配置里写明的
			{filepath.Join(conf, "up.env"), false, true},   // 软链接指向项目目录的上级目录
			{filepath.Join(conf, "self.env"), false, true}, // 软链接指向它自己的上级目录
			{filepath.Join(conf, "sys.env"), true, false},
		} {
			_, system, err := approveRoot(pol, c.path, project)
			if system != c.system || (err != nil) != c.stop {
				t.Errorf("%s %s：system=%v err=%v", pol.what, c.path, system, err)
			}
		}
	}
}

// 打包目录时子文件在遍历过程中消失（例如临时缓存文件）跳过并记日志，不中断打包；
// 但要打包的根目录本身不存在时必须报错。
func TestHostTarSkipsVanishedChild(t *testing.T) {
	root := t.TempDir()
	keep := filepath.Join(root, "keep.txt")
	os.WriteFile(keep, []byte("ok"), 0o644)
	gone := filepath.Join(root, "gone.tmp")

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	h := hostTar{ctx: context.Background(), roots: []string{root}, base: root, logf: t.Logf}
	if err := h.entry(tw, map[host.FileID]string{}, gone, gone, nil, os.ErrNotExist); err != nil {
		t.Errorf("消失的子文件应跳过：%v", err)
	}
	if err := h.entry(tw, map[host.FileID]string{}, root, root, nil, os.ErrNotExist); err == nil {
		t.Error("根目录本身不存在时应报错")
	}
	tw.Close()
}

// 非 root 用户运行迁出时，挂载目录或项目目录里有读不到的文件，要在停机前的统计阶段就报错停下，
// 不能吞掉权限错误、停掉容器之后才在打包时失败。
func TestTreeSizeDetectsPermissionError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 读得了任何文件")
	}
	root := t.TempDir()
	secret := filepath.Join(root, "secret.db")
	os.WriteFile(secret, []byte("data"), 0)
	t.Cleanup(func() { os.Chmod(secret, 0o600) })
	if _, _, err := treeSize(context.Background(), []string{root}, nil, 0); err == nil {
		t.Fatal("读不到的文件应在统计阶段就返回权限错误")
	}
}

// 打包容器里改动过的文件：接口按每个路径的上级目录给出相对路径，改成相对于根目录（目录名带 /，硬链接的目标
// 跟着改）；打包时已经没了的路径跳过，读不到的停下。
func TestChangesStream(t *testing.T) {
	archive := func(entries ...*tar.Header) []byte {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		for _, h := range entries {
			tw.WriteHeader(h)
			if h.Typeflag == tar.TypeReg {
				tw.Write([]byte(strings.ToUpper(h.Name[len(h.Name)-1:])))
			}
		}
		tw.Close()
		return b.Bytes()
	}
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/containers/app/archive" {
			return false
		}
		switch r.URL.Query().Get("path") {
		case "/etc/app/conf.d":
			w.Write(archive(&tar.Header{Name: "conf.d/", Typeflag: tar.TypeDir, Mode: 0o755},
				&tar.Header{Name: "conf.d/a", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
				&tar.Header{Name: "conf.d/hard", Typeflag: tar.TypeLink, Linkname: "conf.d/a"}))
		case "/var/lib/x":
			w.Write(archive(&tar.Header{Name: "x", Typeflag: tar.TypeReg, Mode: 0o600, Size: 1}))
		case "/gone":
			http.NotFound(w, r)
		default:
			return false // /bad：Docker 内部错误
		}
		return true
	})
	dc := fake.Client()
	rc := changesStream(context.Background(), dc, "app", []string{"/etc/app/conf.d", "/gone", "/var/lib/x"})
	defer rc.Close()
	var got []string
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		got = append(got, h.Name+"→"+h.Linkname+"="+string(body))
	}
	if want := "etc/app/conf.d/→= etc/app/conf.d/a→=A etc/app/conf.d/hard→etc/app/conf.d/a= var/lib/x→=X"; strings.Join(got, " ") != want {
		t.Errorf("打包的：%v，应为 %s", got, want)
	}
	bad := changesStream(context.Background(), dc, "app", []string{"/bad"})
	defer bad.Close()
	if _, err := io.ReadAll(bad); err == nil || !strings.Contains(err.Error(), "/bad") {
		t.Errorf("读不到时应停下：%v", err)
	}
}

// 默认停机打包时文件意外缩短必须报错（不能静默补 0 掩盖外部进程仍在写入）；allowShrink=true 才补 0。
func TestCopyOpenRejectsShrinkWhenStopped(t *testing.T) {
	var out bytes.Buffer
	if err := copyOpen(context.Background(), &out, strings.NewReader("abc"), "/data/a.db", 8, false, t.Logf); err == nil {
		t.Fatal("停机打包期间文件缩短必须报错")
	}
	out.Reset()
	if err := copyOpen(context.Background(), &out, strings.NewReader("abc"), "/data/a.db", 8, true, t.Logf); err != nil {
		t.Fatalf("allowShrink=true 时应补 0 保 tar 结构：%v", err)
	}
	if !bytes.Equal(out.Bytes(), []byte{'a', 'b', 'c', 0, 0, 0, 0, 0}) {
		t.Fatalf("补 0 结果不对：%x", out.Bytes())
	}
}

// Docker /archive 流在一个完整 tar 成员后提前结束（缺少全零结束块）：copyChanged 必须报错，
// 不能被重写成合法结尾的 tar 而静默丢失后续文件。
func TestChangesStreamRejectsMemberBoundaryTruncation(t *testing.T) {
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	_ = tw.WriteHeader(&tar.Header{Name: "a.txt", Mode: 0o644, Size: 2})
	_, _ = tw.Write([]byte("ok"))
	_ = tw.WriteHeader(&tar.Header{Name: "b.txt", Mode: 0o644, Size: 4})
	_, _ = tw.Write([]byte("lost"))
	_ = tw.Close()
	// 只保留第一个完整成员（512 头 + 512 内容 = 1024 字节），截去第二个成员与结束零块。
	truncated := raw.Bytes()[:1024]

	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/containers/app/archive" {
			w.Write(truncated)
			return true
		}
		http.NotFound(w, r)
		return true
	})
	rc := changesStream(context.Background(), fake.Client(), "app", []string{"/orders"})
	defer rc.Close()
	if _, err := io.ReadAll(rc); err == nil || !strings.Contains(err.Error(), "归档提前结束") {
		t.Fatalf("成员边界截断必须报错，实际：%v", err)
	}
}

// 停机打包期间普通文件若发生同长度原地改写或变长，fileUnchanged 必须报错拦截。
func TestFileUnchangedDetectsMutation(t *testing.T) {
	p := filepath.Join(t.TempDir(), "db.dat")
	if err := os.WriteFile(p, []byte("1234"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := fileUnchanged(f, p, before); err != nil {
		t.Fatalf("未改动的文件不应报错：%v", err)
	}
	// 变长（追加写入）必须报错。
	if err := os.WriteFile(p, []byte("12345678"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := fileUnchanged(f, p, before); err == nil {
		t.Fatal("停机打包期间文件被改写变长必须报错")
	}
}

// 容器可写层中父目录自身改权限（0700 → 0755）且同时新增子文件：changesStream 必须同时携带子文件与父目录权限头，
// 不复制目录内无关文件，并在还原到 0700 目录时把目录权限更新为 0755。
func TestChangesStreamPreservesParentDirMode(t *testing.T) {
	fileTar := func() []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		_ = tw.WriteHeader(&tar.Header{Name: "order.json", Mode: 0o644, Size: 5})
		_, _ = tw.Write([]byte("order"))
		_ = tw.Close()
		return buf.Bytes()
	}()
	dirTar := func() []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		_ = tw.WriteHeader(&tar.Header{Name: "data/", Typeflag: tar.TypeDir, Mode: 0o755, Uid: 1000, Gid: 1000})
		// 目录内还带有一个无关镜像原文件：copyDirHeader 必须只取目录头，绝不抄入该文件。
		_ = tw.WriteHeader(&tar.Header{Name: "data/unmodified.bin", Mode: 0o644, Size: 6})
		_, _ = tw.Write([]byte("ignore"))
		_ = tw.Close()
		return buf.Bytes()
	}()
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/containers/app/archive" {
			return false
		}
		switch r.URL.Query().Get("path") {
		case "/app/data/order.json":
			w.Write(fileTar)
		case "/app/data":
			w.Write(dirTar)
		default:
			http.NotFound(w, r)
		}
		return true
	})
	rc := changesStream(context.Background(), fake.Client(), "app", []string{"/app/data/order.json"}, "/app/data")
	defer rc.Close()

	// 还原到一个预先为 0700 的目标目录树，确认 order.json 落盘、目录权限更新为 0755、且未混入无关文件。
	dst := t.TempDir()
	targetDir := filepath.Join(dst, "app", "data")
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(rc)
	var seen []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, h.Name)
		full := filepath.Join(dst, h.Name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(full, os.FileMode(h.Mode)&0o777); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(full, os.FileMode(h.Mode)&0o777); err != nil {
				t.Fatal(err)
			}
		case tar.TypeReg:
			b, _ := io.ReadAll(tr)
			if err := os.WriteFile(full, b, os.FileMode(h.Mode)&0o777); err != nil {
				t.Fatal(err)
			}
		}
	}
	if strings.Join(seen, ",") != "app/data/order.json,app/data/" {
		t.Fatalf("归档成员应只有子文件与父目录头，实际：%v", seen)
	}
	st, err := os.Stat(targetDir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o755 {
		t.Fatalf("父目录权限应恢复为 0755，实际：%04o", st.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(targetDir, "unmodified.bin")); !os.IsNotExist(err) {
		t.Fatal("不应递归打包父目录中未改动的原文件")
	}
}
