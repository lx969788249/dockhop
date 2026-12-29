package restore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/preflight"
	"github.com/lx969788249/dockhop/internal/spec"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 恢复数据：数据卷、目录（连同软链接）、Compose 项目文件。写之前先把原来的备份好、记进事务日志，
// 文件操作见 files.go，读写数据卷见 volumes.go。

// errLinked 表示要写的地方在新服务器上是软链接，不迁入（ui.Failure 的 Kind，见 preflight.LinkedBind）。
var errLinked = errors.New("要写的地方是软链接")

func (r *migrate) restoreData(ctx context.Context) error {
	s := r.Screen
	vols, binds := dataTargets(r.sc.writes(r.chk), r.sc.explicitVolumes)
	nv, nb := 0, 0
	for _, v := range r.pkg.m.Volumes {
		isExplicit := r.sc.explicitVolumes[v.Name]
		if !vols[v.Name] {
			switch {
			case (!v.Anonymous || isExplicit) && r.chk.d.AttachVolume(v.Name) && r.usesVolume(v.Name):
				if err := r.restoreVolume(ctx, v); err != nil {
					return err
				}
				nv++
			case (!v.Anonymous || isExplicit) && r.chk.d.KeepVolume(v.Name):
				s.Detail("按检查时的选择保留已有的数据卷 %s", v.Name)
			}
			continue
		}
		if err := r.restoreVolume(ctx, v); err != nil {
			return err
		}
		nv++
	}
	for _, b := range r.pkg.m.Binds {
		if spec.IsSystemPath(b.Path) {
			s.Detail("宿主机系统路径只重建挂载、不覆盖：%s", b.Path)
			continue
		}
		if r.chk != nil && r.chk.d.KeepBind(b.Path) {
			s.Detail("共享存储目录 %s 按检查时的选择保留原样，未写回旧快照", b.Path)
			continue
		}
		if !slices.Contains(binds, b.Path) {
			continue
		}
		r.in("b:" + b.Path)
		if err := r.restoreBind(ctx, b); err != nil {
			return &ui.Failure{Reason: "目录 " + b.Path + " 恢复失败", Err: err}
		}
		nb++
	}
	for _, p := range r.sc.projects {
		r.in("p:" + p.Name)
		if err := r.installProject(p); err != nil {
			return &ui.Failure{Reason: "Compose 项目 " + p.Name + " 的文件没能放回原来的位置", Err: err}
		}
	}
	r.in("")
	if r.Test.Fails("after-data") {
		return &ui.Failure{Reason: "（测试）模拟恢复数据之后失败"}
	}
	r.Test.PauseAt(ctx, r.Home, "after-data")
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var parts []string
	if nv > 0 {
		parts = append(parts, fmt.Sprintf("%d 个数据卷", nv))
	}
	if nb > 0 {
		parts = append(parts, fmt.Sprintf("%d 个目录", nb))
	}
	if len(r.sc.projects) > 0 {
		parts = append(parts, fmt.Sprintf("%d 个 Compose 项目", len(r.sc.projects)))
	}
	s.End(strings.Join(parts, " · "))
	return nil
}

func volumeDriver(d string) string {
	if d == "" {
		return "local"
	}
	return d
}

func (r *migrate) usesVolume(name string) bool {
	for _, it := range r.sc.items {
		for _, m := range it.c.Mounts {
			if m.Type == "volume" && m.Name == name {
				return true
			}
		}
	}
	return false
}

