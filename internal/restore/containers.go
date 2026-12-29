package restore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/compose"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/preflight"
	"github.com/lx969788249/dockhop/internal/spec"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 创建容器：独立容器按原始配置创建，Compose 项目的容器交给 Compose 创建，再放回容器里的改动和
// 匿名卷的数据；网络按迁移记录创建。这里只创建、不启动，先后顺序由 startup.go 安排。

// citem 是要迁入的一个容器。
type citem struct {
	m     bundle.Container
	raw   json.RawMessage
	c     *docker.Container
	newID string
	img   string // 创建容器用的镜像（算过之后缓存）

	startedAt      time.Time     // 在新服务器上启动它的时候
	ready          bool          // 已经确认就绪
	extra          time.Duration // 等它就绪时额外多给的时间（见 unit.again）
	readyRestarts  int           // 首次就绪时记录的 RestartCount，供提交前复查检测中途重启
	readyStartedAt string        // 首次就绪时记录的 StartedAt
}

func (it *citem) name() string { return it.m.Name }

// want 是迁过去之后容器应该是什么状态（见 citem.want）。
type want int

const (
	wantRunning want = iota + 1
	wantPaused
	wantStopped
)

// want 是迁过去之后这个容器应该是什么状态：和旧服务器上一样，一直在重启的也算在运行。启动哪些、等它
// 就绪、提交前复查、结果摘要都按它判断：原来在运行的，迁完自己退出了，哪怕退出码是 0 也算没成功。
func (it *citem) want() want {
	switch {
	case it.c.State.Paused:
		return wantPaused
	case it.c.State.Running || it.c.State.Status == "restarting":
		return wantRunning
	}
	return wantStopped
}

// starts 表示迁过去要启动它（暂停着的启动、就绪之后再暂停）。
func (it *citem) starts() bool { return it.want() != wantStopped }

// 容器里没挂载出来的改动分两部分恢复：删除的文件做进镜像（Docker 没有删除容器里文件的接口，
// 只能在临时容器里删掉再 commit，见 imageWithout）；新增和修改的文件在容器创建之后、启动之前
// 写进这个容器（applyChanges）。这样每个容器的新增、修改都是它自己的，镜像只承载删除。

// baseImage 是创建容器用的原镜像：旧版本镜像、改名后的 digest 镜像，或者原来的镜像名。
func (r *migrate) baseImage(it *citem) string {
	if it.m.OldImage != "" {
		return it.m.OldImage
	}
	if v := r.imageAs[it.c.Config.Image]; v != "" {
		return v
	}
	return it.c.Config.Image
}

func deletedOf(it *citem) []string {
	if it.m.Changes == nil {
		return nil
	}
	return it.m.Changes.Deleted
}

// image 是创建这个独立容器用的镜像：原镜像，容器里删除过文件时是删掉这些文件的镜像。
func (r *migrate) image(ctx context.Context, it *citem) (string, error) {
	if it.img != "" {
		return it.img, nil
	}
	img, err := r.imageWithout(ctx, r.baseImage(it), deletedOf(it), it.m.Name)
	if err != nil {
		return "", fmt.Errorf("容器 %s 里删除过的文件没能在新容器里删除：%v", it.m.Name, err)
	}
	it.img = img
	return img, nil
}

