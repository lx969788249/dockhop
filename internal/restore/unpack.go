package restore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/compose"
	"github.com/lx969788249/dockhop/internal/crypto"
	"github.com/lx969788249/dockhop/internal/preflight"
	"github.com/lx969788249/dockhop/internal/spec"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 解开迁移包，在改动任何东西之前检查里面的每一份数据：路径越没越界、有没有通过软链接写到
// 别处、会不会盖住 DockHop 自己的目录，Compose 项目的配置读不读得懂。内容有问题的迁移包重新
// 下载也用不上，直接删掉。

// unpack 解密、解开迁移包，并在改动任何东西之前检查里面的每一份数据。返回这一步的摘要。
// 复用本地文件或多路分片下载没有流式摘要时，在 bundle.Extract 的同一遍顺序读盘中同步计算
// SHA-256，避免大迁移包先整盘读一遍核对、再整盘读一遍解包。
func (r *run) unpack(ctx context.Context, chk *checked, pkg *bundleFiles) (string, error) {
	want := chk.plan.BundleSHA256
	if want != "" && r.sums[pkg.bundlePath] != "" {
		if err := r.verifyDownload(pkg.bundlePath, want, "迁移包"); err != nil {
			return "", err
		}
		want = "" // 已命中本次单连接流式摘要，解包时无需再算一遍
	}
	size, err := r.extractBundle(ctx, pkg, want)
	if err != nil {
		_ = os.RemoveAll(pkg.dataDir)
		return "", r.unpackError(ctx, chk, pkg, err)
	}
	m, err := bundle.ReadManifest(pkg.dataDir)
	if err != nil {
		return "", err
	}
	pkg.m = m
	if err := r.scan(pkg); err != nil {
		return "", r.badBundle(chk, pkg, err)
	}
	if is := r.homeClash(pkg); is != nil {
		pkg.dropDownload()
		return "", &ui.Failure{Reason: is.Title, Hint: is.Hint}
	}
	if err := ctx.Err(); err != nil {
		_ = os.RemoveAll(pkg.dataDir)
		return "", err
	}
	return fmt.Sprintf("%s · 校验通过", ui.HumanBytes(size)), nil
}

