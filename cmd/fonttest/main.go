// 独立校验：从 msyh.ttc 抽出的 TTF 是否是合法字体
package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"sort"

	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

type tbl struct {
	tag    string
	srcOff uint32
	length uint32
}

func extractTTF(ttcData []byte, index int) ([]byte, error) {
	if len(ttcData) < 16 {
		return nil, errors.New("过小")
	}
	if string(ttcData[0:4]) != "ttcf" {
		return nil, errors.New("非 TTC")
	}
	numFonts := int(binary.BigEndian.Uint32(ttcData[8:12]))
	if index >= numFonts {
		return nil, errors.New("索引越界")
	}
	off := int(binary.BigEndian.Uint32(ttcData[12+4*index : 16+4*index]))
	return buildSFNT(ttcData, off)
}

func buildSFNT(src []byte, off int) ([]byte, error) {
	numTables := int(binary.BigEndian.Uint16(src[off+4 : off+6]))
	if numTables == 0 || off+12+16*numTables > len(src) {
		return nil, errors.New("目录越界")
	}
	ts := make([]tbl, 0, numTables)
	for i := 0; i < numTables; i++ {
		p := off + 12 + i*16
		t := tbl{
			tag:    string(src[p : p+4]),
			srcOff: binary.BigEndian.Uint32(src[p+8 : p+12]),
			length: binary.BigEndian.Uint32(src[p+12 : p+16]),
		}
		if int(t.srcOff)+int(t.length) > len(src) {
			return nil, errors.New("表越界")
		}
		ts = append(ts, t)
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i].tag < ts[j].tag })

	hl := 12 + 16*numTables
	out := make([]byte, 0, hl+len(src))
	out = append(out, src[off:off+12]...)

	// 第一段：完整写出表目录。
	// 表必须落在 4 字节边界（sfnt 规范强制，x/image/font/sfnt 会直接拒绝非对齐偏移），
	// 所以长度不是 4 倍数的表要补零，否则后续所有表的偏移会整体错位。
	cur := uint32(hl)
	for _, t := range ts {
		rec := make([]byte, 16)
		copy(rec[0:4], t.tag)
		binary.BigEndian.PutUint32(rec[4:8], 0) // checksum 置 0，多数渲染器不校验
		binary.BigEndian.PutUint32(rec[8:12], cur)
		binary.BigEndian.PutUint32(rec[12:16], t.length)
		out = append(out, rec...)

		cur += t.length
		if pad := cur & 3; pad != 0 {
			cur += uint32(4 - pad)
		}
	}

	// 第二段：按目录顺序依次搬运表数据，补零到 4 字节边界
	for _, t := range ts {
		out = append(out, src[t.srcOff:t.srcOff+t.length]...)
		if pad := t.length & 3; pad != 0 {
			out = append(out, make([]byte, 4-pad)...)
		}
	}
	return out, nil
}

func main() {
	raw, err := os.ReadFile(`C:\Windows\Fonts\msyh.ttc`)
	if err != nil {
		fmt.Println("读取失败:", err)
		os.Exit(1)
	}
	fmt.Printf("源文件: %d 字节, tag=%s, 内含字体数=%d\n",
		len(raw), string(raw[0:4]), binary.BigEndian.Uint32(raw[8:12]))

	ttf, err := extractTTF(raw, 0)
	if err != nil {
		fmt.Println("提取失败:", err)
		os.Exit(1)
	}
	fmt.Printf("提取结果: %d 字节, sfntVersion=%#08x\n",
		len(ttf), binary.BigEndian.Uint32(ttf[0:4]))

	// debug：回读生成结果的表目录，确认 tag 顺序与偏移
	nT := int(binary.BigEndian.Uint16(ttf[4:6]))
	fmt.Printf("生成文件 numTables=%d，表目录：\n", nT)
	for i := 0; i < nT; i++ {
		p := 12 + 16*i
		t := string(ttf[p : p+4])
		o := binary.BigEndian.Uint32(ttf[p+8 : p+12])
		l := binary.BigEndian.Uint32(ttf[p+12 : p+16])
		fmt.Printf("  [%2d] %q off=%d len=%d (o%%4=%d)\n", i, t, o, l, o%4)
	}

	f, err := sfnt.Parse(ttf)
	if err != nil {
		fmt.Println("sfnt 解析失败:", err)
		os.Exit(1)
	}
	name, _ := f.Name(nil, sfnt.NameIDFull)
	family, _ := f.Name(nil, sfnt.NameIDFamily)
	fmt.Printf("sfnt 解析成功: 字体名=%q 家族=%q 字形数=%d\n", name, family, f.NumGlyphs())

	// 抽查几个汉字能否取到轮廓（证明 glyf 表搬对了）
	for _, r := range []rune{'证', '件', '合', '并', '导', '出'} {
		idx, err := f.GlyphIndex(&sfnt.Buffer{}, r)
		if err != nil || idx == 0 {
			fmt.Printf("  字形 %c 缺失 (idx=%d)\n", r, idx)
			continue
		}
		// 20px 大小（Int26_6 单位是 1/64 像素）
		seg, err := f.LoadGlyph(&sfnt.Buffer{}, idx, fixed.I(20), nil)
		if err != nil {
			fmt.Printf("  字形 %c 轮廓加载失败: %v\n", r, err)
			continue
		}
		_ = seg
		fmt.Printf("  字形 %c OK (idx=%d)\n", r, idx)
	}

	if err := os.WriteFile(`C:\Users\CCC\Desktop\IDCRAD_TOOL\_re_work\msyh_extracted.ttf`, ttf, 0o644); err == nil {
		fmt.Println("已导出副本: _re_work/msyh_extracted.ttf")
	}
}
