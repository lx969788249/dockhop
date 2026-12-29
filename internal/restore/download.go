package restore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 下载迁移包和要从旧服务器拿的镜像文件，用之前按迁移计划核对。下载的文件放在这次迁入的
// 工作目录里：失败时保留，用同一个链接重新迁入不用重新下载；换了新链接，旧的就删掉。

// 核对下载的文件时停下的两种情况（ui.Failure 的 Kind）。
var (
	errNoChecksums = errors.New("迁移计划里没有镜像文件的校验值")
	errMismatch    = errors.New("下载的文件和迁移计划里记的校验值对不上")
)

// dropStale 删掉以前的链接留下的下载和记录。失败时保留它们，是为了用同一个链接重新迁入时
// 不用重新下载、跳过已经迁入的；一个链接对应旧服务器上的一次迁出，换了新链接，旧的就用不上了。
func (r *run) dropStale() {
	keep := "in-" + r.opts.Link.Token
	dropStaleWorkDirs(r.defaultWorkBase(), keep)
	dropStaleStateFiles(filepath.Join(r.Home, "state"), keep)
}

func dropStaleWorkDirs(dir, keep string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), "in-") && e.Name() != keep {
			p := filepath.Join(dir, e.Name())
			if host.IsOwnedDir(p) {
				_ = os.RemoveAll(p)
			}
		}
	}
}

func dropStaleStateFiles(dir, keep string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			if name := strings.TrimSuffix(e.Name(), ".json"); strings.HasPrefix(name, "in-") && name != keep {
				p := filepath.Join(dir, e.Name())
				if isOwnedDoneStateFile(p) {
					_ = os.Remove(p)
				}
			}
		}
	}
}

func isOwnedDoneStateFile(path string) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return false
	}
	if _, hasContainers := raw["containers"]; !hasContainers {
		return false
	}
	var ds doneState
	return json.Unmarshal(b, &ds) == nil && len(ds.Containers) > 0
}

func (r *run) defaultWorkBase() string {
	return filepath.Join(r.Home, "work")
}

func (r *run) workBase(chk *checked) string {
	if chk.d.Workdir != "" && filepath.Clean(chk.d.Workdir) != filepath.Clean(r.defaultWorkBase()) {
		return host.WorkspaceRoot(chk.d.Workdir)
	}
	return r.defaultWorkBase()
}

func (r *run) unlockWorkdir() {
	if r.workLock != nil {
		r.workLock.Unlock()
		r.workLock = nil
	}
}

