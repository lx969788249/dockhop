package restore

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/compose"
	"github.com/lx969788249/dockhop/internal/crypto"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 检查 Compose 配置时，报错说的是临时目录里没有的文件（迁入时会放回去），不算数；说的是
// 临时目录里有的文件（读不懂它），算数。
func TestMissingIn(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "compose.yml"), []byte("x"), 0o600)
	if !missingIn("env file "+dir+"/conf/app.env not found: stat "+dir+"/conf/app.env: no such file or directory", dir) {
		t.Error("没有的文件应算作缺文件")
	}
	if missingIn(dir+"/compose.yml: yaml: line 3: mapping values are not allowed", dir) {
		t.Error("有的文件读不懂，不是缺文件")
	}
}

// 检查 Compose 配置时，配置里用 ../ 引用的项目外文件在临时目录里会解析到 stage 外面
// （例如 env_file: ../shared.env 解析到 <workdir>/shared.env），仍应算作缺少外部文件而放行；
// 但即使有 build: ..（mapped 恰好是 stage 的父目录），临时目录里已有的 compose.yml 语法错误仍必须报出。
func TestMissingOutsideRelativePaths(t *testing.T) {
	work := t.TempDir()
	stage := filepath.Join(work, "check-app")
	os.MkdirAll(stage, 0o700)
	os.WriteFile(filepath.Join(stage, "compose.yml"), []byte("services: {}\n"), 0o600)

	p := bundle.Project{
		Name:       "app",
		WorkingDir: "/opt/apps/blog",
		Outside:    []string{"/opt/apps/shared.env", "/opt/top.env"},
	}
	if !missingOutside("env file "+filepath.Join(work, "shared.env")+" not found", p, stage) {
		t.Error("../shared.env 映射到 stage 外面，应算缺外部文件")
	}
	if !missingOutside("env file "+filepath.Clean(filepath.Join(stage, "../../top.env"))+" not found", p, stage) {
		t.Error("../../top.env 映射到更上层目录，应算缺外部文件")
	}
	pParent := bundle.Project{
		Name:       "app",
		WorkingDir: "/opt/apps/blog",
		Outside:    []string{"/opt/apps"}, // 例如 build: ..
	}
	if missingOutside(filepath.Join(stage, "compose.yml")+": yaml: line 3: invalid", pParent, stage) {
		t.Error("build: .. 映射到 workdir 时，stage 里已有文件的语法错误不应被当成缺文件")
	}
	if !missingOutside("env file "+filepath.Join(work, "sub", "app.env")+" not found", pParent, stage) {
		t.Error("build: .. 目录里不存在的外部 env 文件应算缺文件")
	}
}

