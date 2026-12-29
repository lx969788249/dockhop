package backup

import (
	"archive/tar"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/compose"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/helper"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/spec"
	"github.com/lx969788249/dockhop/internal/ui"
)

// stopWaves 把要停的容器分批：依赖别人的容器（借用网络等，以及 Compose depends_on）在前面的批次，
// 被依赖的在后面；同一批里的容器互不依赖可同时停止与并发恢复。恢复时按相反的批次顺序。
func stopWaves(inv *inventory, items []*item, projects ...*projectInfo) [][]*item {
	in := map[*item]bool{}
	for _, it := range items {
		in[it] = true
	}
	dependents := map[*item][]*item{}
	addDep := func(it, dep *item) {
		if dep != nil && in[dep] && dep != it && !slices.Contains(dependents[dep], it) {
			dependents[dep] = append(dependents[dep], it)
		}
	}
	for _, it := range items {
		for _, ref := range spec.Dependencies(it.c) {
			addDep(it, inv.lookup(ref))
		}
	}
	for _, p := range projects {
		addProjectDeps(p, func(it, dep *item) { addDep(it, dep) }, func(s compose.Service) []string { return s.Needs() })
	}
	level := map[*item]int{}
	var depth func(it *item, guard int) int
	depth = func(it *item, guard int) int {
		if l, ok := level[it]; ok {
			return l
		}
		l := 0
		if guard < len(items) { // 循环依赖时不再往下找
			for _, d := range dependents[it] {
				l = max(l, depth(d, guard+1)+1)
			}
		}
		level[it] = l
		return l
	}
	var waves [][]*item
	for _, it := range items {
		l := depth(it, 0)
		for len(waves) <= l {
			waves = append(waves, nil)
		}
		waves[l] = append(waves[l], it)
	}
	return waves
}

// healthyDeps 返回容器在停机恢复时需要等待健康就绪的上游容器 ID 列表（来自 Compose depends_on condition: service_healthy）。
func healthyDeps(projects []*projectInfo) map[string][]string {
	out := map[string][]string{}
	for _, p := range projects {
		addProjectDeps(p, func(it, dep *item) {
			if dep != it && dep.c.State.Running && dep.c.State.Status != "restarting" && !slices.Contains(out[it.c.ID], dep.c.ID) {
				out[it.c.ID] = append(out[it.c.ID], dep.c.ID)
			}
		}, func(s compose.Service) []string { return s.NeedsHealthy() })
	}
	return out
}

func addProjectDeps(p *projectInfo, onEdge func(it, dep *item), needsOf func(compose.Service) []string) {
	if p == nil || len(p.services) == 0 {
		return
	}
	bySvc := map[string][]*item{}
	for _, it := range p.u.items {
		if svc := it.c.Config.Labels[labelService]; svc != "" {
			bySvc[svc] = append(bySvc[svc], it)
		}
	}
	for _, it := range p.u.items {
		svc := it.c.Config.Labels[labelService]
		for _, need := range needsOf(p.services[svc]) {
			for _, dep := range bySvc[need] {
				onEdge(it, dep)
			}
		}
	}
}

// stopContainers 按批停止容器（同一批同时停，各自用自己的停止等待时间），
// 并逐个确认确实停了；返回停止超时被强杀（退出码 137 或 OOM）的容器名列表。
func stopContainers(ctx context.Context, dc *docker.Client, waves [][]StoppedContainer, screen *ui.Screen) ([]string, error) {
	total := 0
	for _, w := range waves {
		total += len(w)
	}
	var done atomic.Int32
	var forced []string
	for _, wave := range waves {
		errs := make([]error, len(wave))
		waveForced := make([]bool, len(wave))
		var wg sync.WaitGroup
		for i, c := range wave {
			wg.Add(1)
			go func() {
				defer wg.Done()
				waveForced[i], errs[i] = stopOne(ctx, dc, c, screen)
				screen.Count("停止容器", int(done.Add(1)), total, c.Name)
			}()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			return nil, err
		}
		for i, f := range waveForced {
			if f {
				forced = append(forced, wave[i].Name)
			}
		}
	}
	slices.Sort(forced)
	return forced, nil
}

