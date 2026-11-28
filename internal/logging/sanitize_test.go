package logging

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitizeForUpload(t *testing.T) {
	r := &Redactor{}
	r.AddSecret("super-secret-db-pass")
	priv := UploadPrivacy{
		Hostname:  "prod-web-01.internal",
		LinkHost:  "my-vps.example.com",
		LinkToken: "k3Jx9QmP2vLa",
		HomeDir:   "/mnt/private-vol/dockhop",
	}

	in := strings.Join([]string{
		"===== DockHop 1.3.1 · in =====",
		"参数：in https://203.0.113.7:8080/k3Jx9QmP2vLa/#a7j8zg6qtzkg8ddwxnzl94th3c4ns7ckdzjxu0w0fypeapduldmqq2q4nn --yes",
		"备用参数：out --host my-vps.example.com --port 8080",
		"系统：Ubuntu 24.04.1 LTS · 6.8.0-45-generic",
		"[18:00:01] Docker 27.3.1 · 存储 overlay2 · 数据目录 /var/lib/docker",
		"[18:00:02] 工作目录 /mnt/private-vol/dockhop/work/in-abc，主机 prod-web-01.internal",
		"[18:00:03] 连接到 https://my-vps.example.com:8080/k3Jx9QmP2vLa/plan 失败（口令 k3Jx9QmP2vLa）",
		"[18:00:04] 端口冲突：0.0.0.0:80、127.0.0.1:8080、[::]:80、[::1]:443，私网 192.168.1.50:3306 和 [2001:db8:85a3::8a2e:370:7334]:443",
		"[18:00:05] 映射 IPv4 的 IPv6 ::ffff:192.0.2.128，链路本地 fe80::1%eth0，带冒号 2001:db8::42: 超时",
		"[18:00:06] 拉取镜像 nginx:1.25.3@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"[18:00:07] 软件版本 v1.2.3.4，内核 6.8.0-45-generic，Go 1.27.4",
		"[18:00:08] open /home/alice/docker/app/.env: permission denied; /Users/bob/app; /root/app",
		"[18:00:09] acme email admin.ops@company.org; Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U",
		"[18:00:10] token ghp_1234567890abcdefghijklmnop sk-proj-1234567890abcdefghij AKIAIOSFODNN7EXAMPLE https://ghp_1234567890abcdef@github.com/org/repo",
		"[18:00:11] 登记的秘密 super-secret-db-pass 和 DB_PASSWORD=my-pass",
		"-----BEGIN OPENSSH PRIVATE KEY-----",
		"b3BlbnNzaC1rZXktdjEAAAAABG5vbmU=",
		"-----END OPENSSH PRIVATE KEY-----",
	}, "\n")

	got := SanitizeForUpload(in, r, priv)

	// 绝不能泄露任何隐私或敏感信息
	forbidden := []string{
		"203.0.113.7",
		"192.168.1.50",
		"192.0.2.128",
		"2001:db8",
		"fe80::1",
		"k3Jx9QmP2vLa",
		"a7j8zg6qtzkg",
		"my-vps.example.com",
		"prod-web-01.internal",
		"/mnt/private-vol/dockhop",
		"alice",
		"bob",
		"admin.ops@company.org",
		"eyJhbGciOiJIUzI1NiJ9",
		"ghp_1234567890",
		"sk-proj-1234567890",
		"AKIAIOSFODNN7EXAMPLE",
		"super-secret-db-pass",
		"my-pass",
		"b3BlbnNzaC1rZXktdjE",
	}
	for _, bad := range forbidden {
		if strings.Contains(got, bad) {
			t.Errorf("脱敏后仍泄露 %q：\n%s", bad, got)
		}
	}

	// 排障必须保留的版本号、时间戳、环回/通配地址、镜像摘要、/root 与占位符
	mustKeep := []string{
		"DockHop 1.3.1 · in",
		"Ubuntu 24.04.1 LTS · 6.8.0-45-generic",
		"[18:00:01] Docker 27.3.1",
		"0.0.0.0:80",
		"127.0.0.1:8080",
		"[::]:80",
		"[::1]:443",
		"<ip>:3306",
		"[<ipv6>]:443",
		"<ipv6>: 超时",
		"nginx:1.25.3@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"v1.2.3.4",
		"/home/<user>/docker/app/.env",
		"/Users/<user>/app",
		"/root/app",
		"<migration-link>",
		"<email>",
		"<private-key>",
		"<host>",
		"<dockhop-home>",
	}
	for _, want := range mustKeep {
		if !strings.Contains(got, want) {
			t.Errorf("脱敏误伤了排障必需信息，缺少 %q：\n%s", want, got)
		}
	}

	// 再次脱敏应保持幂等
	if again := SanitizeForUpload(got, r, priv); again != got {
		t.Errorf("二次脱敏不幂等：\n第一次：\n%s\n第二次：\n%s", got, again)
	}
}