// serviceImage 是 Compose 服务的镜像。同一个服务的副本只能用同一个镜像（覆盖文件按服务写），
// 所以镜像里只删掉每个副本都删过的文件；只有部分副本删过的文件，别的副本里还在，不能删，
// 在删过它的副本里就会重新出现，这里明确提示。新增和修改的文件不在镜像里，每个副本各写各的。
func (r *migrate) serviceImage(ctx context.Context, project, svc string, reps []*citem) (string, error) {
	base := r.baseImage(reps[0])
	for _, it := range reps[1:] {
		if b := r.baseImage(it); b != base {
			r.Screen.Warn("Compose 服务 %s 的副本用的镜像不一样（%s、%s），都按第一个副本的镜像创建", svc, base, b)
			break
		}
	}
	common := deletedOf(reps[0])
	for _, it := range reps[1:] {
		common = intersect(common, deletedOf(it))
	}
	for _, it := range reps {
		if extra := len(deletedOf(it)) - len(common); extra > 0 {
			r.Screen.Warn("容器 %s 里删除过的 %d 个文件在新服务器上会重新出现：同一个 Compose 服务的副本只能用同一个镜像，"+
				"别的副本里还有这些文件", it.m.Name, extra)
		}
	}
	img, err := r.imageWithout(ctx, base, common, project+"-"+svc)
	if err != nil {
		return "", fmt.Errorf("删除过的文件没能在 Compose 服务 %s 的新容器里删除：%v", svc, err)
	}
	for _, it := range reps {
		it.img = img
	}
	return img, nil
}

func intersect(a, b []string) []string {
	in := map[string]bool{}
	for _, v := range b {
		in[v] = true
	}
	var out []string
	for _, v := range a {
		if in[v] {
			out = append(out, v)
		}
	}
	return out
}

