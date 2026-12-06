package detect

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Expiry 是身份证「有效期限」的解析结果。
//
// 三个状态必须区分清楚，否则界面会把「没认出来」当成「合格」：
//   - Known=false            这一面根本没有有效期（人像面），或者 OCR 没认出来
//   - LongTerm=true          有效期至「长期」，永远不过期
//   - 其余                   有明确的截止日，用 Expired 判断
//
// 有效期只印在国徽面（反面），人像面没有 —— 所以调用方通常在
// side != SideFront 时才解析。
type Expiry struct {
	Raw      string    // 原始文本片段，如 "2015.05.20-2035.05.20"，便于日志核对
	Start    time.Time // 起始日（OCR 只认出截止日时为零值）
	End      time.Time // 截止日（LongTerm 时为零值）
	LongTerm bool      // 有效期至长期
	Known    bool      // 是否解析成功
}

// dateRe 匹配 2015.05.20 / 2015-05-20 / 2015年5月20日 三种写法。
//
// 分隔符故意给得很宽：RapidOCR 对小字号钢印体常把「.」认成「·」「。」「，」，
// 或者干脆吞掉。年份必须是 4 位，所以证件号码那一串数字不会误命中。
var dateRe = regexp.MustCompile(
	`(\d{4})\s*[.\-/·。，,、年]\s*(\d{1,2})\s*[.\-/·。，,、月]\s*(\d{1,2})\s*日?`)

// ExtractExpiry 从国徽面的 OCR 结果里取「有效期限」。
//
// 版式是「有效期限 2015.05.20-2035.05.20」，但 OCR 的切块方式很不固定：
// 有的把整段连成一块，有的把标签、起始日、截止日切成三块。所以先在
// 「有效期限」标签之后找，找不到再用全篇兜底（要求两个日期紧挨着，
// 避免把「签发日期」和「出生」凑成一对）。
func ExtractExpiry(blocks []TextBlock) Expiry {
	all := joinBlocks(blocks)
	seg := ""
	if i := strings.Index(all, "有效期限"); i >= 0 {
		seg = all[i+len("有效期限"):]
		// 标签后面紧跟的其它字段要切掉，否则会把它们的日期混进来
		for _, cut := range []string{"签发机关", "签发日期", "公民身份号码"} {
			if j := strings.Index(seg, cut); j > 0 {
				seg = seg[:j]
			}
		}
		if r := []rune(seg); len(r) > 48 {
			seg = string(r[:48])
		}
	}
	// 标签后面的片段优先；它解析不出来再全篇兜底
	for _, s := range []string{seg, all} {
		if e, ok := parseExpiryText(s); ok {
			return e
		}
	}
	return Expiry{}
}

// parseExpiryText 在一段文本里找「起始日-截止日」或「起始日-长期」。
func parseExpiryText(s string) (Expiry, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Expiry{}, false
	}
	longTerm := strings.Contains(s, "长期")

	ms := dateRe.FindAllStringSubmatchIndex(s, -1)
	if len(ms) == 0 {
		return Expiry{}, false
	}

	// 先落成 (起止下标, 日期) 列表，下标用来判断两个日期是否紧挨着
	type hit struct {
		from, to int
		t        time.Time
	}
	hs := make([]hit, 0, len(ms))
	for _, m := range ms {
		t, ok := mkDate(s[m[2]:m[3]], s[m[4]:m[5]], s[m[6]:m[7]])
		if !ok {
			continue
		}
		hs = append(hs, hit{from: m[0], to: m[1], t: t})
	}
	if len(hs) == 0 {
		return Expiry{}, false
	}

	// 紧挨着的一对日期（中间最多隔 6 个字符，通常是「-」「~」「至」）= 起止
	for k := 0; k+1 < len(hs); k++ {
		if gap := hs[k+1].from - hs[k].to; gap <= 6 && !hs[k+1].t.Before(hs[k].t) {
			return Expiry{
				Raw:   s[hs[k].from:hs[k+1].to],
				Start: hs[k].t,
				End:   hs[k+1].t,
				Known: true,
			}, true
		}
	}

	// 「2015.05.20-长期」：只有起始日 + 长期
	if longTerm && len(hs) == 1 {
		return Expiry{
			Raw:      s[hs[0].from:hs[0].to] + "-长期",
			Start:    hs[0].t,
			LongTerm: true,
			Known:    true,
		}, true
	}

	// 只剩一个孤零零的日期 → 认不出起止，按「未知」处理，不猜
	return Expiry{}, false
}

// mkDate 组装日期并做合法性检查，顺带挡掉 2015.13.40 这种 OCR 噪声。
func mkDate(ys, ms, ds string) (time.Time, bool) {
	y, e1 := strconv.Atoi(ys)
	m, e2 := strconv.Atoi(ms)
	d, e3 := strconv.Atoi(ds)
	if e1 != nil || e2 != nil || e3 != nil {
		return time.Time{}, false
	}
	if y < 1900 || y > 2100 || m < 1 || m > 12 || d < 1 || d > 31 {
		return time.Time{}, false
	}
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.Local)
	if t.Day() != d || t.Month() != time.Month(m) {
		return time.Time{}, false // 2 月 30 日之类
	}
	return t, true
}

// Text 返回给人看的有效期，例如「2015.05.20 - 2035.05.20」。
func (e Expiry) Text() string {
	if !e.Known {
		return ""
	}
	if e.LongTerm {
		if e.Start.IsZero() {
			return "长期"
		}
		return e.Start.Format("2006.01.02") + " - 长期"
	}
	if e.Start.IsZero() {
		return "至 " + e.End.Format("2006.01.02")
	}
	return e.Start.Format("2006.01.02") + " - " + e.End.Format("2006.01.02")
}

// Expired 判断是否已过期。
// 到期日当天仍然有效（证面写「至 2035.05.20」，2035.05.20 当天可以正常用）。
func (e Expiry) Expired(now time.Time) bool {
	if !e.Known || e.LongTerm || e.End.IsZero() {
		return false
	}
	return dayOf(now).After(e.End)
}

// DaysLeft 返回距到期还有多少天（负数表示已过期多少天）。
// 长期或未知返回一个足够大的数，方便调用方直接比较。
func (e Expiry) DaysLeft(now time.Time) int {
	if !e.Known || e.LongTerm || e.End.IsZero() {
		return 1 << 20
	}
	return int(e.End.Sub(dayOf(now)).Hours() / 24)
}

// dayOf 抹掉时分秒，只按「日」比较，避免当天 09:00 判成过期
func dayOf(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

// joinBlocks 把文本块按顺序连起来（用空格分隔，保留块边界便于正则跨块匹配）。
func joinBlocks(blocks []TextBlock) string {
	var sb strings.Builder
	for _, b := range blocks {
		t := strings.TrimSpace(b.Text)
		if t == "" {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteByte(' ')
		}
		sb.WriteString(t)
	}
	return sb.String()
}
