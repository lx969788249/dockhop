package restore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/spec"
	"github.com/lx969788249/dockhop/internal/ui"
)

// undo 按事务日志撤销迁入：删除这次迁入的内容，把被替换的原有服务放回去。迁入失败、被中断时在同一个进程里
// 执行；程序被强制结束时，下次运行再执行。
type undo struct {
	dc     *docker.Client
	screen *ui.Screen
	logf   func(string, ...any)
	vio    *volumeIO
	fail   func(point string) bool // 测试用：在指定的位置模拟失败
	record func(Entry) error       // 把回滚自己做的改动追加到事务日志（见 opRebuilt）
	// mountPoint 判断一个目录本身是不是挂载点（见 Deps.MountPoint）。
	mountPoint func(path string) (bool, error)
	// defaults 是回滚重建旧容器时用的默认值（就是这台服务器自己的），第一次用到时向 Docker 读（见 sourceDefaults）。
	defaults *spec.SourceDefaults
}

// rollback 返回没能撤销的地方；为空表示已经全部撤销。
//
// 顺序和改动的顺序相反，分三遍：
//  1. 先停下所有可能在写数据的容器（stopWriters）：删除这次新建的容器，再把临时停过、又在运行的
//     已有容器重新停下（提交之后才出错或被中断，或者上次回滚已经放回、重建了原来的服务时会这样）。
//     没能做到时停下：它们可能还在写数据，这时放回的数据会被覆盖，回滚资料全部保留，交给
//     人工处理。
//  2. 再处理数据（undoData）：删除这次写入的网络、Compose 文件、目录、数据卷，放回原有的。
//  3. 最后放回旧服务（bringBackOld）：旧容器改回原名、重建旧 Compose 容器，再按依赖统一启动原来
//     在运行的（包括临时停下的）。原有的数据没能全部放回时，旧服务保持停止，以免在不完整的数据上运行。
func (u *undo) rollback(ctx context.Context, entries []Entry) []string {
	var problems []string
	note := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		problems = append(problems, msg)
		u.logf("回滚：%s", msg)
	}
	u.stopWriters(ctx, entries, note)
	if u.fail("rollback-remove") {
		note("（测试）模拟新容器没能删除")
	}
	if len(problems) > 0 {
		note("有容器没能删除或停下，为了安全没有动数据，原有服务当前保持停止，回滚资料全部保留")
		return problems
	}
	u.undoData(ctx, entries, note)
	if u.fail("rollback-data") {
		note("（测试）模拟数据没能放回")
	}
	dataOK := len(problems) == 0
	if !dataOK {
		note("原有的数据没能全部放回，原来的服务保持停止，请按回滚资料人工处理")
	}
	u.bringBackOld(ctx, entries, dataOK, note)
	return problems
}

// ownership 从事务日志汇总容器归属，供第 1 遍和第 3 遍共同遵守：
//   - oldIDs：新服务器上原有的容器（含上次回滚已重建的），绝不能当成新容器删掉；
//   - createdIDs：本次事务确切创建并记下 ID 的容器（独立容器和 Compose 容器）；
//   - createdByName：已经记下 opCreated 的独立容器名；
//   - composeCreated：已经记下新建容器 ID 的 Compose 项目名；
//   - rebuiltByName：上次回滚重建的原有 Compose 容器（名字 → 新 ID），供第 1 遍精确重停，绝不按裸名停陌生容器。
type ownership struct {
	oldIDs         map[string]bool
	createdIDs     map[string]bool
	createdByName  map[string]bool
	composeCreated map[string]bool
	rebuiltByName  map[string]string
	oldImages      map[string]string
}

func journalOwnership(entries []Entry) ownership {
	own := ownership{
		oldIDs:         map[string]bool{},
		createdIDs:     map[string]bool{},
		createdByName:  map[string]bool{},
		composeCreated: map[string]bool{},
		rebuiltByName:  map[string]string{},
		oldImages:      map[string]string{},
	}
	for _, e := range entries {
		switch e.Op {
		case opStop, opRename:
			own.oldIDs[e.ID] = true
		case opRebuilt:
			own.oldIDs[e.ID] = true
			own.rebuiltByName[e.Name] = e.ID
		case opOldImages:
			for k, v := range e.Images {
				own.oldImages[k] = v
			}
		case opCreated:
			own.createdIDs[e.ID] = true
			own.createdByName[e.Name] = true
			if len(e.Names) > 0 && e.Names[0] != "" {
				own.composeCreated[e.Names[0]] = true
			}
		}
		for _, o := range e.Old {
			own.oldIDs[o.ID] = true
		}
	}
	return own
}

// stopWriters 是回滚的第 1 遍：删除这次新建的容器，停下临时停过、又被启动了的容器。
func (u *undo) stopWriters(ctx context.Context, entries []Entry, note func(string, ...any)) {
	own := journalOwnership(entries)
	resolved := map[string]bool{} // 倒序遍历中已明确有 opCreated 或 opNotCreated 落点的容器名
	u.screen.Note("删除这次新建的容器")
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		switch e.Op {
		case opContainer:
			// 建好了的按记下的 ID 删（opCreated），明确创建失败的跳过（opNotCreated），都不再按名字动。
			if !resolved[e.Name] {
				u.removeUnrecorded(ctx, e, own.oldIDs, note)
			}
		case opCreated:
			resolved[e.Name] = true
			u.removeCreated(ctx, e.Name, e.ID, note)
		case opNotCreated:
			resolved[e.Name] = true
		case opHelper:
			u.removeHelper(ctx, e, note)
		case opStop:
			u.restop(ctx, e, note)
		case opComposeOld:
			u.restopOldCompose(ctx, e, own, note)
		case opComposeUp:
			u.removeComposeUp(ctx, e, own, note)
		case opStart, opRename, opOldImages, opVolume, opStage, opBind, opContents, opLink, opFile, opMkdir, opNetwork, opNetCreated, opNetNotCreated,
			opImages, opTag, opRebuilt, opCommit, opPartialCommit:
			// 这一遍不用管：数据在第 2 遍，原来的服务在第 3 遍，opRebuilt 在最前面已经看过
		default:
			note("日志里有不认识的记录 %s，没有撤销", e.Op)
		}
	}
}