// imageWithout 做出删掉 deleted 这些文件的镜像 dockhop-image:<name>：在临时容器里删除，再在
// 这台服务器上 commit（本机 commit 没问题，只是导出 commit 的镜像有问题）。镜像的配置和原镜像
// 相同，容器的配置照常来自原始配置。没有要删的文件时就是原镜像。
func (r *migrate) imageWithout(ctx context.Context, base string, deleted []string, name string) (string, error) {
	if len(deleted) == 0 {
		return base, nil
	}
	if r.volumes(ctx).helperBin == "" {
		r.Screen.Warn("%s 里删除过 %d 个文件，Docker 不在这台服务器上，没法在新容器里删除它们（文件还在，来自镜像）", name, len(deleted))
		return base, nil
	}
	dc := r.Docker
	baseRaw, err := dc.InspectImageRaw(ctx, base)
	if err != nil {
		return "", err
	}
	var baseImg struct {
		Config struct {
			Entrypoint []string `json:"Entrypoint"`
			Cmd        []string `json:"Cmd"`
			User       string   `json:"User"`
		} `json:"Config"`
	}
	_ = json.Unmarshal(baseRaw, &baseImg)
	bc := baseImg.Config
	// 临时容器只改入口命令（删除文件）和用户（root 才能删）；commit 时把入口命令、命令和
	// 用户改回原镜像的，镜像的其他配置本来就和原镜像一样。
	tmp := map[string]any{
		"Image": base, "Entrypoint": append([]string{"/dockhop-helper", "__remove"}, deleted...),
		"HostConfig": helperHostConfig(r.volumes(ctx).helperBin),
	}
	commitCfg := map[string]any{"Entrypoint": nonNil(bc.Entrypoint), "Cmd": nonNil(bc.Cmd)}
	if bc.User != "" && bc.User != "root" && bc.User != "0" && bc.User != "0:0" {
		tmp["User"] = "0:0"
		commitCfg["User"] = bc.User
	}
	// 这个临时容器不能带 dockhop.helper 标签：commit 时标签会进到镜像里，再跟着镜像到
	// 迁入的容器上。所以记进事务日志，程序被强制结束后由回滚或提交后的清理删除。
	helper := fmt.Sprintf("dockhop-helper-%s-%d", runID, r.volumes(ctx).n.Add(1))
	if err := r.j.add(Entry{Op: opHelper, Name: helper}); err != nil {
		return "", err
	}
	id, err := dc.CreateContainer(ctx, helper, tmp)
	if err != nil {
		return "", err
	}
	defer dc.RemoveContainerAndVolumes(context.WithoutCancel(ctx), id)
	if err := dc.StartContainer(ctx, id); err != nil {
		return "", err
	}
	if code, err := dc.WaitContainer(ctx, id); err != nil || code != 0 {
		if logs := strings.TrimSpace(dc.ContainerLogs(ctx, id, 5)); logs != "" && r.Log != nil {
			r.Log.LocalBlock("删除容器 "+name+" 内旧文件临时容器输出：", logs)
		}
		if err != nil {
			return "", fmt.Errorf("删除文件失败：%v", err)
		}
		return "", fmt.Errorf("删除文件失败（退出码 %d，详情见本地日志）", code)
	}
	tag := name
	if len(tag) > 128 {
		tag = tag[:128]
	}
	if err := r.noteTag(ctx, "dockhop-image:"+tag); err != nil {
		return "", err
	}
	if _, err := dc.CommitWithConfig(ctx, id, "dockhop-image", tag, commitCfg); err != nil {
		return "", err
	}
	return "dockhop-image:" + tag, nil
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// applyChanges 在容器创建之后、启动之前，把它里面新增和修改的文件写进去。
func (r *migrate) applyChanges(ctx context.Context, it *citem) error {
	ch := it.m.Changes
	if ch == nil || (len(ch.Paths) == 0 && len(ch.Dirs) == 0) {
		return nil
	}
	rc := bundle.OpenStream(r.pkg.dataDir, "changes/"+it.m.Name, ch.Parts)
	defer rc.Close()
	if err := r.Docker.PutArchive(ctx, it.newID, "/", rc); err != nil {
		return fmt.Errorf("容器 %s 里的改动没能写入：%v", it.m.Name, err)
	}
	return nil
}

// createContainer 用原始配置创建一个独立容器（不启动）。
func (r *migrate) createContainer(ctx context.Context, it *citem) error {
	img, err := r.image(ctx, it)
	if err != nil {
		return err
	}
	imgRaw, _ := r.Docker.InspectImageRaw(ctx, img)
	built, err := spec.Rebuild{
		Raw: it.raw, Image: img, ImageConfig: imgRaw,
		Source: spec.SourceDefaults{CgroupVersion: r.pkg.m.Source.CgroupVersion, LoggingDriver: r.pkg.m.Source.LoggingDriver, DefaultRuntime: r.pkg.m.Source.DefaultRuntime},
		NameOf: r.pkg.nameOfOld,
		Port: func(ip, port, cport, proto string) (string, string, bool) {
			ch, ok := r.chk.d.PortFor(preflight.PortRef{Container: it.m.Name, HostIP: ip, HostPort: port, ContainerPort: cport, Proto: proto})
			if !ok {
				return ip, port, true
			}
			if ch.Drop {
				return "", "", false
			}
			return ch.NewIP, ch.NewPort, true
		},
		AutoIP:       func(n string) bool { return r.chk.d.AutoIPFor(it.m.Name, n) },
		MultiNetwork: r.Docker.AtLeast("1.44"),
	}.Build()
	if err != nil {
		return fmt.Errorf("容器 %s 的配置有问题：%v", it.m.Name, err)
	}
	wantImg := ""
	if img, err := r.Docker.InspectImage(ctx, it.img); err == nil {
		wantImg = img.ID
	}
	if err := r.j.add(Entry{Op: opContainer, Name: it.m.Name, Image: wantImg}); err != nil {
		return err
	}
	id, err := r.Docker.CreateContainer(ctx, it.m.Name, built.Body)
	if err != nil {
		if docker.IsClientError(err) {
			// Docker 返回明确的 4xx 拒绝（例如 409 同名冲突），说明本次事务没有建出该容器，
			// 记下 opNotCreated 防止回滚按名字误删他人刚建的同名容器。
			_ = r.j.add(Entry{Op: opNotCreated, Name: it.m.Name})
		}
		return fmt.Errorf("容器 %s 创建失败：%v", it.m.Name, err)
	}
	// 建好就记下 ID，回滚按它删（见 opCreated）。记不下来就马上删掉它：留着的话，回滚分不清它是不是这次建的。
	if err := r.j.add(Entry{Op: opCreated, Name: it.m.Name, ID: id}); err != nil {
		_ = r.Docker.RemoveContainerAndVolumes(context.WithoutCancel(ctx), id)
		return err
	}
	it.newID = id
	for _, c := range built.Connects {
		if err := r.Docker.ConnectNetwork(ctx, c.Network, id, c.Endpoint); err != nil {
			return fmt.Errorf("容器 %s 连接网络 %s 失败：%v", it.m.Name, c.Network, err)
		}
	}
	return nil
}

// nameOfOld 把旧服务器上的容器 ID（或前缀）换成容器名。
func (pkg *bundleFiles) nameOfOld(ref string) string {
	for _, c := range pkg.m.Containers {
		if c.ID == ref || c.Name == ref || (len(ref) >= 12 && strings.HasPrefix(c.ID, ref)) {
			return c.Name
		}
	}
	return ""
}

// transplantAnonymous 把迁移过来的匿名卷数据放进新容器的匿名卷：匿名卷只有随机编号，
// 新容器创建时 Docker 给它新建了一个（可能还复制了镜像里的文件），清空后写入迁移的数据。
func (r *migrate) transplantAnonymous(ctx context.Context, it *citem, newID string) error {
	return r.transplantAnonymousWith(ctx, it, newID, nil)
}

func (r *migrate) transplantAnonymousWith(ctx context.Context, it *citem, newID string, cur *docker.Container) error {
	var src struct {
		Mounts []docker.Mount `json:"Mounts"`
	}
	_ = json.Unmarshal(it.raw, &src)
	for _, m := range src.Mounts {
		if m.Type != "volume" || !spec.IsAnonymousVolume(m.Name) || spec.IsExplicitNamedVolume(it.c, m.Name) || r.sc.explicitVolumes[m.Name] {
			continue
		}
		v, ok := r.sc.anonVolumes[m.Name]
		if !ok {
			continue
		}
		if cur == nil {
			c, _, err := r.Docker.InspectContainer(ctx, newID)
			if err != nil {
				return err
			}
			cur = c
		}
		target := ""
		named := ""
		for _, nm := range cur.Mounts {
			if nm.Type == "volume" && nm.Destination == m.Destination {
				if spec.IsAnonymousMount(cur, nm) && !r.sc.preExistingVolumes[nm.Name] && !r.sc.explicitVolumes[nm.Name] {
					target = nm.Name
				} else {
					named = nm.Name
				}
			}
		}
		if named != "" {
			// 绝不清空有名字的数据卷：配置漂移导致 Compose 把原匿名卷挂载成了已有外部命名卷或新命名卷，
			// 直接清空会破坏目标机原有业务数据且无回滚备份。
			return fmt.Errorf("容器 %s 的 %s 在旧服务器上是匿名卷，但在新服务器上挂载了有名字的数据卷 %s（配置文件与旧服务器运行状态不一致），为了保护数据已中止迁入", it.m.Name, m.Destination, named)
		}
		if target == "" {
			r.Screen.Warn("容器 %s 的 %s 在新服务器上不是匿名卷了，那里的数据没有迁入", it.m.Name, m.Destination)
			continue
		}
		r.Screen.Detail("匿名卷：%s 的 %s 沿用迁移过来的数据", it.m.Name, m.Destination)
		if err := r.writeVolumeStream(ctx, v, target, true, nil); err != nil {
			return fmt.Errorf("容器 %s 的匿名卷（%s）数据写入失败：%v", it.m.Name, m.Destination, err)
		}
	}
	return nil
}

// createProject 用 Compose 创建项目的容器（不启动），放回匿名卷的数据和容器里的改动。
func (r *migrate) createProject(ctx context.Context, u *unit) error {
	if r.tool == nil {
		return errors.New("新服务器没有安装 docker compose")
	}
	p := u.project
	members := u.items
	// -f 按旧服务器上的原样写法传（在项目目录里运行），容器标签里记的配置文件才和原来一样。
	files := p.ConfigArgs
	if len(files) == 0 {
		files = p.ConfigFiles
	}
	cp := compose.Project{Name: p.Name, WorkingDir: p.WorkingDir, Files: append([]string(nil), files...), EnvFiles: append([]string(nil), p.EnvFiles...)}
	services := uniqueServices(members)
	configured, err := r.tool.Services(ctx, cp)
	if err != nil {
		r.Log.LocalPrintf("读不出 Compose 项目 %s 的配置：%v", p.Name, err)
	} else if configured != nil {
		// 安装项目文件合并进真实 WorkingDir 后再核对一次展开结果，拦截目标目录残留 .env 改写卷名或绑定路径。
		if merr := checkProjectMountsAt(p.Name, p.WorkingDir, "", configured, members); merr != nil {
			return merr
		}
	}
	// 旧版本镜像、改名的 digest 镜像、删掉了文件的镜像，以及只写了 build: 没写 image: 的服务
	// （避免 v1→v2 默认镜像名 proj_svc / proj-svc 不一致或触发重新构建）：用一个临时的覆盖文件
	// 按服务指定旧容器实际用的镜像，不改用户自己的文件。
	override := map[string]map[string]string{}
	for _, svc := range services {
		reps := replicas(members, svc)
		img, err := r.serviceImage(ctx, p.Name, svc, reps)
		if err != nil {
			return err
		}
		cfg, hasCfg := configured[svc]
		if img != reps[0].c.Config.Image || (hasCfg && cfg.Image == "" && img != "") {
			override[svc] = map[string]string{"image": img}
		}
	}
	if len(override) > 0 {
		path := filepath.Join(r.pkg.workdir, "dockhop-override-"+p.Name+".yml")
		b, _ := json.Marshal(map[string]any{"services": override}) // JSON 也是合法的 YAML
		if err := os.WriteFile(path, b, 0o600); err != nil {
			return err
		}
		cp.Files = append(cp.Files, path)
	}
	nets, err := r.Docker.Networks(ctx)
	if err != nil {
		return fmt.Errorf("创建 Compose 项目 %s 前读取网络列表失败：%v", p.Name, err)
	}
	var before []string
	for _, n := range nets {
		full, err := r.Docker.InspectNetwork(ctx, n.ID)
		if docker.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("创建 Compose 项目 %s 前读取网络 %s 失败：%v", p.Name, n.Name, err)
		}
		if full.Labels["com.docker.compose.project"] == p.Name {
			before = append(before, full.Name)
		}
	}
	if err := r.j.add(Entry{Op: opComposeUp, Name: p.Name, Names: before}); err != nil {
		return err
	}
	// 一个服务可能有多个副本（deploy.replicas、--scale）：按旧服务器上的个数创建，
	// 再按副本编号一一对应，每个副本的匿名卷和容器里的改动放进对应的新容器。
	// 只在个数和配置文件里写的不一样时才加 --scale：有的 Compose 版本（例如 2.17）会把它
	// 算进记在容器上的配置摘要，之后用户自己 docker compose up 时就会重建容器。
	// --no-build 防止镜像已就位时还触发构建，--no-deps 防止拉起未迁移的依赖服务。
	args := append([]string{"up", "--no-start", "--no-build", "--no-deps"}, r.tool.PullMissing(ctx)...)
	for _, svc := range services {
		want, have := len(replicas(members, svc)), 1
		if c, ok := configured[svc]; ok {
			have = c.Replicas()
		}
		if want != have {
			args = append(args, "--scale", fmt.Sprintf("%s=%d", svc, want))
		}
	}
	if err := r.tool.Exec(ctx, cp, r.Log.LocalPrintf, append(args, services...)...); err != nil {
		var ce *compose.ExecError
		if errors.As(err, &ce) && ce.Detail != "" {
			return &ui.Failure{Reason: "Compose 项目 " + p.Name + " 的 " + ce.Cmd + " 失败", Local: ce.Detail}
		}
		return err
	}
	list, err := r.Docker.ContainersByLabel(ctx, "com.docker.compose.project="+p.Name)
	if err != nil {
		return err
	}
	type matched struct {
		it   *citem
		name string
		id   string
	}
	var pairs []matched
	for _, svc := range services {
		old := replicas(members, svc)
		var created []docker.ContainerSummary
		for _, c := range list {
			if c.Labels["com.docker.compose.service"] == svc {
				created = append(created, c)
			}
		}
		sort.SliceStable(created, func(i, j int) bool {
			return replicaNumber(created[i].Labels) < replicaNumber(created[j].Labels)
		})
		if len(created) != len(old) {
			return fmt.Errorf("服务 %s 在旧服务器上有 %d 个容器，新服务器上创建出了 %d 个", svc, len(old), len(created))
		}
		for i, it := range old {
			name := created[i].Name()
			if name == "" {
				name = it.m.Name
			}
			pairs = append(pairs, matched{it: it, name: name, id: created[i].ID})
		}
	}
	for _, m := range pairs {
		m.it.newID = m.id
		if err := r.j.add(Entry{Op: opCreated, Name: m.name, ID: m.id, Names: []string{p.Name}}); err != nil {
			return err
		}
	}
	for _, it := range members {
		newC, _, err := r.Docker.InspectContainer(ctx, it.newID)
		if err != nil {
			return fmt.Errorf("创建容器 %s 后读不到挂载状态：%v", it.m.Name, err)
		}
		if err := verifyCreatedMounts(p.Name, it, newC); err != nil {
			return err
		}
		if err := r.transplantAnonymousWith(ctx, it, it.newID, newC); err != nil {
			return err
		}
		if err := r.applyChanges(ctx, it); err != nil {
			return err
		}
	}
	u.services, u.configured = services, configured
	return nil
}

