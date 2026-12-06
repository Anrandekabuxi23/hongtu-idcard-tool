// 校验 A4 成品的排版：内容是否上下分两块、各自是否水平居中、整体是否垂直居中、间距对不对。
// 做法：逐行统计非白像素，把连续的"有内容行"合并成段。
package main

import (
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"os"
)

const (
	a4W = 2480
	a4H = 3508
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println("用法: layoutcheck <A4图片>")
		os.Exit(1)
	}
	f, err := os.Open(os.Args[1])
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		fmt.Println("解码失败:", err)
		os.Exit(1)
	}
	b := img.Bounds()
	fmt.Printf("图片: %dx%d\n", b.Dx(), b.Dy())

	// 逐行统计非白像素数与水平范围
	type rowInfo struct {
		count      int
		minX, maxX int
	}
	rows := make([]rowInfo, b.Dy())
	for y := 0; y < b.Dy(); y++ {
		rows[y] = rowInfo{minX: b.Dx(), maxX: -1}
		for x := 0; x < b.Dx(); x++ {
			r, g, bb, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			// 白色 = 三通道都接近 255
			if r>>8 < 240 || g>>8 < 240 || bb>>8 < 240 {
				rows[y].count++
				if x < rows[y].minX {
					rows[y].minX = x
				}
				if x > rows[y].maxX {
					rows[y].maxX = x
				}
			}
		}
	}

	// 把连续有内容的行（>0）合并成段，允许 2 行以内的空隙
	type seg struct {
		y0, y1     int
		minX, maxX int
	}
	var segs []seg
	cur := seg{y0: -1}
	gapRun := 0
	for y := 0; y < len(rows); y++ {
		if rows[y].count > 0 {
			if cur.y0 < 0 {
				cur = seg{y0: y, minX: rows[y].minX, maxX: rows[y].maxX}
			} else {
				cur.y1 = y
				if rows[y].minX < cur.minX {
					cur.minX = rows[y].minX
				}
				if rows[y].maxX > cur.maxX {
					cur.maxX = rows[y].maxX
				}
			}
			gapRun = 0
		} else if cur.y0 >= 0 {
			gapRun++
			if gapRun > 2 {
				cur.y1 = y - gapRun
				segs = append(segs, cur)
				cur = seg{y0: -1}
				gapRun = 0
			}
		}
	}
	if cur.y0 >= 0 {
		cur.y1 = len(rows) - 1
		segs = append(segs, cur)
	}

	fmt.Printf("\n检出内容块: %d 个\n", len(segs))
	for i, s := range segs {
		left, right := s.minX, b.Dx()-1-s.maxX
		centerOff := (s.minX+s.maxX)/2 - b.Dx()/2
		fmt.Printf("  块%d  y=%4d..%-4d (高 %d)  x=%4d..%-4d (宽 %d)  左留白=%d 右留白=%d 水平偏移=%+d\n",
			i, s.y0, s.y1, s.y1-s.y0+1, s.minX, s.maxX, s.maxX-s.minX+1, left, right, centerOff)
	}

	if len(segs) >= 2 {
		gap := segs[1].y0 - segs[0].y1 - 1
		contentH := (segs[len(segs)-1].y1 - segs[0].y0 + 1)
		top := segs[0].y0
		bottom := b.Dy() - 1 - segs[len(segs)-1].y1
		fmt.Printf("\n排版判定:\n")
		// 上下还是左右？看两块的 y 区间是否分离
		if segs[1].y0 > segs[0].y1 {
			fmt.Printf("  排布方向 = 上下 ✓（两块 y 区间不重叠）\n")
		} else {
			fmt.Printf("  排布方向 = 左右 ✗（两块 y 区间重叠，是并排的）\n")
		}
		fmt.Printf("  两张之间间距 = %d px\n", gap)
		fmt.Printf("  整体垂直居中：上留白=%d 下留白=%d 偏差=%d\n", top, bottom, abs(top-bottom))
		fmt.Printf("  内容总高 = %d / %d\n", contentH, b.Dy())
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