func (r *run) extractBundle(ctx context.Context, pkg *bundleFiles, want string) (size int64, err error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	f, err := os.Open(pkg.bundlePath)
	if err != nil {
		return 0, &ui.Failure{Reason: "打不开迁移包 " + pkg.bundlePath, Err: err}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, &ui.Failure{Reason: "读不到迁移包信息 " + pkg.bundlePath, Err: err}
	}
	size = st.Size()
	cr := &ctxReader{ctx: ctx, r: f}
	var src io.Reader = cr
	var sum hash.Hash
	if want != "" {
		sum = sha256.New()
		src = io.TeeReader(cr, sum)
	}
	p := r.Screen.StartProgress("校验并解开", size, "")
	defer func() { p.Done(err) }()
	err = bundle.Extract(src, r.opts.Link, pkg.dataDir, p)
	if cerr := ctx.Err(); cerr != nil {
		return 0, cerr
	}
	var gotSum string
	var sumErr error
	if sum != nil && (err == nil || isBundleContentErr(err)) {
		// tar 在结束块处返回 EOF 时，文件尾可能还剩少量未读字节（压缩/加密尾块或被篡改附加内容），补读完再算整文件摘要。
		_, sumErr = io.Copy(sum, cr)
		gotSum = hex.EncodeToString(sum.Sum(nil))
	}
	if cerr := ctx.Err(); cerr != nil {
		return 0, cerr
	}
	if sum != nil {
		if err == nil {
			if sumErr != nil {
				return 0, &ui.Failure{Reason: "读不了下载的迁移包 " + pkg.bundlePath, Err: sumErr}
			}
			err = r.checkSum(pkg.bundlePath, gotSum, want, "迁移包")
		} else if sumErr == nil && gotSum != "" {
			if merr := r.checkSum(pkg.bundlePath, gotSum, want, "迁移包"); merr != nil {
				err = merr
			}
		}
	}
	return size, err
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func isBundleContentErr(err error) bool {
	return errors.Is(err, crypto.ErrWrongKey) || errors.Is(err, crypto.ErrCorrupted) || errors.Is(err, bundle.ErrUnsafe)
}

func (r *run) unpackError(ctx context.Context, chk *checked, pkg *bundleFiles, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var fl *ui.Failure
	if errors.Is(err, errMismatch) || errors.As(err, &fl) {
		return err
	}
	switch {
	case errors.Is(err, crypto.ErrWrongKey):
		return err
	case errors.Is(err, crypto.ErrCorrupted), errors.Is(err, bundle.ErrUnsafe):
		return r.badBundle(chk, pkg, err)
	default:
		return &ui.Failure{Reason: "解开迁移包失败", Err: err, Hint: "执行 df -h 检查磁盘空间"}
	}
}

// badBundle 报告迁移包里的内容有问题（解不开，或者有不合规的内容）。下载的文件重新运行也用不上，删掉。
// 解密时每一段都经过认证：能解开、只是内容不合规的，就是旧服务器打包的内容；解密发现被改坏的，
// 迁移计划记了 SHA-256 并且核对过，说明旧服务器上的文件本身就坏了。这些重新下载还是一样，只能
// 在旧服务器重新迁出。只有旧版本的计划没有记 SHA-256 时，被改坏才可能是下载时出的错，先重新下载
// （errRedownload）。
func (r *run) badBundle(chk *checked, pkg *bundleFiles, err error) error {
	pkg.dropDownload()
	if pkg.downloaded && errors.Is(err, crypto.ErrCorrupted) && chk.plan.BundleSHA256 == "" {
		return &ui.Failure{Kind: errRedownload, Err: err,
			Hint: "已删除下载的文件，重新运行即可重新下载；如果再次出现，请在旧服务器重新运行迁出"}
	}
	return &ui.Failure{Err: err, Hint: "在旧服务器重新运行迁出"}
}

// errRedownload 表示迁移包解不开可能是下载时出的错，重新运行会重新下载（见 badBundle）。
var errRedownload = errors.New("下载的迁移包可能坏了")

// homeClash 按迁移包里实际要写的目录，再确认一遍不会盖住 DockHop 自己的目录（和迁入前检查同一条规则）。
// 这是新服务器上的设置问题；换了 DOCKHOP_HOME，下载的文件也会放到别处，这里下载的同样用不上。
func (r *run) homeClash(pkg *bundleFiles) *preflight.Issue {
	for _, b := range pkg.m.Binds {
		paths := []string{b.Path}
		for _, l := range b.AllLinks() {
			paths = append(paths, l.Link)
		}
		for _, p := range paths {
			if is := preflight.HomeClash(p, r.Home); is != nil {
				return is
			}
		}
	}
	return nil
}

// missingIn 表示报错 msg 提到了 dir 下面一个不存在的路径。
func missingIn(msg, dir string) bool {
	for _, path := range regexp.MustCompile(regexp.QuoteMeta(dir)+`/[^\s"':,]+`).FindAllString(msg, -1) {
		if _, err := os.Lstat(path); err != nil {
			return true
		}
	}
	return false
}

// missingOutside 表示 config -q 的报错提到的是检查临时目录里本来就没有的文件（迁入时会一起
// 放回去，或者本来就在挂载目录里）：临时目录（及其上级 workdir）里不存在的路径、原路径里的项目/
// 外部/跳过文件，以及外部/跳过文件相对项目目录的 ../ 路径落到临时目录外面之后的位置。
func missingOutside(msg string, p bundle.Project, stage string) bool {
	if missingIn(msg, stage) || missingIn(msg, filepath.Dir(stage)) || strings.Contains(msg, p.WorkingDir+"/") {
		return true
	}
	for _, path := range append(append([]string(nil), p.Outside...), p.Skipped...) {
		if strings.Contains(msg, path) {
			return true
		}
		if rel, err := filepath.Rel(p.WorkingDir, path); err == nil {
			mapped := filepath.Clean(filepath.Join(stage, rel))
			if _, err := os.Lstat(mapped); err != nil {
				if strings.Contains(msg, mapped) {
					return true
				}
			} else if missingIn(msg, mapped) {
				return true
			}
		}
	}
	return false
}

// checkArchive 扫描单条 tar 归档流的安全与完整性，并在清单附带 ArchiveStats 时核对条目数、文件数、字节数与流 SHA-256。
func checkArchive(dataDir, prefix string, parts int, what string, want *bundle.ArchiveStats, progress io.Writer, roots ...string) error {
	rc := bundle.OpenStream(dataDir, prefix, parts)
	defer rc.Close()
	var src io.Reader = rc
	if progress != nil {
		src = io.TeeReader(rc, progress)
	}
	got, err := bundle.ScanArchiveWithStats(src, roots...)
	if err != nil {
		return fmt.Errorf("%s的数据有问题，已拒绝迁入（还没有改动任何东西）：%v", what, err)
	}
	if want == nil || want.Equal(got) {
		return nil
	}
	if want.Entries == got.Entries && want.Files == got.Files && want.FileBytes == got.FileBytes {
		return fmt.Errorf("%s的数据校验和与源端清单不一致，已拒绝迁入（还没有改动任何东西）", what)
	}
	return fmt.Errorf("%s的数据清点与源端清单不一致（期望 %d 项/%d 个文件/%d 字节，实际 %d 项/%d 个文件/%d 字节），已拒绝迁入（还没有改动任何东西）",
		what, want.Entries, want.Files, want.FileBytes, got.Entries, got.Files, got.FileBytes)
}

func scanTotal(m *bundle.Manifest) int64 {
	var n int64
	for _, v := range m.Volumes {
		n += v.Bytes
	}
	for _, c := range m.Containers {
		if c.Changes != nil {
			n += c.Changes.Bytes
		}
	}
	for _, b := range m.Binds {
		n += b.Bytes
	}
	return n
}

// scan 检查迁移包里所有的卷、目录和 Compose 文件（路径是否越界、有没有通过软链接
// 写到别处，以及与源端打包时记录的清点摘要与校验和是否一致）。
func (r *run) scan(pkg *bundleFiles) (err error) {
	prog := r.Screen.StartProgress("安全校验", scanTotal(pkg.m), "")
	defer func() { prog.Done(err) }()
	for _, f := range pkg.m.ImageFiles {
		if !validImageFileName(f.File) {
			return fmt.Errorf("迁移包清单里的镜像文件名不对：%q", f.File)
		}
	}
	for _, v := range pkg.m.Volumes {
		if err := checkArchive(pkg.dataDir, "volumes/"+v.Name, v.Parts, "数据卷 "+v.Name+" ", v.Stats, prog, "dockhop-data"); err != nil {
			return err
		}
	}
	for _, c := range pkg.m.Containers {
		if c.Changes == nil {
			continue
		}
		for _, p := range append(append(append([]string(nil), c.Changes.Paths...), c.Changes.Dirs...), c.Changes.Deleted...) {
			if !filepath.IsAbs(p) || filepath.Clean(p) == "/" || strings.Contains(p, "..") {
				return fmt.Errorf("容器 %s 里改动的路径不对：%q", c.Name, p)
			}
		}
		if len(c.Changes.Paths)+len(c.Changes.Dirs) > 0 {
			rc := bundle.OpenStream(pkg.dataDir, "changes/"+c.Name, c.Changes.Parts)
			err := bundle.ScanChangesWithDirs(io.TeeReader(rc, prog), c.Changes.Paths, c.Changes.Dirs)
			rc.Close()
			if err != nil {
				return fmt.Errorf("容器 %s 里改动的数据有问题，已拒绝迁入（还没有改动任何东西）：%v", c.Name, err)
			}
		}
	}
	for _, b := range pkg.m.Binds {
		if !filepath.IsAbs(b.Path) || b.Path == "/" {
			return fmt.Errorf("迁移包里的目录路径不对：%q", b.Path)
		}
		if err := checkArchive(pkg.dataDir, "binds/"+b.ID, b.Parts, "目录 "+b.Path+" ", b.Stats, prog, strings.TrimPrefix(b.Path, "/")); err != nil {
			return err
		}
		for _, l := range b.AllLinks() {
			if !filepath.IsAbs(l.Link) || filepath.Clean(l.Link) != l.Link || l.Link == "/" || spec.IsSystemPrefix(l.Link) || !spec.Within(l.Target, b.Path) {
				return fmt.Errorf("迁移包里目录 %s 的软链接不对：%q → %q", b.Path, l.Link, l.Target)
			}
		}
	}
	for _, p := range pkg.m.Projects {
		if !filepath.IsAbs(p.WorkingDir) || spec.IsSystemPrefix(p.WorkingDir) {
			return fmt.Errorf("迁移包里 Compose 项目 %s 的目录不对：%q", p.Name, p.WorkingDir)
		}
		if p.DirParts > 0 {
			if err := checkArchive(pkg.dataDir, "compose/"+p.Name+"/dir", p.DirParts, "Compose 项目 "+p.Name+" ", nil, prog); err != nil {
				return err
			}
		}
		if p.CheckParts > 0 {
			if err := checkArchive(pkg.dataDir, "compose/"+p.Name+"/check", p.CheckParts, "Compose 项目 "+p.Name+" 的配置文件", nil, prog); err != nil {
				return err
			}
		}
		if p.OutParts > 0 {
			roots := make([]string, len(p.Outside))
			for i, o := range p.Outside {
				if !filepath.IsAbs(o) || spec.IsSystemPrefix(o) {
					return fmt.Errorf("迁移包里 Compose 项目 %s 引用的路径不对：%q", p.Name, o)
				}
				roots[i] = strings.TrimPrefix(o, "/")
			}
			if err := checkArchive(pkg.dataDir, "compose/"+p.Name+"/outside", p.OutParts, "Compose 项目 "+p.Name+" 引用的文件", nil, prog, roots...); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkCompose 在改动新服务器之前，用新服务器上的 docker compose 把要迁入的每个 Compose 项目（decide
// 定下的）的配置文件读一遍。老版本读不懂新写法时在这里就停下，不用等到替换掉已有的服务、写完
// 数据之后才发现。
func (r *run) checkCompose(ctx context.Context, tool *compose.Tool, pkg *bundleFiles, sc *scope) error {
	s := r.Screen
	if len(sc.projects) == 0 {
		return nil
	}
	if tool == nil {
		return &ui.Failure{Reason: "新服务器没有安装 Docker Compose，没法启动 Compose 项目（还没有改动新服务器）",
			Hint: "安装 Docker Compose（Docker 官方源的 docker-compose-plugin）后重新运行，迁移包已经下载好，不用重新下载"}
	}
	for _, p := range sc.projects {
		s.Note("检查 Compose 项目 " + p.Name + " 的配置文件")
		if err := r.checkProject(ctx, tool, pkg, sc, p); err != nil {
			var f *ui.Failure
			if errors.As(err, &f) {
				return f
			}
			hint := "检查这个项目的配置文件在新服务器的 docker compose " + tool.Version + " 上能不能用"
			if tool.Legacy() {
				hint = legacyHint(tool)
			}
			var ce *composeCheckError
			if errors.As(err, &ce) {
				return &ui.Failure{Reason: "新服务器上的 docker compose 读不懂 Compose 项目 " + p.Name + " 的配置文件（还没有改动新服务器）",
					Local: ce.detail, Hint: hint}
			}
			return &ui.Failure{Reason: "新服务器上的 docker compose 读不懂 Compose 项目 " + p.Name + " 的配置文件（还没有改动新服务器）", Err: err,
				Hint: hint}
		}
	}
	return nil
}

// composeCheckError 把 docker compose config 的原始报错行放进仅本地显示字段，避免 .env 里的敏感值随脱敏日志上传。
type composeCheckError struct{ detail string }

func (e *composeCheckError) Error() string { return e.detail }

// checkProject 把项目目录解到临时目录里，执行 docker compose config -q，并核对配置里声明的命名卷
// 是否与旧服务器运行容器的实际挂载一致。引用了项目目录以外的文件、或者用绝对路径引用文件时，临时目录里
// 没有这些文件，相关的报错不算数。
func (r *run) checkProject(ctx context.Context, tool *compose.Tool, pkg *bundleFiles, sc *scope, p bundle.Project) error {
	files := p.ConfigArgs
	if len(files) == 0 {
		files = p.ConfigFiles
	}
	// 检查用的项目文件：整个项目目录；项目目录随某个挂载目录迁移时，是单独打包的配置文件。
	stream, parts := "dir", p.DirParts
	if parts == 0 {
		stream, parts = "check", p.CheckParts
	}
	if parts == 0 {
		// v1.1.5 及以前的迁移包没有单独打包配置文件：项目文件都在挂载目录里，这里拿不到。
		r.Log.Printf("Compose 项目 %s 的文件随挂载目录迁移，迁移包里没有单独的配置文件，跳过检查", p.Name)
		return nil
	}
	stageRoot := filepath.Join(pkg.workdir, "check-"+p.Name)
	_ = os.RemoveAll(stageRoot)
	stage := stageRoot
	mapWork, mapStage := p.WorkingDir, stageRoot
	if cleanWork := filepath.Clean(p.WorkingDir); filepath.IsAbs(cleanWork) && cleanWork != "/" {
		// 在 stageRoot 下镜像原始绝对路径层级，这样 ../shared/secret.txt 等向上相对路径也能还原回原宿主机路径。
		stage = filepath.Join(stageRoot, strings.TrimPrefix(cleanWork, "/"))
		mapWork, mapStage = "/", stageRoot
	}
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return nil
	}
	defer os.RemoveAll(stageRoot)
	rc := bundle.OpenStream(pkg.dataDir, "compose/"+p.Name+"/"+stream, parts)
	_, err := bundle.ExtractTree(rc, stage)
	rc.Close()
	if err != nil {
		r.Log.Printf("没能解开 Compose 项目 %s 的文件来检查：%v", p.Name, err)
		return nil
	}
	args, outPath := stagePaths(files, p.WorkingDir, stage)
	if outPath != "" {
		r.Log.Printf("Compose 项目 %s 的配置文件 %s 不在项目目录里，跳过检查", p.Name, outPath)
		return nil
	}
	envArgs, outEnv := stagePaths(p.EnvFiles, p.WorkingDir, stage)
	if outEnv != "" {
		r.Log.Printf("Compose 项目 %s 的环境文件 %s 不在项目目录里，跳过检查", p.Name, outEnv)
		return nil
	}
	stageProj := compose.Project{Name: p.Name, WorkingDir: stage, Files: args, EnvFiles: envArgs}
	err = tool.Exec(ctx, stageProj, r.Log.LocalPrintf, "config", "-q")
	if err == nil {
		if services, serr := tool.Services(ctx, stageProj); serr == nil && services != nil {
			return checkProjectMountsAt(p.Name, mapWork, mapStage, services, sc.items)
		} else if serr != nil {
			r.Log.LocalPrintf("检查 Compose 项目 %s 挂载声明时读不出配置：%v", p.Name, serr)
		}
		return nil
	}
	// 只检查新服务器的 Compose 读不读得懂配置；报错说的是检查时手边没有的文件（迁入时会和
	// 项目一起放回去，或者本来就在挂载目录里）的，不算数。
	msg := err.Error()
	if missingOutside(msg, p, stage) {
		r.Log.Printf("检查 Compose 项目 %s 时的报错涉及临时目录里没有的文件，不算数", p.Name)
		return nil
	}
	detail := strings.TrimPrefix(msg, "config -q 失败：")
	var ce *compose.ExecError
	if errors.As(err, &ce) && ce.Detail != "" {
		detail = ce.Detail
	}
	detail = strings.ReplaceAll(detail, stage, p.WorkingDir)
	return &composeCheckError{detail: strings.ReplaceAll(detail, stageRoot, "")}
}

// checkProjectMounts 核对 Compose 配置展开的挂载声明是否与旧服务器运行容器的实际挂载一致。
func checkProjectMounts(project string, services map[string]compose.Service, items []*citem) error {
	return checkProjectMountsAt(project, "", "", services, items)
}

// checkProjectMountsAt 复用 spec.CompareMounts 双向核对 Compose 展开后的挂载声明与运行容器实际挂载是否一致。
func checkProjectMountsAt(project, workDir, stageDir string, services map[string]compose.Service, items []*citem) error {
	for _, it := range items {
		if it.m.Project != project || it.c == nil {
			continue
		}
		svc, ok := services[it.m.Service]
		if !ok {
			continue
		}
		mismatches := spec.CompareMounts(
			spec.ContainerMounts(it.c),
			spec.ComposeMounts(svc.Mounts(), workDir, stageDir),
			spec.MountCompareOpts{
				IgnoreMissingAnon: true,
				SkipRemoved:       len(it.c.HostConfig.VolumesFrom) > 0,
			},
		)
		if len(mismatches) > 0 {
			return driftFailure(project, it.m.Service, mismatches[0].Target, mismatches[0].Detail)
		}
	}
	return nil
}

func driftFailure(project, service, dest, detail string) error {
	return &ui.Failure{
		Reason: fmt.Sprintf("Compose 项目 %s 的服务 %s 在 %s 处配置和运行中的容器不一致：%s", project, service, dest, detail),
		Hint:   "请先在旧服务器让运行中的容器与 Compose 文件一致（docker compose up -d），或清理目标项目目录残留的 .env 文件后重新迁移",
	}
}

// stagePaths 把 paths（绝对路径或相对于 workingDir）映射到临时目录 stage 下；有路径不在 workingDir
// 里面时返回那个路径，表示无法在临时目录里单独检查。
func stagePaths(paths []string, workingDir, stage string) ([]string, string) {
	var out []string
	for _, f := range paths {
		orig := f
		if filepath.IsAbs(f) {
			if !spec.Within(f, workingDir) {
				return nil, orig
			}
			f, _ = filepath.Rel(workingDir, f)
		}
		f = filepath.Join(stage, f)
		if !spec.Within(f, stage) {
			return nil, orig
		}
		out = append(out, f)
	}
	return out, ""
}

func legacyHint(tool *compose.Tool) string {
	return "新服务器的 docker-compose " + tool.Version + " 是老版本，可能读不懂这个项目配置文件里的新写法。" +
		"安装新版 Docker Compose（Docker 官方源的 docker-compose-plugin，或者把 GitHub 上下载的 docker-compose 放到 " +
		"/usr/local/lib/docker/cli-plugins/）后重新运行，迁移包已经下载好，不用重新下载"
}