// verifyCreatedMounts 在容器创建后、回填匿名卷与启动之前，复用 spec.CompareMounts 双向核对新容器与旧服务器运行容器的实际挂载。
func verifyCreatedMounts(project string, it *citem, newC *docker.Container) error {
	if it.c == nil || newC == nil {
		return nil
	}
	mismatches := spec.CompareMounts(
		spec.ContainerMounts(it.c),
		spec.ContainerMounts(newC),
		spec.MountCompareOpts{ExactRW: true},
	)
	if len(mismatches) > 0 {
		return driftFailure(project, it.m.Service, mismatches[0].Target, mismatches[0].Detail)
	}
	return nil
}

// replicas 是服务 svc 在旧服务器上的容器，按副本编号排好。
func replicas(items []*citem, svc string) []*citem {
	var out []*citem
	for _, it := range items {
		if it.m.Service == svc {
			out = append(out, it)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return replicaNumber(out[i].c.Config.Labels) < replicaNumber(out[j].c.Config.Labels)
	})
	return out
}

// replicaNumber 是 Compose 给容器记的副本编号（com.docker.compose.container-number）。
func replicaNumber(labels map[string]string) int {
	n, _ := strconv.Atoi(labels["com.docker.compose.container-number"])
	return n
}

func uniqueServices(items []*citem) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.m.Service)
	}
	return uniq(out)
}