// restoreVolume 恢复单个有名字的数据卷。当目标机上尚无同名卷但 local 绑定卷指向的宿主机目录
// 已存在时，同样视为已有底层存储：先建卷并完整备份原目录内容再清空替换，回滚时先放回原文件再删卷。
// 指向远端/外部共享存储（如 NFS/CIFS/分布式卷插件）的数据卷绝不静默回灌旧快照：必须经用户确认仅挂载原存储。
func (r *migrate) restoreVolume(ctx context.Context, v bundle.Volume) error {
	s, dc := r.Screen, r.Docker
	var meta struct {
		Driver  string            `json:"Driver"`
		Options map[string]string `json:"Options"`
		Labels  map[string]string `json:"Labels"`
	}
	if b, err := os.ReadFile(filepath.Join(r.pkg.dataDir, "volumes", v.Name+".json")); err == nil {
		_ = json.Unmarshal(b, &meta)
	}
	driver := meta.Driver
	if driver == "" {
		driver = v.Driver
	}
	r.in("v:" + v.Name)
	if spec.IsRemoteVolume(driver, meta.Options) {
		if r.chk != nil && r.chk.d.AttachVolume(v.Name) {
			return r.attachRemoteVolume(ctx, v.Name, driver, meta.Options, meta.Labels)
		}
		return &ui.Failure{
			Reason: fmt.Sprintf("数据卷 %s 使用远端/外部存储（%s），为了避免把旧快照写回旧服务器正在使用的同一份共享数据已中止迁入",
				v.Name, spec.RemoteVolumeDesc(driver, meta.Options)),
			Hint: "若要接回原远端存储，请重新运行迁入并在检查时确认只挂载不回灌旧快照（同时确保旧服务器已停止写入）；若要复制到独立存储，请改用独立本地卷或独立导出目录",
		}
	}
	cur, err := dc.InspectVolume(ctx, v.Name)
	existed := err == nil
	if err != nil && !docker.IsNotFound(err) {
		return &ui.Failure{Reason: "读取数据卷 " + v.Name + " 失败", Err: err}
	}
	dev := spec.LocalBindDevice(meta.Driver, meta.Options)
	if dev != "" && spec.IsSystemPath(dev) {
		return &ui.Failure{Reason: fmt.Sprintf("数据卷 %s 绑定了系统目录 %s，为了安全拒绝清空替换", v.Name, dev),
			Hint: "请改用非系统数据目录，或在排除该服务后手动迁移"}
	}
	if dev != "" && r.Docker.Local() {
		if fsType, mp, rerr := host.RemoteMountOf(dev); rerr == nil && fsType != "" {
			if r.chk != nil && r.chk.d.AttachVolume(v.Name) {
				return r.attachRemoteVolume(ctx, v.Name, driver, meta.Options, meta.Labels)
			}
			return &ui.Failure{
				Reason: fmt.Sprintf("数据卷 %s 绑定的目录 %s 位于远端/共享文件系统（%s，挂载点 %s），为了避免覆盖旧服务器共用的数据已中止迁入", v.Name, dev, fsType, mp),
				Hint:   "确认旧服务器已停止写入后重新运行迁入并在检查时选择仅挂载不回灌旧快照，或改用独立本地目录",
			}
		}
	}
	devExisted := false
	if dev != "" {
		st, ok, lerr := lstatExists(dev)
		if lerr != nil {
			return &ui.Failure{Reason: fmt.Sprintf("检查数据卷 %s 绑定的目录 %s 失败", v.Name, dev), Err: lerr}
		}
		if ok {
			if st.Mode()&os.ModeSymlink != 0 {
				dest, _ := os.Readlink(dev)
				return &ui.Failure{Kind: errLinked, Reason: preflight.LinkedBind(dev, dest)}
			}
			devExisted = true
		}
	}
	if err := r.prepareVolume(ctx, v.Name, cur, meta.Driver, meta.Options, meta.Labels, existed, dev, devExisted); err != nil {
		return err
	}
	p := s.StartProgress("卷 "+v.Name, v.Bytes, "")
	werr := r.writeVolumeStream(ctx, v, v.Name, mustClear(v.Name, existed || devExisted), p)
	p.Done(werr)
	if werr == nil && r.Test.Fails("volume:"+v.Name) {
		werr = errors.New("（测试）模拟写入失败")
	}
	if werr != nil {
		return &ui.Failure{Reason: "数据卷 " + v.Name + " 写入失败", Err: werr, Hint: "执行 df -h 检查磁盘空间"}
	}
	_ = os.RemoveAll(filepath.Join(r.pkg.dataDir, "volumes", v.Name))
	return nil
}

// writeVolumeStream 流式把迁移包里数据卷 v 的归档写入目标卷 target，并在同一遍读取中核对流 SHA-256 与源端清单一致。
func (r *migrate) writeVolumeStream(ctx context.Context, v bundle.Volume, target string, clear bool, progress io.Writer) error {
	rc := bundle.OpenStream(r.pkg.dataDir, "volumes/"+v.Name, v.Parts)
	defer rc.Close()
	sum := sha256.New()
	tee := io.TeeReader(rc, sum)
	var src io.Reader = tee
	if progress != nil {
		src = io.TeeReader(tee, progress)
	}
	var err error
	if clear {
		err = r.volumes(ctx).replace(ctx, target, src)
	} else {
		err = r.volumes(ctx).write(ctx, target, src)
	}
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, tee)
	if v.Stats != nil {
		if v.Stats.Digest != "" && hex.EncodeToString(sum.Sum(nil)) != v.Stats.Digest {
			return fmt.Errorf("数据卷 %s 写入时的归档校验和与源端清单不一致", v.Name)
		}
		r.out.verified.addVolume(*v.Stats)
	}
	return nil
}

