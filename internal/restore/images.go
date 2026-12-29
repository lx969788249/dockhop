package restore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/crypto"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/preflight"
	"github.com/lx969788249/dockhop/internal/transfer"
	"github.com/lx969788249/dockhop/internal/ui"
)

// ---------- 镜像从哪里来 ----------
//
// 迁移包格式版本 2 起，每个镜像单独成一个文件，由旧服务器的下载服务提供（见 bundle.ImageFile）。
// 新服务器在下载之前逐个决定：本机已经有一模一样的镜像就直接用；能从镜像仓库（或本机配置的
// 镜像加速）按摘要拉到一模一样的镜像就自己拉；都不行才从旧服务器下载。拉取失败、卡住或太慢时
// 自动改从旧服务器下载。按摘要拉到的一定是同一个镜像，和从旧服务器传过来的完全一样；容器里
// 改过的文件不在镜像里，照旧从旧服务器传。这些都不显示在屏幕上，只写进日志。

// imageSource 是一个镜像文件对应的镜像从哪里来；两项都没有表示从旧服务器下载。
type imageSource struct {
	local string // 本机已经有一模一样的镜像：它在本机的 ID
	pull  bool   // 能从镜像仓库按摘要拉到
}

const (
	// pullCheckTimeout 是查询一个镜像能不能拉到最多等多久（只查询、不下载）。
	pullCheckTimeout = 15 * time.Second
	// 拉取在 pullWindow 里进展不到 pullMinBytes（下载和解压合起来）就算卡住或太慢，
	// 放弃拉取，改从旧服务器下载：一分钟不到 3MB，约 50KB/s（测试时可以改短，见 testpoint.Settings）。
	pullWindow   = time.Minute
	pullMinBytes = int64(3 << 20)
)

// decideImages 决定迁移计划里每个镜像文件从哪里来（镜像文件 → 来处，从旧服务器下载的不在里面）。查询镜像
// 仓库同时进行：连不上镜像仓库时也只多等一次超时。
func (r *run) decideImages(ctx context.Context, files []bundle.ImageFile) map[string]imageSource {
	images := map[string]imageSource{}
	// 向镜像仓库的查询同时进行，各自只写自己那一格，全部查完再填表。
	pullable := make([]bool, len(files))
	var wg sync.WaitGroup
	for i, f := range files {
		names := strings.Join(f.Refs, "、")
		if id := r.localImage(ctx, f); id != "" {
			images[f.File] = imageSource{local: id}
			r.Log.Printf("镜像 %s：本机已经有一模一样的，直接用", names)
			continue
		}
		if f.Pull == "" {
			r.Log.Printf("镜像 %s：没有仓库摘要（自己构建或导入的），从旧服务器下载", names)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, cancel := context.WithTimeout(ctx, pullCheckTimeout)
			err := r.Docker.DistributionInspect(c, f.Pull)
			cancel()
			if err != nil {
				r.Log.Printf("镜像 %s：镜像仓库里查不到 %s（%v），从旧服务器下载", names, f.Pull, err)
				return
			}
			pullable[i] = true
			r.Log.Printf("镜像 %s：从镜像仓库按摘要拉取 %s", names, f.Pull)
		}()
	}
	wg.Wait()
	for i, f := range files {
		if pullable[i] {
			images[f.File] = imageSource{pull: true}
		}
	}
	return images
}

// localImage 返回本机上和 f 完全一致（ID/配置摘要与目标平台均匹配）的镜像 ID；
// 多平台索引摘要若在本机解析出不同平台或不同配置变体，绝不复用，回退走源端导出镜像。
func (r *run) localImage(ctx context.Context, f bundle.ImageFile) string {
	for _, ref := range []string{f.ID, f.ConfigID, f.Pull} {
		if ref == "" {
			continue
		}
		if img, err := r.Docker.InspectImage(ctx, ref); err == nil && sameImage(f, img) {
			return img.ID
		}
	}
	return ""
}

