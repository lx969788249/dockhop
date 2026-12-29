package backup

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/crypto"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 停机打包（屏幕上的第 4、5 步）：分批停下选中的容器，把配置、数据卷、目录、Compose 项目文件和
// 容器里的改动写进加密的迁移包；再把每个镜像单独导出成一个加密文件，新服务器能从镜像仓库按
// 摘要拉到的就不用下载。

// pack 是第 4、5 步：停机打包数据，打包镜像并写完迁移包。返回清单、迁移包的大小和 SHA-256。
func (r *run) pack(ctx context.Context, col *collected, link crypto.Link, path string) (*bundle.Manifest, int64, string, error) {
	s := r.Screen
	s.Begin(4, totalSteps, "停机打包数据")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return nil, 0, "", &ui.Failure{Reason: "无法创建迁移包", Err: err}
	}
	defer f.Close()
	sum := sha256.New()
	w, err := bundle.NewWriter(io.MultiWriter(f, sum), link)
	if err != nil {
		return nil, 0, "", &ui.Failure{Reason: "无法创建迁移包", Err: err}
	}
	m := r.newManifest(ctx)
	if err := addConfigs(w, m, col); err != nil {
		return nil, 0, "", &ui.Failure{Reason: "写入迁移包失败", Err: err}
	}
	if err := r.packData(ctx, w, m, col); err != nil {
		return nil, 0, "", err
	}

	s.Begin(5, totalSteps, "打包镜像")
	if err := r.packImages(ctx, link, m, col); err != nil {
		return nil, 0, "", err
	}
	if err := w.AddJSON("manifest.json", m); err != nil {
		return nil, 0, "", &ui.Failure{Reason: "写入迁移包失败", Err: err}
	}
	if err := w.Close(); err != nil {
		return nil, 0, "", &ui.Failure{Reason: "写入迁移包失败", Err: err, Hint: "执行 df -h 检查磁盘空间"}
	}
	if err := f.Close(); err != nil {
		return nil, 0, "", &ui.Failure{Reason: "写入迁移包失败", Err: err, Hint: "执行 df -h 检查磁盘空间"}
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, 0, "", &ui.Failure{Reason: "写入迁移包失败", Err: err}
	}
	r.summary = append(r.summary, fmt.Sprintf("迁移的服务：%s · 迁移包 %s", r.chosen, ui.HumanBytes(st.Size()+imageFileBytes(m.ImageFiles))))
	return m, st.Size(), hex.EncodeToString(sum.Sum(nil)), nil
}

// newManifest 是迁移包清单的开头：格式版本和旧服务器的环境，其余的打包时填。
func (r *run) newManifest(ctx context.Context) *bundle.Manifest {
	dc := r.Docker
	info, _ := dc.Info(ctx)
	hostname, _ := os.Hostname()
	return &bundle.Manifest{Format: bundle.Format, Version: bundle.Version, CreatedAt: time.Now().UTC(), DockHop: r.Version,
		Source: bundle.Source{Hostname: hostname, Docker: dc.Server().Version, API: dc.APIVersion(), Arch: info.Architecture, Compose: r.composeVersion,
			OS: info.OperatingSystem, CgroupVersion: info.CgroupVersion, LoggingDriver: info.LoggingDriver,
			DefaultRuntime: info.DefaultRuntime, StorageDriver: info.Driver},
		Images: bundle.Images{Refs: map[string]string{}}}
}

// addConfigs 把选中的容器、网络、数据卷的配置写进迁移包。
func addConfigs(w *bundle.Writer, m *bundle.Manifest, col *collected) error {
	for _, it := range col.sel.items {
		if err := w.AddJSON("containers/"+it.name()+".json", it.raw); err != nil {
			return err
		}
	}
	for _, n := range col.networks {
		m.Networks = append(m.Networks, n.name)
		if err := w.AddJSON("networks/"+n.name+".json", n.raw); err != nil {
			return err
		}
	}
	for _, v := range col.volumes {
		if err := w.AddJSON("volumes/"+v.name+".json", v.raw); err != nil {
			return err
		}
	}
	return nil
}