func stopOne(ctx context.Context, dc *docker.Client, c StoppedContainer, screen *ui.Screen) (bool, error) {
	if c.State == "paused" {
		if err := dc.UnpauseContainer(ctx, c.ID); err != nil {
			return false, fmt.Errorf("容器 %s 没能从暂停中恢复，无法停止：%v", c.Name, err)
		}
	}
	if err := dc.StopContainer(ctx, c.ID, nil); err != nil {
		return false, fmt.Errorf("容器 %s 没能停止：%v", c.Name, err)
	}
	ct, _, err := dc.InspectContainer(ctx, c.ID)
	if err != nil {
		return false, fmt.Errorf("停止后读不到容器 %s 的状态：%v", c.Name, err)
	}
	if ct.State.Running {
		return false, fmt.Errorf("容器 %s 停止后仍在运行", c.Name)
	}
	if ct.State.ExitCode == 137 || ct.State.OOMKilled {
		screen.Warn("容器 %s 停止超时被强制结束（退出码 %d），若它使用了非崩溃安全的数据文件，迁入后请检查数据完整性", c.Name, ct.State.ExitCode)
		return true, nil
	}
	return false, nil
}

// layerState 检查容器的镜像和可写层：moved 说明原来的镜像名为什么不能用（已经指向
// 别的版本或已删除）；keep、dirs、deleted 是要迁移的新增/修改路径、仅保留元数据的修改父目录和删除路径。
func layerState(ctx context.Context, dc *docker.Client, it *item) (moved string, keep, dirs, deleted []string, err error) {
	img, err := dc.InspectImage(ctx, it.c.Config.Image)
	switch {
	case err != nil && docker.IsNotFound(err):
		moved = "镜像名 " + it.c.Config.Image + " 已经不存在"
	case err != nil:
		return "", nil, nil, nil, err
	case img.ID != it.c.Image:
		moved = "镜像名 " + it.c.Config.Image + " 已经指向别的版本"
	}
	if it.c.HostConfig.ReadonlyRootfs {
		return moved, nil, nil, nil, nil // 只读的容器里不会有改动
	}
	changes, err := dc.ContainerChanges(ctx, it.c.ID)
	if err != nil {
		return "", nil, nil, nil, err
	}
	mounts := spec.MountDestinations(it.c)
	keep, deleted = spec.LayerChanges(changes, mounts)
	dirs = spec.LayerParentDirs(changes, mounts)
	return moved, keep, dirs, deleted, nil
}

// changesStream 把容器里改动过的路径（及可选的仅元数据父目录）打成一个 tar（路径相对于根目录），
// 通过 Docker 接口读取，容器停着也能读。
func changesStream(ctx context.Context, dc *docker.Client, id string, paths []string, dirMeta ...string) io.ReadCloser {
	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
		err := func() error {
			for _, p := range paths {
				if err := copyChanged(ctx, dc, id, p, tw); err != nil {
					return err
				}
			}
			for _, d := range dirMeta {
				if err := copyDirHeader(ctx, dc, id, d, tw); err != nil {
					return err
				}
			}
			return tw.Close()
		}()
		pw.CloseWithError(err)
	}()
	return pr
}

// copyDirHeader 只读取容器目录 p 自身的第一个 tar 目录头（保留 mode/uid/gid/mtime），不递归打包其子项，
// 避免父目录因有子文件变化而被 LayerChanges 跳过时丢失 chmod/chown 权限改动。
func copyDirHeader(ctx context.Context, dc *docker.Client, id, p string, tw *tar.Writer) error {
	dctx, cancel := context.WithCancel(ctx)
	rc, err := dc.GetArchive(dctx, id, p)
	if docker.IsNotFound(err) {
		cancel()
		return nil
	}
	if err != nil {
		cancel()
		return fmt.Errorf("读取容器目录 %s 的权限信息失败：%v", p, err)
	}
	h, rerr := tar.NewReader(rc).Next()
	cancel()
	_ = rc.Close()
	if rerr == io.EOF {
		return nil
	}
	if rerr != nil {
		return fmt.Errorf("解析容器目录 %s 的权限信息失败：%v", p, rerr)
	}
	if h.Typeflag != tar.TypeDir {
		return nil
	}
	h.Name = strings.TrimPrefix(path.Clean(p), "/") + "/"
	h.Size = 0
	return tw.WriteHeader(h)
}

