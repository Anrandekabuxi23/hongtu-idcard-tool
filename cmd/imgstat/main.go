// 图像统计：尺寸、颜色直方图、指定颜色命中数。用于无头校验界面渲染结果。
package main

import (
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"sort"
	"strings"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println("用法: imgstat <图片> [#rrggbb ...]")
		os.Exit(1)
	}
	f, err := os.Open(os.Args[1])
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	defer f.Close()
	img, format, err := image.Decode(f)
	if err != nil {
		fmt.Println("解码失败:", err)
		os.Exit(1)
	}
	b := img.Bounds()
	fmt.Printf("格式=%s 尺寸=%dx%d\n", format, b.Dx(), b.Dy())

	// 目标颜色（形如 #0078d4）
	targets := map[uint32]string{}
	for _, a := range os.Args[2:] {
		if !strings.HasPrefix(a, "#") || len(a) != 7 {
			continue
		}
		var r, g, bb uint32
		fmt.Sscanf(a, "#%02x%02x%02x", &r, &g, &bb)
		targets[r<<16|g<<8|bb] = a
	}

	hist := map[uint32]int{}
	hits := map[uint32]int{}
	total := 0
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			r, g, bb, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			c := (r >> 8) << 16 | (g >> 8) << 8 | (bb >> 8)
			hist[c]++
			if _, ok := targets[c]; ok {
				hits[c]++
			}
			total++
		}
	}

	fmt.Printf("总像素=%d 唯一颜色数=%d\n", total, len(hist))

	type kv struct {
		c uint32
		n int
	}
	arr := make([]kv, 0, len(hist))
	for c, n := range hist {
		arr = append(arr, kv{c, n})
	}
	sort.Slice(arr, func(i, j int) bool { return arr[i].n > arr[j].n })

	fmt.Printf("\n占比最高的 12 种颜色:\n")
	for i, e := range arr {
		if i >= 12 {
			break
		}
		hex := fmt.Sprintf("#%06x", e.c)
		pct := float64(e.n) / float64(total) * 100
		fmt.Printf("  %s  %7d 次  %5.2f%%\n", hex, e.n, pct)
	}

	if len(targets) > 0 {
		fmt.Printf("\n目标颜色命中:\n")
		for c, name := range targets {
			n := hits[c]
			pct := float64(n) / float64(total) * 100
			mark := "✗ 未出现"
			if n > 0 {
				mark = "✓ 已渲染"
			}
			fmt.Printf("  %s  %7d 次  %5.3f%%  %s\n", name, n, pct, mark)
		}
	}
}