// packData 是第 4 步里停机的那一段：先核对容器还是读的时候的样子（见 recheck），停下要打包的容器，
// 打包容器里的改动、数据卷和宿主机上的数据，再立即恢复停下的容器。
func (r *run) packData(ctx context.Context, w *bundle.Writer, m *bundle.Manifest, col *collected) error {
	if err := r.recheck(ctx, col); err != nil {
		return err
	}
	downStart := time.Now()
	forced, err := r.stopSources(ctx, col)
	if err != nil {
		return err
	}
	m.ForceStopped = forced
	changes, err := r.packContainers(ctx, w, m, col)
	if err != nil {
		return err
	}
	volumes, err := r.packVolumes(ctx, w, m, col)
	if err != nil {
		return err
	}
	host, err := r.packHost(ctx, w, m, col)
	if err != nil {
		return err
	}
	if err := r.resumeSources(ctx, downStart); err != nil {
		return err
	}
	summary := ui.HumanBytes(changes + volumes + host)
	if r.downtime > 0 {
		summary += " · 服务已恢复运行（停了" + downtimeText(r.downtime) + "）"
	}
	r.Screen.End(summary)
	return nil
}

// stopSources 停下要打包的容器和与它们共用数据的容器（col.shared），按依赖分批（见 stopWaves）。
// 先登记再停，程序在任何时候被强制结束，下次运行都能恢复它们。返回停止超时被强杀的容器名。
func (r *run) stopSources(ctx context.Context, col *collected) ([]string, error) {
	s := r.Screen
	var stopList []StoppedContainer
	var waves [][]StoppedContainer
	all := append(append([]*item(nil), col.shared...), col.sel.items...)
	waitHealth := healthyDeps(col.projects)
	for wi, wave := range stopWaves(&inventory{byName: indexByName(all), byID: indexByID(all)}, all, col.projects...) {
		var w []StoppedContainer
		for _, it := range wave {
			if it.c.State.Running || it.c.State.Status == "restarting" {
				w = append(w, StoppedContainer{
					Name:       it.name(),
					ID:         it.c.ID,
					State:      stoppedState(it.c),
					Wave:       wi + 1, // 1 起始：恢复时按最大批次往批次 1 逆序并发拉起
					WaitHealth: waitHealth[it.c.ID],
				})
			}
		}
		if len(w) > 0 {
			waves = append(waves, w)
			stopList = append(stopList, w...)
		}
	}
	if len(stopList) == 0 {
		return nil, nil
	}
	if err := writeStopped(r.Home, r.engineID, stopList); err != nil {
		return nil, &ui.Failure{Reason: "无法写入停机记录，为了安全没有停止任何容器", Err: err, Hint: "检查 " + r.Home + " 是否可写"}
	}
	r.stopped, r.toRestore = stopList, len(stopList)
	forced, err := stopContainers(ctx, r.Docker, waves, s)
	if err != nil {
		return nil, &ui.Failure{Kind: errStopSource, Err: err, Hint: "执行 docker ps 检查容器状态"}
	}
	r.Test.PauseAt(ctx, r.Home, "after-stop")
	return forced, nil
}

// resumeSources 在数据都已经打包之后立即恢复停下的源容器：后面的镜像导出、压缩和下载都不需要停机。
func (r *run) resumeSources(ctx context.Context, downStart time.Time) error {
	if len(r.stopped) == 0 {
		return nil
	}
	var failed []string
	r.Screen.Finish(ctx, func(ctx context.Context) { failed = restoreStates(ctx, r.Docker, r.stopped, r.Screen) })
	r.downtime = time.Since(downStart)
	r.restored = len(r.stopped) - len(failed)
	r.stopped = nil
	if len(failed) > 0 {
		return &ui.Failure{Kind: errRestoreStopped, Reason: fmt.Sprintf("有 %d 个源容器没能恢复原来的状态：%s", len(failed), strings.Join(failed, "、")),
			Hint: "立即执行 docker ps -a 检查，并用 docker start 容器名 手动启动"}
	}
	_ = removeStopped(r.Home)
	return nil
}