// undoData 是回滚的第 2 遍：删除这次写入的网络、文件、目录和数据卷，放回原有的，最后把改动过的
// 镜像名改回去。
func (u *undo) undoData(ctx context.Context, entries []Entry, note func(string, ...any)) {
	u.screen.Note("删除这次写入的网络、文件、目录和数据卷，放回原有的")
	var tags []Entry             // 改动过的镜像名，最后一起改回去（见 undoTags）
	var had []string             // 加载镜像之前已有的镜像
	volKeep := map[string]bool{} // 备份尚未成功放回的数据卷：绝不能按更早的 opVolume 删掉卷
	netDone := map[string]bool{} // 倒序遍历中已明确有 opNetCreated 或 opNetNotCreated 落点的网络名
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		switch e.Op {
		case opComposeUp:
			u.removeComposeNetworks(ctx, e, note)
		case opNetCreated:
			netDone[e.Name] = true
			if err := u.dc.RemoveNetwork(ctx, e.ID); err != nil && !docker.IsNotFound(err) {
				note("本次新建的网络 %s 没能删除：%v", e.Name, err)
			}
		case opNetNotCreated:
			netDone[e.Name] = true
		case opNetwork:
			if netDone[e.Name] {
				continue
			}
			if err := u.dc.RemoveNetwork(ctx, e.Name); err != nil && !docker.IsNotFound(err) {
				note("本次新建的网络 %s 没能删除：%v", e.Name, err)
			}
		case opFile:
			undoFile(e, note)
		case opMkdir:
			_ = os.Remove(e.Path) // 只删空目录；里面还有别的东西就留着
		case opLink:
			if st, err := os.Lstat(e.Path); err == nil && st.Mode()&os.ModeSymlink != 0 {
				if err := os.Remove(e.Path); err != nil {
					note("本次新建的软链接 %s 没能删除：%v", e.Path, err)
				}
			}
		case opStage:
			if err := os.RemoveAll(e.Path); err != nil {
				note("解压用的临时目录 %s 没能删除：%v", e.Path, err)
			}
		case opBind:
			u.undoBind(e, note)
		case opContents:
			u.undoContents(e, note)
		case opVolume:
			u.undoVolume(ctx, e, entries, volKeep, note)
		case opTag:
			tags = append(tags, e)
		case opImages:
			had = e.Names
		case opStart, opStop, opRename, opComposeOld, opOldImages, opContainer, opCreated, opNotCreated, opHelper, opRebuilt, opCommit,
			opPartialCommit:
			// 这一遍不用管：容器在第 1 遍，原来的服务在第 3 遍
		default:
			note("日志里有不认识的记录 %s，没有撤销", e.Op)
		}
	}
	u.undoTags(ctx, tags, had, note)
}

// bringBackOld 是回滚的第 3 遍：放回新服务器上原来的服务。先全部放回去：旧容器改回原名，再重建原来的
// Compose 容器（改回原名之后，按名字引用它们的才找得到）；start 为真（原有的数据都放回了）时，最后按
// 依赖统一启动原来在运行的，被借用网络等的先启动。依赖可能跨项目、跨独立容器（例如一个项目借用另一个
// 项目的容器的网络），按日志一条一条地放回、启动，会把用到别人的排在前面，它就启动不了。
func (u *undo) bringBackOld(ctx context.Context, entries []Entry, start bool, note func(string, ...any)) {
	u.screen.Note("放回新服务器上原来的服务")
	images := map[string]string{}
	rebuilt := map[string]string{}  // 上次回滚重建过的原有 Compose 容器：名字 → 重建后的 ID
	oldNames := map[string]string{} // 原来的 Compose 容器：ID → 名字
	names := map[string]string{}    // 要放回、要启动的全部容器：ID → 名字
	var olds []OldContainer
	for _, e := range entries {
		for k, v := range e.Images {
			images[k] = v
		}
		for _, o := range e.Old {
			oldNames[o.ID], names[o.ID] = o.Name, o.Name
			olds = append(olds, o)
		}
		switch e.Op {
		case opStop, opRename:
			names[e.ID] = e.Name
		case opRebuilt:
			rebuilt[e.Name] = e.ID
		}
	}
	own := journalOwnership(entries)
	oldProject := map[string]string{}
	for _, e := range entries {
		if e.Op == opComposeOld {
			for _, o := range e.Old {
				oldProject[o.Name] = e.Name
			}
		}
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Op == opRename {
			u.undoRename(ctx, entries[i], own.createdIDs, note)
		}
	}
	type revive struct {
		name, id, state string
		deps            []string
	}
	var revives []revive
	depsOf := func(c *docker.Container) []string { return containerDeps(c, nameIn(names)) }
	conf := map[string]*docker.Container{}
	for _, o := range olds {
		conf[o.Name] = &docker.Container{}
		_ = json.Unmarshal(o.Raw, conf[o.Name])
	}
	for _, o := range dependencyOrder(olds, func(o OldContainer) string { return o.Name },
		func(o OldContainer) []string { return depsOf(conf[o.Name]) }) {
		proj := oldProject[o.Name]
		if id := u.undoOldCompose(ctx, o, rebuilt[o.Name], images[o.ID], nameIn(oldNames), own.createdIDs, own.composeCreated[proj], proj, note); id != "" {
			revives = append(revives, revive{o.Name, id, o.State, depsOf(conf[o.Name])})
		}
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if e := entries[i]; e.Op == opStop {
			var deps []string
			if c, _, err := u.dc.InspectContainer(ctx, e.ID); err == nil {
				deps = depsOf(c)
			}
			revives = append(revives, revive{e.Name, e.ID, e.State, deps})
		}
	}
	if !start {
		return
	}
	for _, v := range dependencyOrder(revives, func(v revive) string { return v.name }, func(v revive) []string { return v.deps }) {
		if err := restoreState(ctx, u.dc, v.id, v.state); err != nil {
			note("原来的容器 %s 没能恢复原来的状态（%s）：%v", v.name, v.state, err)
		}
	}
}

