package restore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/crypto"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 下载的文件和迁移计划里记的 SHA-256 对不上（被换成了同一次迁移的另一个文件也一样）：删掉，
// 不能用。对得上、或者旧版本的计划没有记录时照常用。
func TestVerifyDownload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image-1")
	os.WriteFile(path, []byte("image-2 的内容"), 0o600)
	var out bytes.Buffer
	r := testRun(t, Deps{Screen: ui.New(&out, false, nil)}, Options{})
	want, _ := fileSHA256(path)
	if err := r.verifyDownload(path, want, "镜像文件"); err != nil {
		t.Fatal(err)
	}
	if err := r.verifyDownload(path, "", "镜像文件"); err != nil {
		t.Fatal(err)
	}
	if err := r.verifyDownload(path, strings.Repeat("0", 64), "镜像文件"); !errors.Is(err, errMismatch) {
		t.Fatalf("对不上时应失败：%v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("对不上的文件应删掉")
	}
}

// verifyDownload 优先使用本次下载流式算出的摘要（免重读），对不上时仍删文件并清缓存；
// 同时确认 client() 在同一次迁入里复用同一个连接客户端。
func TestVerifyDownloadCachedSumAndClientReuse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bundle")
	os.WriteFile(path, []byte("abc"), 0o600)
	link, _ := crypto.NewLink("127.0.0.1", 1)
	r := testRun(t, Deps{}, Options{Link: link})
	c1, c2 := r.client(), r.client()
	if c1 != c2 {
		t.Fatal("同一次迁入应复用同一个 transfer.Client")
	}
	cached := strings.Repeat("a", 64)
	r.recordSum(path, cached)
	if err := r.verifyDownload(path, cached, "迁移包"); err != nil {
		t.Fatalf("命中本次流式摘要时不应报错：%v", err)
	}
	if err := r.verifyDownload(path, strings.Repeat("b", 64), "迁移包"); !errors.Is(err, errMismatch) {
		t.Fatalf("摘要不匹配时应失败：%v", err)
	}
	if _, ok := r.sums[path]; ok {
		t.Error("摘要不匹配后应清除缓存记录")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("摘要不匹配时应删除文件")
	}
}

// 1.1.6 之前的旧服务器没有在迁移计划里记镜像文件的 SHA-256：要从旧服务器下载（或者拉取失败时
// 可能改从旧服务器下载）的镜像被对调了也发现不了，下载之前就停下。本机已经有的不用下载，照常用。
func TestCheckSums(t *testing.T) {
	files := []bundle.ImageFile{{File: "image-1", Refs: []string{"app:1"}}, {File: "image-2", Refs: []string{"db:1"}, Pull: "db@sha256:abc"}}
	for _, c := range []struct {
		name   string
		images map[string]imageSource
		sums   bool
		ok     bool
	}{
		{"都要下载、没有校验值", map[string]imageSource{}, false, false},
		{"能拉取、没有校验值", map[string]imageSource{"image-1": {local: "sha256:1"}, "image-2": {pull: true}}, false, false},
		{"本机都有", map[string]imageSource{"image-1": {local: "sha256:1"}, "image-2": {local: "sha256:2"}}, false, true},
		{"有校验值", map[string]imageSource{}, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			plan := &bundle.Plan{Images: append([]bundle.ImageFile(nil), files...)}
			if c.sums {
				for i := range plan.Images {
					plan.Images[i].SHA256 = strings.Repeat("0", 64)
				}
			}
			var out bytes.Buffer
			r := testRun(t, Deps{Screen: ui.New(&out, false, nil)}, Options{})
			if err := r.checkSums(&checked{plan: plan, images: c.images}); (err == nil) != c.ok || !c.ok && !errors.Is(err, errNoChecksums) {
				t.Fatalf("结果：%v", err)
			}
		})
	}
}

