package preflight

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/spec"
	"github.com/lx969788249/dockhop/internal/ui"
)

// Runner 反复检查、让用户处理问题，直到没有需要处理的问题。
type Runner struct {
	Screen  *ui.Screen
	Prompt  *ui.Prompter
	Auto    bool // --yes：自动采用推荐做法
	Collect func() (*Target, error)
	// AutoWorkdir 在默认工作目录空间不够（disk_base）且尚未手动指定 Workdir 时静默寻找更大的本地磁盘目录；
	// 返回非空路径时会直接切换并重查，不打断用户。为空时不自动切换。
	AutoWorkdir func(plan *bundle.Plan, t *Target, res *Result) string
	shown       map[string]bool // 已经显示过的说明和提醒，重新检查时不重复显示
	raised      bool
}

// Raised 表示这次检查有没有提醒过用户留意、或者问过用户怎么处理（只是说一声的不算）。
func (r *Runner) Raised() bool { return r.raised }

// firstTime 表示这个问题是第一次出现：重新检查时同样的说明和提醒不再显示。
func (r *Runner) firstTime(i Issue) bool {
	if r.shown[i.Title] {
		return false
	}
	r.shown[i.Title] = true
	return true
}

// autoRounds 是 --yes 自动处理最多做几轮。
const autoRounds = 3

// errRecheck 表示用户处理好了、要重新检查。
var errRecheck = errors.New("重新检查")

// Run 执行检查。返回 nil 表示可以继续，Decisions 里是用户的选择。
func (r *Runner) Run(plan *bundle.Plan, d *Decisions, o Options) (*Result, error) {
	if r.shown == nil {
		r.shown = map[string]bool{}
	}
	auto := r.Auto
	triedAutoDir := false
	for round := 1; ; round++ {
		if d.Workdir != "" {
			o.BaseDir = host.WorkspaceRoot(d.Workdir)
		}
		t, err := r.Collect()
		if ui.Canceled(err) {
			return nil, err
		}
		if err != nil {
			return nil, &ui.Failure{Reason: "读取新服务器的情况失败", Err: err}
		}
		revalidateApprovals(plan, t, d)
		res := Evaluate(plan, t, d, o)
		if !triedAutoDir && d.Workdir == "" && r.AutoWorkdir != nil && slices.ContainsFunc(res.Issues, func(i Issue) bool { return i.Kind == "disk_base" }) {
			triedAutoDir = true
			if dir := r.AutoWorkdir(plan, t, res); dir != "" {
				d.Workdir = dir
				round--
				continue
			}
		}
		asks, stops := r.classify(res.Issues)
		if len(stops) > 0 {
			return res, r.stop(stops)
		}
		if len(asks) == 0 {
			return res, nil
		}
		r.raised = true
		// 自动处理了几轮还有问题（处理一个又冒出另一个、或者处理不了）：交给用户。
		// 每轮处理完都会再检查一次，最后一轮处理好了也算数。
		if auto && round > autoRounds {
			if !r.Prompt.Interactive() {
				return res, &ui.Failure{Reason: "自动处理之后仍有问题没有解决：" + asks[0].Title, Hint: "查看上面的问题，处理后重新运行"}
			}
			auto = false
		}
		if err := r.handle(asks, plan, t, d, auto); err != nil {
			return res, err
		}
	}
}

// classify 把检查出的问题分开：说明和提醒当场显示（重新检查时同样的不再显示），要问的和要停下的交回去。
func (r *Runner) classify(issues []Issue) (asks, stops []Issue) {
	for _, i := range issues {
		switch i.Level {
		case Note:
			if r.firstTime(i) {
				r.Screen.Info("%s", i.Title)
			}
		case Info:
			if r.firstTime(i) {
				r.raised = true
				r.Screen.Warn("%s", i.Title)
			}
		case Ask:
			asks = append(asks, i)
		case Stop:
			stops = append(stops, i)
		}
	}
	return asks, stops
}

