package transfer

import (
	"strconv"
	"strings"
)

// byteSpan 表示已覆盖的一个半开字节区间 [start, end)。
type byteSpan struct {
	start, end int64
}

// byteSet 维护按起点排序、互不重叠的已覆盖字节区间，用于多路分片下载与断线重传下的准确进度统计。
type byteSet struct {
	spans []byteSpan
	total int64
}

// add 并入区间 [start, end)，返回当前总覆盖字节数。
func (b *byteSet) add(start, end int64) int64 {
	if end <= start {
		return b.total
	}
	lo, hi := start, end
	out := make([]byteSpan, 0, len(b.spans)+1)
	inserted := false
	var sum int64
	for _, s := range b.spans {
		switch {
		case s.end < lo:
			out = append(out, s)
			sum += s.end - s.start
		case s.start > hi:
			if !inserted {
				out = append(out, byteSpan{lo, hi})
				sum += hi - lo
				inserted = true
			}
			out = append(out, s)
			sum += s.end - s.start
		default:
			if s.start < lo {
				lo = s.start
			}
			if s.end > hi {
				hi = s.end
			}
		}
	}
	if !inserted {
		out = append(out, byteSpan{lo, hi})
		sum += hi - lo
	}
	b.spans = out
	b.total = sum
	return b.total
}

// parseRangeHeader 解析单个 HTTP Range 请求头：
//   - "bytes=1024-"（单线程断点续传，无结束位）：返回 (1024, true)，表示客户端此前已拥有 [0, 1024)；
//   - "bytes=1024-2047"（多线程分片区间，有明确结束位）：返回 (1024, false)，仅计实际发出的区间；
//   - 无 Range 或无法识别：返回 (0, true)。
func parseRangeHeader(h string) (start int64, openEnded bool) {
	spec, ok := strings.CutPrefix(strings.TrimSpace(h), "bytes=")
	if !ok || strings.Contains(spec, ",") {
		return 0, true
	}
	a, b, ok := strings.Cut(spec, "-")
	if !ok || a == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(strings.TrimSpace(a), 10, 64)
	if err != nil || n < 0 {
		return 0, true
	}
	return n, strings.TrimSpace(b) == ""
}