// 解开后发现迁移包里的内容有问题：下载的文件重新运行也用不上，删掉。只有解密发现被改坏、而迁移
// 计划没有记 SHA-256（旧版本）时，才可能是下载时出的错，提示重新下载；其余只能在旧服务器重新迁出。
func TestBadBundleDropsDownload(t *testing.T) {
	cases := []struct {
		name              string
		corrupt, verified bool
		redownload        bool
	}{
		{"内容不合规、核对过", false, true, false},
		{"内容不合规、计划没记校验值", false, false, false}, // 解密通过就是旧服务器打包的内容
		{"被改坏、核对过", true, true, false},         // 旧服务器上的文件本身就坏了
		{"被改坏、计划没记校验值", true, false, true},
	}
	for _, c := range cases {
		dir := t.TempDir()
		link, _ := crypto.NewLink("127.0.0.1", 1)
		path := filepath.Join(dir, "bundle")
		f, _ := os.Create(path)
		w, _ := bundle.NewWriter(f, link)
		var tb bytes.Buffer
		tw := tar.NewWriter(&tb)
		tw.WriteHeader(&tar.Header{Name: "dockhop-data/", Typeflag: tar.TypeDir, Mode: 0o755})
		tw.WriteHeader(&tar.Header{Name: "dockhop-data/etc", Typeflag: tar.TypeSymlink, Linkname: "/etc"})
		tw.WriteHeader(&tar.Header{Name: "dockhop-data/etc/evil", Typeflag: tar.TypeReg, Mode: 0o644, Size: 4})
		tw.Write([]byte("evil"))
		tw.Close()
		parts, n, _ := w.AddStream("volumes/v", &tb)
		w.AddJSON("manifest.json", bundle.Manifest{Format: bundle.Format, Version: bundle.Version,
			Volumes: []bundle.Volume{{Name: "v", Driver: "local", Bytes: n, Parts: parts}}})
		w.Close()
		f.Close()
		if c.corrupt {
			b, _ := os.ReadFile(path)
			b[len(b)-20] ^= 0xff
			os.WriteFile(path, b, 0o600)
		}
		plan := &bundle.Plan{}
		if c.verified {
			plan.BundleSHA256, _ = fileSHA256(path)
		}
		var out bytes.Buffer
		r := testRun(t, Deps{Screen: ui.New(&out, false, nil), Home: dir}, Options{Link: link})
		pkg := &bundleFiles{downloaded: true, bundlePath: path, dataDir: filepath.Join(dir, "data")}
		_, err := r.unpack(context.Background(), &checked{plan: plan}, pkg)
		if err == nil || errors.Is(err, errRedownload) != c.redownload {
			t.Errorf("%s：%v", c.name, err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s：下载的迁移包应删掉", c.name)
		}
	}
}

// 迁移包单遍解包并校验 SHA-256：
// 1. 无流式缓存摘要（如多路并发下载或复用本地包）时，解包同步算完含尾块的整文件摘要并通过；
// 2. 文件被调包（同密钥另一合法包）、传输损坏（密文篡改）或文件尾附加脏字节，均返回 errMismatch 并同时清理 dataDir 和 bundle；
// 3. 命中已有缓存摘要且不符时直接返回 errMismatch，不创建 dataDir。
func TestUnpackSinglePassHashVerification(t *testing.T) {
	makeValidBundle := func(t *testing.T, dir, name string, link crypto.Link, content string) (string, string) {
		t.Helper()
		p := filepath.Join(dir, name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		w, err := bundle.NewWriter(f, link)
		if err != nil {
			t.Fatal(err)
		}
		var tb bytes.Buffer
		tw := tar.NewWriter(&tb)
		tw.WriteHeader(&tar.Header{Name: "dockhop-data/", Typeflag: tar.TypeDir, Mode: 0o755})
		tw.WriteHeader(&tar.Header{Name: "dockhop-data/f.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(content))})
		tw.Write([]byte(content))
		tw.Close()
		parts, n, err := w.AddStream("volumes/v", &tb)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.AddJSON("manifest.json", bundle.Manifest{
			Format: bundle.Format, Version: bundle.Version,
			Volumes: []bundle.Volume{{Name: "v", Driver: "local", Bytes: n, Parts: parts}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		f.Close()
		sum, err := fileSHA256(p)
		if err != nil {
			t.Fatal(err)
		}
		return p, sum
	}

	// 1. 无缓存摘要，正常合法包（验证 tar EOF 后尾块补读不误报）
	dir1 := t.TempDir()
	link, _ := crypto.NewLink("127.0.0.1", 1)
	p1, sum1 := makeValidBundle(t, dir1, "bundle", link, "hello-parallel")
	var out bytes.Buffer
	r1 := testRun(t, Deps{Screen: ui.New(&out, false, nil), Home: dir1}, Options{Link: link})
	pkg1 := &bundleFiles{downloaded: true, bundlePath: p1, dataDir: filepath.Join(dir1, "data")}
	if _, err := r1.unpack(context.Background(), &checked{plan: &bundle.Plan{BundleSHA256: sum1}}, pkg1); err != nil {
		t.Fatalf("合法迁移包单遍解包校验应通过：%v", err)
	}

	// 2. 同密钥另一份合法包调包
	dir2 := t.TempDir()
	p2, _ := makeValidBundle(t, dir2, "bundle", link, "swapped-payload")
	r2 := testRun(t, Deps{Screen: ui.New(&out, false, nil), Home: dir2}, Options{Link: link})
	pkg2 := &bundleFiles{downloaded: true, bundlePath: p2, dataDir: filepath.Join(dir2, "data")}
	if _, err := r2.unpack(context.Background(), &checked{plan: &bundle.Plan{BundleSHA256: sum1}}, pkg2); !errors.Is(err, errMismatch) {
		t.Fatalf("调包应返回 errMismatch，实际：%v", err)
	}
	for _, gone := range []string{pkg2.bundlePath, pkg2.dataDir} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("调包后应删除 %s", gone)
		}
	}

	// 3. 传输中密文损坏（Extract 报 ErrCorrupted 且整文件 SHA-256 与计划不符 -> 应归为 errMismatch 而非旧机坏包）
	dir3 := t.TempDir()
	p3, sum3 := makeValidBundle(t, dir3, "bundle", link, "hello-parallel")
	raw3, _ := os.ReadFile(p3)
	raw3[len(raw3)-20] ^= 0xff
	os.WriteFile(p3, raw3, 0o600)
	r3 := testRun(t, Deps{Screen: ui.New(&out, false, nil), Home: dir3}, Options{Link: link})
	pkg3 := &bundleFiles{downloaded: true, bundlePath: p3, dataDir: filepath.Join(dir3, "data")}
	if _, err := r3.unpack(context.Background(), &checked{plan: &bundle.Plan{BundleSHA256: sum3}}, pkg3); !errors.Is(err, errMismatch) {
		t.Fatalf("传输损坏（摘要不符）应返回 errMismatch，实际：%v", err)
	}
	for _, gone := range []string{pkg3.bundlePath, pkg3.dataDir} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("传输损坏后应删除 %s", gone)
		}
	}

	// 4. 文件尾附加额外字节（Extract 能解完，但补读尾部后 SHA-256 必须检出）
	dir4 := t.TempDir()
	p4, sum4 := makeValidBundle(t, dir4, "bundle", link, "hello-parallel")
	raw4, _ := os.ReadFile(p4)
	os.WriteFile(p4, append(raw4, []byte("trailing-junk")...), 0o600)
	r4 := testRun(t, Deps{Screen: ui.New(&out, false, nil), Home: dir4}, Options{Link: link})
	pkg4 := &bundleFiles{downloaded: true, bundlePath: p4, dataDir: filepath.Join(dir4, "data")}
	if _, err := r4.unpack(context.Background(), &checked{plan: &bundle.Plan{BundleSHA256: sum4}}, pkg4); !errors.Is(err, errMismatch) {
		t.Fatalf("文件尾附加脏字节应返回 errMismatch，实际：%v", err)
	}
	for _, gone := range []string{pkg4.bundlePath, pkg4.dataDir} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("尾部篡改后应删除 %s", gone)
		}
	}

	// 5. 命中单连接缓存摘要且不符：直接拦下，不创建 dataDir
	dir5 := t.TempDir()
	p5, sum5 := makeValidBundle(t, dir5, "bundle", link, "hello-parallel")
	r5 := testRun(t, Deps{Screen: ui.New(&out, false, nil), Home: dir5}, Options{Link: link})
	r5.recordSum(p5, strings.Repeat("0", 64))
	pkg5 := &bundleFiles{downloaded: true, bundlePath: p5, dataDir: filepath.Join(dir5, "data")}
	if _, err := r5.unpack(context.Background(), &checked{plan: &bundle.Plan{BundleSHA256: sum5}}, pkg5); !errors.Is(err, errMismatch) {
		t.Fatalf("缓存摘要不符应直接返回 errMismatch，实际：%v", err)
	}
	for _, gone := range []string{pkg5.bundlePath, pkg5.dataDir} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("缓存摘要不符不应保留 %s", gone)
		}
	}

	// 6. 已取消上下文绝不能跳过 SHA-256 校验并返回“校验通过”（R-15 / DH-19）
	dir6 := t.TempDir()
	p6, _ := makeValidBundle(t, dir6, "bundle", link, "hello-cancel")
	r6 := testRun(t, Deps{Screen: ui.New(&out, false, nil), Home: dir6}, Options{Link: link})
	pkg6 := &bundleFiles{downloaded: true, bundlePath: p6, dataDir: filepath.Join(dir6, "data")}
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if msg, err := r6.unpack(cctx, &checked{plan: &bundle.Plan{BundleSHA256: strings.Repeat("0", 64)}}, pkg6); !errors.Is(err, context.Canceled) || msg != "" {
		t.Fatalf("已取消上下文必须返回 context.Canceled，绝不能返回校验通过：msg=%q err=%v", msg, err)
	}
	if _, err := os.Stat(p6); err != nil {
		t.Errorf("用户取消不应误删已下载的加密包：%v", err)
	}
	if _, err := os.Stat(pkg6.dataDir); !os.IsNotExist(err) {
		t.Errorf("取消后应清理临时明文目录 %s", pkg6.dataDir)
	}
}