// nameIn 返回按 ids（ID → 名字）把引用的 ID（或它的前缀）换成名字的函数：原来的 Compose 容器
// 删除、重建之后 ID 就变了，它们之间按 ID 的引用（借用网络的 container:<ID> 等）要改成按名字。
func nameIn(ids map[string]string) func(string) string {
	return func(ref string) string {
		for id, name := range ids {
			if id == ref || len(ref) >= 12 && strings.HasPrefix(id, ref) {
				return name
			}
		}
		return ""
	}
}

// undoTags 把镜像名改回迁入前的样子（tags 是日志里改动过的镜像名，按撤销的顺序）：原来指向别的
// 镜像的改回去，原来没有的删掉；再删掉这次迁入带来的、已经没有名字的镜像。加载镜像之前这台服务器
// 上就有的镜像（had）一个不删。
//
// 删掉镜像最后一个名字时，Docker 会连镜像一起删（有容器在用时不让删），所以：
//  1. 先把原来指向别的镜像的名字全部改回去。要是先删原来没有的名字，它指向的镜像可能被一起删掉，
//     而后面要改回去的名字原来正指向它（迁入时一个名字挪走、另一个新名字加到了它上面）；
//  2. 再删原来没有的名字。它是原有的镜像唯一的名字时不删（那个镜像原来没有名字，迁入时用上了它、
//     加了这个名字）：删了名字，镜像就没了；
//  3. 最后看名字改回去之前指向的镜像，没有名字了、又不是原有的，删掉（见 removeImages）。
func (u *undo) undoTags(ctx context.Context, tags []Entry, had []string, note func(string, ...any)) {
	var brought []string // 名字改回去之前指向的镜像
	for _, e := range tags {
		if e.ID == "" {
			continue
		}
		cur, err := u.dc.InspectImage(ctx, e.Name)
		switch {
		case docker.IsNotFound(err):
		case err != nil:
			note("读不到镜像 %s：%v", e.Name, err)
			continue
		case cur.ID == e.ID:
			continue // 还指向原来的镜像（没来得及改，或者之前撤销过）
		}
		repo, tag := splitTag(e.Name)
		if err := u.dc.TagImage(ctx, e.ID, repo, tag); err != nil {
			note("镜像名 %s 没能改回原来的镜像：%v", e.Name, err)
			continue
		}
		if cur != nil {
			brought = append(brought, cur.ID)
		}
	}
	for _, e := range tags {
		if e.ID != "" {
			continue
		}
		cur, err := u.dc.InspectImage(ctx, e.Name)
		switch {
		case docker.IsNotFound(err):
			continue // 已经删掉了（之前撤销过）
		case err != nil:
			note("读不到镜像 %s：%v", e.Name, err)
			continue
		case slices.Contains(had, cur.ID) && len(cur.RepoTags) <= 1:
			u.logf("回滚：镜像名 %s 是原有的镜像 %s 唯一的名字，删掉名字 Docker 会连镜像一起删，保留", e.Name, cur.ID)
			continue
		}
		if err := u.dc.RemoveImage(ctx, e.Name); err != nil && !docker.IsNotFound(err) {
			u.logf("回滚：镜像名 %s 有容器在用，保留：%v", e.Name, err)
		}
	}
	u.removeImages(ctx, brought, had)
}

// removeImages 删掉这次迁入带来的镜像：镜像名都改回去之后，它们原来指向的这些镜像（ids）没有
// 名字、也没有容器在用的，就删掉。加载镜像之前这台服务器上就有的（had）一个不删，哪怕现在没有
// 名字；按 ID 删镜像时 Docker 会连它仅剩的一个名字一起删，所以还有名字的也不删。
func (u *undo) removeImages(ctx context.Context, ids, had []string) {
	for _, id := range ids {
		if slices.Contains(had, id) {
			continue
		}
		if img, err := u.dc.InspectImage(ctx, id); err != nil || len(img.RepoTags) > 0 {
			continue // 已经删掉了（同一个镜像出现了几次），或者还有名字指向它
		}
		if err := u.dc.RemoveImage(ctx, id); err != nil && !docker.IsNotFound(err) {
			u.logf("回滚：镜像 %s 有容器在用，保留：%v", id, err)
		}
	}
}