// sameImage 核对目标引擎上的镜像 img 是否与源端记录的 f 是同一份具体镜像（而不仅是共享同一个多平台索引）：
//   - 若记录了平台且目标镜像也带平台字段，平台必须一致；
//   - 若目标镜像 ID 等于源端 ID 或配置摘要 ConfigID，确认一致；
//   - 兼容 classic → containerd 跨存储：若目标引擎返回的是 f.Pull 的索引摘要，还必须确认平台严格一致才接受。
func sameImage(f bundle.ImageFile, img *docker.Image) bool {
	if img == nil {
		return false
	}
	if f.Platform != "" {
		if got := img.Platform(); got != "" && got != f.Platform {
			return false
		}
	}
	if f.ID == "" && f.ConfigID == "" {
		return true
	}
	if (f.ID != "" && img.ID == f.ID) || (f.ConfigID != "" && img.ID == f.ConfigID) {
		return true
	}
	if d := pullDigest(f.Pull); d != "" && img.ID == d && f.Platform != "" && img.Platform() == f.Platform {
		return true
	}
	return false
}

func pullDigest(ref string) string {
	if _, d, ok := strings.Cut(ref, "@"); ok && strings.HasPrefix(d, "sha256:") {
		return d
	}
	return ""
}

// fromOldServer 表示这个镜像文件要从旧服务器下载。
func (chk *checked) fromOldServer(f bundle.ImageFile) bool {
	src := chk.images[f.File]
	return src.local == "" && !src.pull
}

// needsImage 表示镜像文件 f 是否会被未跳过的容器用到。含 dockhop-image: 引用的旧版本镜像
// 在解包前看不出对应哪个容器，保守保留到解包后按 ImageID 精确筛选。
func (chk *checked) needsImage(f bundle.ImageFile) bool {
	if chk == nil || chk.plan == nil || len(chk.plan.Containers) == 0 {
		return true
	}
	for _, ref := range f.Refs {
		if strings.HasPrefix(ref, "dockhop-image:") {
			return true
		}
	}
	for _, c := range chk.plan.Containers {
		if chk.d.SkippedContainer(c) {
			continue
		}
		want := fullTag(c.Image)
		for _, ref := range f.Refs {
			if want == fullTag(ref) {
				return true
			}
		}
	}
	return false
}

// neededImages 返回迁移计划里未跳过容器需要用到的镜像文件。
func (chk *checked) neededImages() []bundle.ImageFile {
	var out []bundle.ImageFile
	for _, f := range chk.plan.Images {
		if chk.needsImage(f) {
			out = append(out, f)
		}
	}
	return out
}

