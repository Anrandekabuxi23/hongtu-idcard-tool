// 画质调整算法的数值自检：读一张证件图，跑各种参数组合，打印统计量与断言结果。
//
// 用法：go run ./cmd/enhancetest <图片路径> [输出目录]

package main

import (
	"fmt"
	"image"
	_ "image/jpeg"
	"image/png"
	"os"
	"path/filepath"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"

	"idcardmerge/imgproc"
)

var fails int

func check(name string, ok bool, detail string) {
	status := "OK  "
	if !ok {
		status = "FAIL"
		fails++
	}
	fmt.Printf("[%s] %-28s %s\n", status, name, detail)
}

func main() {
	src := os.Args[1]
	outDir := "enhanceout"
	if len(os.Args) > 2 {
		outDir = os.Args[2]
	}
	os.MkdirAll(outDir, 0755)

	f, err := os.Open(src)
	if err != nil {
		fmt.Println("打开失败:", err)
		os.Exit(1)
	}
	img, _, err := image.Decode(f)
	f.Close()
	if err != nil {
		fmt.Println("解码失败:", err)
		os.Exit(1)
	}

	base := imgproc.ImageStats(img)
	fmt.Printf("原图: %s  %dx%d  亮度 min=%.0f max=%.0f mean=%.1f\n\n",
		filepath.Base(src), img.Bounds().Dx(), img.Bounds().Dy(),
		base.Min, base.Max, base.Mean)

	save := func(name string, im image.Image) {
		p := filepath.Join(outDir, name)
		ff, e := os.Create(p)
		if e != nil {
			fmt.Println("创建失败:", e)
			return
		}
		defer ff.Close()
		if e := png.Encode(ff, im); e != nil {
			fmt.Println("编码失败:", e)
		}
	}

	// ---------- 1. 恒等：应当原样返回，一个像素都不许变 ----------
	id := imgproc.Apply(img, imgproc.Default())
	check("恒等参数返回原图", id == img, fmt.Sprintf("same=%v", id == img))

	// ---------- 2. 黑白模式：三通道必须完全相等 ----------
	g := imgproc.Apply(img, imgproc.Params{Mode: imgproc.ModeGray})
	save("gray.png", g)
	isGray := grayCheck(g)
	check("黑白模式三通道相等", isGray, "逐像素比对 R==G==B")

	// ---------- 3. 手动亮度 ----------
	bUp := imgproc.Apply(img, imgproc.Params{Bright: 40})
	su := imgproc.ImageStats(bUp)
	save("bright_up40.png", bUp)
	check("亮度 +40 提升均值", su.Mean > base.Mean+20,
		fmt.Sprintf("%.1f → %.1f", base.Mean, su.Mean))

	bDn := imgproc.Apply(img, imgproc.Params{Bright: -40})
	sd := imgproc.ImageStats(bDn)
	save("bright_dn40.png", bDn)
	check("亮度 -40 降低均值", sd.Mean < base.Mean-20,
		fmt.Sprintf("%.1f → %.1f", base.Mean, sd.Mean))

	// ---------- 4. 手动对比度：明暗两端应被拉开 ----------
	cUp := imgproc.Apply(img, imgproc.Params{Contrast: 60})
	sc := imgproc.ImageStats(cUp)
	save("contrast_up60.png", cUp)
	// 对比度提高后，暗部更暗、亮部更亮，整体标准差应当变大
	check("对比度 +60 拉开层次", spread(cUp) > spread(img)*1.05,
		fmt.Sprintf("标准差 %.1f → %.1f", spread(img), spread(cUp)))
	_ = sc

	// ---------- 5. 自动色阶 ----------
	lo, hi, mn := imgproc.AutoReport(img)
	fmt.Printf("自动色阶诊断: 黑场 lo=%.1f 白场 hi=%.1f 原均值=%.1f\n\n", lo, hi, mn)
	auto := imgproc.Apply(img, imgproc.Params{AutoBright: true, AutoContrast: true})
	sa := imgproc.ImageStats(auto)
	save("auto.png", auto)
	// 自动色阶应当把黑白场拉开：黑场压到 0、白场顶到 255
	check("自动色阶扩展动态范围",
		(sa.Max-sa.Min) >= (base.Max-base.Min),
		fmt.Sprintf("范围 %.0f → %.0f（min %.0f→%.0f max %.0f→%.0f）",
			base.Max-base.Min, sa.Max-sa.Min, base.Min, sa.Min, base.Max, sa.Max))
	// 真正有意义的指标是「层次被拉开」：亮度标准差必须变大，
	// 平均值本身没有参考价值（证件照大量白底，均值天然偏高）
	check("自动色阶拉开画面层次",
		spread(auto) > spread(img)*1.1,
		fmt.Sprintf("标准差 %.1f → %.1f", spread(img), spread(auto)))

	// ---------- 6. 颜色增强 ----------
	e1 := imgproc.Apply(img, imgproc.Params{Enhance: 50})
	save("enhance50.png", e1)
	check("颜色增强后画面有变化", !sameBytes(img, e1), "与原图逐字节比对")
	check("颜色增强不溢出", imgproc.ImageStats(e1).Mean > 1, "均值未塌成全黑")

	// ---------- 7. 黑白 + 自动 + 增强（老打印机典型组合）----------
	combo := imgproc.Apply(img, imgproc.Params{
		Mode: imgproc.ModeGray, AutoBright: true, AutoContrast: true, Enhance: 50,
	})
	save("combo_gray_auto_enh50.png", combo)
	check("组合参数仍是灰度图", grayCheck(combo), "黑白+自动+增强")
	cs := imgproc.ImageStats(combo)
	fmt.Printf("\n组合（黑白+自动+增强50）: min=%.0f max=%.0f mean=%.1f 标准差=%.1f\n",
		cs.Min, cs.Max, cs.Mean, spread(combo))

	// ---------- 8. 极端参数不得崩、不得溢出 ----------
	ext := imgproc.Apply(img, imgproc.Params{Bright: 100, Contrast: 100, Enhance: 100})
	save("extreme.png", ext)
	es := imgproc.ImageStats(ext)
	check("极端参数不崩溃/不越界", es.Mean >= 0 && es.Mean <= 255,
		fmt.Sprintf("mean=%.1f min=%.0f max=%.0f", es.Mean, es.Min, es.Max))

	fmt.Printf("\n输出目录：%s\n", outDir)
	if fails > 0 {
		fmt.Printf("失败 %d 项\n", fails)
		os.Exit(1)
	}
	fmt.Println("全部通过")
}

