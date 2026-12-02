package restore

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/spec"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 改动前的准备（事务里的第一批改动）：临时停下和迁入的数据共用的容器，把要替换的同名服务和
// Compose 项目改名备份，失败时都能放回去。

// prepare 备份要替换的已有服务，临时停下和迁入的数据共用的容器（都是 decide 找出来的）。
func (r *migrate) prepare(ctx context.Context) error {
	s, dc := r.Screen, r.Docker
	if err := r.recheck(ctx); err != nil {
		return err
	}
	r.volumes(ctx) // 先准备好读写数据卷要用的（这时镜像都已加载）

	stopped := 0
	for _, w := range r.sc.writers {
		name := w.summary.Name()
		e := Entry{Op: opStop, Name: name, ID: w.summary.ID, State: stateOf(w.full), Group: r.sc.groupOf["w:"+name]}
		if err := r.stopContainer(ctx, e); err != nil {
			return err
		}
		r.shared = append(r.shared, e)
		s.Detail("临时停止共用数据的容器：%s", name)
		stopped++
	}

	// 和迁入的容器同名、不随 Compose 项目一起备份的已有容器（见 decide）：严格按批准时的不可变 ID
	// 读取完整配置与网络信息（绝不按名重查、绝不吞错），再停止、记日志、改名备份并断开网络释放固定 IP。
	backedUp := 0
	for _, it := range r.sc.items {
		wantID := r.sc.targets[it.m.Name]
		if wantID == "" {
			continue
		}
		r.in("c:" + it.m.Name)
		c, raw, err := dc.InspectContainer(ctx, wantID)
		if docker.IsNotFound(err) {
			return &ui.Failure{Kind: errChanged, Reason: "新服务器上的容器 " + it.m.Name + " 在检查之后已被移除或重建，为了安全没有替换它",
				Hint: "重新运行迁入，会按新服务器现在的样子重新检查"}
		}
		if err != nil {
			return &ui.Failure{Reason: "读取已有容器 " + it.m.Name + " 失败", Err: err}
		}
		if c.ID != wantID || c.ShortName() != it.m.Name {
			return &ui.Failure{Kind: errChanged, Reason: "新服务器上的容器 " + it.m.Name + " 在检查之后有了变化，为了安全没有替换它",
				Hint: "重新运行迁入，会按新服务器现在的样子重新检查"}
		}
		var nets struct {
			NetworkSettings struct {
				Networks json.RawMessage `json:"Networks"`
			} `json:"NetworkSettings"`
		}
		if err := json.Unmarshal(raw, &nets); err != nil {
			return &ui.Failure{Reason: "解析已有容器 " + it.m.Name + " 的网络配置失败", Err: err}
		}
		if len(c.NetworkSettings.Networks) > 0 && len(nets.NetworkSettings.Networks) == 0 {
			return &ui.Failure{Reason: "未能保存已有容器 " + it.m.Name + " 的网络配置，为了安全没有断开其网络"}
		}
		if err := r.stopContainer(ctx, Entry{Op: opStop, Name: c.ShortName(), ID: c.ID, State: stateOf(c)}); err != nil {
			return err
		}
		backup := it.m.Name + ".dockhop-backup-" + runID
		if err := r.j.add(Entry{Op: opRename, Name: it.m.Name, ID: c.ID, Backup: backup, Networks: nets.NetworkSettings.Networks}); err != nil {
			return err
		}
		if err := dc.RenameContainer(ctx, c.ID, backup); err != nil {
			return &ui.Failure{Reason: "没能先备份已有的容器 " + it.m.Name + "（改名失败）", Err: err}
		}
		mode := c.HostConfig.NetworkMode
		if mode != "host" && mode != "none" && !strings.HasPrefix(mode, "container:") {
			for n := range c.NetworkSettings.Networks {
				if err := dc.DisconnectNetwork(ctx, n, c.ID); err != nil && !docker.IsNotFound(err) {
					return &ui.Failure{Reason: "没能释放已有容器 " + it.m.Name + " 占用的网络地址", Err: err}
				}
			}
		}
		backedUp++
	}

	// 已有的同名 Compose 项目：记下每个容器的完整配置，停止，把有改动的存成回滚镜像，再删除。
	for _, p := range r.sc.replaceProjects {
		r.in("p:" + p)
		if err := r.backupProject(ctx, p, r.sc.existingProjects[p]); err != nil {
			return err
		}
		backedUp += len(r.sc.existingProjects[p])
	}
	r.in("")
	if r.Test.Fails("prepare") {
		return &ui.Failure{Reason: "（测试）模拟备份已有服务时失败"}
	}
	if backedUp > 0 {
		s.Info("已备份 %d 个同名的容器，迁入失败时会放回原来的", backedUp)
	}
	if stopped > 0 {
		s.Info("临时停止了 %d 个和迁入的服务共用数据的容器，迁入完成后自动恢复", stopped)
	}
	return nil
}

