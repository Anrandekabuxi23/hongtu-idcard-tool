//go:build windows

// 从 Windows 的 .ttc（TrueType Collection，如 msyh.ttc 微软雅黑）里抽出单个 TTF。
// 原因：Fyne 的字体加载器只接受 TTF/OTF，读不了 .ttc；而 Windows 的中文 UI 字体
// （微软雅黑）在系统里只有 .ttc 形式，直接用会退化成默认衬线字体，中文发虚。
//
// TTC 结构：
//   ttcf 头 = tag(4) version(4) numFonts(4) offsetTable[numFonts](4*n)
//   每个 offset 指向一个完整的 sfnt 头（sfntVersion numTables searchRange ... + 表目录），
//   但表数据是**共享**的，所以必须按表目录把各表内容重新拼接到新的 sfnt 头后面。

package main

import (
	"encoding/binary"
	"errors"
	"os"
	"sort"
)

type sfntTable struct {
	tag    string
	srcOff uint32
	length uint32
}

// extractTTF 从 ttcData 中抽取第 index 个字体，返回独立的 TTF 字节流。
func extractTTF(ttcData []byte, index int) ([]byte, error) {
	if len(ttcData) < 16 {
		return nil, errors.New("文件过小，不是 TTC")
	}
	if string(ttcData[0:4]) != "ttcf" {
		return nil, errors.New("不是 TTC 文件（缺少 ttcf 标记）")
	}
	numFonts := int(binary.BigEndian.Uint32(ttcData[8:12]))
	if index < 0 || index >= numFonts {
		return nil, errors.New("字体索引越界")
	}
	off := int(binary.BigEndian.Uint32(ttcData[12+4*index : 16+4*index]))
	return buildSFNT(ttcData, off)
}

func buildSFNT(src []byte, off int) ([]byte, error) {
	if off+12 > len(src) {
		return nil, errors.New("sfnt 头越界")
	}
	numTables := int(binary.BigEndian.Uint16(src[off+4 : off+6]))
	if numTables == 0 || off+12+16*numTables > len(src) {
		return nil, errors.New("表目录越界")
	}

	tbls := make([]sfntTable, 0, numTables)
	for i := 0; i < numTables; i++ {
		p := off + 12 + i*16
		t := sfntTable{
			tag:    string(src[p : p+4]),
			srcOff: binary.BigEndian.Uint32(src[p+8 : p+12]),
			length: binary.BigEndian.Uint32(src[p+12 : p+16]),
		}
		if int(t.srcOff)+int(t.length) > len(src) {
			return nil, errors.New("表数据越界")
		}
		tbls = append(tbls, t)
	}
	// sfnt 规范要求表目录按 tag 升序排列
	sort.Slice(tbls, func(i, j int) bool { return tbls[i].tag < tbls[j].tag })

	headerLen := 12 + 16*numTables
	out := make([]byte, 0, headerLen+len(src))
	// 12 字节 sfnt 头直接沿用（sfntVersion/numTables/searchRange/entrySelector/rangeShift）
	out = append(out, src[off:off+12]...)

	// 第一段：完整写出表目录。
	// 每个表都必须落在 4 字节边界上：sfnt 规范强制，x/image/font/sfnt 会直接以
	// errInvalidTableOffset 拒绝非对齐偏移。所以长度不是 4 倍数的表要补零，
	// 否则后续所有表的偏移会整体错位。
	// 目录与数据必须分两段写，交替写会让目录被表数据冲断。
	cursor := uint32(headerLen)
	for _, t := range tbls {
		rec := make([]byte, 16)
		copy(rec[0:4], t.tag)
		// checksum 置 0：绝大多数渲染器（含 go-text 与 Fyne）不校验，置 0 是通行做法
		binary.BigEndian.PutUint32(rec[4:8], 0)
		binary.BigEndian.PutUint32(rec[8:12], cursor)
		binary.BigEndian.PutUint32(rec[12:16], t.length)
		out = append(out, rec...)

		cursor += t.length
		if pad := cursor & 3; pad != 0 {
			cursor += uint32(4 - pad)
		}
	}

	// 第二段：按目录顺序依次搬运表数据，补零到 4 字节边界
	for _, t := range tbls {
		out = append(out, src[t.srcOff:t.srcOff+t.length]...)
		if pad := t.length & 3; pad != 0 {
			out = append(out, make([]byte, 4-pad)...)
		}
	}
	return out, nil
}

// loadCJKFont 优先取微软雅黑，失败则退回等线，都失败返回 nil（用 Fyne 默认字体）。
// 返回的是可直接交给 fyne.StaticResource 的 TTF 字节。
func loadCJKFont() []byte {
	for _, p := range []string{
		`C:\Windows\Fonts\msyh.ttc`,
		`C:\Windows\Fonts\msyhl.ttc`,
	} {
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) < 16 {
			continue
		}
		ttf, err := extractTTF(raw, 0)
		if err == nil && len(ttf) > 4096 {
			return ttf
		}
	}
	// 等线本身就是独立 TTF，直接读即可
	if raw, err := os.ReadFile(`C:\Windows\Fonts\Deng.ttf`); err == nil && len(raw) > 4096 {
		return raw
	}
	return nil
}

// loadCJKFontBold 取微软雅黑 Bold（msyhbd.ttc）
func loadCJKFontBold() []byte {
	raw, err := os.ReadFile(`C:\Windows\Fonts\msyhbd.ttc`)
	if err != nil || len(raw) < 16 {
		return nil
	}
	ttf, err := extractTTF(raw, 0)
	if err != nil || len(ttf) <= 4096 {
		return nil
	}
	return ttf
}