// copyChanged 把容器 id 里的 p（文件或目录）抄进 tw。接口返回的路径相对于 p 的上级目录，改成相对于根目录；
// 打包时已经没了的跳过。用 TarEOFChecker 确认上游归档带全零结束块，避免成员边界截断时被重写成合法空结尾而静默丢文件。
func copyChanged(ctx context.Context, dc *docker.Client, id, p string, tw *tar.Writer) error {
	rc, err := dc.GetArchive(ctx, id, p)
	if docker.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取容器里的 %s 失败：%v", p, err)
	}
	defer rc.Close()
	prefix := strings.TrimPrefix(path.Dir(p), "/")
	trk := bundle.NewTarEOFChecker(rc)
	tr := tar.NewReader(trk)
	var afterData int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			if !trk.EndedWithZeroBlock(afterData) {
				return fmt.Errorf("读取容器里的 %s 时归档提前结束（缺少 tar 结束标记）", p)
			}
			return nil
		}
		if err != nil {
			return err
		}
		afterData = trk.BytesRead() + ((h.Size + 511) / 512 * 512)
		h.Name = path.Join(prefix, h.Name)
		if h.Typeflag == tar.TypeDir {
			h.Name += "/"
		}
		if h.Typeflag == tar.TypeLink {
			h.Linkname = path.Join(prefix, h.Linkname)
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			return err
		}
	}
}

// openVolume 读出卷里的全部内容（tar 流，路径以 dockhop-data/ 开头）。用迁移涉及的
// 镜像创建一个不启动的临时容器挂载这个卷，通过 Docker 接口读取；不需要额外的镜像，
// 也不需要联网。close 会删掉临时容器。
func openVolume(ctx context.Context, dc *docker.Client, v *volumeInfo, name, lock string) (io.ReadCloser, error) {
	spec := map[string]any{
		"Image":      v.imageID,
		"Entrypoint": []string{"/dockhop-helper-never-started"},
		"Labels":     helper.Labels(lock),
		"HostConfig": map[string]any{
			"NetworkMode": "none",
			"Mounts":      []map[string]any{{"Type": "volume", "Source": v.name, "Target": "/dockhop-data", "ReadOnly": true}},
		},
	}
	id, err := dc.CreateContainer(ctx, name, spec)
	if err != nil {
		return nil, fmt.Errorf("创建读取数据卷 %s 的临时容器失败：%v", v.name, err)
	}
	rc, err := dc.GetArchive(ctx, id, "/dockhop-data")
	if err != nil {
		_ = dc.RemoveContainerAndVolumes(context.WithoutCancel(ctx), id)
		return nil, fmt.Errorf("读取数据卷 %s 失败：%v", v.name, err)
	}
	return &cleanupReader{ReadCloser: rc, cleanup: func() { _ = dc.RemoveContainerAndVolumes(context.WithoutCancel(ctx), id) }}, nil
}

type cleanupReader struct {
	io.ReadCloser
	cleanup func()
}

func (c *cleanupReader) Close() error {
	err := c.ReadCloser.Close()
	c.cleanup()
	return err
}

// walkRoot 和 filepath.WalkDir 一样遍历 root，只是 root 本身是软链接时（例如项目目录 /root/app 指向
// 数据盘上的 /data/app）遍历它指向的内容：WalkDir 不进入软链接，以前项目目录什么都没打包。fn 收到
// 两个路径：按 root 写的（名字、给人看的都用它），和真实的（读文件用）。
func walkRoot(root string, fn func(p, real string, d fs.DirEntry, err error) error) error {
	resolved := host.RealPath(root)
	return filepath.WalkDir(resolved, func(p string, d fs.DirEntry, err error) error {
		return fn(root+strings.TrimPrefix(p, resolved), p, d, err)
	})
}