// restop 把临时停过、现在又在运行的已有容器重新停下（暂停的先恢复再停）。e.ID 可以是
// ID 或名字。
func (u *undo) restop(ctx context.Context, e Entry, note func(string, ...any)) {
	c, _, err := u.dc.InspectContainer(ctx, e.ID)
	switch {
	case docker.IsNotFound(err), err == nil && !c.State.Running:
		return
	case err != nil:
		note("没法确认临时停过的容器 %s 已经停下：%v", e.Name, err)
		return
	}
	u.stopRunning(ctx, c, e.Name, note)
}

func (u *undo) stopRunning(ctx context.Context, c *docker.Container, name string, note func(string, ...any)) {
	if !c.State.Running {
		return
	}
	if c.State.Paused {
		if err := u.dc.UnpauseContainer(ctx, c.ID); err != nil {
			note("临时停过的容器 %s 又在运行，没能停下：%v", name, err)
			return
		}
	}
	if err := u.dc.StopContainer(ctx, c.ID, nil); err != nil {
		note("临时停过的容器 %s 又在运行，没能停下：%v", name, err)
	}
}

// restopOldCompose 把原来的 Compose 容器重新停下：
//   - 优先按原 ID 或 opRebuilt 记下的重建 ID 精确停机；查询出错（非 404）必须报问题并阻断后续动数据；
//   - 仅当尚未记录 opCreated 且同名容器属于同一 Compose 项目且镜像匹配（上次回滚重建但未记下 opRebuilt）时，
//     才按名字停下它；绝不停掉管理员手工启动的独立应急容器。
func (u *undo) restopOldCompose(ctx context.Context, e Entry, own ownership, note func(string, ...any)) {
	hasCreated := own.composeCreated[e.Name]
	for _, o := range e.Old {
		if u.restopByKnownID(ctx, o.Name, o.ID, own.rebuiltByName[o.Name], note) {
			continue
		}
		if hasCreated {
			continue
		}
		c, _, err := u.dc.InspectContainer(ctx, o.Name)
		if err != nil {
			if !docker.IsNotFound(err) {
				note("没法确认原来的容器 %s 已经停下：%v", o.Name, err)
			}
			continue
		}
		var src struct {
			Image string `json:"Image"`
		}
		_ = json.Unmarshal(o.Raw, &src)
		if !own.createdIDs[c.ID] && isForeignOccupant(c, false, e.Name, src.Image, own.oldImages[o.ID]) {
			continue
		}
		u.stopRunning(ctx, c, o.Name, note)
	}
}

func (u *undo) restopByKnownID(ctx context.Context, name, oldID, rebuiltID string, note func(string, ...any)) bool {
	for _, ref := range []string{oldID, rebuiltID} {
		if ref == "" {
			continue
		}
		c, _, err := u.dc.InspectContainer(ctx, ref)
		switch {
		case err == nil:
			u.stopRunning(ctx, c, name, note)
			return true
		case docker.IsNotFound(err):
			continue
		default:
			note("没法确认原来的容器 %s（%s）已经停下：%v", name, shortContainerID(ref), err)
			return true
		}
	}
	return false
}

// removeCreated 删掉这次新建的容器 id。只有 Docker 明确说没有这个容器，才算已经删掉；其他错误说明
// 不知道它还在不在写数据。
func (u *undo) removeCreated(ctx context.Context, name, id string, note func(string, ...any)) {
	if err := u.dc.RemoveContainerAndVolumes(ctx, id); err != nil && !docker.IsNotFound(err) {
		note("本次新建的容器 %s 没能删除：%v", name, err)
	}
}

// removeUnrecorded 删除新建时没记下 ID 的独立容器（opContainer 之后既无 opCreated 也无 opNotCreated）：
// 仅在“创建时间晚于 opContainer、不属于 oldIDs、从未启动（状态为 created）且镜像匹配（若有记录）”时才删除；
// 已运行或镜像不符的同名容器（例如 409 竞争或崩溃后管理员手工创建的应急服务）一律保留并明确报告。
func (u *undo) removeUnrecorded(ctx context.Context, e Entry, oldIDs map[string]bool, note func(string, ...any)) {
	c, _, err := u.dc.InspectContainer(ctx, e.Name)
	switch {
	case docker.IsNotFound(err):
		return
	case err != nil:
		note("没法确认本次新建的容器 %s 已经删除：%v", e.Name, err)
		return
	case oldIDs[c.ID]:
		return
	case !c.Created.After(e.Time):
		u.logf("回滚：容器 %s 在迁入要新建它之前就有了，不是这次建的，没有删除", e.Name)
		return
	}
	status := c.State.Status
	if status == "" && c.State.Running {
		status = "running"
	}
	if status != "" && status != "created" {
		note("容器 %s（%s）不在本次新建记录中且状态为 %s，为避免误删其他容器已保留，请确认后手动处理",
			e.Name, shortContainerID(c.ID), status)
		return
	}
	if e.Image != "" && c.Image != "" && c.Image != e.Image {
		note("容器 %s（%s）的镜像与本次迁入不一致，为避免误删其他容器已保留，请确认后手动处理",
			e.Name, shortContainerID(c.ID))
		return
	}
	u.removeCreated(ctx, e.Name, c.ID, note)
}

// removeHelper 删除 DockHop 自己的临时容器（按日志里记下的名字，名字里带着进程号）。
func (u *undo) removeHelper(ctx context.Context, e Entry, note func(string, ...any)) {
	if err := u.dc.RemoveContainerAndVolumes(ctx, e.Name); err != nil && !docker.IsNotFound(err) {
		note("临时容器 %s 没能删除：%v", e.Name, err)
	}
}