// 换了新链接时，以前的链接留下的、确认属于 DockHop 的下载和记录删掉；这个链接自己的、迁出的以及无归属文件不动。
func TestDropStale(t *testing.T) {
	home := t.TempDir()
	link, _ := crypto.NewLink("127.0.0.1", 1)
	cur := "in-" + link.Token
	_ = host.MarkOwnedDir(filepath.Join(home, "work", "in-old"))
	_ = host.MarkOwnedDir(filepath.Join(home, "work", cur))
	for _, p := range []string{"work/in-old/bundle", "work/in-user/note", "work/" + cur + "/bundle", "work/out-abc/bundle",
		"state/in-user.json", "state/" + cur + ".json", "state/out-stopped.json"} {
		full := filepath.Join(home, p)
		os.MkdirAll(filepath.Dir(full), 0o700)
		os.WriteFile(full, []byte("x"), 0o600)
	}
	os.WriteFile(filepath.Join(home, "state", "in-old.json"), []byte(`{"engine_id":"ENG-1","containers":[{"name":"app","id":"id-1"}]}`), 0o600)
	r := testRun(t, Deps{Home: home}, Options{Link: link})
	r.dropStale()
	for p, keep := range map[string]bool{"work/in-old": false, "state/in-old.json": false,
		"work/in-user/note": true, "state/in-user.json": true,
		"work/" + cur: true, "state/" + cur + ".json": true, "work/out-abc": true, "state/out-stopped.json": true} {
		if _, err := os.Stat(filepath.Join(home, p)); (err == nil) != keep {
			t.Errorf("%s：留着=%v，应为 %v", p, err == nil, keep)
		}
	}
}