// hostTar 把宿主机上的 roots（目录或文件）写成一个 tar 流。base 为 "/" 时，名字是完整
// 路径去掉开头的 /（挂载目录）；否则是相对于 base 的路径（Compose 项目目录）。
// 保留属主、权限、修改时间、软链接、设备文件、扩展属性和空洞（见 bundle.FileHeader）；同一个文件的
// 几个名字（硬链接）只打包一份内容，其余记成指向它的硬链接。socket 没法放进 tar，跳过并记日志。
// root 本身是软链接时打包它指向的内容（见 walkRoot）。excludes 里的路径不打包，按原来的写法
// 或者真实路径（挂载目录记的是真实路径）都行。
type hostTar struct {
	ctx         context.Context
	roots       []string
	base        string
	excludes    []string
	bigLimit    int64
	onSkip      func(string) // 实际打包过程中跳过超过 bigLimit 的文件时回调，保证清单与归档内容严格一致
	allowShrink bool         // 仅 --no-stop 不停机打包时允许文件变短后用 0 补齐；默认停机打包发现文件缩短直接报错
	logf        func(string, ...any)
}

// stream 返回 tar 流；在另一个协程里边读文件边写，出错时读取端会收到这个错误。
func (h hostTar) stream() io.ReadCloser {
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(h.write(pw)) }()
	return pr
}