// packContainers 把选中的容器记进清单，打包容器里没挂载出来的改动：只打包改动的文件，迁入时写进
// 新建的容器。镜像名已经指向别的版本的，给容器实际用的旧版本临时起个名字，导出它。返回打包的大小。
func (r *run) packContainers(ctx context.Context, w *bundle.Writer, m *bundle.Manifest, col *collected) (int64, error) {
	s, dc := r.Screen, r.Docker
	var packed int64
	for i, it := range col.sel.items {
		s.Count("检查容器里的改动", i+1, len(col.sel.items), it.name())
		moved, keep, dirs, deleted, err := layerState(ctx, dc, it)
		if err != nil {
			return 0, &ui.Failure{Kind: errPackChanges, Reason: "检查容器 " + it.name() + " 的改动失败", Err: err}
		}
		mc := bundle.Container{Name: it.name(), ID: it.c.ID, Image: it.c.Config.Image, ImageID: it.c.Image,
			Project: projectOf(col, it), Service: it.c.Config.Labels[labelService],
			State: stateName(it.c.State.Status, it.c.State.Paused)}
		if moved != "" {
			tag := strings.ToLower(it.c.ID[:12])
			if err := dc.TagImage(ctx, it.c.Image, "dockhop-image", tag); err != nil {
				return 0, &ui.Failure{Kind: errPackChanges, Reason: "容器 " + it.name() + " 的镜像没法导出", Err: err}
			}
			r.tempTags = append(r.tempTags, "dockhop-image:"+tag)
			mc.OldImage = "dockhop-image:" + tag
			s.Detail("容器 %s 的%s，迁移它实际用的旧版本镜像", it.name(), moved)
		}
		if len(keep)+len(dirs)+len(deleted) > 0 {
			s.Detail("容器 %s 里有没挂载出来的改动：%d 处新增或修改、%d 处删除，一起迁移", it.name(), len(keep), len(deleted))
			rc := changesStream(ctx, dc, it.c.ID, keep, dirs...)
			parts, n, err := r.addStream(w, "changes/"+it.name(), "容器 "+it.name()+" 里的改动", rc, col.layerBytes[it])
			rc.Close()
			if err != nil {
				return 0, &ui.Failure{Kind: errPackChanges, Reason: "打包容器 " + it.name() + " 里的改动失败", Err: err, Hint: diskHint(err)}
			}
			packed += n
			mc.Changes = &bundle.Changes{Paths: keep, Dirs: dirs, Deleted: deleted, Bytes: n, Parts: parts}
		}
		m.Containers = append(m.Containers, mc)
	}
	return packed, nil
}

// packVolumes 打包选中的数据卷，记进清单。返回打包的大小。
// 边打包边校验卷的 tar 完整性并统计文件清点与流摘要（见 addVerifiedStream）：Docker 归档流在成员边界
// 提前断开时，旧服务器当场报错，绝不生成可交付的残缺迁移包。
func (r *run) packVolumes(ctx context.Context, w *bundle.Writer, m *bundle.Manifest, col *collected) (int64, error) {
	var packed int64
	for i, v := range col.volumes {
		rc, err := openVolume(ctx, r.Docker, v, fmt.Sprintf("dockhop-helper-%s-%d", r.rid, i+1), lockPath(r.Home))
		if err != nil {
			return 0, &ui.Failure{Kind: errPackVolume, Err: err}
		}
		parts, n, stats, err := r.addVerifiedStream(w, "volumes/"+v.name, "卷 "+displayVolume(v), rc, max(v.bytes, 0), "dockhop-data")
		rc.Close()
		if err != nil {
			return 0, &ui.Failure{Kind: errPackVolume, Reason: "打包数据卷 " + displayVolume(v) + " 失败", Err: err, Hint: diskHint(err)}
		}
		packed += n
		st := stats
		m.Volumes = append(m.Volumes, bundle.Volume{Name: v.name, Driver: v.driver, Anonymous: v.anonymous, Bytes: n, Parts: parts, Stats: &st})
	}
	return packed, nil
}