// 自定义外部下载目录完整生命周期：
// 1. 准备、失败清理、同链接重试续传、换新链接回收旧任务、成功清理全过程都不碰用户父目录与无关文件（含 in- 前缀）；
// 2. 自动选盘传进来的 .dockhop-work 不会重复套用子目录；
// 3. 遇到无法确认归属的已有 .dockhop-work 直接报错并完整保留原内容。
func TestCustomWorkdirLifecycleAndOwnership(t *testing.T) {
	base := t.TempDir()
	// 用户已有文件与目录（包括 in- 前缀目录和 in-backup.json）
	os.MkdirAll(filepath.Join(base, "in-progress"), 0o700)
	os.WriteFile(filepath.Join(base, "in-progress", "note.txt"), []byte("keep-1"), 0o600)
	os.WriteFile(filepath.Join(base, "in-backup.json"), []byte("keep-2"), 0o600)
	os.WriteFile(filepath.Join(base, "readme.txt"), []byte("keep-3"), 0o600)

	assertUserFilesIntact := func(stage string) {
		t.Helper()
		for rel, want := range map[string]string{
			"in-progress/note.txt": "keep-1",
			"in-backup.json":       "keep-2",
			"readme.txt":           "keep-3",
		} {
			got, err := os.ReadFile(filepath.Join(base, rel))
			if err != nil || string(got) != want {
				t.Fatalf("%s：%s 遭到改动：got=%q err=%v", stage, rel, got, err)
			}
		}
	}

	// 第一次迁入（token1）：创建 base/.dockhop-work/in-token1，写入加密包与解压数据后模拟失败。
	r1 := testRun(t, Deps{}, Options{})
	r1.opts.Link.Token = "token1"
	chk := &checked{}
	chk.d.Workdir = base
	pkg1 := &bundleFiles{}
	if err := r1.prepareWorkdir(chk, pkg1); err != nil {
		t.Fatal(err)
	}
	wantWorkdir1 := filepath.Join(base, ".dockhop-work", "in-token1")
	if pkg1.workdir != wantWorkdir1 {
		t.Fatalf("workdir = %q, want %q", pkg1.workdir, wantWorkdir1)
	}
	os.WriteFile(filepath.Join(pkg1.workdir, "bundle"), []byte("encrypted-bundle"), 0o600)
	os.MkdirAll(pkg1.dataDir, 0o700)
	os.WriteFile(filepath.Join(pkg1.dataDir, "plain"), []byte("decrypted"), 0o600)

	// 失败清理：只删 dataDir，保留加密下载包，保留用户文件。
	r1.cleanFiles(pkg1, false)
	if _, err := os.Stat(pkg1.dataDir); !os.IsNotExist(err) {
		t.Fatal("失败后应清理解密数据 dataDir")
	}
	if _, err := os.Stat(filepath.Join(pkg1.workdir, "bundle")); err != nil {
		t.Fatalf("失败后应保留加密下载包以便重试：%v", err)
	}
	assertUserFilesIntact("失败退出后")

	// 同链接重试（即使传的是带 .dockhop-work 的自动选盘路径）：不应嵌套，且继续复用加密包。
	chkAuto := &checked{}
	chkAuto.d.Workdir = filepath.Join(base, ".dockhop-work")
	pkgRetry := &bundleFiles{}
	if err := r1.prepareWorkdir(chkAuto, pkgRetry); err != nil {
		t.Fatal(err)
	}
	if pkgRetry.workdir != wantWorkdir1 {
		t.Fatalf("自动选盘路径不应重复嵌套：got %q, want %q", pkgRetry.workdir, wantWorkdir1)
	}
	if data, err := os.ReadFile(filepath.Join(pkgRetry.workdir, "bundle")); err != nil || string(data) != "encrypted-bundle" {
		t.Fatalf("同链接重试应复用已有加密下载包：data=%q err=%v", data, err)
	}
	// 上一任务结束释放外部工作区锁后，换新链接（token2）才能接管并回收旧任务 in-token1。
	r1.cleanFiles(pkgRetry, false)

	// 换新链接（token2）：只回收确认归属工作区里的旧任务 in-token1，绝不碰用户文件。
	r2 := testRun(t, Deps{}, Options{})
	r2.opts.Link.Token = "token2"
	pkg2 := &bundleFiles{}
	if err := r2.prepareWorkdir(chk, pkg2); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wantWorkdir1); !os.IsNotExist(err) {
		t.Fatal("换新链接时应回收旧任务 in-token1")
	}
	assertUserFilesIntact("换链接清理旧任务后")

	// 成功清理：删掉 in-token2 和 .dockhop-work，但保留用户父目录和用户文件。
	r2.cleanFiles(pkg2, true)
	if _, err := os.Stat(filepath.Join(base, ".dockhop-work")); !os.IsNotExist(err) {
		t.Fatal("成功后空的 .dockhop-work 应被清理")
	}
	assertUserFilesIntact("成功清理后")

	// 空的自定义父目录在成功后也必须保留，绝不删掉用户目录本身。
	emptyParent := t.TempDir()
	chkEmpty := &checked{}
	chkEmpty.d.Workdir = emptyParent
	pkgEmpty := &bundleFiles{}
	if err := r2.prepareWorkdir(chkEmpty, pkgEmpty); err != nil {
		t.Fatal(err)
	}
	r2.cleanFiles(pkgEmpty, true)
	if _, err := os.Stat(emptyParent); err != nil {
		t.Fatalf("成功后绝不能删除用户的空父目录：%v", err)
	}

	// 无法确认归属的已有 .dockhop-work：直接报错并保留原内容。
	unownedBase := t.TempDir()
	unownedWS := filepath.Join(unownedBase, ".dockhop-work")
	os.MkdirAll(filepath.Join(unownedWS, "in-other"), 0o700)
	os.WriteFile(filepath.Join(unownedWS, "in-other", "secret.txt"), []byte("mine"), 0o600)
	chkUnowned := &checked{}
	chkUnowned.d.Workdir = unownedBase
	if err := r2.prepareWorkdir(chkUnowned, &bundleFiles{}); err == nil {
		t.Fatal("无法确认归属的 .dockhop-work 应被拒绝")
	}
	if data, err := os.ReadFile(filepath.Join(unownedWS, "in-other", "secret.txt")); err != nil || string(data) != "mine" {
		t.Fatalf("拒绝时原目录内容必须完整保留：data=%q err=%v", data, err)
	}
}
