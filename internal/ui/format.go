package ui

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// HumanBytes 把字节数写成 1.5KB、23MB 这样的形式；整数部分达到两位后不再保留小数。
func HumanBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	v := float64(n)
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i == 0 || v >= 10 {
		return fmt.Sprintf("%d%s", int64(v), units[i])
	}
	s := strconv.FormatFloat(v, 'f', 1, 64)
	s = strings.TrimSuffix(s, ".0")
	return s + units[i]
}

// Elapsed 把时长写成“3 秒”“1 分 3 秒”“1 小时 2 分 3 秒”。
func Elapsed(d time.Duration) string {
	sec := int64(d / time.Second)
	if sec < 0 {
		sec = 0
	}
	switch {
	case sec >= 3600:
		return fmt.Sprintf("%d 小时 %d 分 %d 秒", sec/3600, sec%3600/60, sec%60)
	case sec >= 60:
		return fmt.Sprintf("%d 分 %d 秒", sec/60, sec%60)
	default:
		return fmt.Sprintf("%d 秒", sec)
	}
}

// CJKSpaced 用于把英文或数字嵌进中文句子：与英文、数字相邻时加一个空格，
// 与中文或全角符号相邻时不加。
func CJKSpaced(text string) string {
	if text == "" {
		return text
	}
	r := []rune(text)
	left, right := "", ""
	if isASCIIAlnum(r[0]) {
		left = " "
	}
	if isASCIIAlnum(r[len(r)-1]) {
		right = " "
	}
	return left + text + right
}

func isASCIIAlnum(c rune) bool {
	return c < 128 && (c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z')
}

// runeWidth 估算一个字在终端里占几列：中文等全角字符占两列。
func runeWidth(r rune) int {
	if r >= 0x2E80 {
		return 2
	}
	return 1
}

// displayWidth 估算文字在终端里占的列数。
func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		w += runeWidth(r)
	}
	return w
}

// Truncate 把文字截到不超过 width 列，截掉的部分用“…”表示。
func Truncate(s string, width int) string {
	if width <= 0 || displayWidth(s) <= width {
		return s
	}
	var b strings.Builder
	w := 0
	for _, r := range s {
		if w+runeWidth(r) > width-1 {
			break
		}
		b.WriteRune(r)
		w += runeWidth(r)
	}
	return b.String() + "…"
}

// Names 把名字用“、”连起来；超过 5 个时只写前 5 个，后面写“等 N 项”。
func Names(names []string) string {
	if len(names) > 5 {
		return strings.Join(names[:5], "、") + fmt.Sprintf(" 等 %d 项", len(names))
	}
	return strings.Join(names, "、")
}

// ShortPath 在进度里显示路径：太长时只留最后两级，例如 …/halo/data。完整路径写在日志里。
func ShortPath(p string) string {
	if displayWidth(p) <= 30 {
		return p
	}
	parts := strings.Split(strings.TrimRight(p, "/"), "/")
	if len(parts) <= 3 {
		return p
	}
	return "…/" + strings.Join(parts[len(parts)-2:], "/")
}

// ShortImage 在进度里显示镜像名：去掉仓库前缀和摘要，例如 ghcr.io/immich-app/immich-server:release → immich-server:release。
func ShortImage(ref string) string {
	if i := strings.Index(ref, "@sha256:"); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		return ref[i+1:]
	}
	return ref
}