func stateOf(c *docker.Container) string {
	if c.State.Paused {
		return "paused"
	}
	return c.State.Status
}

// stopContainer 记下并停止一个容器（暂停的先恢复再停）。
func (r *migrate) stopContainer(ctx context.Context, e Entry) error {
	if err := r.j.add(e); err != nil {
		return err
	}
	if e.State == "paused" {
		if err := r.Docker.UnpauseContainer(ctx, e.ID); err != nil {
			return &ui.Failure{Reason: "容器 " + e.Name + " 没能从暂停中恢复，无法停止", Err: err}
		}
	}
	if err := r.Docker.StopContainer(ctx, e.ID, nil); err != nil {
		return &ui.Failure{Reason: "没能停止新服务器上的容器 " + e.Name, Err: err}
	}
	if ct, _, err := r.Docker.InspectContainer(ctx, e.ID); err == nil && (ct.State.ExitCode == 137 || ct.State.OOMKilled) {
		r.Screen.Warn("新服务器上的容器 %s 停止超时被强制结束（退出码 %d），若回滚或恢复该服务请检查数据完整性", e.Name, ct.State.ExitCode)
	}
	return nil
}

func (r *migrate) backupProject(ctx context.Context, project string, list []docker.ContainerSummary) error {
	s, dc := r.Screen, r.Docker
	var old []OldContainer
	for _, c := range list {
		full, raw, err := dc.InspectForRebuild(ctx, c.ID) // 带上用户指定的 MAC 地址：回滚时原样重建
		if docker.IsNotFound(err) {
			return &ui.Failure{Kind: errChanged, Reason: "新服务器上的 Compose 容器 " + c.Name() + " 在检查之后已被移除或重建，为了安全没有替换它",
				Hint: "重新运行迁入，会按新服务器现在的样子重新检查"}
		}
		if err != nil {
			return &ui.Failure{Reason: "读取已有的 Compose 容器 " + c.Name() + " 失败", Err: err}
		}
		if full.ID != c.ID || full.ShortName() != c.Name() {
			return &ui.Failure{Kind: errChanged, Reason: "新服务器上的 Compose 容器 " + c.Name() + " 在检查之后有了变化，为了安全没有替换它",
				Hint: "重新运行迁入，会按新服务器现在的样子重新检查"}
		}
		o := OldContainer{Name: full.ShortName(), ID: full.ID, State: stateOf(full), Raw: raw, Volumes: map[string]string{}}
		for _, m := range full.Mounts {
			if m.Type == "volume" && spec.IsAnonymousVolume(m.Name) {
				o.Volumes[m.Destination] = m.Name
			}
		}
		old = append(old, o)
	}
	if err := r.j.add(Entry{Op: opComposeOld, Name: project, Old: old}); err != nil {
		return err
	}
	s.Detail("备份新服务器上已有的 Compose 项目：%s", project)
	images := map[string]string{}
	for _, o := range old {
		if o.State == "paused" {
			_ = dc.UnpauseContainer(ctx, o.ID)
		}
		if err := dc.StopContainer(ctx, o.ID, nil); err != nil {
			return &ui.Failure{Reason: "没能停止已有的 Compose 容器 " + o.Name, Err: err}
		}
		// 读不到容器里有没有改动时不能当作没有：接下来要删除这个容器，没备份的改动就找不回来了。
		changes, err := dc.ContainerChanges(ctx, o.ID)
		if err != nil {
			return &ui.Failure{Reason: "读不到已有的 Compose 容器 " + o.Name + " 里有没有改动，为了安全没有删除它", Err: err}
		}
		full, _, err := dc.InspectContainer(ctx, o.ID)
		if err != nil {
			return &ui.Failure{Reason: "读取已有的 Compose 容器 " + o.Name + " 失败，为了安全没有删除它", Err: err}
		}
		if full.State.ExitCode == 137 || full.State.OOMKilled {
			s.Warn("新服务器上的容器 %s 停止超时被强制结束（退出码 %d），若回滚后恢复该服务请检查数据完整性", o.Name, full.State.ExitCode)
		}
		if !spec.WritableChanged(changes, spec.MountDestinations(full)) {
			continue
		}
		tag := strings.ToLower(runID + "-" + o.ID[:12])
		if _, err := dc.Commit(ctx, o.ID, "dockhop-rollback", tag, false); err != nil {
			return &ui.Failure{Reason: "没能备份已有的 Compose 容器 " + o.Name, Err: err}
		}
		images[o.ID] = "dockhop-rollback:" + tag
	}
	if err := r.j.add(Entry{Op: opOldImages, Name: project, Images: images}); err != nil {
		return err
	}
	for _, o := range old {
		// 不删匿名卷：回滚重建旧容器时还要用。
		if err := dc.RemoveContainer(ctx, o.ID, true); err != nil && !docker.IsNotFound(err) {
			return &ui.Failure{Reason: "没能移开已有的 Compose 容器 " + o.Name, Err: err}
		}
	}
	return nil
}