// addVerifiedStream 流式把 tar 归档写入迁移包，同时复用 bundle.ScanArchiveWithStats 校验整个 tar 流的
// 完整性（包含 tar 结束标记与成员安全）并计算条目数、普通文件数、文件字节数与流 SHA-256，不额外落盘、不二次读取。
func (r *run) addVerifiedStream(w *bundle.Writer, prefix, label string, rc io.Reader, est int64, roots ...string) (int, int64, bundle.ArchiveStats, error) {
	type scanRes struct {
		stats bundle.ArchiveStats
		err   error
	}
	pr, pw := io.Pipe()
	scanDone := make(chan scanRes, 1)
	go func() {
		stats, err := bundle.ScanArchiveWithStats(pr, roots...)
		if err != nil {
			pr.CloseWithError(err)
		} else {
			_, _ = io.Copy(io.Discard, pr)
			pr.Close()
		}
		scanDone <- scanRes{stats: stats, err: err}
	}()
	parts, n, err := r.addStream(w, prefix, label, io.TeeReader(rc, pw), est)
	pw.CloseWithError(err)
	res := <-scanDone
	if err != nil {
		return parts, n, bundle.ArchiveStats{}, err
	}
	return parts, n, res.stats, res.err
}

// packHost 打包宿主机上的数据（见 hostRoots），把挂载的目录和 Compose 项目记进清单，连同每一份分了
// 几段以及挂载目录的归档清点摘要。返回打包的大小。
func (r *run) packHost(ctx context.Context, w *bundle.Writer, m *bundle.Manifest, col *collected) (int64, error) {
	var packed int64
	parts := map[string]int{}
	streamBytes := map[string]int64{}
	stats := map[string]bundle.ArchiveStats{}
	actualSkipped := map[string][]string{}
	for _, root := range col.hostRoots() {
		excludes := append(append([]string(nil), root.excludes...), r.ownDirs(root.paths...)...)
		var skipped []string
		rc := hostTar{
			ctx: ctx, roots: root.paths, base: root.base, excludes: excludes, bigLimit: root.bigLimit,
			onSkip: func(p string) { skipped = append(skipped, p) },
			logf:   r.Log.Printf,
		}.stream()
		var n int
		var size int64
		var err error
		if root.verifyRoot != "" {
			var st bundle.ArchiveStats
			n, size, st, err = r.addVerifiedStream(w, root.stream, root.label, rc, root.bytes, root.verifyRoot)
			stats[root.stream] = st
		} else {
			n, size, err = r.addStream(w, root.stream, root.label, rc, root.bytes)
		}
		rc.Close()
		if err != nil {
			return 0, &ui.Failure{Kind: errPackHost, Reason: root.fail, Err: err, Hint: diskHint(err)}
		}
		parts[root.stream] = n
		streamBytes[root.stream] = size
		if root.bigLimit > 0 {
			sort.Strings(skipped)
			actualSkipped[root.stream] = skipped
		}
		packed += size
	}
	for _, b := range col.binds {
		var st *bundle.ArchiveStats
		if got, ok := stats[bindStream(b)]; ok {
			cp := got
			st = &cp
		}
		// 稀疏文件按归档流实际字节数与原占块大小取大者，确保解包阶段工作盘预算不低估。
		bytes := max(b.bytes, streamBytes[bindStream(b)])
		m.Binds = append(m.Binds, bundle.Bind{ID: b.id, Path: b.path, Link: b.link(), Links: b.links, Dir: b.dir, Bytes: bytes, Parts: parts[bindStream(b)], Stats: st})
	}
	for _, p := range col.projects {
		dirKey, outKey := projectStream(p, "dir"), projectStream(p, "outside")
		skipped := p.skipped
		if _, ok := actualSkipped[dirKey]; ok || actualSkipped[outKey] != nil {
			skipped = append(append([]string(nil), actualSkipped[dirKey]...), actualSkipped[outKey]...)
			sort.Strings(skipped)
		}
		mp := bundle.Project{Name: p.u.project, WorkingDir: p.u.workingDir, ConfigFiles: p.u.files, ConfigArgs: p.u.fileArgs,
			EnvFiles: p.u.envFiles, Outside: p.outside, DirFiles: p.dirFiles, Skipped: skipped, ConfigDrift: p.drift,
			DirParts: parts[dirKey], CheckParts: parts[projectStream(p, "check")], OutParts: parts[outKey]}
		for _, it := range p.u.items {
			mp.Services = append(mp.Services, it.c.Config.Labels[labelService])
		}
		m.Projects = append(m.Projects, mp)
	}
	return packed, nil
}