// 解开后按迁移包里实际要写的目录再查一遍：目录或者它的软链接盖住 DockHop 自己的目录时不迁，
// 提示换 DOCKHOP_HOME（和迁入前检查同一条规则）。
func TestHomeClash(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "dockhop")
	app := filepath.Join(root, "app")
	r := testRun(t, Deps{Home: home}, Options{})
	pkg := &bundleFiles{m: &bundle.Manifest{Binds: []bundle.Bind{{Path: app}}}}
	if is := r.homeClash(pkg); is != nil {
		t.Fatalf("不重叠时不应拦下：%s", is.Title)
	}
	pkg.m.Binds[0].Links = []bundle.BindLink{{Link: filepath.Join(home, "cfg"), Target: app}}
	if is := r.homeClash(pkg); is == nil || !strings.Contains(is.Title, filepath.Join(home, "cfg")) || !strings.Contains(is.Hint, "DOCKHOP_HOME") {
		t.Fatalf("软链接在 DockHop 的目录里时应拦下：%+v", is)
	}
}

// 解包后 scan 必须核对源端清单记录的数据卷/目录 ArchiveStats（条数、文件数、字节数与流 SHA-256）；
// 老版本迁移包（Stats == nil）向后兼容放行。
func TestScanRejectsArchiveStatsMismatch(t *testing.T) {
	dir := t.TempDir()
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	tw.WriteHeader(&tar.Header{Name: "dockhop-data/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.WriteHeader(&tar.Header{Name: "dockhop-data/a.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 5})
	tw.Write([]byte("hello"))
	tw.Close()
	raw := tb.Bytes()
	wantStats, err := bundle.ScanArchiveWithStats(bytes.NewReader(raw), "dockhop-data")
	if err != nil {
		t.Fatal(err)
	}
	volDir := filepath.Join(dir, "volumes", "v")
	if err := os.MkdirAll(volDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(volDir, "part-000001"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	r := testRun(t, Deps{}, Options{})

	// 1. 清点完全匹配：放行
	if err := r.scan(&bundleFiles{dataDir: dir, m: &bundle.Manifest{
		Volumes: []bundle.Volume{{Name: "v", Parts: 1, Stats: &wantStats}},
	}}); err != nil {
		t.Fatalf("清点一致时不应报错：%v", err)
	}
	// 2. 老版本迁移包（Stats == nil）：放行
	if err := r.scan(&bundleFiles{dataDir: dir, m: &bundle.Manifest{
		Volumes: []bundle.Volume{{Name: "v", Parts: 1}},
	}}); err != nil {
		t.Fatalf("老版本无 Stats 清单应兼容放行：%v", err)
	}
	// 3. 文件数篡改：拒绝
	wrongCount := wantStats
	wrongCount.Files++
	if err := r.scan(&bundleFiles{dataDir: dir, m: &bundle.Manifest{
		Volumes: []bundle.Volume{{Name: "v", Parts: 1, Stats: &wrongCount}},
	}}); err == nil || !strings.Contains(err.Error(), "数据清点") {
		t.Fatalf("文件数不一致必须拒绝：%v", err)
	}
	// 4. 同大小但校验和篡改：拒绝
	wrongDigest := wantStats
	wrongDigest.Digest = strings.Repeat("f", 64)
	if err := r.scan(&bundleFiles{dataDir: dir, m: &bundle.Manifest{
		Volumes: []bundle.Volume{{Name: "v", Parts: 1, Stats: &wrongDigest}},
	}}); err == nil || !strings.Contains(err.Error(), "校验和") {
		t.Fatalf("流校验和不一致必须拒绝：%v", err)
	}
}

// 迁入端 checkProject 在临时目录解析含文件型 secrets / configs（包括 ../ 相对路径）的 Compose 项目时，
// 路径映射回原宿主机路径并与运行容器比对通过；真实删改声明时仍拦截，且绝不泄露密码内容。
func TestCheckProjectFileSecretsAndRelativePaths(t *testing.T) {
	tool, err := compose.Detect(t.Context(), "")
	if err != nil || tool.Legacy() {
		t.Skip("需要 Docker Compose v2 或更高版本")
	}
	workDir := "/srv/apps/site"
	secretLocal := filepath.Join(workDir, "db_password.txt")
	secretShared := "/srv/apps/shared/common.key"
	cfgLocal := filepath.Join(workDir, "app.conf")

	buildPkg := func(yamlBody string) (*bundleFiles, bundle.Project) {
		base := t.TempDir()
		dataDir := filepath.Join(base, "data")
		partDir := filepath.Join(dataDir, "compose", "site", "dir")
		os.MkdirAll(partDir, 0o700)
		var tb bytes.Buffer
		tw := tar.NewWriter(&tb)
		tw.WriteHeader(&tar.Header{Name: "compose.yaml", Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(yamlBody))})
		tw.Write([]byte(yamlBody))
		tw.Close()
		os.WriteFile(filepath.Join(partDir, "part-000001"), tb.Bytes(), 0o600)
		return &bundleFiles{workdir: base, dataDir: dataDir}, bundle.Project{
			Name:        "site",
			WorkingDir:  workDir,
			ConfigArgs:  []string{"compose.yaml"},
			ConfigFiles: []string{filepath.Join(workDir, "compose.yaml")},
			DirParts:    1,
		}
	}

	c := &docker.Container{Name: "/site-db-1", Mounts: []docker.Mount{
		{Type: "bind", Source: secretLocal, Destination: "/run/secrets/db_password", Mode: "ro", RW: false},
		{Type: "bind", Source: secretShared, Destination: "/etc/mysql/common.key", Mode: "ro", RW: false},
		{Type: "bind", Source: cfgLocal, Destination: "/app_cfg", Mode: "ro", RW: false},
	}}
	sc := &scope{items: []*citem{{c: c, m: bundle.Container{Name: "site-db-1", Project: "site", Service: "db"}}}}
	r := testRun(t, Deps{}, Options{})

	// 1. 项目目录内相对路径 + ../ 跨目录相对路径 + 文件型 config 均应通过迁入端挂载检查
	pkgOK, projOK := buildPkg(`services:
  db:
    image: mysql:8
    secrets:
      - db_password
      - source: shared_key
        target: /etc/mysql/common.key
    configs: [app_cfg]
secrets:
  db_password:
    file: ./db_password.txt
  shared_key:
    file: ../shared/common.key
configs:
  app_cfg:
    file: ./app.conf
`)
	if err := r.checkProject(t.Context(), tool, pkgOK, sc, projOK); err != nil {
		t.Fatalf("合法文件型 secrets/configs 应在迁入检查通过：%v", err)
	}

	// 2. 迁入包中移除 db_password 密码文件声明：必须在迁入前拦截
	pkgDrift, projDrift := buildPkg(`services:
  db:
    image: mysql:8
    secrets:
      - source: shared_key
        target: /etc/mysql/common.key
    configs: [app_cfg]
secrets:
  shared_key:
    file: ../shared/common.key
configs:
  app_cfg:
    file: ./app.conf
`)
	if err := r.checkProject(t.Context(), tool, pkgDrift, sc, projDrift); err == nil || !strings.Contains(err.Error(), "/run/secrets/db_password") {
		t.Fatalf("移除密码挂载必须在迁入检查拦截：%v", err)
	}
}