// removeComposeUp 兜底清理并核查 Compose 项目容器：
//   - 原有容器（oldIDs）与本遍已按 ID 删掉的容器（createdIDs）跳过；
//   - 在 opComposeUp 记录之前已存在的容器不删；
//   - createProject 用 up --no-start 创建容器且在启动前记录 opCreated，所以没来得及记下 ID 的半落库容器
//     必定仍处于 created（从未启动）状态，可以安全删除；
//   - 若项目下出现记录时间之后创建的、已启动/运行中（状态非 created）且不在 createdIDs 的容器（例如崩溃后
//     管理员手工启动的应急容器），绝不停止也不删除，必须保留并明确报告。
func (u *undo) removeComposeUp(ctx context.Context, e Entry, own ownership, note func(string, ...any)) {
	list, err := u.dc.ContainersByLabel(ctx, "com.docker.compose.project="+e.Name)
	if err != nil {
		note("读不到 Compose 项目 %s 的容器：%v", e.Name, err)
		return
	}
	for _, c := range list {
		if own.oldIDs[c.ID] || own.createdIDs[c.ID] {
			continue
		}
		full, _, ierr := u.dc.InspectContainer(ctx, c.ID)
		if ierr != nil {
			if docker.IsNotFound(ierr) {
				continue
			}
			note("没法确认 Compose 项目 %s 的容器 %s 归属：%v", e.Name, c.Name(), ierr)
			continue
		}
		if !e.Time.IsZero() && !full.Created.IsZero() && !full.Created.After(e.Time) {
			u.logf("回滚：Compose 容器 %s 在迁入启动项目之前就存在，不是这次建的，没有删除", c.Name())
			continue
		}
		status := full.State.Status
		if status == "" && full.State.Running {
			status = "running"
		}
		if status != "" && status != "created" {
			note("Compose 项目 %s 的容器 %s（%s）不在本次新建记录中且状态为 %s，为避免误删应急容器已保留，请确认后手动处理",
				e.Name, c.Name(), shortContainerID(c.ID), status)
			continue
		}
		if err := u.dc.RemoveContainerAndVolumes(ctx, c.ID); err != nil && !docker.IsNotFound(err) {
			note("Compose 项目 %s 的新容器 %s 没能删除：%v", e.Name, c.Name(), err)
		}
	}
}

func (u *undo) removeComposeNetworks(ctx context.Context, e Entry, note func(string, ...any)) {
	nets, err := u.dc.Networks(ctx)
	if err != nil {
		note("读不到 Compose 项目 %s 的网络列表，没法确认新建网络已删除：%v", e.Name, err)
		return
	}
	before := map[string]bool{}
	for _, n := range e.Names {
		before[n] = true
	}
	for _, n := range nets {
		full, err := u.dc.InspectNetwork(ctx, n.ID)
		if docker.IsNotFound(err) {
			continue
		}
		if err != nil {
			note("读不到网络 %s，没法确认它是不是 Compose 项目 %s 新建的：%v", n.Name, e.Name, err)
			continue
		}
		if full.Labels["com.docker.compose.project"] != e.Name || before[full.Name] {
			continue
		}
		if err := u.dc.RemoveNetwork(ctx, full.ID); err != nil && !docker.IsNotFound(err) {
			note("Compose 项目 %s 新建的网络 %s 没能删除：%v", e.Name, full.Name, err)
		}
	}
}

func hasPendingVolumeBackup(entries []Entry, name string) bool {
	for _, e := range entries {
		if e.Op == opVolume && e.Name == name && e.Backup != "" {
			if _, err := os.Stat(e.Backup); err == nil {
				return true
			}
		}
	}
	return false
}

func (u *undo) undoVolume(ctx context.Context, e Entry, entries []Entry, volKeep map[string]bool, note func(string, ...any)) {
	_, err := u.dc.InspectVolume(ctx, e.Name)
	if err != nil && !docker.IsNotFound(err) {
		volKeep[e.Name] = true
		note("读不到数据卷 %s 的状态，为了安全没有删改它：%v", e.Name, err)
		return
	}
	exists := err == nil
	if e.Backup != "" {
		if !exists {
			if !e.Existed {
				if _, serr := os.Stat(e.Backup); errors.Is(serr, os.ErrNotExist) {
					return // 新建的绑定卷已在上次回滚中放回原目录并删卷，幂等跳过
				}
			}
			volKeep[e.Name] = true
			note("数据卷 %s 不见了，没法放回原来的数据", e.Name)
			return
		}
		if !u.restoreVolumeBackup(ctx, e, note) {
			volKeep[e.Name] = true
			return
		}
	}
	if !e.Existed && exists {
		if volKeep[e.Name] || hasPendingVolumeBackup(entries, e.Name) {
			return // 同名卷仍有未成功写回的备份文件，必须保留卷以便下次重试放回原数据
		}
		if err := u.dc.RemoveVolume(ctx, e.Name); err != nil && !docker.IsNotFound(err) {
			note("本次新建的数据卷 %s 没能删除：%v", e.Name, err)
			return
		}
	}
	if !e.Existed && e.Backup == "" && e.Path != "" && !volKeep[e.Name] && !hasPendingVolumeBackup(entries, e.Name) {
		if mounted, err := u.mountPoint(e.Path); err != nil || mounted {
			note("本次新建的数据卷 %s 绑定的目录 %s 是挂载点（或判断不了：%v），未删除，请人工确认", e.Name, e.Path, err)
			return
		}
		if err := os.RemoveAll(e.Path); err != nil {
			note("本次新建的数据卷 %s 绑定的目录 %s 没能清理：%v", e.Name, e.Path, err)
		}
	}
}