// packImages 是第 5 步：把容器用到的每个镜像单独导出成加密文件（见 exportImages），记进清单。
func (r *run) packImages(ctx context.Context, link crypto.Link, m *bundle.Manifest, col *collected) error {
	refSet := map[string]string{}
	for _, c := range m.Containers {
		ref := c.Image
		if c.OldImage != "" {
			ref = c.OldImage
		}
		refSet[ref] = c.ImageID
	}
	m.Images.Refs = refSet
	files, n, err := r.exportImages(ctx, link, refSet, col.imageBytes)
	if err != nil {
		return &ui.Failure{Reason: "导出镜像失败", Err: err, Hint: "执行 df -h 检查磁盘空间，并确认 Docker 运行正常"}
	}
	m.Images.Bytes, m.ImageFiles = n, files
	r.removeTempTags()
	return nil
}

// exportImages 把每个镜像（同一个镜像 ID 的所有名字一起）单独导出成一个压缩、加密的
// 文件，放在工作目录的 images/ 下，由下载服务单独提供：新服务器本机已经有、或者能从
// 镜像仓库按摘要拉到一模一样的镜像时，就不用从这里下载。返回这些文件和导出的总字节数
// （压缩前）。
func (r *run) exportImages(ctx context.Context, link crypto.Link, refSet map[string]string, estimate int64) ([]bundle.ImageFile, int64, error) {
	byID := map[string][]string{}
	for ref, id := range refSet {
		byID[id] = append(byID[id], ref)
	}
	groups := make([][]string, 0, len(byID))
	for _, refs := range byID {
		sort.Strings(refs)
		groups = append(groups, refs)
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i][0] < groups[j][0] })
	dir := filepath.Join(r.workdir, "images")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, 0, err
	}
	p := r.Screen.StartProgress("打包镜像", estimate, "Docker 正在打包镜像，请耐心等待")
	p.SetWaitHint("Docker 打包中")
	var files []bundle.ImageFile
	var total int64
	for i, refs := range groups {
		label := ui.ShortImage(refs[0])
		if len(groups) > 1 {
			label = fmt.Sprintf("%d/%d %s", i+1, len(groups), label)
		}
		p.SetLabel(label)
		f := bundle.ImageFile{File: fmt.Sprintf("image-%d", i+1), ID: refSet[refs[0]], Refs: refs}
		if err := r.verifyImageRefs(ctx, refs, f.ID); err != nil {
			p.Done(err)
			return nil, 0, err
		}
		f.Pull, f.Platform = r.pullRefAndPlatform(ctx, f.ID, refs)
		n, size, sum, cfgID, err := r.exportImage(ctx, link, refs, f.ID, filepath.Join(dir, f.File), p)
		if err != nil {
			p.Done(err)
			return nil, 0, err
		}
		if err := r.verifyImageRefs(ctx, refs, f.ID); err != nil {
			p.Done(err)
			return nil, 0, err
		}
		f.ConfigID = cfgID
		f.Bytes, f.Size, f.SHA256, total = size, n, sum, total+n
		files = append(files, f)
	}
	p.Done(nil)
	return files, total, nil
}

// verifyImageRefs 核对 refs 里的每个镜像引用仍然指向采集时记下的 wantID：
// 防止采集后、导出前或导出期间镜像标签被重新指向新版本，导致导出的实际内容与清单不一致。
func (r *run) verifyImageRefs(ctx context.Context, refs []string, wantID string) error {
	if wantID == "" {
		return nil
	}
	for _, ref := range refs {
		img, err := r.Docker.InspectImage(ctx, ref)
		if err != nil {
			return &ui.Failure{Reason: "导出镜像前读不到 " + ref + "（可能已被删除）", Err: err, Hint: "确认镜像仍在后重新运行迁出"}
		}
		if img.ID != wantID {
			return &ui.Failure{Reason: fmt.Sprintf("镜像 %s 在导出期间指向了别的版本（%s → %s），为了避免迁错版本已中止", ref, shortDigest(wantID), shortDigest(img.ID)),
				Hint: "暂停自动构建或更新任务后重新运行迁出"}
		}
	}
	return nil
}