// ---------------------------------------------------------------- 辅助

func grayCheck(im image.Image) bool {
	b := im.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := im.At(x, y).RGBA()
			if r != g || g != bl {
				return false
			}
		}
	}
	return true
}

// spread 用亮度标准差衡量画面层次
func spread(im image.Image) float64 {
	b := im.Bounds()
	n, sum, sum2 := 0, 0.0, 0.0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := im.At(x, y).RGBA()
			l := (float64(r)*0.299 + float64(g)*0.587 + float64(bl)*0.114) / 257
			sum += l
			sum2 += l * l
			n++
		}
	}
	if n == 0 {
		return 0
	}
	m := sum / float64(n)
	v := sum2/float64(n) - m*m
	if v < 0 {
		v = 0
	}
	return sqrtApprox(v)
}

func sqrtApprox(v float64) float64 {
	x := v
	for i := 0; i < 40; i++ {
		x = (x + v/x) / 2
	}
	return x
}

func sameBytes(a, b image.Image) bool {
	ab, bb := a.Bounds(), b.Bounds()
	if ab.Dx() != bb.Dx() || ab.Dy() != bb.Dy() {
		return false
	}
	for y := 0; y < ab.Dy(); y++ {
		for x := 0; x < ab.Dx(); x++ {
			r1, g1, b1, _ := a.At(ab.Min.X+x, ab.Min.Y+y).RGBA()
			r2, g2, b2, _ := b.At(bb.Min.X+x, bb.Min.Y+y).RGBA()
			if r1 != r2 || g1 != g2 || b1 != b2 {
				return false
			}
		}
	}
	return true
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}
