package detect

import (
	"image"
	"image/color"
	"image/draw"
	"math"
)

// 中华人民共和国第二代居民身份证（ISO/IEC 7810 ID-1）标准：
// 长 85.60mm × 宽 54.00mm，四角为半径 3.18mm 的圆角。
// 按 300DPI 折算：1011 × 638 px，圆角半径 38 px。
const (
	CardWidthMM  = 85.6
	CardHeightMM = 54.0
	CardRadiusMM = 3.18

	CardWidthPx  = 1011 // round(85.6/25.4*300)
	CardHeightPx = 638  // round(54.0/25.4*300)
	CardRadiusPx = 38   // round(3.18/25.4*300)
)

// A4 尺寸 @300DPI（210mm x 297mm）
const (
	A4W = 2480
	A4H = 3508

	// 横向 A4（297mm x 210mm）
	A4LandW = 3508
	A4LandH = 2480
)

var colorWhite = color.RGBA{255, 255, 255, 255}

// ComposeA4Scaled 把 1~N 张证件按**上下排布**合成到一张 A4 画布：
// 每张都水平居中、整体垂直居中，相邻两张之间留 gap 像素的间距。
//
// canvasW 允许指定画布宽度：
//   - 导出/打印用 A4W（2480）；
//   - 界面预览用小得多的宽度（如 620），这样拖动间距/画质滑条时不必反复重建 2480×3508。
//
// gap 按同一比例缩放后传入（预览时传 gap*scale），保证预览与成品的比例一致。
func ComposeA4Scaled(cards []image.Image, gap int, canvasW int) *image.RGBA {
	canvasH := canvasW * A4H / A4W
	if canvasW <= 0 {
		canvasW, canvasH = A4W, A4H
	}
	canvasImg := image.NewRGBA(image.Rect(0, 0, canvasW, canvasH))
	white := image.NewUniform(colorWhite)
	draw.Draw(canvasImg, canvasImg.Bounds(), white, image.Point{}, draw.Src)

	if len(cards) == 0 {
		return canvasImg
	}

	// 先算所有卡片叠起来（含间距）的总高，再据此把整体摆到垂直中间
	totalH := 0
	for i, c := range cards {
		totalH += c.Bounds().Dy()
		if i > 0 {
			totalH += gap
		}
	}
	y := (canvasH - totalH) / 2
	if y < 0 {
		y = 0 // 间距过大导致放不下时，至少保证第一张完整
	}

	for _, c := range cards {
		cb := c.Bounds()
		// 每张各自水平居中（宽度不同也能对齐中线）
		x := (canvasW - cb.Dx()) / 2
		drawRoundedCard(canvasImg, x, y, c)
		y += cb.Dy() + gap
	}
	return canvasImg
}

// ComposeA4Multi 按标准 A4（2480×3508）合成，供导出与打印使用。
func ComposeA4Multi(cards []image.Image, gap int) *image.RGBA {
	return ComposeA4Scaled(cards, gap, A4W)
}

// Rotate90CW 把整页内容顺时针旋转 90°。
// 横向打印用它：纵向排好的 A4（2480×3508）转完正好是横向 A4（3508×2480），
// 配合 DEVMODE 的 dmOrientation，纸和内容一起转，读的时候不用再歪头。
func Rotate90CW(src image.Image) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, h, w))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dst.Set(h-1-y, x, src.At(b.Min.X+x, b.Min.Y+y))
		}
	}
	return dst
}

// ComposeA4 兼容旧接口：正面在上、反面在下。
// front / back 为 nil 时只排另一张（同样居中）。
func ComposeA4(front, back image.Image, gap int) *image.RGBA {
	var cards []image.Image
	if front != nil {
		cards = append(cards, front)
	}
	if back != nil {
		cards = append(cards, back)
	}
	return ComposeA4Multi(cards, gap)
}

// drawRoundedCard 把一张证件按国标圆角画到画布上。
//
// 为什么不在 Rectify 里一次做好：画质处理（imgproc.Apply）会把图像重建成不透明
// 的 RGB，透明角会被写成黑色。所以真正的圆角在排版这一步做——先把卡片画进临时
// 图层，按预乘 alpha 打上圆角遮罩，再用 Over 叠到白纸上，四角就是干净的白。
func drawRoundedCard(dst *image.RGBA, x, y int, c image.Image) {
	cb := c.Bounds()
	w, h := cb.Dx(), cb.Dy()
	if w <= 0 || h <= 0 {
		return
	}
	tmp := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(tmp, tmp.Bounds(), c, cb.Min, draw.Src)
	roundMaskAlpha(tmp, int(math.Round(CardRadiusMM/CardWidthMM*float64(w))))
	draw.Draw(dst, image.Rect(x, y, x+w, y+h), tmp, image.Point{}, draw.Over)
}

// roundMaskAlpha 给图像四角套上半径 r 的圆角遮罩（4×4 超采样，边缘平滑）。
// 只处理四个角落区域；alpha 与 RGB 同步预乘，避免缩放/合成时角落发灰。
func roundMaskAlpha(img *image.RGBA, r int) {
	if r <= 0 {
		return
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if r*2 > w || r*2 > h {
		return
	}
	rf := float64(r)
	const ss = 4
	for y := 0; y < h; y++ {
		cy := math.Min(float64(y)+0.5, float64(h)-float64(y)-0.5)
		if cy >= rf {
			continue // 上下中间带，整行都不需要处理
		}
		for x := 0; x < w; x++ {
			cx := math.Min(float64(x)+0.5, float64(w)-float64(x)-0.5)
			if cx >= rf {
				continue
			}
			covered := 0
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					px := float64(x) + (float64(sx)+0.5)/ss
					py := float64(y) + (float64(sy)+0.5)/ss
					qx := math.Min(px, float64(w)-px)
					qy := math.Min(py, float64(h)-py)
					if qx >= rf || qy >= rf {
						covered++
						continue
					}
					dx, dy := rf-qx, rf-qy
					if dx*dx+dy*dy <= rf*rf {
						covered++
					}
				}
			}
			if covered == ss*ss {
				continue
			}
			i := img.PixOffset(x, y)
			a := int(img.Pix[i+3]) * covered / (ss * ss)
			for ch := 0; ch < 3; ch++ {
				img.Pix[i+ch] = uint8(int(img.Pix[i+ch]) * a / 255)
			}
			img.Pix[i+3] = uint8(a)
		}
	}
}
