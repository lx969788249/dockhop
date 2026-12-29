package restore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lx969788249/dockhop/internal/compose"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 事务：对新服务器的改动从 begin 开始，每一处都先记进事务日志（journal.go）；全部服务验证通过
// 后 commit，之后不再回滚；任何一步失败或被中断都 rollback，按日志撤销（rollback.go）。上次
// 迁入被强制结束、留下没提交的日志时，下次运行先补救。

// begin 开始事务：从这里起，对新服务器的每一处改动都先记进事务日志，失败、中断时按日志撤销。之后的几步
// 都在返回的 migrate 上。
func (r *run) begin(tool *compose.Tool, chk *checked, pkg *bundleFiles, sc *scope) (*migrate, error) {
	if _, err := os.Stat(filepath.Join(r.rbDir, "journal.jsonl")); err == nil {
		return nil, &ui.Failure{Reason: "上一次事务日志仍在 " + r.rbDir + "，为了避免丢失恢复或清理记录已中止新事务",
			Hint: "请先重新运行迁入完成上次恢复，或人工确认后再清理该目录"}
	}
	if err := os.RemoveAll(r.rbDir); err != nil {
		return nil, &ui.Failure{Reason: "无法清理回滚资料目录 " + r.rbDir, Err: err}
	}
	j, err := openJournalFor(r.rbDir, r.engineID)
	if err != nil {
		return nil, &ui.Failure{Reason: "无法创建事务日志，为了安全没有改动任何东西", Err: err, Hint: "检查 " + r.Home + " 是否可写"}
	}
	return &migrate{run: r, tool: tool, chk: chk, pkg: pkg, sc: sc, j: j,
		imageAs: map[string]string{}, noted: map[string]bool{}}, nil
}

func (r *migrate) commit(ctx context.Context) error {
	s := r.Screen
	if ok, failed := r.sc.splitGroups(); len(failed) > 0 {
		return r.commitPartial(ctx, ok, failed)
	}
	// 先把临时停下的共用数据的容器恢复；恢复不了就全部删除。
	for i := len(r.shared) - 1; i >= 0; i-- {
		e := r.shared[i]
		if err := restoreState(ctx, r.Docker, e.ID, e.State); err != nil {
			return &ui.Failure{Reason: "新服务已验证，但临时停下的容器 " + e.Name + " 没能恢复", Err: err}
		}
	}
	// 这是不可逆的提交点：之后不再删除。
	if err := r.j.add(Entry{Op: opCommit}); err != nil {
		return err
	}
	r.out.committed = true
	entries, err := readJournal(r.rbDir)
	if err != nil {
		r.out.cleanupLeft = []string{"事务日志读不了（" + err.Error() + "），回滚资料没有删除"}
	} else {
		r.out.cleanupLeft = r.undo.cleanupCommitted(ctx, entries)
	}
	if len(r.out.cleanupLeft) == 0 {
		r.j.close()
		if err := os.RemoveAll(r.rbDir); err != nil {
			r.out.cleanupLeft = append(r.out.cleanupLeft, r.rbDir)
		}
	}
	r.clearDone()
	if len(r.out.cleanupLeft) > 0 {
		s.Warn("服务和数据都已迁入，但有些回滚资料没能删除：%s", strings.Join(r.out.cleanupLeft, "；"))
		s.Fail()
		return ui.ErrReported
	}
	r.noteKept(r.sc.items)
	s.End(r.sc.countText())
	return nil
}

// noteKept 说明迁入的容器里需要知道的情况。
func (r *run) noteKept(items []*citem) {
	for _, it := range items {
		switch {
		case it.m.OldImage != "":
			r.Screen.Info("%s 用的是旧版本的镜像（旧服务器上的 %s 已经更新过），迁入后保持原样，镜像名为 %s", it.m.Name, it.c.Config.Image, it.img)
		case it.m.Changes != nil:
			// 和在旧服务器上一样：用新镜像重建容器时，容器里的改动本来就会丢。不是迁移带来的问题，只写日志。
			r.Screen.Detail("%s 里没挂载出来的改动已一起迁入；以后用新镜像重建这个容器时，这些改动会丢失", it.m.Name)
		}
	}
}