func (u *undo) restoreVolumeBackup(ctx context.Context, e Entry, note func(string, ...any)) bool {
	f, err := os.Open(e.Backup)
	if errors.Is(err, os.ErrNotExist) {
		return true // 已经放回去了（之前撤销过）：放回之后备份就删了，日志里有这一条时备份一定已经存好
	}
	if err != nil {
		note("数据卷 %s 的备份读不到：%v", e.Name, err)
		return false
	}
	defer f.Close()
	if err := bundle.ScanArchive(f, "dockhop-data"); err != nil {
		note("数据卷 %s 的备份有问题：%v", e.Name, err)
		return false
	}
	_, _ = f.Seek(0, 0)
	if err := u.vio.replace(ctx, e.Name, f); err != nil {
		note("数据卷 %s 没能放回原来的数据：%v", e.Name, err)
		return false
	}
	// 放回之后必须删掉备份，和放回去的目录、文件一样：如果删不掉，绝不能放行旧服务启动并接收新写入，
	// 否则下次重放事务日志时会拿这份残留备份再次清空并覆盖新数据。
	if err := os.Remove(e.Backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		note("数据卷 %s 已放回，但备份文件 %s 没能删除（为避免重放覆盖新数据已暂停启动旧服务）：%v", e.Name, e.Backup, err)
		return false
	}
	return true
}

// undoRename 让改名备份的旧容器回到原来的名字、接回原来的网络（和固定 IP）。可以重复执行，
// 不管上次做到哪一步：备份还在就改回原名；已经叫回原名的不用改。若原名被非本次事务创建的容器
// （例如崩溃后管理员手工应急建的容器）占用，绝不删掉它，同时保留旧容器备份交由人工处理。
func (u *undo) undoRename(ctx context.Context, e Entry, createdIDs map[string]bool, note func(string, ...any)) {
	_, _, err := u.dc.InspectContainer(ctx, e.Backup)
	switch {
	case err == nil:
		if c, _, err := u.dc.InspectContainer(ctx, e.Name); err == nil && c.ID != e.ID {
			if !createdIDs[c.ID] {
				note("旧容器 %s 的名字已被其他容器（%s）占用，为避免误删应急容器没有移除它；旧容器备份仍保留在 %s", e.Name, shortContainerID(c.ID), e.Backup)
				return
			}
			_ = u.dc.RemoveContainerAndVolumes(ctx, c.ID)
		}
		if err := u.dc.RenameContainer(ctx, e.ID, e.Name); err != nil {
			note("旧容器 %s 没能改回原名，它现在叫 %s：%v", e.Name, e.Backup, err)
			return
		}
	case !docker.IsNotFound(err):
		note("读不到改名备份的旧容器 %s：%v", e.Backup, err)
		return
	default:
		if c, _, err := u.dc.InspectContainer(ctx, e.Name); err != nil || c.ID != e.ID {
			note("旧容器 %s 和它的备份都找不到了", e.Name)
			return
		}
	}
	reconnect(ctx, u.dc, e.ID, e.Networks, note, e.Name)
}

func shortContainerID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func isForeignOccupant(c *docker.Container, hasCreated bool, proj, wantImage, rollbackImage string) bool {
	if hasCreated {
		return true
	}
	if proj != "" && c.Config.Labels["com.docker.compose.project"] != proj {
		return true
	}
	if rollbackImage != "" && (c.Config.Image == rollbackImage || c.Image == rollbackImage) {
		return false
	}
	if wantImage != "" && c.Image != wantImage {
		return true
	}
	return false
}

// reconnect 按记录重新连上网络（包括固定 IP 和别名），并在接网后复核网络成员关系；
// 任何读取或解析失败都必须通过 note 记录回滚问题，绝不静默跳过并删掉事务日志。
func reconnect(ctx context.Context, dc *docker.Client, id string, raw json.RawMessage, note func(string, ...any), name string) {
	if len(raw) == 0 || string(raw) == "null" {
		return
	}
	var nets map[string]map[string]any
	if err := json.Unmarshal(raw, &nets); err != nil {
		note("旧容器 %s 的网络记录损坏，没能确认网络是否接回：%v", name, err)
		return
	}
	if len(nets) == 0 {
		return
	}
	cur, _, err := dc.InspectContainer(ctx, id)
	if err != nil {
		note("读不到旧容器 %s 的当前网络状态，没能确认业务网络是否接回：%v", name, err)
		return
	}
	var connectedAny bool
	var failedNets []string
	for n, ep := range nets {
		if _, ok := cur.NetworkSettings.Networks[n]; ok || n == "host" || n == "none" {
			continue
		}
		endpoint := map[string]any{}
		if ipam, ok := ep["IPAMConfig"].(map[string]any); ok && len(ipam) > 0 {
			endpoint["IPAMConfig"] = ipam
		}
		short := shortContainerID(id)
		var aliases []string
		if list, ok := ep["Aliases"].([]any); ok {
			for _, a := range list {
				if s, _ := a.(string); s != "" && s != short {
					aliases = append(aliases, s)
				}
			}
		}
		if len(aliases) > 0 {
			endpoint["Aliases"] = aliases
		}
		if err := dc.ConnectNetwork(ctx, n, id, endpoint); err != nil {
			note("旧容器 %s 没能重新连上网络 %s：%v", name, n, err)
			failedNets = append(failedNets, n)
			continue
		}
		connectedAny = true
	}
	if !connectedAny {
		return
	}
	after, _, err := dc.InspectContainer(ctx, id)
	if err != nil {
		note("接回网络后读不到旧容器 %s 的状态，没能确认网络已就位：%v", name, err)
		return
	}
	for n := range nets {
		if n == "host" || n == "none" || slices.Contains(failedNets, n) {
			continue
		}
		if _, ok := after.NetworkSettings.Networks[n]; !ok {
			note("旧容器 %s 尚未连上原业务网络 %s，请检查后手动连接", name, n)
		}
	}
}