// attachRemoteVolume 仅在新服务器登记远端/外部共享卷（若尚不存在），绝不向远端存储写回旧快照；
// 失败回滚时仅移除目标机上的卷登记，不改动远端存储内容。
func (r *migrate) attachRemoteVolume(ctx context.Context, name, driver string, opts, labels map[string]string) error {
	s, dc := r.Screen, r.Docker
	cur, err := dc.InspectVolume(ctx, name)
	existed := err == nil
	if err != nil && !docker.IsNotFound(err) {
		return &ui.Failure{Reason: "读取数据卷 " + name + " 失败", Err: err}
	}
	if existed {
		if volumeDriver(cur.Driver) != volumeDriver(driver) || !maps.Equal(cur.Options, opts) {
			return &ui.Failure{Reason: "新服务器上已有同名、但存储方式不同的数据卷 " + name + "，拒绝挂载",
				Hint: "确认新服务器上的这个卷可以删除后，执行 docker volume rm " + name + " 再重试"}
		}
		s.Detail("远端存储卷 %s 已存在，直接沿用、未写回旧快照数据", name)
	} else {
		if err := r.j.add(Entry{Op: opVolume, Name: name, Existed: false}); err != nil {
			return err
		}
		if err := dc.CreateVolume(ctx, name, driver, opts, labels); err != nil {
			return &ui.Failure{Reason: "数据卷 " + name + " 创建失败", Err: err, Hint: "确认新服务器能访问该远端存储并已安装对应的驱动或挂载工具"}
		}
		s.Detail("已挂载远端存储卷 %s，未写回旧快照数据", name)
	}
	_ = os.RemoveAll(filepath.Join(r.pkg.dataDir, "volumes", name))
	return nil
}

func (r *migrate) prepareVolume(ctx context.Context, name string, cur *docker.Volume, driver string, opts, labels map[string]string, existed bool, dev string, devExisted bool) error {
	s, dc := r.Screen, r.Docker
	entry := Entry{Op: opVolume, Name: name, Existed: existed}
	if !existed && dev != "" && !devExisted {
		// 本次新建的 local 绑定卷底层目录：回滚删卷后一并清理写入的数据，不留残余文件。
		entry.Path = dev
	}
	if existed {
		if volumeDriver(cur.Driver) != volumeDriver(driver) || !maps.Equal(cur.Options, opts) {
			return &ui.Failure{Reason: "新服务器上已有同名、但存储方式不同的数据卷 " + name + "，拒绝覆盖",
				Hint: "确认新服务器上的这个卷可以删除后，执行 docker volume rm " + name + " 再重试"}
		}
		entry.Backup = r.j.file("volume")
		s.Note("备份新服务器上原有的数据卷 · " + name)
		if err := r.saveVolume(ctx, name, entry.Backup); err != nil {
			return &ui.Failure{Reason: "没能先备份新服务器上原有的数据卷 " + name, Err: err, Hint: "执行 df -h 检查磁盘空间"}
		}
	}
	if err := r.j.add(entry); err != nil {
		return err
	}
	if existed {
		return nil
	}
	if dev != "" && !devExisted {
		if err := r.mkdirAll(dev, 0o755); err != nil {
			return &ui.Failure{Reason: "数据卷 " + name + " 绑定的目录 " + dev + " 创建失败", Err: err}
		}
	}
	if err := dc.CreateVolume(ctx, name, driver, opts, labels); err != nil {
		return &ui.Failure{Reason: "数据卷 " + name + " 创建失败", Err: err, Hint: "不是 local 驱动的卷，需要先在新服务器安装对应的卷插件"}
	}
	if !devExisted {
		return nil
	}
	backup := r.j.file("volume")
	s.Note("备份数据卷绑定的已有目录 · " + name)
	if err := r.saveVolume(ctx, name, backup); err != nil {
		return &ui.Failure{Reason: "没能先备份数据卷 " + name + " 绑定的已有目录 " + dev, Err: err, Hint: "执行 df -h 检查磁盘空间"}
	}
	return r.j.add(Entry{Op: opVolume, Name: name, Existed: false, Backup: backup})
}

