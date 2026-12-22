package backup

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"

	"github.com/lx969788249/dockhop/internal/ui"
)

// 停机打包与恢复阶段的错误类别（ui.Failure 的 Kind），用于 failPoint 精准区分不含隐私的固定错误点。
var (
	errStopSource     = errors.New("停止源容器失败")
	errPackChanges    = errors.New("打包容器改动失败")
	errPackVolume     = errors.New("打包数据卷失败")
	errPackHost       = errors.New("打包宿主机数据失败")
	errFileChanged    = errors.New("停机打包期间文件发生变化")
	errRestoreStopped = errors.New("恢复源容器失败")
)

// 结果摘要：迁出成功、新服务器只迁入了一部分、失败或被中断时分别怎么说，停机多久，停下的
// 容器恢复了没有。还没改动就取消时只说一句已取消。

// ending 是一次迁出的结局：结果摘要按它写，失败的次数按它统计（见 Deps.Failed）。
type ending int

const (
	endCancelled   ending = iota // 还没改动这台服务器就取消了
	endSucceeded                 // 正常结束：新服务器迁入成功，或者传输开始之后自己结束了传输
	endInterrupted               // 改动之后（停机打包时）按 Ctrl+C 中断了
	endFailed                    // 停机打包之后失败，包括停下的容器没能全部恢复
	endStopped                   // 还没改动这台服务器就停下了（检查发现问题、停机前核对发现情况变了）：不算失败
)

// ending 在收拾完（恢复停下的容器、删除临时文件）之后定下结局，err 是各个步骤返回的错误。
// 按没按 Ctrl+C 看 ctx：被打断的那一步返回什么错误都有可能。新服务器迁入失败时，传输开始之后
// 自己结束传输也算正常结束：失败算在新服务器那边，一次迁移只算一次。
func (r *run) ending(ctx context.Context, err error) ending {
	interrupted := ctx.Err() != nil && r.server == nil
	unrestored := r.toRestore > 0 && r.restored < r.toRestore
	switch {
	case (ui.Canceled(err) || ctx.Err() != nil) && r.toRestore == 0 && r.server == nil:
		return endCancelled // 回答问题时按了 Ctrl+C、Ctrl+D，或者检查、打包时按了 Ctrl+C
	case err == nil && !interrupted && !unrestored:
		return endSucceeded
	case interrupted:
		return endInterrupted
	case r.toRestore == 0 && r.server == nil:
		return endStopped
	default:
		return endFailed
	}
}

// StepPoint 把迁出的步骤序号（1–6）映射为不含隐私信息的固定错误点代号；不在任何步骤里时为空。
func StepPoint(step int) string {
	switch step {
	case 1:
		return "out:env"
	case 2:
		return "out:select"
	case 3:
		return "out:collect"
	case 4:
		return "out:pack"
	case 5:
		return "out:images"
	case 6:
		return "out:serve"
	default:
		return ""
	}
}

func (r *run) failPoint(err error) string {
	switch {
	case errors.Is(err, errRestoreStopped), r.toRestore > 0 && r.restored < r.toRestore:
		return "out:restore_stopped"
	case errors.Is(err, syscall.ENOSPC):
		return "out:disk_full"
	case errors.Is(err, errStopSource):
		return "out:stop"
	case errors.Is(err, errPackChanges):
		return "out:pack_changes"
	case errors.Is(err, errPackVolume):
		return "out:pack_volume"
	case errors.Is(err, errFileChanged):
		return "out:pack_changed"
	case errors.Is(err, errPackHost):
		return "out:pack_host"
	}
	if p := StepPoint(r.Screen.Step()); p != "" {
		return p
	}
	if r.server != nil {
		return "out:serve"
	}
	return "out:other"
}

// report 打印结果摘要。
func (r *run) report(end ending) error {
	// 还没改动就取消了：什么都没做，不用摆出一整块失败结果。
	if end == endCancelled {
		r.Screen.Println("\n已取消，这台服务器上什么都没有改动。")
		return ui.ErrCancelled
	}
	success := end == endSucceeded
	lines := append([]string(nil), r.summary...)
	hostLine := ""
	switch {
	case r.toRestore > 0 && r.restored < r.toRestore:
		hostLine = fmt.Sprintf("这台服务器：停下的 %d 个容器只恢复了 %d 个，请立即人工检查", r.toRestore, r.restored)
	case r.toRestore > 0 && r.downtime > 0:
		hostLine = "这台服务器：打包时停了" + downtimeText(r.downtime) + "，服务都已恢复运行"
	case r.toRestore > 0:
		hostLine = "这台服务器：停下的容器都已恢复原来的状态"
	case success:
		hostLine = "这台服务器：服务一直在运行，没有改动"
	}
	if hostLine != "" {
		lines = append(lines, hostLine)
	}
	rep := ui.Report{Title: "迁出结果", Lines: lines, Elapsed: time.Since(r.started), Success: success}
	switch {
	case success && r.status == "success":
		rep.Result = "✅ 迁移完成，新服务器已迁入成功"
	case success:
		switch r.status {
		case "partial":
			rep.Result = "⚠️ 已结束传输，新服务器只迁入了一部分"
		case "failed":
			rep.Result = "⚠️ 已结束传输，新服务器迁入失败"
		default:
			rep.Result = "⚠️ 已结束传输，没有收到新服务器迁入成功的消息"
		}
		rep.Next = []string{"要迁移时重新运行迁出，会生成一个新的链接"}
	case end == endInterrupted:
		rep.Result = "⚠️ 迁出已中断"
	default:
		rep.Result = "❌ 迁出失败"
		r.Screen.Fail()
	}
	if !success {
		rep.LogPath = r.Log.Path()
	}
	r.Screen.PrintReport(rep)
	if success {
		return nil // 用户自己结束传输也算正常结束
	}
	return ui.ErrReported
}

// downtimeText 是停机时长；不到一秒时不写“0 秒”。
func downtimeText(d time.Duration) string {
	if d < time.Second {
		return "不到 1 秒"
	}
	return " " + ui.Elapsed(d)
}