// undoOldCompose 按记录原样重建新服务器上原有的 Compose 容器（不启动，启动见 rollback），
// 返回它的 ID；没能重建时为空。rebuilt 是上次回滚重建它之后的 ID（见 opRebuilt）。nameOf 把配置里
// 引用的旧 ID 换成名字。
func (u *undo) undoOldCompose(ctx context.Context, o OldContainer, rebuilt, image string, nameOf func(string) string, createdIDs map[string]bool, hasCreated bool, proj string, note func(string, ...any)) string {
	// 还没被删除，或者上次回滚已经重建过（之后可能已经运行、写过东西）：只需恢复状态。
	for _, ref := range []string{o.ID, rebuilt} {
		if ref == "" {
			continue
		}
		c, _, err := u.dc.InspectContainer(ctx, ref)
		switch {
		case err == nil:
			return c.ID
		case docker.IsNotFound(err):
			continue
		default:
			note("读不到原来的容器 %s（%s）的状态：%v", o.Name, shortContainerID(ref), err)
			return ""
		}
	}
	var src struct {
		Image  string `json:"Image"`
		Config struct {
			Image string `json:"Image"`
		} `json:"Config"`
	}
	_ = json.Unmarshal(o.Raw, &src)
	// 第 1 遍已经按 ID 删掉了本次迁入新建的容器；若原名仍被不属于本次事务的容器占用，
	// 仅在“尚未记录 opCreated 且该容器属于同一 Compose 项目并匹配原镜像/回滚镜像（上次回滚重建但未落盘）”时才替换，
	// 其余情况（例如崩溃后管理员手工创建的无项目标签应急容器）绝不误删。
	c, _, ierr := u.dc.InspectContainer(ctx, o.Name)
	switch {
	case ierr == nil:
		if !createdIDs[c.ID] && isForeignOccupant(c, hasCreated, proj, src.Image, image) {
			note("原来的容器 %s 的名字已被其他容器（%s）占用，为避免误删没有移除它，请确认后手动处理", o.Name, shortContainerID(c.ID))
			return ""
		}
		_ = u.dc.RemoveContainerAndVolumes(ctx, c.ID)
	case !docker.IsNotFound(ierr):
		note("读不到容器 %s 的状态，为避免误删没有重建：%v", o.Name, ierr)
		return ""
	}
	if image == "" {
		// 没有改动、没存回滚镜像：用原来的镜像。标签还指向同一个镜像时用名字（看起来和原来
		// 一样）；否则按 ID。containerd 存储里容器记的 ID 不一定能直接当镜像用，都不行时用名字。
		image = src.Config.Image
		if img, err := u.dc.InspectImage(ctx, src.Config.Image); err != nil || img.ID != src.Image {
			if _, err := u.dc.InspectImage(ctx, src.Image); err == nil {
				image = src.Image
			}
		}
	}
	built, err := spec.Rebuild{
		Raw: o.Raw, Image: image, Source: u.sourceDefaults(ctx), KeepVolumes: o.Volumes,
		NameOf:       nameOf,
		MultiNetwork: u.dc.AtLeast("1.44"),
	}.Build()
	if err != nil {
		note("原来的容器 %s 没能重建：%v", o.Name, err)
		return ""
	}
	id, err := u.dc.CreateContainer(ctx, o.Name, built.Body)
	if err != nil {
		note("原来的容器 %s 没能重建：%v", o.Name, err)
		return ""
	}
	connected := true
	for _, c := range built.Connects {
		if err := u.dc.ConnectNetwork(ctx, c.Network, id, c.Endpoint); err != nil {
			note("原来的容器 %s 没能连上网络 %s：%v", o.Name, c.Network, err)
			connected = false
		}
	}
	// 记下重建后的 ID：这次回滚没做完就被结束时，下次再回滚认得它就是原来的服务，不会当成迁入的新
	// 容器删掉。网络没接好的不记，下次删掉重建。没能记下（比如磁盘满了）不算回滚失败：原来的服务
	// 已经回来了；算失败的话回滚资料会留下，下次运行又回滚一遍，反而会把它删掉重建。
	if connected {
		if err := u.record(Entry{Op: opRebuilt, Name: o.Name, ID: id}); err != nil {
			u.logf("回滚：重建的原来的容器 %s 没能记进事务日志：%v", o.Name, err)
		}
	}
	return id
}

// sourceDefaults 是回滚重建旧容器时用的默认值：这台服务器自己的（见 spec.SourceDefaults），第一次用到时向 Docker 读。
func (u *undo) sourceDefaults(ctx context.Context) spec.SourceDefaults {
	if u.defaults == nil {
		info, _ := u.dc.Info(ctx)
		u.defaults = &spec.SourceDefaults{CgroupVersion: info.CgroupVersion, LoggingDriver: info.LoggingDriver, DefaultRuntime: info.DefaultRuntime}
	}
	return *u.defaults
}