func (r *migrate) saveVolume(ctx context.Context, name, path string) error {
	rc, err := r.volumes(ctx).read(ctx, name)
	if err != nil {
		return err
	}
	defer rc.Close()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// 接下来就要清空这个卷：边落盘边按还原时的同一套规则核验完整（含 tar 结束块），
	// 并刷盘确保备份持久化，避免残缺备份在清空原卷后无法回滚。
	pr, pw := io.Pipe()
	scanErr := make(chan error, 1)
	go func() {
		err := bundle.ScanArchive(pr, "dockhop-data")
		if err != nil {
			pr.CloseWithError(err)
		} else {
			_, _ = io.Copy(io.Discard, pr)
			pr.Close()
		}
		scanErr <- err
	}()
	_, err = io.Copy(f, io.TeeReader(rc, pw))
	pw.CloseWithError(err)
	if serr := <-scanErr; err == nil {
		err = serr
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = host.SyncDir(filepath.Dir(path))
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

func (r *migrate) restoreBind(ctx context.Context, b bundle.Bind) error {
	// 迁入前检查已经在路径本身是软链接时停下（见 preflight.LinkedBind），这里是动手之前最后再看一次：
	// 检查之后才被换成软链接的，同样不迁入；路径暂时读不到时也必须停下，不能当作不存在。
	if st, ok, err := lstatExists(b.Path); err != nil {
		return fmt.Errorf("检查目录 %s 失败：%w", b.Path, err)
	} else if ok && st.Mode()&os.ModeSymlink != 0 {
		dest, _ := os.Readlink(b.Path)
		return &ui.Failure{Kind: errLinked, Reason: preflight.LinkedBind(b.Path, dest)}
	}
	if r.Docker != nil && r.Docker.Local() {
		if fsType, mp, rerr := host.RemoteMountOf(b.Path); rerr == nil && fsType != "" {
			return &ui.Failure{
				Reason: fmt.Sprintf("目录 %s 位于远端/共享文件系统（%s，挂载点 %s），为了避免覆盖旧服务器正在使用的同一份共享数据已中止写入", b.Path, fsType, mp),
				Hint:   "重新运行迁入并在检查时选择保留该共享目录不回灌旧快照，或改用独立本地目录",
			}
		}
	}
	// 整个替换，还是原地换内容（单独挂载的目录不能改名），见 dirs.go。
	swap, err := r.newDirSwap(b.Path, b.Dir)
	if err != nil {
		return err
	}
	if err := r.mkdirAll(filepath.Dir(b.Path), 0o755); err != nil {
		return err
	}
	// 解压用的临时目录先记进日志：程序被强制结束时它会留下来，回滚时删掉。
	if err := r.j.add(Entry{Op: opStage, Path: swap.stage}); err != nil {
		return err
	}
	_ = os.RemoveAll(swap.stage)
	if err := os.Mkdir(swap.stage, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(swap.stage)
	rc := bundle.OpenStream(r.pkg.dataDir, "binds/"+b.ID, b.Parts)
	p := r.Screen.StartProgress("目录 "+ui.ShortPath(b.Path), b.Bytes, "")
	lost, stats, err := bundle.ExtractTreeWithStats(io.TeeReader(rc, p), swap.stage)
	rc.Close()
	p.Done(err)
	if err == nil && b.Stats != nil && !b.Stats.Equal(stats) {
		err = fmt.Errorf("目录 %s 解压时的清点结果与源端清单不一致", b.Path)
	}
	if err == nil && r.Test.Fails("bind:"+b.Path) {
		err = errors.New("（测试）模拟写入失败")
	}
	if err != nil {
		return err
	}
	staged := filepath.Join(swap.stage, strings.TrimPrefix(b.Path, "/"))
	st, err := os.Lstat(staged)
	if err != nil {
		return fmt.Errorf("迁移包里缺少 %s", b.Path)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("迁移包里的 %s 是软链接，拒绝使用", b.Path)
	}
	if err := r.swapIn(swap, staged); err != nil {
		return err
	}
	if b.Stats != nil {
		r.out.verified.addBind(stats)
	}
	_ = os.RemoveAll(filepath.Join(r.pkg.dataDir, "binds", b.ID))
	for _, l := range b.AllLinks() {
		if err := r.restoreLink(l.Link, l.Target); err != nil {
			return err
		}
	}
	if len(lost) > 0 {
		r.Screen.Warn("目录 %s 所在的磁盘不支持这些扩展属性，没能保留：%s", b.Path, lost)
	}
	return nil
}

// restoreLink 源端挂载的是软链接时，数据已经恢复到真实路径，在原路径重建同一个链接。
func (r *migrate) restoreLink(link, target string) error {
	if link == "" {
		return nil
	}
	if spec.IsSystemPrefix(link) {
		return fmt.Errorf("软链接路径 %s 属于系统敏感目录，为了安全拒绝创建", link)
	}
	st, existed, err := lstatExists(link)
	if err != nil {
		return fmt.Errorf("检查软链接路径 %s 失败：%w", link, err)
	}
	if existed {
		if st.Mode()&os.ModeSymlink != 0 {
			if host.RealPath(link) == host.RealPath(target) {
				return nil
			}
			dest, _ := os.Readlink(link)
			return fmt.Errorf("新服务器上已有软链接 %s，但它指向 %s（应该指向 %s）", link, dest, target)
		}
		return fmt.Errorf("新服务器上的 %s 已存在、不是软链接，没法让它指向迁移过来的 %s", link, target)
	}
	if err := r.mkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	if err := r.j.add(Entry{Op: opLink, Path: link}); err != nil {
		return err
	}
	return os.Symlink(target, link)
}

// installProject 把 Compose 项目目录和它引用的目录外文件放回原来的位置。逐个文件
// 安装（合并），不删除新服务器上这个目录里原有的其他文件；DockHop 自己的目录不动。
func (r *migrate) installProject(p bundle.Project) error {
	// 迁入前检查已经在要放文件的地方是软链接时停下（见 preflight.LinkedProject），这里是动手之前最后再看
	// 一次：检查之后才被换成软链接的，同样不放。
	var paths []string
	if p.DirParts > 0 {
		paths = append(paths, p.WorkingDir)
	}
	if p.OutParts > 0 {
		paths = append(paths, p.Outside...)
	}
	for _, path := range paths {
		if st, ok, err := lstatExists(path); err != nil {
			return fmt.Errorf("检查项目路径 %s 失败：%w", path, err)
		} else if ok && st.Mode()&os.ModeSymlink != 0 {
			dest, _ := os.Readlink(path)
			return &ui.Failure{Kind: errLinked, Reason: preflight.LinkedProject(p.Name, path, dest)}
		}
		if r.Docker != nil && r.Docker.Local() {
			if fsType, mp, rerr := host.RemoteMountOf(path); rerr == nil && fsType != "" {
				return &ui.Failure{
					Reason: fmt.Sprintf("Compose 项目 %s 的路径 %s 位于远端/共享文件系统（%s，挂载点 %s），为了避免覆盖旧服务器共用的项目文件已中止写入", p.Name, path, fsType, mp),
					Hint:   "请将项目文件放到独立本地目录，或排除该项目后手动迁移",
				}
			}
		}
	}
	skip := func(path string) bool { return spec.Within(path, r.Home) || spec.Within(path, r.pkg.workdir) }
	lost := host.LostXattrs{}
	if p.DirParts > 0 {
		dirLost, err := r.extractAndInstall("compose/"+p.Name+"/dir", p.DirParts, p.WorkingDir, skip)
		if err != nil {
			return err
		}
		lost.Add(dirLost)
	} else if st, err := os.Stat(p.WorkingDir); err != nil || !st.IsDir() {
		// 项目目录随挂载目录迁移（DirParts == 0）时，它本身可能是 restoreBind 刚建好的指向真实目录
		// 的软链接：这里用 os.Stat 跟过软链接确认它已经是目录，不再误触发 mkdirAll 的 os.Lstat 报错。
		if err := r.mkdirAll(p.WorkingDir, 0o755); err != nil {
			return err
		}
	}
	if p.OutParts > 0 {
		outLost, err := r.extractAndInstall("compose/"+p.Name+"/outside", p.OutParts, "/", skip)
		if err != nil {
			return err
		}
		lost.Add(outLost)
	}
	if len(lost) > 0 {
		r.Screen.Warn("Compose 项目 %s 的文件所在的磁盘不支持这些扩展属性，没能保留：%s", p.Name, lost)
	}
	return nil
}

// extractAndInstall 把迁移包里的 prefix 解到临时目录，再逐个放到 dest 下（见 installTree）。返回因为磁盘不支持
// 没能保留的扩展属性（临时目录、dest 所在的磁盘）。
func (r *migrate) extractAndInstall(prefix string, parts int, dest string, skip func(string) bool) (host.LostXattrs, error) {
	stage := filepath.Join(r.pkg.workdir, "stage-"+strings.ReplaceAll(prefix, "/", "-"))
	_ = os.RemoveAll(stage)
	if err := os.Mkdir(stage, 0o700); err != nil {
		return nil, err
	}
	defer os.RemoveAll(stage)
	rc := bundle.OpenStream(r.pkg.dataDir, prefix, parts)
	lost, err := bundle.ExtractTree(rc, stage)
	rc.Close()
	if err != nil {
		return nil, err
	}
	installed, err := r.installTree(stage, dest, skip)
	lost.Add(installed)
	return lost, err
}