// stop 在有没法继续的问题时停下：只有一个时，原因和建议都写在最后的结果里，这里不重复；好几个时先都列出来。
func (r *Runner) stop(stops []Issue) error {
	r.Screen.Hold()
	if len(stops) > 1 {
		r.Screen.Println(fmt.Sprintf("发现 %d 个无法继续的问题，还没有下载或改动任何东西：", len(stops)))
		r.list("✗", stops)
	}
	return &ui.Failure{Reason: stops[0].Title, Hint: stops[0].Hint}
}

// handle 处理这一轮要处理的问题（auto 时自动采用推荐的做法），都处理了返回 nil，接着重新检查。不能提问、
// 又不自动处理时，列出问题停下。
func (r *Runner) handle(asks []Issue, plan *bundle.Plan, t *Target, d *Decisions, auto bool) error {
	if !r.Prompt.Interactive() && !auto {
		r.Screen.Hold()
		r.Screen.Println(fmt.Sprintf("发现 %d 个需要处理的问题，还没有下载或改动任何东西：", len(asks)))
		r.list("!", asks)
		return &ui.Failure{Reason: asks[0].Title,
			Hint: "处理后重新运行；或者加上 --yes，自动采用推荐的做法（例如自动换一个空闲端口）"}
	}
	if !auto {
		r.Screen.Hold()
		r.Screen.Println(fmt.Sprintf("发现 %d 个需要处理的问题（还没有下载或改动任何东西）：", len(asks)))
	}
	for i, a := range asks {
		err := r.resolve(a, plan, t, d, i+1, len(asks), auto)
		if errors.Is(err, errRecheck) {
			break
		}
		if err != nil {
			return resolveFailure(a, err, auto)
		}
	}
	if !auto {
		r.Screen.Println("\n重新检查……")
	}
	return nil
}

// list 列出问题和建议，mark 是每行开头的记号（✗ 没法继续的，! 要处理的）。
func (r *Runner) list(mark string, issues []Issue) {
	for _, i := range issues {
		r.Screen.Println("  " + mark + " " + i.Title)
		if i.Hint != "" {
			r.Screen.Println("    建议：" + i.Hint)
		}
	}
}

// resolveFailure 是处理问题 a 时出的错 err 的结果：检查没通过的（*ui.Failure）照原样；用户选了取消的，说明
// 取消了什么、接下来怎么办；别的（例如回答时按了 Ctrl+C）原样返回。
func resolveFailure(a Issue, err error, auto bool) error {
	var f *ui.Failure
	if errors.As(err, &f) {
		return f
	}
	if errors.Is(err, errCancel) {
		hint := "处理后用同一个链接重新迁入即可继续"
		if auto {
			hint = "这个问题没法自动处理，请处理后重新运行"
		}
		return &ui.Failure{Reason: "已取消：" + a.Title, Hint: hint}
	}
	return err
}

var errCancel = errors.New("取消")

// resolve 处理一个问题。返回 nil 表示已经记下选择，errRecheck 表示要重新检查，
// errCancel 表示取消迁入。auto 时自动采用推荐做法，没法自动处理时返回 errCancel。
func (r *Runner) resolve(i Issue, plan *bundle.Plan, t *Target, d *Decisions, n, total int, auto bool) error {
	q := &question{r: r, plan: plan, t: t, i: i, d: d, n: n, total: total, auto: auto}
	switch i.Kind {
	case "port", "host_ip":
		return q.port()
	case "existing_container", "existing_project":
		return q.existing()
	case "skip_with_data":
		return q.sharedData()
	case "ip_conflict", "subnet_conflict", "network_mismatch":
		return q.network()
	case "network_isolation":
		return q.networkIsolation()
	case "volume_mismatch":
		return q.volume()
	case "volume_remote":
		return q.remoteVolume()
	case "bind_remote":
		return q.remoteBind()
	case "digest":
		return q.digest()
	case "disk_base":
		return q.diskBase()
	default: // disk_docker、disk_bind 等：只能清理后重查
		return q.recheckOnly()
	}
}

