package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/lx969788249/dockhop/internal/logging"
	"github.com/lx969788249/dockhop/internal/ui"
)

// reportPayload 是经用户明确同意后上传的脱敏错误日志。
type reportPayload struct {
	Mode     string `json:"mode"`
	Point    string `json:"point"`
	Platform string `json:"platform"`
	Log      string `json:"log"`
}

// offerLogUpload 在迁移失败且终端可交互时，询问用户是否同意上传脱敏后的错误日志以帮助改进 DockHop。
// 遵循最小打扰与隐私优先原则：
//   - 默认选“否”（直接回车不上传），绝不自动上传；
//   - 非交互终端、用户主动取消/中断、关闭统计（DOCKHOP_NO_STATS=1 / DO_NOT_TRACK=1）或非正式版时不询问；
//   - 上传前对日志做深度脱敏，自动隐藏密码、密钥、Token、IP、迁移链接、主机名、邮箱和家目录用户名；
//   - 上传失败只给一行提示，不影响本地日志与退出码。
func offerLogUpload(t *task, runErr error, mode, point, linkHost, linkToken string) {
	if !shouldOfferUpload(t, runErr, point) {
		return
	}
	logPath := t.log.Path()
	if logPath == "" {
		return
	}
	raw, err := os.ReadFile(logPath)
	if err != nil || len(raw) == 0 {
		return
	}
	hostname, _ := os.Hostname()
	homeDir := ""
	if !t.ownHome {
		homeDir = t.home
	}
	sanitized := logging.SanitizeForUpload(string(raw), t.redactor, logging.UploadPrivacy{
		Hostname:  hostname,
		LinkHost:  linkHost,
		LinkToken: linkToken,
		HomeDir:   homeDir,
	})
	t.screen.Println("")
	t.screen.Println("是否同意将脱敏后的错误日志上传给开发者，帮助改进 DockHop？")
	t.screen.Println("说明：上传前会自动剥离容器输出、健康检查输出与 Compose 原始输出（不会上传容器内业务数据），并隐藏密码、密钥、Token、IP、迁移链接、主机名和邮箱等隐私信息；")
	t.screen.Println("      仅保留系统/Docker 版本、迁移步骤、容器/项目名与报错摘要以便排障（约 " + ui.HumanBytes(int64(len(sanitized))) + "；完整日志仅留在本地：" + logPath + "）。")
	ok, err := t.prompt.Confirm("同意上传脱敏日志吗？", false)
	if err != nil || !ok {
		return
	}
	body, err := json.Marshal(reportPayload{
		Mode:     mode,
		Point:    point,
		Platform: t.env.Platform,
		Log:      sanitized,
	})
	if err != nil {
		return
	}
	status, id := statsRequest(t.env, http.MethodPost, t.env.Report, "application/json", body, 15*time.Second)
	switch status {
	case http.StatusOK, http.StatusCreated, http.StatusNoContent:
		if id != "" {
			t.screen.Println(t.screen.Green("✓") + " 已上传脱敏日志（编号：" + id + "），感谢帮助改进 DockHop！")
		} else {
			t.screen.Println(t.screen.Green("✓") + " 已上传脱敏日志，感谢帮助改进 DockHop！")
		}
	default:
		t.screen.Println(t.screen.Orange("!") + " 上传失败（不影响本地日志）；若手动提交公开 Issue，请注意本地日志保留了容器输出，发帖前请先检查")
	}
}

func shouldOfferUpload(t *task, runErr error, point string) bool {
	if t == nil || runErr == nil || point == "" {
		return false
	}
	if errors.Is(runErr, ui.ErrCancelled) || ui.Canceled(runErr) || t.env.Context.Err() != nil {
		return false
	}
	if t.env.Report == "" || !t.env.countOn() || !t.prompt.Interactive() {
		return false
	}
	return true
}