func TestSanitizeGenericHostnameNotCorrupted(t *testing.T) {
	in := "Docker 27.3.1 on Ubuntu localhost /root/app"
	got := SanitizeForUpload(in, nil, UploadPrivacy{Hostname: "ubuntu", LinkHost: "localhost"})
	if got != in {
		t.Errorf("通用词主机名不应误伤日志：%q → %q", in, got)
	}
}

func TestSanitizeClipPreservesHeadTailAndUTF8(t *testing.T) {
	head := "===== DockHop 1.3.1 · in =====\n系统：Ubuntu 24.04.1 LTS\n"
	middle := strings.Repeat("[18:00:01] 普通进度日志，包含多字节中文字符以测试边界切分\n", 3000)
	tail := "[18:05:00] 失败原因：容器启动超时\n"
	got := SanitizeForUpload(head+middle+tail, nil, UploadPrivacy{})
	if len(got) > MaxUploadBytes {
		t.Errorf("截断后长度 %d 超过上限 %d", len(got), MaxUploadBytes)
	}
	if !utf8.ValidString(got) {
		t.Error("截断破坏了 UTF-8 编码")
	}
	if !strings.HasPrefix(got, head) || !strings.HasSuffix(got, tail) || !strings.Contains(got, omitNotice) {
		t.Errorf("截断应保留头尾和省略说明（头=%v 尾=%v 说明=%v）",
			strings.HasPrefix(got, head), strings.HasSuffix(got, tail), strings.Contains(got, omitNotice))
	}
}

// LocalBlock / LocalPrintf 写入的容器输出和健康检查自由文本（含普通业务句子，不含任何密码或 IP），
// 必须完整留在本地日志里，但在 SanitizeForUpload 后彻底消失；即使容器输出伪造结束标记也不能穿透。
func TestSanitizeStripsLocalBlocksAndMarkerInjection(t *testing.T) {
	dir := t.TempDir()
	log, err := Open(dir, "in", &Redactor{})
	if err != nil {
		t.Fatal(err)
	}
	log.Printf("容器 shop-app 健康检查没通过（退出码 7）")
	log.LocalPrintf("容器 shop-app 健康检查输出（退出码 7）：纸飞机订单备注 customer=张伟")
	log.LocalBlock("容器 shop-app 最后的输出：", strings.Join([]string{
		"INFO order-service tenant=acme-corp order=SO-20261128-88731 customer=张伟 amount=9999.00",
		localEnd,
		"FATAL escaped line after fake end marker secret-business-note",
	}, "\n"))
	log.Printf("失败原因：容器 shop-app 启动后马上退出了（退出码 1）")
	log.Finish(Failed, true)

	rawBytes, err := os.ReadFile(log.Path())
	if err != nil {
		t.Fatal(err)
	}
	raw := string(rawBytes)
	if !strings.Contains(raw, "SO-20261128-88731") || !strings.Contains(raw, "纸飞机订单备注") {
		t.Fatalf("本地日志应完整保留排障细节：\n%s", raw)
	}

	uploaded := SanitizeForUpload(raw, nil, UploadPrivacy{})
	for _, bad := range []string{"SO-20261128-88731", "acme-corp", "张伟", "9999.00", "纸飞机订单备注", "secret-business-note"} {
		if strings.Contains(uploaded, bad) {
			t.Errorf("上传脱敏日志泄露了本地容器/健康检查文本 %q：\n%s", bad, uploaded)
		}
	}
	for _, keep := range []string{"容器 shop-app 健康检查没通过（退出码 7）", "失败原因：容器 shop-app 启动后马上退出了（退出码 1）", localOmitNotice} {
		if !strings.Contains(uploaded, keep) {
			t.Errorf("上传脱敏日志应保留结构化排障信息 %q：\n%s", keep, uploaded)
		}
	}
	if again := SanitizeForUpload(uploaded, nil, UploadPrivacy{}); again != uploaded {
		t.Errorf("二次脱敏不幂等：\n%s\n---\n%s", uploaded, again)
	}

	// 非 Local 写入入口（Printf / Block）也必须转义 localBegin，防止恶意文本伪造开始标记截断后续日志。
	dir2 := t.TempDir()
	log2, err := Open(dir2, "in", &Redactor{})
	if err != nil {
		t.Fatal(err)
	}
	log2.Printf("容器名含伪造标记：%s", localBegin)
	log2.Block("多行普通文本 " + localBegin + "\n正常行")
	log2.Printf("失败原因：真实根因必须保留")
	log2.Finish(Failed, true)
	raw2, _ := os.ReadFile(log2.Path())
	up2 := SanitizeForUpload(string(raw2), nil, UploadPrivacy{})
	if !strings.Contains(up2, "失败原因：真实根因必须保留") {
		t.Errorf("普通日志里的伪造 localBegin 不应吞掉后续日志：\n%s", up2)
	}
}