// question 是检查发现的一个问题（共 total 个里的第 n 个），按用户的选择记进 d。
type question struct {
	r        *Runner
	plan     *bundle.Plan
	t        *Target
	i        Issue
	d        *Decisions
	n, total int
	auto     bool // 按 --yes 自动采用推荐做法
}

func (q *question) show() {
	q.r.Screen.Println(fmt.Sprintf("\n问题 %d/%d：%s", q.n, q.total, q.i.Title))
}

// choose 让用户从 options 里选一个，返回第几个（从 1 开始）。auto 时直接选第一个，也就是推荐的做法。
func (q *question) choose(options ...string) (int, error) {
	if q.auto {
		q.r.Screen.Warn("%s → 按 --yes 自动选择：%s", q.i.Title, strings.TrimSuffix(options[0], "（推荐）"))
		return 1, nil
	}
	q.show()
	return q.r.Prompt.Choose(options)
}

// manual 用在没法自动处理的问题上：auto 时取消迁入，否则和 choose 一样让用户选。note 是选之前的说明，
// 可以为空。
func (q *question) manual(note string, options ...string) (int, error) {
	if q.auto {
		return 0, errCancel
	}
	q.show()
	if note != "" {
		q.r.Screen.Println("  " + note)
	}
	return q.r.Prompt.Choose(options)
}

func (q *question) skipProject(reason string) {
	q.d.SkipProjects = add(q.d.SkipProjects, q.i.Project)
	q.d.Skipped = append(q.d.Skipped, Skip{Project: q.i.Project, Reason: reason})
}

func (q *question) skipContainer(reason string) {
	q.d.SkipContainers = add(q.d.SkipContainers, q.i.Container)
	q.d.Skipped = append(q.d.Skipped, Skip{Container: q.i.Container, Reason: reason})
}

// fixOrSkipProject 处理写在 Compose 项目配置文件里的东西（端口、固定 IP）：配置文件是用户自己的，不替用户
// 改，只能让用户处理后重新检查，或者跳过这个项目（reason 是跳过的原因）。
func (q *question) fixOrSkipProject(note, reason string) error {
	c, err := q.manual(note, "我已处理好，重新检查（推荐）", "暂时跳过 "+q.i.Project+" 项目，继续迁移其他容器", "取消迁入")
	if err != nil {
		return err
	}
	switch c {
	case 1:
		return errRecheck
	case 2:
		q.skipProject(reason)
		return nil
	}
	return errCancel
}

