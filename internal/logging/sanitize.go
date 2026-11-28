package logging

import (
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// MaxUploadBytes 是上传脱敏日志的最大字节数。超过时保留开头（版本和环境信息）和结尾（失败过程），
// 省略中间部分。
const (
	MaxUploadBytes  = 64 * 1024
	uploadHeadBytes = 12 * 1024
	omitNotice      = "\n...（日志过长，中间已省略）...\n"
	localOmitNotice = "[已省略本地日志片段（容器或健康检查输出，仅保留在本地日志）]"
)

// UploadPrivacy 是上传脱敏日志前额外隐藏的本机和连接信息。
type UploadPrivacy struct {
	Hostname  string // 本机主机名（os.Hostname）
	LinkHost  string // 迁移链接里的公网 IP 或域名（--host 或 link.Host）
	LinkToken string // 迁移链接里的下载口令（link.Token）
	HomeDir   string // 用户通过 DOCKHOP_HOME 指定的目录（默认 ~/.dockhop 不用额外替换）
}

var uploadPatterns = []struct {
	re   *regexp.Regexp
	repl string
}{
	// PEM 私钥块（跨行）
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`), "<private-key>"},
	// 迁移链接（带端口的路径或带 # 密钥的链接），先于口令、IP 替换，整条链接一起遮掉
	{regexp.MustCompile(`https?://[^\s'"）)》]+:\d+/[A-Za-z0-9]{8,64}/(?:plan|bundle|alive|status|images/[^\s'"）)》]*|#[^\s'"）)》]*)?`), "<migration-link>"},
	{regexp.MustCompile(`https?://[^\s'"）)》]+/[A-Za-z0-9]{8,64}/#[^\s'"）)》]*`), "<migration-link>"},
	// 命令行里的 --host 地址
	{regexp.MustCompile(`(--host(?:\s+|=))[^\s'"]+`), "${1}<server>"},
	// HTTP 认证头、Bearer Token、JWT、常见 API 密钥前缀
	{regexp.MustCompile(`(?i)(authorization\s*[:=]\s*(?:bearer|basic|token)\s+)\S+`), "${1}" + mask},
	{regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{16,}`), "${1}" + mask},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`), "<jwt>"},
	{regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr|github_pat|glpat|sk|xoxb|xoxp)_[A-Za-z0-9_-]{16,}\b`), mask},
	{regexp.MustCompile(`\b(?:sk|glpat)-[A-Za-z0-9_-]{16,}\b`), mask},
	{regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`), mask},
	// 网址用户名位置直接放令牌的写法（例如 https://ghp_xxx@github.com）
	{regexp.MustCompile(`([a-z][a-z0-9+.-]*://)[^/\s:@]{8,}@`), "${1}" + mask + "@"},
	// 邮箱（不误伤 image@sha256:...：摘要没有域名后缀）
	{regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`), "<email>"},
	// 家目录路径里的用户名（/root 不算个人隐私，保留）
	{regexp.MustCompile(`(/home/|/Users/)([^/\s'"）):,]+)`), "${1}<user>"},
}

var (
	ipv6CandRe = regexp.MustCompile(`[0-9A-Fa-f:.]{2,}(?:%[A-Za-z0-9_.-]+)?`)
	ipv4CandRe = regexp.MustCompile(`(?:\d{1,3}\.){3}\d{1,3}`)
)

// genericWords 是不做精确主机名替换的常见词，免得把日志里的系统名或本机环回地址误伤。
var genericWords = map[string]bool{
	"localhost": true, "docker": true, "linux": true, "ubuntu": true, "debian": true,
	"alpine": true, "centos": true, "fedora": true, "rocky": true, "alma": true,
	"root": true, "127.0.0.1": true, "0.0.0.0": true, "::1": true,
}

// SanitizeForUpload 在把错误日志上传给开发者之前，彻底剥离仅限本地的容器/健康检查自由文本、
// 隐藏服务器隐私信息并控制大小。在 Redactor 隐藏密码、密钥的基础上，额外隐藏迁移链接、
// 公私网 IP、本机主机名、邮箱、家目录用户名、私钥块和常见令牌；保留版本号、时间戳、
// 127.0.0.1 / 0.0.0.0 / :: / ::1 和报错过程。
func SanitizeForUpload(raw string, r *Redactor, p UploadPrivacy) string {
	s := stripLocalBlocks(raw)
	s = r.Redact(s)
	for _, pat := range uploadPatterns {
		s = pat.re.ReplaceAllString(s, pat.repl)
	}
	s = replacePrivacyLiterals(s, p)
	s = maskIPv6(s)
	s = maskIPv4(s)
	return clipUpload(s, MaxUploadBytes)
}

// stripLocalBlocks 移除所有由 LocalBlock/LocalPrintf 写入的本地专用片段。
// 若遇到未闭合的开始标记（例如写日志中途被强杀），从该标记起直到文件末尾一并移除，绝不放行。
func stripLocalBlocks(s string) string {
	if !strings.Contains(s, localBegin) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for {
		start := strings.Index(s, localBegin)
		if start < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:start])
		b.WriteString(localOmitNotice)
		rest := s[start+len(localBegin):]
		end := strings.Index(rest, localEnd)
		if end < 0 {
			return b.String()
		}
		s = rest[end+len(localEnd):]
	}
}