// cleanPlaintext 清理工作目录下所有解密后的临时明文目录与临时覆盖文件（包含 SIGKILL 强停可能遗留的 check-* / stage-*），
// 保留加密下载包以便同链接重试续传。
func cleanPlaintext(workdir string) error {
	var firstErr error
	remove := func(p string) {
		if err := os.RemoveAll(p); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	remove(filepath.Join(workdir, "data"))
	for _, pat := range []string{"check-*", "stage-*", "dockhop-override-*.yml"} {
		matches, _ := filepath.Glob(filepath.Join(workdir, pat))
		for _, m := range matches {
			remove(m)
		}
	}
	return firstErr
}

// prepareWorkdir 建这次迁入的工作目录（按链接里的下载口令起名：同一个链接重新迁入时接着用上次下载的），
// 记进 pkg。手动或自动换到外部目录时，只在 DockHop 自己创建并写入归属标记的 .dockhop-work 内操作，
// 先对外部工作区加锁再清理旧目录，绝不干扰正在使用同一外部工作区的其他迁入任务或用户父目录。
func (r *run) prepareWorkdir(chk *checked, pkg *bundleFiles) error {
	keep := "in-" + r.opts.Link.Token
	base := r.defaultWorkBase()
	r.unlockWorkdir()
	if chk.d.Workdir != "" && filepath.Clean(chk.d.Workdir) != filepath.Clean(base) {
		ws, err := host.PrepareOwnedWorkdir(chk.d.Workdir)
		if err != nil {
			return &ui.Failure{Reason: "无法准备工作目录 " + host.WorkspaceRoot(chk.d.Workdir), Err: err,
				Hint: "换一个空目录存放下载文件后重试"}
		}
		lock, err := host.TryLock(filepath.Join(ws, host.WorkdirLockName))
		if err != nil {
			return &ui.Failure{Reason: "工作目录 " + ws + " 正被另一个迁入任务占用", Err: err,
				Hint: "等待另一项迁入完成，或换用另一个外部下载目录后重试"}
		}
		r.workLock = lock
		base = ws
		dropStaleWorkDirs(base, keep)
	}
	pkg.workdir = filepath.Join(base, keep)
	pkg.dataDir = filepath.Join(pkg.workdir, "data")
	if err := host.MarkOwnedDir(pkg.workdir); err != nil {
		r.unlockWorkdir()
		return &ui.Failure{Reason: "无法创建工作目录 " + pkg.workdir, Err: err}
	}
	// 上次失败或强停留下的解密明文先全部删掉，重新解开（加密的下载文件保留，不用重新下载）。
	if err := cleanPlaintext(pkg.workdir); err != nil {
		r.unlockWorkdir()
		return &ui.Failure{Reason: "无法清理上次留下的明文文件 " + pkg.workdir, Err: err}
	}
	return nil
}

// download 按检查的结果（chk）下载迁移包和要从旧服务器拿的镜像文件，下到哪里记进 pkg。
func (r *run) download(ctx context.Context, chk *checked, pkg *bundleFiles) error {
	if err := r.checkSums(chk); err != nil {
		return err
	}
	if err := r.prepareWorkdir(chk, pkg); err != nil {
		return err
	}
	pkg.bundlePath = filepath.Join(pkg.workdir, "bundle")
	pkg.downloaded = true
	// 先下载要从旧服务器拿的镜像，最后下载迁移包：迁移包一下完，旧服务器就显示“正在迁入”。
	var parts []fetchPart
	for _, f := range chk.neededImages() {
		if chk.fromOldServer(f) {
			parts = append(parts, fetchPart{url: r.opts.Link.ImageURL(f.File), path: pkg.imagePath(f), size: f.Bytes})
		}
	}
	parts = append(parts, fetchPart{url: r.opts.Link.BundleURL(), path: pkg.bundlePath, size: chk.plan.Sizes.Bundle})
	return r.fetch(ctx, "下载迁移包", parts)
}

// dropDownload 删掉下载的迁移包：解开后发现重新运行也用不上它。
func (pkg *bundleFiles) dropDownload() {
	if pkg.downloaded {
		_ = os.Remove(pkg.bundlePath)
	}
}

// checkSums 确认可能要从旧服务器下载的镜像文件（从镜像仓库拉不下来时也会改从旧服务器下载），
// 迁移计划里都记着 SHA-256（见 verifyDownload）。1.1.6 之前的旧服务器没有记：同一次迁移的
// 镜像文件有好几个，被对调了也发现不了，不能用。迁移包只有一个，没有可以对调的，没记时照常用。
func (r *run) checkSums(chk *checked) error {
	for _, f := range chk.neededImages() {
		if chk.images[f.File].local == "" && f.SHA256 == "" {
			return &ui.Failure{Kind: errNoChecksums, Reason: "旧服务器上的 DockHop 是 1.1.6 之前的版本，迁移计划里没有镜像文件的校验值，" +
				"没法确认下载的镜像没有被调换（还没有下载或改动任何东西）",
				Hint: "在旧服务器上结束这次迁出，重新运行一行命令迁出（会用最新版），再用新的链接迁入"}
		}
	}
	return nil
}

func (r *run) recordSum(path, sum string) {
	if sum == "" {
		delete(r.sums, path)
		return
	}
	if r.sums == nil {
		r.sums = map[string]string{}
	}
	r.sums[path] = sum
}

// verifyDownload 在用下载的文件之前，按迁移计划（经过认证）里记的 SHA-256 确认它就是旧服务器
// 上的那个文件：同一次迁移的文件都用同一把密钥加密，网络上的设备把两个文件对调，解密也
// 发现不了。对不上时删掉它，重新运行时会重新下载。没有记录时不检查（见 checkSums）。
// 若文件是本次刚从头下载完的，直接复核边写盘边算出的摘要，避免大文件再全盘重读一遍。
func (r *run) verifyDownload(path, want, what string) error {
	if want == "" {
		return nil
	}
	got := r.sums[path]
	if got == "" {
		var err error
		got, err = fileSHA256(path)
		if err != nil {
			return &ui.Failure{Reason: "读不了下载的" + what + " " + path, Err: err}
		}
	}
	return r.checkSum(path, got, want, what)
}

func (r *run) checkSum(path, got, want, what string) error {
	if got == want {
		return nil
	}
	delete(r.sums, path)
	_ = os.Remove(path)
	return &ui.Failure{Kind: errMismatch, Reason: "下载的" + what + "和旧服务器上的对不上（可能在网络上被改动过），已删除",
		Hint: "重新运行迁入，会重新下载；如果再次出现，检查两台服务器之间的网络"}
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// cleanFiles 删除工作文件：成功时全部删除；失败时清理全部解密明文与临时目录（含 check-*/stage-*），
// 保留加密的下载文件以便同链接重试。外部工作区只在释放锁且确认为 DockHop 归属并已清空时删除 .dockhop-work 自身。
func (r *run) cleanFiles(pkg *bundleFiles, success bool) {
	defer r.unlockWorkdir()
	if pkg.workdir == "" {
		return
	}
	_ = cleanPlaintext(pkg.workdir)
	if success {
		if err := os.RemoveAll(pkg.workdir); err != nil {
			r.Screen.Warn("临时文件没能删除，请手动删除：%s", pkg.workdir)
		} else if parent := filepath.Dir(pkg.workdir); filepath.Clean(parent) != filepath.Clean(r.defaultWorkBase()) {
			r.unlockWorkdir()
			host.RemoveOwnedWorkdirIfEmpty(parent)
		}
	}
}
