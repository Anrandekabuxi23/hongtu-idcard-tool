package detect

import (
	"image"
	"math"
)

// OrderCorners 把任意顺序的 4 个角点排为 左上/右上/右下/左下
func OrderCorners(kps [4][2]float64) [4][2]float64 {
	var tl, tr, br, bl [2]float64
	minS, maxS, maxD, minD := math.Inf(1), math.Inf(-1), math.Inf(-1), math.Inf(1)
	for _, p := range kps {
		s := p[0] + p[1]
		d := p[0] - p[1]
		if s < minS {
			minS, tl = s, p
		}
		if s > maxS {
			maxS, br = s, p
		}
		if d > maxD {
			maxD, tr = d, p
		}
		if d < minD {
			minD, bl = d, p
		}
	}
	return [4][2]float64{tl, tr, br, bl}
}

// solveHomography 解 4 点单应性矩阵（高斯消元，部分主元）
func solveHomography(src, dst [4][2]float64) [9]float64 {
	var A [8][9]float64
	for i := 0; i < 4; i++ {
		x, y := src[i][0], src[i][1]
		u, v := dst[i][0], dst[i][1]
		A[i*2] = [9]float64{x, y, 1, 0, 0, 0, -u * x, -u * y, u}
		A[i*2+1] = [9]float64{0, 0, 0, x, y, 1, -v * x, -v * y, v}
	}
	// 高斯-约当消元
	for col := 0; col < 8; col++ {
		piv := col
		for r := col + 1; r < 8; r++ {
			if math.Abs(A[r][col]) > math.Abs(A[piv][col]) {
				piv = r
			}
		}
		A[col], A[piv] = A[piv], A[col]
		p := A[col][col]
		if math.Abs(p) < 1e-12 {
			continue
		}
		for j := col; j < 9; j++ {
			A[col][j] /= p
		}
		for r := 0; r < 8; r++ {
			if r == col {
				continue
			}
			f := A[r][col]
			if f == 0 {
				continue
			}
			for j := col; j < 9; j++ {
				A[r][j] -= f * A[col][j]
			}
		}
	}
	var H [9]float64
	for i := 0; i < 8; i++ {
		H[i] = A[i][8]
	}
	H[8] = 1
	return H
}

// Rectify 把 kps 四角区域透视矫正为 outW x outH 的图像（双线性采样）
func Rectify(img image.Image, kps [4][2]float64, outW, outH int) *image.RGBA {
	src := OrderCorners(kps)
	var dst [4][2]float64
	dst[0] = [2]float64{0, 0}
	dst[1] = [2]float64{float64(outW), 0}
	dst[2] = [2]float64{float64(outW), float64(outH)}
	dst[3] = [2]float64{0, float64(outH)}
	H := solveHomography(dst, src) // 目标->源 的映射（逆映射用）

	// 源图像转 RGBA 便于采样
	b := img.Bounds()
	wImg, hImg := b.Dx(), b.Dy()
	rgba := image.NewRGBA(image.Rect(0, 0, wImg, hImg))
	for y := 0; y < hImg; y++ {
		for x := 0; x < wImg; x++ {
			rgba.Set(x, y, img.At(b.Min.X+x, b.Min.Y+y))
		}
	}

	out := image.NewRGBA(image.Rect(0, 0, outW, outH))
	for y := 0; y < outH; y++ {
		for x := 0; x < outW; x++ {
			u := H[0]*float64(x) + H[1]*float64(y) + H[2]
			v := H[3]*float64(x) + H[4]*float64(y) + H[5]
			w := H[6]*float64(x) + H[7]*float64(y) + H[8]
			if w == 0 {
				continue
			}
			u /= w
			v /= w
			if u < 0 || u > float64(wImg-1) || v < 0 || v > float64(hImg-1) {
				continue // 留黑边；调用方可按需改白底
			}
			x0 := int(math.Floor(u))
			y0 := int(math.Floor(v))
			fx := u - float64(x0)
			fy := v - float64(y0)
			x1 := clampi(x0+1, 0, wImg-1)
			y1 := clampi(y0+1, 0, hImg-1)
			x0 = clampi(x0, 0, wImg-1)
			y0 = clampi(y0, 0, hImg-1)
			for c := 0; c < 4; c++ {
				i00 := (y0*wImg + x0) * 4
				i10 := (y0*wImg + x1) * 4
				i01 := (y1*wImg + x0) * 4
				i11 := (y1*wImg + x1) * 4
				v00 := float64(rgba.Pix[i00+c])
				v10 := float64(rgba.Pix[i10+c])
				v01 := float64(rgba.Pix[i01+c])
				v11 := float64(rgba.Pix[i11+c])
				val := v00*(1-fx)*(1-fy) + v10*fx*(1-fy) + v01*(1-fx)*fy + v11*fx*fy
				oi := (y*outW + x) * 4
				out.Pix[oi+c] = uint8(clampf(val, 0, 255) + 0.5)
			}
		}
	}
	// 四角按国标半径做成透明，排版时与白纸自然融合，
	// 不会留下「矩形框 + 角落一块白」的裁切痕迹
	roundCorners(out, int(math.Round(CardRadiusMM/CardWidthMM*float64(outW))))
	return out
}

func clampf(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// roundCorners 把图像四角按半径 r 做成透明（4×4 超采样，边缘平滑）。
// 只处理四个角落区域，其余像素不动，代价很小。
func roundCorners(img *image.RGBA, r int) {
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
			continue // 上下中间带，不需要处理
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
			// image.RGBA 是「预乘 alpha」，透明处 RGB 也必须同比例衰减，
			// 否则缩小/合成时这些像素会把颜色带进来，圆角看起来发灰
			for c := 0; c < 3; c++ {
				img.Pix[i+c] = uint8(int(img.Pix[i+c]) * a / 255)
			}
			img.Pix[i+3] = uint8(a)
		}
	}
}