// validImageFileName 校验镜像文件名仅为单段安全文件名，防止路径穿越写到工作目录外。
func validImageFileName(name string) bool {
	return name != "" && !strings.ContainsAny(name, `/\`) && bundle.ValidName(name)
}

// imagePath 是镜像文件 f 下载到的地方：这次迁入的工作目录里。
func (pkg *bundleFiles) imagePath(f bundle.ImageFile) string {
	return filepath.Join(pkg.workdir, "images", f.File)
}

// fetchPart 是一轮下载里的一个文件。
type fetchPart struct {
	url, path string
	size      int64 // 0 表示事先不知道
}

// fetch 从旧服务器依次下载几个文件，显示一条总的进度；旧服务器也按这一轮的总大小显示进度。
// 文件已经有一部分时从断点继续。
func (r *run) fetch(ctx context.Context, label string, parts []fetchPart) error {
	s := r.Screen
	var total int64
	for _, p := range parts {
		total += p.size
	}
	p := s.StartProgress(label, total, "下载停住了：网络可能断开了，会自动从断点继续")
	var before int64
	for _, part := range parts {
		if err := os.MkdirAll(filepath.Dir(part.path), 0o700); err != nil {
			p.Done(err)
			return &ui.Failure{Reason: "无法创建下载目录", Err: err}
		}
		r.recordSum(part.path, "")
		first := true
		sum, err := r.client().DownloadWithHash(ctx, transfer.Part{URL: part.url, Size: part.size, Before: before, Total: total}, part.path,
			func(done, all int64) {
				if total == 0 && all > 0 {
					p.SetTotal(before + all)
				}
				if first {
					first = false
					if done > 0 {
						p.SetBase(before + done)
						return
					}
				}
				p.Set(before + done)
			})
		if err != nil {
			p.Done(err)
			var ce *transfer.ConnError
			if errors.As(err, &ce) {
				return &ui.Failure{Reason: ce.Reason, Hint: ce.Hint}
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &ui.Failure{Reason: label + "失败", Err: err, Hint: "检查两台服务器之间的网络后重新运行，会从断点继续"}
		}
		r.recordSum(part.path, sum)
		if st, err := os.Stat(part.path); err == nil {
			before += st.Size()
		}
	}
	p.Done(nil)
	return nil
}

// loadImageFiles 让每个需要的镜像都在这台服务器上就位：本机已有的加上原来的名字；能拉到的从镜像
// 仓库拉；其余的用从旧服务器下载的文件加载。只被跳过的容器用到的镜像跳过不加载。
func (r *migrate) loadImageFiles(ctx context.Context) error {
	var files []bundle.ImageFile
	for _, f := range r.pkg.m.ImageFiles {
		if r.usesImage(f.ID, f.Refs...) {
			files = append(files, f)
		}
	}
	for i, f := range files {
		label := ""
		if len(f.Refs) > 0 {
			label = ui.ShortImage(f.Refs[0])
		}
		if len(files) > 1 {
			label = strings.TrimSpace(fmt.Sprintf("%d/%d %s", i+1, len(files), label))
		}
		src := r.chk.images[f.File]
		// 不管从哪里来，最后都会给它加上原来的名字（加载的文件里也带着这些名字）。
		for _, ref := range f.Refs {
			r.in(r.imageKey(f.ID, ref))
			if err := r.noteTag(ctx, ref); err != nil {
				return err
			}
		}
		var err error
		switch {
		case src.local != "":
			err = r.tagRefs(ctx, src.local, f)
		case src.pull:
			err = r.pullImage(ctx, label, f)
		default:
			err = r.loadImageFile(ctx, label, f)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// pullImage 从镜像仓库按摘要拉取 f，再加上原来的名字。拉取失败、卡住或太慢时改从旧服务器
// 下载：旧服务器的下载服务一直开到迁入成功。
func (r *migrate) pullImage(ctx context.Context, label string, f bundle.ImageFile) error {
	p := r.Screen.StartProgress(label, 0, "")
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var activity atomic.Int64
	var tooSlow atomic.Bool
	window, least := cmp.Or(r.Test.PullWindow, pullWindow), cmp.Or(r.Test.PullMinBytes, pullMinBytes)
	go func() {
		t := time.NewTicker(window / 12)
		defer t.Stop()
		last, since := int64(0), time.Now()
		for {
			select {
			case <-pctx.Done():
				return
			case <-t.C:
			}
			if time.Since(since) < window {
				continue
			}
			n := activity.Load()
			if n-last < least {
				tooSlow.Store(true)
				cancel()
				return
			}
			last, since = n, time.Now()
		}
	}()
	err := r.Docker.PullImagePlatform(pctx, f.Pull, f.Platform, func(downloaded, active int64) {
		p.Set(downloaded)
		activity.Store(active)
	})
	p.Done(err)
	if err == nil {
		for _, ref := range []string{f.ID, f.ConfigID, f.Pull} {
			if ref == "" {
				continue
			}
			if img, ierr := r.Docker.InspectImage(ctx, ref); ierr == nil && sameImage(f, img) {
				return r.tagRefs(ctx, img.ID, f)
			}
		}
		err = fmt.Errorf("按摘要拉取到的镜像与源端版本或平台（%s）不一致", f.Platform)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if tooSlow.Load() {
		err = fmt.Errorf("%v 内进展不到 %dMB", window, least>>20)
	}
	r.Log.Printf("从镜像仓库拉取 %s 没成功（%v），改从旧服务器下载", f.Pull, err)
	return r.loadImageFile(ctx, label, f)
}

// loadImageFile 从旧服务器下载 f（还没下载完整的话），解密后加载进 Docker，用完就删。
// 文件里带着镜像原来的名字，加载后就有。
func (r *migrate) loadImageFile(ctx context.Context, label string, f bundle.ImageFile) error {
	s := r.Screen
	path := r.pkg.imagePath(f)
	if st, err := os.Stat(path); err != nil || st.Size() != f.Bytes {
		if err := r.fetch(ctx, "下载镜像", []fetchPart{{url: r.opts.Link.ImageURL(f.File), path: path, size: f.Bytes}}); err != nil {
			return err
		}
	}
	if err := r.verifyDownload(path, f.SHA256, "镜像文件"); err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return &ui.Failure{Reason: "打不开下载的镜像文件 " + path, Err: err}
	}
	defer file.Close()
	rc, err := bundle.OpenImageFile(file, r.opts.Link)
	if err != nil {
		return &ui.Failure{Reason: "镜像文件解不开", Err: err, Hint: "在旧服务器重新运行迁出"}
	}
	p := s.StartProgress(label, f.Size, "镜像较大时需要几分钟")
	p.SetWaitHint("Docker 加载中")
	err = r.Docker.LoadImages(ctx, io.TeeReader(rc, p))
	rc.Close()
	p.Done(err)
	if err != nil {
		if errors.Is(err, crypto.ErrCorrupted) {
			_ = os.Remove(path)
			return &ui.Failure{Reason: "下载的镜像文件不完整或被改动过，已删除", Hint: "重新运行迁入，会重新下载"}
		}
		return &ui.Failure{Reason: "加载镜像失败", Err: err, Hint: "执行 df -h 检查磁盘空间，并确认 Docker 运行正常"}
	}
	_ = os.Remove(path) // 用完就删，省磁盘
	return nil
}

// imageKey 返回一个镜像名跟着哪一组走（见 in）：只保留一部分服务时，没保留的组单独用的名字要
// 改回去，几组都用的留着。按名字算，不按镜像：创建时用这个名字的容器（见 baseImage：用的是旧版本
// 镜像时是那个旧版本的名字，不是配置里原来写的）在哪一组，名字就跟着哪一组；没有容器用它时（同一个
// 镜像的别的名字），跟着用这个镜像（ID 是 id）的容器。这些容器不止一组时为空，算整次迁入共用的。
// 两组用同一个镜像的不同名字时各归各的，按镜像算的话，没保留的那组的名字也会被当成共用的留下来。
// 名字按 Docker 的认法比较（见 fullTag）：app 和 app:latest 是同一个名字。
func (r *migrate) imageKey(id, ref string) string {
	if key, used := r.usersKey(func(it *citem) bool { return fullTag(r.baseImage(it)) == fullTag(ref) }); used {
		return key
	}
	key, _ := r.usersKey(func(it *citem) bool { return id != "" && it.m.ImageID == id })
	return key
}

// usersKey 返回符合 match 的容器所在的组（其中一个容器的键），它们不止一组时为空；used 表示有
// 这样的容器。
func (r *migrate) usersKey(match func(*citem) bool) (key string, used bool) {
	for _, it := range r.sc.items {
		if !match(it) {
			continue
		}
		k := "c:" + it.m.Name
		if used && r.sc.groupOf[k] != r.sc.groupOf[key] {
			return "", true
		}
		key, used = k, true
	}
	return key, used
}

// isRawImageID 表示引用是裸镜像 ID（sha256:... 或 64 位十六进制），不是仓库:标签。
func isRawImageID(ref string) bool {
	if hex, ok := strings.CutPrefix(ref, "sha256:"); ok && len(hex) > 0 {
		return isHex(hex)
	}
	return len(ref) == 64 && isHex(ref)
}

func isHex(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return len(s) > 0
}

// usesImage 表示这次要迁入的容器（r.sc.items）里有没有用到这个镜像（按名字或镜像 ID，和 imageKey 同一条规则）。
// r.sc.items 为空时返回 true（单元测试单独测镜像加载）。
func (r *migrate) usesImage(id string, refs ...string) bool {
	if len(r.sc.items) == 0 {
		return true
	}
	for _, it := range r.sc.items {
		if id != "" && it.m.ImageID == id {
			return true
		}
		base := fullTag(r.baseImage(it))
		for _, ref := range refs {
			if base == fullTag(ref) {
				return true
			}
		}
	}
	return false
}

// noteTag 在镜像名 name 被改动之前（加名字，或者 docker load 按文件里记的名字加名字），把它
// 原来指向哪个镜像记进事务日志：迁入失败时改回去，原来没有的名字删掉（见 undoTags）。同一个名字
// 的不同写法（见 fullTag）只记一次。按摘要的引用（名字@sha256:…）和裸镜像 ID 不是标签，不会被改动。
func (r *migrate) noteTag(ctx context.Context, name string) error {
	if strings.Contains(name, "@sha256:") || isRawImageID(name) || r.noted[fullTag(name)] {
		return nil
	}
	id := ""
	img, err := r.Docker.InspectImage(ctx, name)
	switch {
	case err == nil:
		id = img.ID
	case !docker.IsNotFound(err):
		return &ui.Failure{Reason: "读不到新服务器上的镜像 " + name, Err: err, Hint: "确认 Docker 运行正常后重新运行"}
	}
	if err := r.j.add(Entry{Op: opTag, Name: name, ID: id}); err != nil {
		return err
	}
	r.noted[fullTag(name)] = true
	return nil
}

// tagRefs 给本机的镜像 id 加上 f 原来的名字。按摘要引用和裸镜像 ID 不用打标签。
func (r *run) tagRefs(ctx context.Context, id string, f bundle.ImageFile) error {
	for _, ref := range f.Refs {
		if strings.Contains(ref, "@sha256:") || isRawImageID(ref) {
			continue
		}
		repo, tag := splitTag(ref)
		if err := r.Docker.TagImage(ctx, id, repo, tag); err != nil {
			return &ui.Failure{Reason: "给镜像 " + ref + " 加名字失败", Err: err}
		}
	}
	return nil
}

func (r *migrate) loadImages(ctx context.Context) error {
	s := r.Screen
	// 先记下这台服务器上已有哪些镜像：回滚时只删这次迁入带来的，原有的一个不删（见 removeImages）。
	have, err := r.Docker.Images(ctx)
	if err != nil {
		return &ui.Failure{Reason: "读取镜像列表失败", Err: err, Hint: "确认 Docker 运行正常后重新运行"}
	}
	ids := make([]string, 0, len(have))
	for _, img := range have {
		ids = append(ids, img.ID)
	}
	if err := r.j.add(Entry{Op: opImages, Names: ids}); err != nil {
		return err
	}
	defer r.in("")
	if err := r.loadImageFiles(ctx); err != nil {
		return err
	}
	refs := make([]string, 0, len(r.pkg.m.Images.Refs))
	for ref, id := range r.pkg.m.Images.Refs {
		if r.usesImage(id, ref) {
			refs = append(refs, ref)
		}
	}
	sort.Strings(refs)
	for _, ref := range refs {
		if err := r.resolveImage(ctx, ref); err != nil {
			return err
		}
	}
	s.End(fmt.Sprintf("%d 个镜像 · %s", len(refs), ui.HumanBytes(r.pkg.m.Images.Bytes)))
	return nil
}

// resolveImage 确认迁移包里的一个镜像在这台服务器上能用。按摘要固定、只能用迁移包里那份的镜像
// 加上名字，用它的容器改用这个名字创建（记在 imageAs 里）。
func (r *migrate) resolveImage(ctx context.Context, ref string) error {
	s := r.Screen
	if !strings.Contains(ref, "@sha256:") {
		if _, err := r.Docker.InspectImage(ctx, ref); err != nil {
			return &ui.Failure{Reason: "镜像 " + ref + " 没有加载成功", Err: err}
		}
		return nil
	}
	// digest 固定的镜像：本机已经有这个摘要且内容/平台一致的镜像就直接用。
	wantFile := r.imageFileForRef(ref)
	if img, err := r.Docker.InspectImage(ctx, ref); err == nil && sameImage(wantFile, img) {
		return nil
	}
	// 导出文件里没有仓库清单，加载后按摘要找不到（实验 3、6）。
	if !r.chk.d.UseBundleImage(ref) {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		p := s.StartProgress("补齐镜像清单 · "+ref, 0, "")
		err := r.Docker.PullImagePlatform(pctx, ref, wantFile.Platform, func(downloaded, _ int64) {
			p.Set(downloaded)
		})
		cancel()
		p.Done(err)
		if err == nil {
			if img, ierr := r.Docker.InspectImage(ctx, ref); ierr == nil && sameImage(wantFile, img) {
				return nil
			}
			err = fmt.Errorf("拉取到的多平台镜像变体与源端不一致")
		}
		s.Warn("镜像 %s 没能按摘要补齐（%v），改用迁移包里的镜像", ref, err)
	}
	// 加载后的镜像只能按 ID 找到：旧版 Docker 的 ID 是配置的摘要，新版（containerd 存储）
	// 的 ID 就是引用里的摘要。
	id := ""
	for _, cand := range []string{r.pkg.m.Images.Refs[ref], "sha256:" + ref[strings.LastIndex(ref, "@sha256:")+8:]} {
		if img, err := r.Docker.InspectImage(ctx, cand); err == nil {
			id = img.ID
			break
		}
	}
	if id == "" {
		return &ui.Failure{Reason: "镜像 " + ref + " 没有加载成功"}
	}
	// 用 ref 的容器会改用名字 as 创建，名字跟着它们走。
	as := preflight.StripDigest(ref)
	r.in(r.imageKey(r.pkg.m.Images.Refs[ref], ref))
	if err := r.noteTag(ctx, as); err != nil {
		return err
	}
	repo, tag := splitTag(as)
	if err := r.Docker.TagImage(ctx, id, repo, tag); err != nil {
		return &ui.Failure{Reason: "给镜像 " + ref + " 加名字失败", Err: err}
	}
	r.imageAs[ref] = as
	return nil
}

func (r *migrate) imageFileForRef(ref string) bundle.ImageFile {
	if r.pkg != nil && r.pkg.m != nil {
		for _, f := range r.pkg.m.ImageFiles {
			if slices.Contains(f.Refs, ref) {
				return f
			}
		}
		if id := r.pkg.m.Images.Refs[ref]; id != "" {
			return bundle.ImageFile{ID: id}
		}
	}
	return bundle.ImageFile{}
}

func splitTag(ref string) (string, string) {
	i := strings.LastIndex(ref, ":")
	if i < 0 || strings.Contains(ref[i:], "/") {
		return ref, "latest"
	}
	return ref[:i], ref[i+1:]
}

// fullTag 返回镜像名在 Docker 里的完整写法，用来判断两种写法是不是同一个名字：没写标签的是
// latest，没写仓库地址的是 docker.io，Docker Hub 的官方镜像在 library/ 下面。app、app:latest、
// library/app、docker.io/library/app:latest 都是同一个名字。按摘要的引用原样返回。
func fullTag(ref string) string {
	if strings.Contains(ref, "@") || isRawImageID(ref) {
		return ref
	}
	repo, tag := splitTag(ref)
	domain, path := "docker.io", repo
	if i := strings.IndexByte(repo, '/'); i >= 0 {
		if first := repo[:i]; strings.ContainsAny(first, ".:") || first == "localhost" {
			domain, path = first, repo[i+1:]
		}
	}
	if domain == "index.docker.io" {
		domain = "docker.io"
	}
	if domain == "docker.io" && !strings.Contains(path, "/") {
		path = "library/" + path
	}
	return domain + "/" + path + ":" + tag
}