func (h hostTar) write(w io.Writer) error {
	bw := bufio.NewWriterSize(w, 128<<10)
	tw := tar.NewWriter(bw)
	links := map[host.FileID]string{} // 有几个名字的文件第一次打包时用的名字
	for _, root := range h.roots {
		if err := walkRoot(root, func(p, real string, d fs.DirEntry, err error) error {
			return h.entry(tw, links, p, real, d, err)
		}); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return bw.Flush()
}

// entry 打包一项：p 是按 root 写的路径（决定名字），real 是真实路径（读文件用），见 walkRoot。
func (h hostTar) entry(tw *tar.Writer, links map[host.FileID]string, p, real string, d fs.DirEntry, err error) error {
	vanished := func(e error) bool {
		if !errors.Is(e, fs.ErrNotExist) || slices.Contains(h.roots, p) {
			return false
		}
		h.logf("文件打包时已消失，跳过：%s", p)
		return true
	}
	if err != nil {
		if vanished(err) {
			return nil
		}
		return fmt.Errorf("读取 %s 失败：%v", p, err)
	}
	if err := h.ctx.Err(); err != nil {
		return err
	}
	for _, e := range h.excludes {
		if p == e || real == e {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
	}
	info, err := os.Lstat(real)
	if err != nil {
		if vanished(err) {
			return nil
		}
		return fmt.Errorf("读取 %s 失败：%v", p, err)
	}
	mode := info.Mode()
	if mode&fs.ModeSocket != 0 {
		h.logf("跳过 socket 文件：%s", p)
		return nil
	}
	if h.bigLimit > 0 && mode.IsRegular() && info.Size() > h.bigLimit {
		if h.onSkip != nil {
			h.onSkip(p)
		}
		return nil
	}
	name, err := h.name(p)
	if err != nil || name == "" {
		return err
	}
	link := ""
	if mode&fs.ModeSymlink != 0 {
		if link, err = os.Readlink(real); err != nil {
			if vanished(err) {
				return nil
			}
			return err
		}
	}
	hdr, err := bundle.FileHeader(real, info, link)
	if err != nil {
		if vanished(err) {
			return nil
		}
		return fmt.Errorf("读取 %s 失败：%v", p, err)
	}
	hdr.Name = name
	if d.IsDir() {
		hdr.Name += "/"
	}
	if id, ok := host.HardLinked(info); ok {
		if first, seen := links[id]; seen {
			hdr.Typeflag, hdr.Linkname, hdr.Size, hdr.PAXRecords = tar.TypeLink, first, 0, nil
			return tw.WriteHeader(hdr)
		}
		links[id] = name
	}
	if mode.IsRegular() {
		f, err := os.Open(real)
		if err != nil {
			if vanished(err) {
				return nil
			}
			return fmt.Errorf("读取 %s 失败：%v", p, err)
		}
		defer f.Close()
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if err := copyOpen(h.ctx, tw, f, real, hdr.Size, h.allowShrink, h.logf); err != nil {
			return err
		}
		if !h.allowShrink {
			return fileUnchanged(f, real, info)
		}
		return nil
	}
	return tw.WriteHeader(hdr)
}

const fileChangedHint = "停止正在写入该目录的宿主机进程或定时任务后重新运行迁出"

// fileUnchanged 在停机打包读完普通文件后复核文件大小、修改时间和 inode，拦截变长、同长度原地改写或被替换的文件。
func fileUnchanged(f *os.File, real string, before fs.FileInfo) error {
	if after, err := f.Stat(); err == nil {
		if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) || !os.SameFile(before, after) {
			return &ui.Failure{
				Kind:   errFileChanged,
				Reason: fmt.Sprintf("文件 %s 在停机打包期间发生了变化（大小或修改时间改变），可能有宿主机进程仍在写入，已中止打包", real),
				Hint:   fileChangedHint,
			}
		}
	}
	if cur, err := os.Lstat(real); err == nil && !os.SameFile(before, cur) {
		return &ui.Failure{
			Kind:   errFileChanged,
			Reason: fmt.Sprintf("文件 %s 在停机打包期间被替换了，可能有宿主机进程仍在写入，已中止打包", real),
			Hint:   fileChangedHint,
		}
	}
	return nil
}

func (h hostTar) name(p string) (string, error) {
	if h.base == "/" {
		return strings.TrimPrefix(p, "/"), nil
	}
	rel, err := filepath.Rel(h.base, p)
	if err != nil {
		return "", err
	}
	if rel == "." {
		return "", nil // 项目目录本身不用记，迁入时会创建
	}
	return filepath.ToSlash(rel), nil
}

// copyFile 写入一个文件的内容（供容器改动流等一般场景使用，允许不停机变短时补 0）。
func copyFile(ctx context.Context, w io.Writer, p string, size int64, logf func(string, ...any)) error {
	f, err := os.Open(p)
	if err != nil {
		return fmt.Errorf("读取 %s 失败：%v", p, err)
	}
	defer f.Close()
	return copyOpen(ctx, w, f, p, size, true, logf)
}

// copyOpen 写入固定长度 size 的文件内容：
//   - allowShrink=true（--no-stop 不停机打包）：文件变短时用 0 补齐保住 tar 格式并记日志；
//   - allowShrink=false（默认停机打包）：文件变短说明仍有宿主机进程在写入，直接报错拒绝产出静默填零的包。
func copyOpen(ctx context.Context, w io.Writer, f io.Reader, p string, size int64, allowShrink bool, logf func(string, ...any)) error {
	n, err := io.CopyN(w, ctxReader{ctx, f}, size)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !errors.Is(err, io.EOF) {
		return fmt.Errorf("读取 %s 失败：%v", p, err)
	}
	if !allowShrink {
		return &ui.Failure{
			Kind:   errFileChanged,
			Reason: fmt.Sprintf("文件 %s 在停机打包期间变短了（%d → %d 字节），可能有其他进程仍在写入，已中止打包", p, size, n),
			Hint:   fileChangedHint,
		}
	}
	logf("文件 %s 在打包时变短了（%d → %d 字节），用 0 补齐", p, size, n)
	_, err = io.CopyN(w, zeroReader{}, size-n)
	return err
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// ctxReader 每读一段之前看一眼 ctx：停机打包一个很大的文件时按 Ctrl+C，也能马上停下，
// 停着的容器尽快恢复，不用等这个文件读完。
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