func shortDigest(id string) string {
	s := strings.TrimPrefix(id, "sha256:")
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// exportImage 导出一个镜像到 path，返回导出的字节数（压缩前）、文件大小、文件 SHA-256 及配置摘要。
// 边导出边核对 tar 里的 manifest.json / index.json 是否与 wantID 一致，防止导出期间标签漂移产出错误版本。
func (r *run) exportImage(ctx context.Context, link crypto.Link, refs []string, wantID, path string, progress io.Writer) (int64, int64, string, string, error) {
	rc, err := r.Docker.SaveImages(ctx, refs)
	if err != nil {
		return 0, 0, "", "", err
	}
	defer rc.Close()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return 0, 0, "", "", err
	}
	type verifyRes struct {
		cfgID string
		err   error
	}
	pr, pw := io.Pipe()
	verifyDone := make(chan verifyRes, 1)
	go func() {
		cfgID, verr := inspectImageTarID(pr, wantID, refs)
		_, _ = io.Copy(io.Discard, pr)
		pr.Close()
		verifyDone <- verifyRes{cfgID: cfgID, err: verr}
	}()
	var n countWriter
	sum := sha256.New()
	err = bundle.WriteImageFile(io.MultiWriter(f, sum), link, io.TeeReader(rc, io.MultiWriter(progress, &n, pw)))
	pw.CloseWithError(err)
	vres := <-verifyDone
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = vres.err
	}
	if err != nil {
		_ = os.Remove(path)
		return 0, 0, "", "", err
	}
	st, err := os.Stat(path)
	if err != nil {
		return 0, 0, "", "", err
	}
	return int64(n), st.Size(), hex.EncodeToString(sum.Sum(nil)), vres.cfgID, nil
}

// inspectImageTarID 检查 docker save 输出的 tar 完整性（全零结束块、无损坏）及 manifest.json / index.json 与 wantID 一致，并返回配置摘要。
func inspectImageTarID(r io.Reader, wantID string, refs []string) (string, error) {
	if !strings.HasPrefix(wantID, "sha256:") {
		return "", nil
	}
	trk := bundle.NewTarEOFChecker(r)
	tr := tar.NewReader(trk)
	var afterData int64
	var found, configs []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			if !trk.EndedWithZeroBlock(afterData) {
				return "", &ui.Failure{Reason: fmt.Sprintf("导出的镜像 %s 归档提前结束（缺少 tar 结束标记），已拒绝生成迁移包", strings.Join(refs, "、")),
					Hint: "Docker 导出连接可能异常断开，请重新运行迁出"}
			}
			break
		}
		if err != nil {
			return "", &ui.Failure{Reason: fmt.Sprintf("导出的镜像 %s 归档损坏，已拒绝生成迁移包", strings.Join(refs, "、")), Err: err,
				Hint: "请确认 Docker 正常运行后重新运行迁出"}
		}
		afterData = trk.BytesRead() + ((h.Size + 511) / 512 * 512)
		switch path.Clean(strings.TrimPrefix(h.Name, "./")) {
		case "manifest.json":
			b, err := io.ReadAll(io.LimitReader(tr, 4<<20))
			if err != nil {
				return "", &ui.Failure{Reason: fmt.Sprintf("读取镜像 %s 清单失败，已拒绝生成迁移包", strings.Join(refs, "、")), Err: err,
					Hint: "请重新运行迁出"}
			}
			cids := manifestConfigIDs(b)
			configs = append(configs, cids...)
			found = append(found, cids...)
		case "index.json":
			b, err := io.ReadAll(io.LimitReader(tr, 4<<20))
			if err != nil {
				return "", &ui.Failure{Reason: fmt.Sprintf("读取镜像 %s 索引失败，已拒绝生成迁移包", strings.Join(refs, "、")), Err: err,
					Hint: "请重新运行迁出"}
			}
			found = append(found, indexManifestIDs(b)...)
		}
	}
	if len(found) == 0 {
		return "", &ui.Failure{Reason: fmt.Sprintf("导出的镜像 %s 缺少有效的 manifest.json / index.json 元数据，归档可能不完整", strings.Join(refs, "、")),
			Hint: "请确认镜像未损坏后重新运行迁出"}
	}
	cfgID := ""
	if len(configs) > 0 {
		cfgID = configs[0]
	}
	for _, id := range found {
		if id == wantID {
			return cfgID, nil
		}
	}
	return "", &ui.Failure{Reason: fmt.Sprintf("导出的镜像 %s 内容与清单版本不一致（期望 %s，实际 %s），已拒绝生成迁移包",
		strings.Join(refs, "、"), shortDigest(wantID), shortDigest(found[0])),
		Hint: "镜像标签可能在导出期间被改动，请重新运行迁出"}
}