func uniq(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range list {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// ensureNetwork 按迁移记录创建网络；新服务器上已有同名、核心设置相同的网络时沿用。
func (r *migrate) ensureNetwork(ctx context.Context, name string, raw json.RawMessage) error {
	var n struct {
		Name       string            `json:"Name"`
		Driver     string            `json:"Driver"`
		Internal   bool              `json:"Internal"`
		Attachable bool              `json:"Attachable"`
		EnableIPv6 bool              `json:"EnableIPv6"`
		EnableIPv4 *bool             `json:"EnableIPv4"`
		Options    map[string]string `json:"Options"`
		Labels     map[string]string `json:"Labels"`
		IPAM       struct {
			Driver  string              `json:"Driver"`
			Options map[string]string   `json:"Options"`
			Config  []docker.IPAMConfig `json:"Config"`
		} `json:"IPAM"`
	}
	if err := json.Unmarshal(raw, &n); err != nil {
		return fmt.Errorf("网络 %s 的配置读不懂：%v", name, err)
	}
	if cur, err := r.Docker.InspectNetwork(ctx, name); err == nil {
		if cur.Internal != n.Internal {
			if !r.chk.d.AllowIsolationFor(name) {
				return fmt.Errorf("新服务器上已有同名网络 %s，但外部访问隔离设置与旧服务器不同；为了安全没有改动或复用它", name)
			}
			r.Screen.Detail("按检查时的选择沿用新服务器上隔离设置不同的已有网络 %s", name)
			return nil
		}
		if r.chk.d.ReuseExisting(name) {
			r.Screen.Detail("按检查时的选择沿用新服务器上已有的网络 %s", name)
			return nil
		}
		if driverName(cur.Driver) != driverName(n.Driver) || !sameSubnets(cur.IPAM.Config, n.IPAM.Config) && !r.chk.d.AutoSubnetFor(name) {
			return fmt.Errorf("新服务器上已有同名网络 %s，但设置和旧服务器不同；为了不影响用它的其他容器，没有改动它", name)
		}
		if !maps.Equal(cur.Labels, n.Labels) {
			r.Screen.Info("网络 %s 已存在，只是标签和旧服务器不同，直接沿用，不做修改", name)
		}
		return nil
	} else if !docker.IsNotFound(err) {
		return err
	}
	ipam := map[string]any{"Driver": n.IPAM.Driver, "Options": n.IPAM.Options}
	if !r.chk.d.AutoSubnetFor(name) {
		ipam["Config"] = n.IPAM.Config
	}
	body := map[string]any{
		"Name": name, "Driver": n.Driver, "Internal": n.Internal, "Attachable": n.Attachable,
		"EnableIPv6": n.EnableIPv6, "Options": n.Options, "Labels": n.Labels, "IPAM": ipam, "CheckDuplicate": true,
	}
	if n.EnableIPv4 != nil {
		body["EnableIPv4"] = *n.EnableIPv4
	}
	if err := r.j.add(Entry{Op: opNetwork, Name: name}); err != nil {
		return err
	}
	id, err := r.Docker.CreateNetwork(ctx, body)
	if err != nil {
		if docker.IsClientError(err) {
			_ = r.j.add(Entry{Op: opNetNotCreated, Name: name})
		}
		return fmt.Errorf("网络 %s 创建失败：%v", name, err)
	}
	if err := r.j.add(Entry{Op: opNetCreated, Name: name, ID: id}); err != nil {
		_ = r.Docker.RemoveNetwork(context.WithoutCancel(ctx), id)
		return err
	}
	return nil
}

// checkComposeNetwork 在交给 Compose 建网之前复核目标机已有的同名网络：
// 若目标机已存在外部访问隔离设置或驱动不一致的同名网络，提前拦截而不是放任 Compose 静默降级或破坏后才报错。
func (r *migrate) checkComposeNetwork(ctx context.Context, name string, raw json.RawMessage) error {
	var want struct {
		Driver   string `json:"Driver"`
		Internal bool   `json:"Internal"`
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		return fmt.Errorf("网络 %s 的配置读不懂：%v", name, err)
	}
	cur, err := r.Docker.InspectNetwork(ctx, name)
	if docker.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if cur.Internal != want.Internal && !r.chk.d.AllowIsolationFor(name) {
		return fmt.Errorf("新服务器上已有同名网络 %s，但外部访问隔离设置与旧服务器不同；为了安全没有改动或复用它", name)
	}
	if driverName(cur.Driver) != driverName(want.Driver) {
		return fmt.Errorf("新服务器上已有同名网络 %s，但网络驱动与旧服务器不同；为了不影响其他容器没有改动它", name)
	}
	return nil
}

func driverName(d string) string {
	if d == "" {
		return "bridge"
	}
	return d
}

func sameSubnets(a, b []docker.IPAMConfig) bool {
	sa, sb := subnets(a), subnets(b)
	return strings.Join(sa, ",") == strings.Join(sb, ",")
}

func subnets(cfg []docker.IPAMConfig) []string {
	var out []string
	for _, c := range cfg {
		if c.Subnet != "" {
			out = append(out, c.Subnet)
		}
	}
	sort.Strings(out)
	return out
}