const restoreStateCheckDelay = 50 * time.Millisecond

// restoreState 把容器恢复成原来的状态：运行或暂停；原来停着的不动。
// 启动后会按原状态做短时复查，确保原来稳定运行的容器没有立刻退出或陷入 restarting 循环，
// 原来暂停的容器确实处于暂停状态。
func restoreState(ctx context.Context, dc *docker.Client, id, state string) error {
	switch state {
	case "running", "restarting", "paused":
	default:
		return nil
	}
	c, _, err := dc.InspectContainer(ctx, id)
	if err != nil {
		return err
	}
	if !c.State.Running && c.State.Status != "restarting" {
		if err := dc.StartContainer(ctx, id); err != nil {
			// 超时等不确定结果时按 ID 复查：Docker 可能已在后台把容器启动起来。
			if verr := verifyRestoredStarted(ctx, dc, id, state); verr != nil {
				return err
			}
		}
	}
	if err := verifyRestoredStarted(ctx, dc, id, state); err != nil {
		return err
	}
	if state == "paused" {
		cur, _, err := dc.InspectContainer(ctx, id)
		if err != nil {
			return err
		}
		if !cur.State.Paused {
			if err := dc.PauseContainer(ctx, id); err != nil {
				return err
			}
			cur, _, err = dc.InspectContainer(ctx, id)
			if err != nil {
				return err
			}
			if !cur.State.Paused {
				return fmt.Errorf("容器未能保持暂停状态（当前状态 %s）", cur.State.Status)
			}
		}
	}
	return nil
}

func verifyRestoredStarted(ctx context.Context, dc *docker.Client, id, wantState string) error {
	stable := 0
	need := 2
	if wantState == "paused" || wantState == "restarting" {
		need = 1
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			if err := sleep(ctx, restoreStateCheckDelay); err != nil {
				return err
			}
		}
		after, _, err := dc.InspectContainer(docker.Quiet(ctx), id)
		if err != nil {
			lastErr = err
			stable = 0
			continue
		}
		if !after.State.Running && after.State.Status != "restarting" {
			return fmt.Errorf("启动后容器退出了（状态 %s，退出码 %d）", after.State.Status, after.State.ExitCode)
		}
		if wantState != "restarting" && after.State.Status == "restarting" {
			lastErr = fmt.Errorf("启动后容器正在反复重启")
			stable = 0
			continue
		}
		stable++
		if stable >= need {
			return nil
		}
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("启动后未能确认容器稳定运行")
}

// cleanupCommitted 提交之后删除回滚资料：改名备份的旧容器、回滚镜像、旧数据，以及被替换的容器的
// 匿名卷（新的容器不用它们，留着就成了没人用的卷）。返回没能删除的东西。
func (u *undo) cleanupCommitted(ctx context.Context, entries []Entry) []string {
	var left []string
	if u.fail("commit-cleanup") {
		left = append(left, "（测试）模拟回滚资料没能删除")
	}
	for _, e := range entries {
		switch e.Op {
		case opHelper:
			u.removeHelper(ctx, e, func(f string, a ...any) { left = append(left, fmt.Sprintf(f, a...)) })
		case opRename:
			if err := u.dc.RemoveContainerAndVolumes(ctx, e.ID); err != nil && !docker.IsNotFound(err) {
				left = append(left, fmt.Sprintf("改名备份的旧容器 %s：%v", e.Backup, err))
			}
		case opComposeOld:
			left = append(left, u.removeOldVolumes(ctx, e)...)
		case opOldImages:
			for _, img := range e.Images {
				if err := u.dc.RemoveImage(ctx, img); err != nil && !docker.IsNotFound(err) {
					left = append(left, fmt.Sprintf("回滚镜像 %s：%v", img, err))
				}
			}
		case opBind:
			if err := cleanupBind(e); err != nil {
				left = append(left, err.Error())
			}
		case opContents:
			if err := cleanupContents(e); err != nil {
				left = append(left, err.Error())
			}
		case opStage:
			if err := os.RemoveAll(e.Path); err != nil {
				left = append(left, fmt.Sprintf("解压用的临时目录 %s：%v", e.Path, err))
			}
		case opStart, opStop, opVolume, opLink, opFile, opMkdir, opNetwork, opNetCreated, opNetNotCreated, opContainer, opCreated, opNotCreated, opImages, opTag,
			opComposeUp, opRebuilt, opCommit, opPartialCommit:
			// 没有要删的回滚资料：数据卷、文件的备份在回滚资料目录里，跟着目录一起删
		default:
			left = append(left, fmt.Sprintf("日志里有不认识的记录 %s，没有清理", e.Op))
		}
	}
	return left
}

// removeOldVolumes 删掉被替换的原有 Compose 容器（e）留下的匿名卷，返回没能删的。删除原有的容器时留着它们，
// 回滚重建时要用（见 spec.Rebuild 的 KeepVolumes）；提交之后就用不上了。还挂在别的容器上的不是没人用的，不删。
func (u *undo) removeOldVolumes(ctx context.Context, e Entry) []string {
	var left []string
	for _, o := range e.Old {
		for _, v := range o.Volumes {
			if err := u.dc.RemoveVolume(ctx, v); err != nil && !docker.IsNotFound(err) && !docker.IsConflict(err) {
				left = append(left, fmt.Sprintf("原来的容器 %s 的匿名卷 %s：%v", o.Name, v, err))
			}
		}
	}
	return left
}