type literalMask struct {
	value string
	repl  string
}

func replacePrivacyLiterals(s string, p UploadPrivacy) string {
	raw := []literalMask{
		{strings.TrimSpace(p.LinkToken), "<token>"},
		{strings.TrimSpace(p.LinkHost), "<server>"},
		{strings.TrimSpace(p.Hostname), "<host>"},
		{strings.TrimSpace(p.HomeDir), "<dockhop-home>"},
	}
	var items []literalMask
	for _, it := range raw {
		if len(it.value) < 4 || genericWords[strings.ToLower(it.value)] {
			continue
		}
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool { return len(items[i].value) > len(items[j].value) })
	for _, it := range items {
		s = strings.ReplaceAll(s, it.value, it.repl)
	}
	return s
}

func maskIPv6(s string) string {
	return ipv6CandRe.ReplaceAllStringFunc(s, func(tok string) string {
		if strings.Count(tok, ":") < 2 {
			return tok
		}
		// 去掉正文末尾附带的单个标点（例如“地址 2001:db8::1: 连接失败”），但保留 :: 结尾。
		core, suffix := trimIPv6Suffix(tok)
		addr, err := netip.ParseAddr(core)
		if err != nil || !addr.Is6() || addr.IsLoopback() || addr.IsUnspecified() {
			return tok
		}
		return "<ipv6>" + suffix
	})
}

func trimIPv6Suffix(tok string) (core, suffix string) {
	core = tok
	for len(core) > 2 {
		last := core[len(core)-1]
		if last == '.' || (last == ':' && core[len(core)-2] != ':') {
			suffix = core[len(core)-1:] + suffix
			core = core[:len(core)-1]
			continue
		}
		break
	}
	return core, suffix
}

func maskIPv4(s string) string {
	locs := ipv4CandRe.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		cand := s[start:end]
		if !validIPv4Boundary(s, start, end) {
			continue
		}
		addr, err := netip.ParseAddr(cand)
		if err != nil || !addr.Is4() || addr.IsLoopback() || addr.IsUnspecified() {
			continue
		}
		b.WriteString(s[last:start])
		b.WriteString("<ip>")
		last = end
	}
	b.WriteString(s[last:])
	return b.String()
}

func validIPv4Boundary(s string, start, end int) bool {
	if start > 0 {
		prev := s[start-1]
		if prev == '.' || prev == 'v' || prev == 'V' || (prev >= '0' && prev <= '9') {
			return false
		}
	}
	if end < len(s) {
		next := s[end]
		if next == '.' || (next >= '0' && next <= '9') {
			return false
		}
	}
	return true
}

// clipUpload 在日志超过 limit 字节时保留开头（环境和版本信息）和结尾（失败详情），
// 按 UTF-8 字符边界和换行切分，不截断多字节中文。
func clipUpload(s string, limit int) string {
	if len(s) <= limit || limit <= len(omitNotice)+64 {
		return s
	}
	headBudget := min(uploadHeadBytes, (limit-len(omitNotice))/3)
	head := trimUTF8End(s[:headBudget])
	if nl := strings.LastIndexByte(head, '\n'); nl > headBudget/2 {
		head = head[:nl]
	}
	tailBudget := limit - len(head) - len(omitNotice)
	tail := trimUTF8Start(s[len(s)-tailBudget:])
	if nl := strings.IndexByte(tail, '\n'); nl >= 0 && nl < tailBudget/2 {
		tail = tail[nl+1:]
	}
	return head + omitNotice + tail
}

func trimUTF8End(s string) string {
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func trimUTF8Start(s string) string {
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[1:]
	}
	return s
}
