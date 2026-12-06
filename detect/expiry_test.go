package detect

import (
	"testing"
	"time"
)

func mkBlocks(texts ...string) []TextBlock {
	out := make([]TextBlock, 0, len(texts))
	for i, t := range texts {
		y := int32(i * 100)
		out = append(out, TextBlock{Text: t, Box: [8]int32{0, y, 200, y, 200, y + 60, 0, y + 60}})
	}
	return out
}

func TestExtractExpiry(t *testing.T) {
	now := time.Date(2026, 10, 19, 0, 0, 0, 0, time.Local)

	cases := []struct {
		name    string
		blocks  []string
		known   bool
		long    bool
		start   string
		end     string
		expired bool
	}{
		{
			name:   "标准连写",
			blocks: []string{"签发机关 XX市公安局", "有效期限 2015.05.20-2035.05.20"},
			known:  true, start: "2015-05-20", end: "2035-05-20",
		},
		{
			name:   "标签与值分块",
			blocks: []string{"签发机关", "XX市公安局", "有效期限", "2015.05.20-2035.05.20"},
			known:  true, start: "2015-05-20", end: "2035-05-20",
		},
		{
			name:   "三段切开",
			blocks: []string{"有效期限", "2015.05.20", "-", "2035.05.20"},
			known:  true, start: "2015-05-20", end: "2035-05-20",
		},
		{
			name:   "长期",
			blocks: []string{"有效期限 2015.05.20-长期"},
			known:  true, long: true, start: "2015-05-20",
		},
		{
			name:   "破折号被认成汉字一",
			blocks: []string{"有效期限2015.05.20一2035.05.20"},
			known:  true, start: "2015-05-20", end: "2035-05-20",
		},
		{
			name:   "年月日写法",
			blocks: []string{"有效期限2015年5月20日-2035年5月20日"},
			known:  true, start: "2015-05-20", end: "2035-05-20",
		},
		{
			name:   "已过期",
			blocks: []string{"有效期限 2005.05.20-2015.05.20"},
			known:  true, start: "2005-05-20", end: "2015-05-20", expired: true,
		},
		{
			name:   "人像面（只有出生日期）",
			blocks: []string{"姓名 张三", "出生 1990.01.01", "公民身份号码 110101199001011234"},
			known:  false,
		},
		{
			name:   "只有一个孤零零的日期不猜",
			blocks: []string{"有效期限 2035.05.20"},
			known:  false,
		},
		{
			name:   "非法日期被挡掉",
			blocks: []string{"有效期限 2015.13.40-2035.55.66"},
			known:  false,
		},
	}

	for _, c := range cases {
		got := ExtractExpiry(mkBlocks(c.blocks...))
		if got.Known != c.known {
			t.Errorf("%s: Known=%v，期望 %v（Raw=%q）", c.name, got.Known, c.known, got.Raw)
			continue
		}
		if !c.known {
			continue
		}
		if got.LongTerm != c.long {
			t.Errorf("%s: LongTerm=%v，期望 %v", c.name, got.LongTerm, c.long)
		}
		if c.start != "" && got.Start.Format("2006-01-02") != c.start {
			t.Errorf("%s: Start=%v，期望 %s", c.name, got.Start, c.start)
		}
		if c.end != "" && got.End.Format("2006-01-02") != c.end {
			t.Errorf("%s: End=%v，期望 %s", c.name, got.End, c.end)
		}
		if got.Expired(now) != c.expired {
			t.Errorf("%s: Expired=%v，期望 %v", c.name, got.Expired(now), c.expired)
		}
	}
}

func TestExpiryBoundary(t *testing.T) {
	e := Expiry{Known: true,
		Start: time.Date(2005, 5, 20, 0, 0, 0, 0, time.Local),
		End:   time.Date(2026, 10, 19, 0, 0, 0, 0, time.Local)}
	// 到期日当天仍然有效
	if e.Expired(time.Date(2026, 10, 19, 23, 59, 0, 0, time.Local)) {
		t.Error("到期日当天被判成过期")
	}
	if !e.Expired(time.Date(2026, 10, 20, 0, 0, 1, 0, time.Local)) {
		t.Error("到期次日没判成过期")
	}
	if e.DaysLeft(time.Date(2026, 10, 9, 0, 0, 0, 0, time.Local)) != 10 {
		t.Errorf("DaysLeft=%d，期望 10", e.DaysLeft(time.Date(2026, 10, 9, 0, 0, 0, 0, time.Local)))
	}

	lt := Expiry{Known: true, LongTerm: true}
	if lt.Expired(time.Date(2099, 1, 1, 0, 0, 0, 0, time.Local)) {
		t.Error("长期被判定过期")
	}
	if (Expiry{}).Expired(time.Now()) {
		t.Error("未知状态被判定过期")
	}
}