func (r *migrate) rollback(ctx context.Context) {
	if r.Screen.FailedStage() == "" {
		r.Screen.Fail()
	}
	r.Screen.Println("迁入没有完成，正在删除这次迁入的内容，让新服务器回到迁入前的样子……")
	entries, err := readJournal(r.rbDir)
	if err != nil {
		r.out.rollbackIssues = []string{"事务日志读不了：" + err.Error()}
		return
	}
	r.out.rollbackIssues = r.undo.rollback(ctx, entries)
	r.out.rollbackDone = true
	if len(r.out.rollbackIssues) == 0 {
		r.j.close()
		if err := os.RemoveAll(r.rbDir); err != nil {
			r.Log.Printf("回滚资料目录没能删除：%v", err)
		}
		r.cleanHelpers(ctx)
	}
}

// recoverInterrupted 检查上次迁入有没有被强制结束、留下没删除的改动。
func (r *run) recoverInterrupted(ctx context.Context) error {
	s := r.Screen
	r.cleanLeftovers(ctx)
	entries, err := readJournal(r.rbDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if errors.Is(err, ErrJournalNewer) {
		return &ui.Failure{Reason: "上次迁入的事务日志是更新版本的 DockHop 写的，这个版本没法接着处理", Err: err,
			Hint: "用一行命令运行最新版本的 DockHop，它会接着删除上次迁入的内容（回滚资料都保留在 " + r.rbDir + "）"}
	}
	if err != nil {
		return &ui.Failure{Reason: "上次迁入的事务日志读不了，没法自动删除上次迁入的内容", Err: err,
			Hint: "回滚资料都保留在 " + r.rbDir + "（journal.jsonl 记着每一处改动），请人工处理后删除这个目录再重新运行"}
	}
	if err := r.checkJournalEngine(ctx, entries, r.rbDir); err != nil {
		return err
	}
	r.undo.vio, _ = r.newVolumeIO(ctx)
	if pc, ok := partialCommitEntry(entries); ok {
		return r.resumePartial(ctx, entries, pc)
	}
	if committed(entries) {
		if left := r.undo.cleanupCommitted(ctx, entries); len(left) > 0 {
			return r.parkLeftovers(left)
		}
		_ = os.RemoveAll(r.rbDir)
		return nil
	}
	changes := 0
	when := ""
	for _, e := range entries {
		if e.Op == opStart {
			when = e.Time.Local().Format("01-02 15:04")
		} else {
			changes++
		}
	}
	if changes == 0 {
		return os.RemoveAll(r.rbDir)
	}
	s.Hold()
	s.Println(fmt.Sprintf("上次迁入（%s）没有完成就被结束了，新服务器上还留着它的 %d 处改动。", when, changes))
	if r.Prompt.Interactive() {
		c, err := r.Prompt.Choose([]string{"删除上次迁入的内容，回到上次迁入之前的样子（推荐）", "保留现在的样子，只删除回滚资料", "退出，我先自己检查"})
		if err != nil {
			return err
		}
		switch c {
		case 2:
			s.Warn("保留了上次迁入到一半的样子，没有删除")
			return os.RemoveAll(r.rbDir)
		case 3:
			return &ui.Failure{Reason: "上次迁入留下的改动还没处理", Hint: "回滚资料在 " + r.rbDir + "；处理好之后重新运行"}
		}
	} else {
		s.Println("没有可以输入的终端，直接删除上次迁入的内容。")
	}
	// 和这次迁入失败时的撤销一样（见 Run）：一旦开始就做完，不因为一次 Ctrl+C 停在一半（见 ui.Screen.Finish）；
	// 没能撤销的地方也一样列在结果摘要里。
	s.Finish(ctx, func(ctx context.Context) { r.out.rollbackIssues = r.undo.rollback(ctx, entries) })
	r.out.rollbackDone = true
	if len(r.out.rollbackIssues) > 0 {
		return &ui.Failure{Reason: "上次迁入的内容没能全部删除"}
	}
	s.Info("已删除上次迁入的内容，回到了上次迁入之前的样子")
	r.cleanHelpers(context.WithoutCancel(ctx))
	return os.RemoveAll(r.rbDir)
}

// parkLeftovers 把已经提交、但回滚资料没删干净的日志挪到一边（rollback/leftover-时间），left 是没删掉的。这次
// 迁入照常进行：开始时（begin）只清空 current，不动它；以后每次迁入都接着删（见 cleanLeftovers），删干净了才删
// 这份记录。挪不开时停下：不然开始这次迁入时会连日志一起删掉，剩下的备份就再也没人管了。
func (r *run) parkLeftovers(left []string) error {
	entries, err := readJournal(r.rbDir)
	if err != nil || !committed(entries) || hasPartialCommit(entries) {
		return &ui.Failure{
			Reason: "上次迁入的事务日志尚未转为纯提交记录，为了避免后续清理误删已恢复的服务，没有自动移走回滚目录",
			Err:    err,
			Hint:   "请先核对服务状态，确认无误后再手动处理 " + r.rbDir,
		}
	}
	dst := filepath.Join(filepath.Dir(r.rbDir), "leftover-"+time.Now().Format("20060102-150405.000000000"))
	if err := os.Rename(r.rbDir, dst); err != nil {
		return &ui.Failure{Reason: "上次迁入留下的回滚资料没能删干净，也没能挪开", Err: err,
			Hint: "回滚资料在 " + r.rbDir + "（journal.jsonl 记着要删的备份）：手动删掉这些备份和这个目录后重新运行"}
	}
	r.Screen.Warn("上次迁入已经完成，但有些回滚资料没能删除：%s。记录留在 %s，以后每次迁入都会接着删", strings.Join(left, "；"), dst)
	return nil
}

// checkJournalEngine 确认事务日志记录的 Docker 引擎 ID 与当前连接的引擎一致，防止切到另一台引擎后误删同名资源。
// 当日志绑定了引擎 ID 时采用 fail-closed：读不到当前引擎 ID 或两者不一致一律中止恢复。
func (r *run) checkJournalEngine(ctx context.Context, entries []Entry, dir string) error {
	want := journalEngineID(entries)
	if want == "" {
		return nil
	}
	cur := r.engineID
	if cur == "" && r.Docker != nil {
		if info, err := r.Docker.Info(ctx); err == nil {
			cur = info.ID
			r.engineID = cur
		}
	}
	if cur == "" {
		return &ui.Failure{
			Reason: "上次迁入的事务日志绑定了 Docker 引擎，但现在读不到当前 Docker 的引擎 ID，为了安全已中止恢复",
			Hint:   "请确认当前连接的 Docker 正常运行后重试，或确认无误后手动处理 " + dir,
		}
	}
	if cur != want {
		return &ui.Failure{
			Reason: "上次迁入的事务日志属于另一台 Docker 引擎，与当前连接的 Docker 不是同一个引擎，为了安全已中止恢复",
			Hint:   "请切回上次迁入所用的 DOCKER_HOST 后再运行（若本机重装过 Docker 或 /etc/docker/key.json 曾重建，请确认容器状态后手动处理 " + dir + "）",
		}
	}
	return nil
}

// cleanLeftovers 接着删以前迁入没删干净的回滚资料（见 parkLeftovers）：删干净了，记录也删掉；还有删不掉的，
// 记录留着，说一声，下次迁入再删。属于另一台 Docker 引擎的遗留目录直接跳过。
func (r *run) cleanLeftovers(ctx context.Context) {
	dirs, _ := filepath.Glob(filepath.Join(filepath.Dir(r.rbDir), "leftover-*"))
	for _, dir := range dirs {
		entries, err := readJournal(dir)
		if err == nil && r.checkJournalEngine(ctx, entries, dir) != nil {
			r.Log.Printf("跳过属于另一台 Docker 引擎的回滚资料目录：%s", dir)
			continue
		}
		if err == nil && (!committed(entries) || hasPartialCommit(entries)) {
			r.Screen.Warn("回滚资料目录 %s 不是纯提交记录（可能含未精简的部分提交日志），为避免误删已恢复服务未自动清理，请人工核对后处理", dir)
			continue
		}
		left := []string{"日志读不了：" + fmt.Sprint(err)}
		if err == nil {
			left = r.undo.cleanupCommitted(ctx, entries)
		}
		if len(left) == 0 {
			_ = os.RemoveAll(dir)
			continue
		}
		r.Screen.Warn("以前迁入留下的回滚资料还有没删掉的：%s（记录在 %s，下次迁入接着删）", strings.Join(left, "；"), dir)
	}
}