// port 处理端口被占用（port）和端口绑定的地址新服务器上没有（host_ip）。
func (q *question) port() error {
	i := q.i
	if i.Project != "" {
		return q.fixOrSkipProject("Compose 项目的端口写在它的配置文件里。请停掉占用端口的程序，或在新服务器上修改 "+i.Project+" 的配置文件中的端口。",
			"端口 "+i.Port.HostPort+" 有冲突")
	}
	// 只改这次选的那一项：同一个端口之前做过的其他调整（例如改绑地址）要保留。
	changePort := func(edit func(*PortChange)) {
		ch := q.d.currentPort(*i.Port)
		edit(&ch)
		q.d.setPort(ch)
	}
	if i.Kind == "host_ip" {
		c, err := q.choose("改为绑定到所有地址（推荐）", "不对外开放这个端口", "取消迁入")
		if err != nil {
			return err
		}
		switch c {
		case 1:
			changePort(func(ch *PortChange) { ch.NewIP = "" })
			return nil
		case 2:
			changePort(func(ch *PortChange) { ch.Drop = true })
			return nil
		}
		return errCancel
	}
	if q.auto {
		if i.Suggest == "" {
			return errCancel
		}
		q.r.Screen.Warn("%s → 按 --yes 自动改用空闲端口 %s", i.Title, i.Suggest)
		changePort(func(ch *PortChange) { ch.NewPort = i.Suggest })
		return nil
	}
	first := "改用空闲端口 " + i.Suggest + "（推荐）"
	if i.Suggest == "" {
		first = "改用其他端口（附近没有找到空闲端口，需要手动输入）"
	}
	c, err := q.choose(first, "输入其他端口", "我先停掉占用端口的程序，然后重新检查", "不对外开放这个端口", "取消迁入")
	if err != nil {
		return err
	}
	switch c {
	case 1, 2:
		port := i.Suggest
		if c == 2 || port == "" {
			port, err = q.r.Prompt.Ask("新端口：", func(s string) error {
				if n, err := strconv.Atoi(s); err != nil || n < 1 || n > 65535 {
					return errors.New("请输入 1 到 65535 之间的端口号")
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
		changePort(func(ch *PortChange) { ch.NewPort = port })
	case 3:
		return errRecheck
	case 4:
		changePort(func(ch *PortChange) { ch.Drop = true })
	default:
		return errCancel
	}
	return nil
}

// existing 处理新服务器上已有的同名容器、Compose 项目：替换它，或者保留它、跳过迁移过来的。
func (q *question) existing() error {
	project := q.i.Kind == "existing_project"
	keep := "保留已有的，跳过这个容器"
	if project {
		keep = "保留已有的，跳过这个项目"
	}
	c, err := q.choose("替换它（推荐，迁入失败时会放回原来的）", keep, "取消迁入")
	if err != nil {
		return err
	}
	switch {
	case c == 1 && !project:
		q.d.ReplaceContainers = add(q.d.ReplaceContainers, q.i.Container)
		if tc, ok := q.t.Containers[q.i.Container]; ok && tc.ID != "" {
			if q.d.ReplaceContainerID == nil {
				q.d.ReplaceContainerID = map[string]string{}
			}
			q.d.ReplaceContainerID[q.i.Container] = tc.ID
		}
	case c == 1:
		q.d.ReplaceProjects = add(q.d.ReplaceProjects, q.i.Project)
		if ids := projectTargetIDs(q.plan, q.t, q.i.Project); len(ids) > 0 {
			if q.d.ReplaceProjectIDs == nil {
				q.d.ReplaceProjectIDs = map[string]map[string]string{}
			}
			q.d.ReplaceProjectIDs[q.i.Project] = ids
		}
	case c == 2 && !project:
		q.skipContainer("保留新服务器上已有的容器")
	case c == 2:
		q.skipProject("保留新服务器上已有的项目")
	default:
		return errCancel
	}
	return nil
}

func projectTargetIDs(plan *bundle.Plan, t *Target, project string) map[string]string {
	planNames := map[string]bool{}
	for _, c := range plan.Containers {
		if c.Project == project {
			planNames[c.Name] = true
		}
	}
	ids := map[string]string{}
	for name, tc := range t.Containers {
		if tc.Project == project || planNames[name] {
			ids[name] = tc.ID
		}
	}
	return ids
}

// revalidateApprovals 在每轮重采目标机状态后核对已批准对象的身份：
// 若被批准替换的容器/项目成员或被批准沿用的网络在轮次之间换了 ID，则吊销旧批准并重新触发检查，
// 防止用户看到 A 做出的决定被静默套用到新出现的 B 上。
func revalidateApprovals(plan *bundle.Plan, t *Target, d *Decisions) {
	if t == nil || d == nil {
		return
	}
	for name, wantID := range d.ReplaceContainerID {
		if wantID == "" {
			continue
		}
		if tc, ok := t.Containers[name]; !ok || tc.ID != wantID {
			d.ReplaceContainers = removeString(d.ReplaceContainers, name)
			delete(d.ReplaceContainerID, name)
		}
	}
	for proj, wantMembers := range d.ReplaceProjectIDs {
		cur := projectTargetIDs(plan, t, proj)
		if !maps.Equal(cur, wantMembers) {
			d.ReplaceProjects = removeString(d.ReplaceProjects, proj)
			delete(d.ReplaceProjectIDs, proj)
		}
	}
	for netName, wantID := range d.ReuseNetworkID {
		if wantID == "" {
			continue
		}
		if tn, ok := t.Networks[netName]; !ok || (tn.ID != "" && tn.ID != wantID) {
			d.ReuseNetwork = removeString(d.ReuseNetwork, netName)
			d.AllowIsolation = removeString(d.AllowIsolation, netName)
			delete(d.ReuseNetworkID, netName)
		}
	}
}

func removeString(list []string, target string) []string {
	return slices.DeleteFunc(list, func(s string) bool { return s == target })
}

// sharedData 处理要迁入的容器和保留下来的已有服务共用数据（skip_with_data）：只能把它也跳过。
func (q *question) sharedData() error {
	what := "容器 " + q.i.Container
	if q.i.Project != "" {
		what = "Compose 项目 " + q.i.Project
	}
	c, err := q.choose("把"+what+"也跳过，不动保留的服务的数据（推荐）", "取消迁入")
	if err != nil {
		return err
	}
	if c != 1 {
		return errCancel
	}
	if q.i.Project != "" {
		q.skipProject("和保留的服务共用数据")
	} else {
		q.skipContainer("和保留的服务共用数据")
	}
	return nil
}

// network 处理固定 IP 冲突（ip_conflict）、网段冲突（subnet_conflict）和新服务器上已有的同名网络配置
// 不同（network_mismatch）。
func (q *question) network() error {
	i := q.i
	if i.Project != "" {
		reason := "固定 IP 有冲突"
		if i.Kind != "ip_conflict" {
			reason = "网络 " + i.Network + " 的网段有冲突，用不了配置文件里的固定 IP"
		}
		return q.fixOrSkipProject("", reason)
	}
	first := map[string]string{
		"ip_conflict":      "改为由 Docker 自动分配 IP（推荐）",
		"subnet_conflict":  "让 Docker 自动选择一个不冲突的网段，网络里的容器改为自动分配 IP（推荐）",
		"network_mismatch": "继续使用新服务器上已有的这个网络，容器改为自动分配 IP（推荐）",
	}[i.Kind]
	c, err := q.choose(first, "取消迁入")
	if err != nil {
		return err
	}
	if c != 1 {
		return errCancel
	}
	switch i.Kind {
	case "ip_conflict":
		q.d.AutoIP = append(q.d.AutoIP, NetRef{Container: i.Container, Network: i.Network})
	case "subnet_conflict":
		q.d.AutoSubnet = add(q.d.AutoSubnet, i.Network)
	default:
		q.d.ReuseNetwork = add(q.d.ReuseNetwork, i.Network)
		if tn, ok := q.t.Networks[i.Network]; ok && tn.ID != "" {
			if q.d.ReuseNetworkID == nil {
				q.d.ReuseNetworkID = map[string]string{}
			}
			q.d.ReuseNetworkID[i.Network] = tn.ID
		}
	}
	return nil
}

// networkIsolation 处理同名网络的 internal 外部隔离属性与旧服务器不同：
// 绝不在 --yes 下静默放行，防止原本内部隔离的网络迁入后意外暴露外部访问。
func (q *question) networkIsolation() error {
	if q.i.Project != "" {
		return q.fixOrSkipProject("", "网络 "+q.i.Network+" 的外部访问隔离设置不同")
	}
	c, err := q.manual("", "取消迁入，我先在新服务器上处理这个网络（推荐）", "确认并继续使用新服务器上已有的这个网络（隔离设置将按新服务器生效）")
	if err != nil {
		return err
	}
	if c != 2 {
		return errCancel
	}
	q.d.ReuseNetwork = add(q.d.ReuseNetwork, q.i.Network)
	q.d.AllowIsolation = add(q.d.AllowIsolation, q.i.Network)
	if tn, ok := q.t.Networks[q.i.Network]; ok && tn.ID != "" {
		if q.d.ReuseNetworkID == nil {
			q.d.ReuseNetworkID = map[string]string{}
		}
		q.d.ReuseNetworkID[q.i.Network] = tn.ID
	}
	return nil
}

// volume 处理新服务器上已有的同名数据卷存储方式不同（volume_mismatch）。
func (q *question) volume() error {
	c, err := q.manual("", "取消迁入，我先处理这个数据卷（推荐）", "保留已有的数据卷，不写入迁移过来的数据")
	if err != nil {
		return err
	}
	if c != 2 {
		return errCancel
	}
	q.d.KeepVolumes = add(q.d.KeepVolumes, q.i.Volume)
	return nil
}

// remoteBind 处理宿主机挂载目录落在远端/网络共享文件系统（如 NFS/CIFS）上：
// 绝不在 --yes 下静默覆盖，只有用户人工明确确认才跳过回灌旧快照、直接沿用新服务器上的共享目录。
func (q *question) remoteBind() error {
	c, err := q.manual("若新旧服务器挂载的是同一份网络共享目录，回灌旧快照会覆盖旧服务器上的实时数据。",
		"取消迁入，我先确认或改用独立本地存储（推荐）",
		"我已确认不会冲突：保留该共享目录原样，不回灌旧快照")
	if err != nil {
		return err
	}
	if c != 2 {
		return errCancel
	}
	q.d.KeepBinds = add(q.d.KeepBinds, q.i.Path)
	return nil
}

// remoteVolume 处理挂载了外部/远端共享存储（如 NFS/CIFS/分布式插件卷）的数据卷：
// 绝不静默把旧快照写回共享存储，也绝不随 --yes 自动放行，必须由用户显式决定。
func (q *question) remoteVolume() error {
	note := "若两台服务器都能访问同一份远端存储，写回迁移包里的旧快照会覆写旧服务器之后写入的新数据。"
	c, err := q.manual(note,
		"取消迁入，先确认独立存储或先停旧服务再接管（推荐）",
		"仅在新服务器挂载原远端存储，不写回迁移包里的旧快照（请先确认旧服务器已停止写入）")
	if err != nil {
		return err
	}
	if c != 2 {
		return errCancel
	}
	q.d.AttachVolumes = add(q.d.AttachVolumes, q.i.Volume)
	return nil
}

// digest 处理按摘要固定了版本、新服务器又没法按摘要拉到的镜像：改用迁移包里的。
func (q *question) digest() error {
	c, err := q.choose("改用迁移包里的镜像（推荐：内容和旧服务器完全相同，只是配置里的镜像名去掉 @sha256 部分）", "取消迁入")
	if err != nil {
		return err
	}
	if c != 1 {
		return errCancel
	}
	q.d.BundleImages = add(q.d.BundleImages, q.i.Image)
	return nil
}

// diskBase 处理存放下载文件的目录空间不够（disk_base）：清理后重新检查，或者换一个目录。
func (q *question) diskBase() error {
	c, err := q.manual("", "我先清理磁盘，然后重新检查（推荐）", "换一个目录存放下载文件", "取消迁入")
	if err != nil {
		return err
	}
	switch c {
	case 1:
		return errRecheck
	case 2:
		dir, err := q.r.Prompt.Ask("目录（例如 /data/dockhop，会在其中建 .dockhop-work）：", func(s string) error {
			return validateCustomWorkdir(s, q.plan, q.t)
		})
		if err != nil {
			return err
		}
		q.d.Workdir = host.WorkspaceRoot(strings.TrimSpace(dir))
		return errRecheck
	}
	return errCancel
}

func validateCustomWorkdir(raw string, plan *bundle.Plan, t *Target) error {
	p := strings.TrimSpace(raw)
	if !filepath.IsAbs(p) {
		return errors.New("请输入以 / 开头的完整路径")
	}
	clean := filepath.Clean(p)
	if clean == "/" {
		return errors.New("不能直接使用根目录 /，请指定子目录（例如 /data/dockhop）")
	}
	ws := host.WorkspaceRoot(clean)
	if spec.IsSystemPrefix(ws) {
		return errors.New("不能放到系统目录里，请换一个目录")
	}
	if plan != nil && HasHomeClash(plan, ws) {
		return errors.New("这个目录和要迁入的数据目录重叠，请换一个目录")
	}
	if t != nil && t.Local {
		if err := host.CheckOwnedWorkdir(ws); err != nil {
			return err
		}
	}
	return nil
}

// recheckOnly 处理只能由用户处理之后重新检查的问题。
func (q *question) recheckOnly() error {
	c, err := q.manual("", "我先处理，然后重新检查（推荐）", "取消迁入")
	if err != nil {
		return err
	}
	if c == 1 {
		return errRecheck
	}
	return errCancel
}

func (d *Decisions) setPort(p PortChange) {
	for i := range d.Ports {
		if d.Ports[i].PortRef == p.PortRef {
			d.Ports[i] = p
			return
		}
	}
	d.Ports = append(d.Ports, p)
}

// Summary 列出检查时做的调整，显示在结果里，让用户知道哪些地方和旧服务器不同。
func (d *Decisions) Summary() []string {
	var out []string
	for _, p := range d.Ports {
		if p.Drop {
			out = append(out, fmt.Sprintf("不再对外开放：%s 的端口 %s", p.Container, p.HostPort))
			continue
		}
		if p.NewPort != p.HostPort {
			out = append(out, fmt.Sprintf("端口变更：%s %s → %s", p.Container, p.HostPort, p.NewPort))
		}
		if p.NewIP != p.HostIP {
			out = append(out, fmt.Sprintf("改绑到所有地址：%s 的端口 %s（原来绑定 %s）", p.Container, p.HostPort, p.HostIP))
		}
	}
	for _, s := range d.Skipped {
		if s.Project != "" {
			out = append(out, fmt.Sprintf("⚠️ 没有迁入：Compose 项目 %s（%s）", s.Project, s.Reason))
		} else {
			out = append(out, fmt.Sprintf("⚠️ 没有迁入：容器 %s（%s）", s.Container, s.Reason))
		}
	}
	for _, a := range d.AutoIP {
		out = append(out, fmt.Sprintf("自动分配 IP：%s 在网络 %s 中", a.Container, a.Network))
	}
	for _, n := range d.AutoSubnet {
		out = append(out, "自动选择网段：网络 "+n)
	}
	for _, n := range d.ReuseNetwork {
		out = append(out, "沿用新服务器已有的网络："+n)
	}
	for _, v := range d.KeepVolumes {
		out = append(out, "保留已有数据卷、没有写入迁移的数据："+v)
	}
	for _, v := range d.AttachVolumes {
		out = append(out, "仅挂载原远端存储、未写回旧快照数据："+v)
	}
	for _, img := range d.BundleImages {
		out = append(out, "改用迁移包里的镜像："+shortRef(img)+" → "+StripDigest(img))
	}
	return out
}

// StripDigest 去掉镜像名里的 @sha256 部分；没有标签时用摘要前 12 位做标签。
func StripDigest(ref string) string {
	name, digest, ok := strings.Cut(ref, "@")
	if !ok {
		return ref
	}
	last := name[strings.LastIndex(name, "/")+1:]
	if strings.Contains(last, ":") {
		return name
	}
	digest = strings.TrimPrefix(digest, "sha256:")
	if len(digest) > 12 {
		digest = digest[:12]
	}
	return name + ":pinned-" + digest
}
