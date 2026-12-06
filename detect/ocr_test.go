package detect

import "testing"

// ExtractName 现在按文本行顺序推断（官方 OCR 接口不回传坐标框），
// 这里覆盖实测遇到过的几种排版与返回顺序。
func TestExtractName(t *testing.T) {
	cases := []struct {
		name   string
		blocks []string
		want   string
	}{
		{
			name:   "标签和值连成一块",
			blocks: []string{"姓名张三", "性别男", "民族汉"},
			want:   "张三",
		},
		{
			name:   "标签和值之间有空格和冒号",
			blocks: []string{"姓名 ： 李四", "性别 女"},
			want:   "李四",
		},
		{
			name:   "标签单独成块，值在其后",
			blocks: []string{"姓名", "王五", "性别男"},
			want:   "王五",
		},
		{
			name:   "值排在标签之前（实测检测框顺序）",
			blocks: []string{"性别 男", "张三", "姓名", "民族汉"},
			want:   "张三",
		},
		{
			name:   "相邻的「民族汉」不能被当成人名",
			blocks: []string{"姓名", "民族汉"},
			want:   "",
		},
		{
			name:   "少数民族姓名带间隔号",
			blocks: []string{"姓名 买买提·艾力", "性别男"},
			want:   "买买提·艾力",
		},
		{
			name:   "值后面粘连了下一个字段",
			blocks: []string{"姓名赵六性别男民族汉"},
			want:   "赵六",
		},
		{
			name:   "国徽面没有姓名",
			blocks: []string{"签发机关 某某市公安局", "有效期限 2015.05.20-2035.05.20"},
			want:   "",
		},
		{
			name:   "只有标签没有值",
			blocks: []string{"姓名"},
			want:   "",
		},
	}
	for _, c := range cases {
		got := ExtractName(mkTextBlocks(c.blocks...))
		if got != c.want {
			t.Errorf("%s: 得到 %q，期望 %q", c.name, got, c.want)
		}
	}
}

func TestClassifySide(t *testing.T) {
	cases := []struct {
		name   string
		blocks []string
		want   string
	}{
		{"人像面", []string{"姓名张三", "性别男", "民族汉", "公民身份号码000000199001010000"}, SideFront},
		{"国徽面", []string{"签发机关 某某市公安局", "有效期限 2015.05.20-2035.05.20"}, SideBack},
		{"空白", []string{}, SideUnknown},
	}
	for _, c := range cases {
		if got := ClassifySide(mkTextBlocks(c.blocks...)); got != c.want {
			t.Errorf("%s: 得到 %s，期望 %s", c.name, got, c.want)
		}
	}
}

// mkTextBlocks 构造只有文本、没有坐标的块（与官方 OCR 接口的输出一致）
func mkTextBlocks(texts ...string) []TextBlock {
	out := make([]TextBlock, 0, len(texts))
	for _, t := range texts {
		out = append(out, TextBlock{Text: t, Score: 1})
	}
	return out
}