func manifestConfigIDs(b []byte) []string {
	var list []struct {
		Config string `json:"Config"`
	}
	if json.Unmarshal(b, &list) != nil {
		return nil
	}
	var out []string
	for _, item := range list {
		cfg := strings.TrimPrefix(item.Config, "blobs/sha256/")
		cfg = strings.TrimSuffix(cfg, ".json")
		if cfg != "" {
			if !strings.HasPrefix(cfg, "sha256:") {
				cfg = "sha256:" + cfg
			}
			out = append(out, cfg)
		}
	}
	return out
}

func indexManifestIDs(b []byte) []string {
	var idx struct {
		Manifests []struct {
			Digest string `json:"digest"`
		} `json:"manifests"`
	}
	if json.Unmarshal(b, &idx) != nil {
		return nil
	}
	var out []string
	for _, m := range idx.Manifests {
		if m.Digest != "" {
			out = append(out, m.Digest)
		}
	}
	return out
}

// pullRefAndPlatform 返回镜像可从仓库按摘要拉取的引用和源端实际平台（Os/Architecture/Variant）。
func (r *run) pullRefAndPlatform(ctx context.Context, id string, refs []string) (pull, platform string) {
	img, err := r.Docker.InspectImage(ctx, id)
	if err != nil {
		return "", ""
	}
	platform = img.Platform()
	if len(img.RepoDigests) == 0 {
		return "", platform
	}
	for _, d := range img.RepoDigests {
		i := strings.LastIndex(d, "@")
		if i < 0 {
			continue
		}
		repo := d[:i]
		for _, ref := range refs {
			if repoOf(ref) == repo {
				return d, platform
			}
		}
	}
	return img.RepoDigests[0], platform
}

// repoOf 去掉镜像名里的标签或摘要，只留仓库名（registry.example.com:5000/app:1.0 → registry.example.com:5000/app）。
func repoOf(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return ref
}

func imageFileBytes(files []bundle.ImageFile) int64 {
	var n int64
	for _, f := range files {
		n += f.Bytes
	}
	return n
}

type countWriter int64

func (c *countWriter) Write(p []byte) (int, error) { *c += countWriter(len(p)); return len(p), nil }

// ownDirs 是 root 里面属于 DockHop 自己的目录（日志、工作目录、正在写的迁移包），
// 打包挂载目录或项目目录时跳过，例如项目目录就是 /root、DockHop 的目录是 /root/.dockhop。
// 按真实路径比较、返回真实路径：root 可能是软链接，打包的是它指向的目录（见 walkRoot）。
func (r *run) ownDirs(roots ...string) []string {
	var out []string
	for _, root := range roots {
		root = host.RealPath(root)
		for _, d := range []string{r.Home, filepath.Dir(r.workdir)} {
			if d = host.RealPath(d); d != "" && (d == root || strings.HasPrefix(d, root+"/")) {
				out = append(out, d)
			}
		}
	}
	return out
}

// addStream 把一条数据流写进迁移包，同时显示进度。
func (r *run) addStream(w *bundle.Writer, prefix, label string, rc io.Reader, total int64) (int, int64, error) {
	p := r.Screen.StartProgress(label, total, "")
	p.SetWaitHint("打包中")
	parts, n, err := w.AddStream(prefix, io.TeeReader(rc, p))
	p.Done(err)
	return parts, n, err
}

func diskHint(err error) string {
	if errors.Is(err, syscall.ENOSPC) {
		return "执行 df -h 检查磁盘空间，或在命令前面加上 DOCKHOP_HOME=空间更大的目录 再运行"
	}
	return ""
}

func displayVolume(v *volumeInfo) string {
	if v.anonymous {
		return v.name[:12] + "（匿名卷）"
	}
	return v.name
}

func indexByName(items []*item) map[string]*item {
	m := map[string]*item{}
	for _, it := range items {
		m[it.name()] = it
	}
	return m
}

func indexByID(items []*item) map[string]*item {
	m := map[string]*item{}
	for _, it := range items {
		m[it.c.ID] = it
	}
	return m
}
