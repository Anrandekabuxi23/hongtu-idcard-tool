// Package imgproc 提供打印/导出前的画质调整：
//   - 色彩模式：彩色 / 黑白
//   - 颜色增强：饱和度提升 + 轻量锐化（应对老打印机打出来发灰、字迹糊）
//   - 亮度 / 对比度：可各自选择「自动」或「手动」
//
// 全部是纯本地的像素运算，不依赖任何第三方库。
package imgproc

import (
	"fmt"
	"image"
	"math"
)

// ColorMode 打印色彩模式
type ColorMode int

const (
	ModeColor ColorMode = iota // 彩色
	ModeGray                   // 黑白（灰度）
)

// Params 一整套画质参数。约定：所有数值 0 表示「原样」，便于持久化和复位。
type Params struct {
	Mode         ColorMode // 彩色 / 黑白
	AutoBright   bool      // 亮度：自动
	AutoContrast bool      // 对比度：自动
	Bright       float64   // 手动亮度  -100..100
	Contrast     float64   // 手动对比度 -100..100
	Enhance      float64   // 颜色增强 0..100
	AutoEnhance  bool      // 颜色增强：自动（按画面统计推算强度）
}

// Default 出厂参数：全部原样，不动画面
func Default() Params {
	return Params{Mode: ModeColor}
}

// IsIdentity 判断是否为「什么都不做」，是的话可以直接跳过整条流水线。
func (p Params) IsIdentity() bool {
	return p.Mode == ModeColor && !p.AutoBright && !p.AutoContrast && !p.AutoEnhance &&
		p.Bright == 0 && p.Contrast == 0 && p.Enhance == 0
}

// Sig 是参数指纹，界面用它判断「画质参数有没有变」，
// 没变就不用重跑整条流水线（间距变化时只重新排版即可）。
func (p Params) Sig() string {
	return fmt.Sprintf("%d|%v|%v|%v|%.2f|%.2f|%.2f",
		p.Mode, p.AutoBright, p.AutoContrast, p.AutoEnhance,
		p.Bright, p.Contrast, p.Enhance)
}

// AutoEnhanceOf 推算「自动颜色增强」应有的强度（0~100）。
//
// 思路：画面越缺什么就越补什么 ——
//   - 亮度标准差低 → 层次平、发灰，需要更强的饱和度与锐化；
//   - 平均彩度低 → 褪色/复印感重，需要更强的饱和度。
//
// 两项各自算「亏空」再相加，最后夹到 0~100。
// 大图按 2 像素步长抽样统计，保证 1012×638 的证件图也能毫秒级算完。
func AutoEnhanceOf(img image.Image) float64 {
	b := img.Bounds()
	if b.Empty() {
		return 0
	}
	step := 1
	if b.Dx()*b.Dy() > 400000 {
		step = 2
	}
	sum, sum2, chromaSum := 0.0, 0.0, 0.0
	count := 0
	for y := b.Min.Y; y < b.Max.Y; y += step {
		for x := b.Min.X; x < b.Max.X; x += step {
			r, g, bl, _ := img.At(x, y).RGBA()
			R, G, B := float64(r>>8), float64(g>>8), float64(bl>>8)
			l := 0.299*R + 0.587*G + 0.114*B
			sum += l
			sum2 += l * l
			mx, mn := R, G
			if B > mx {
				mx = B
			}
			if G < mn {
				mn = G
			}
			if B < mn {
				mn = B
			}
			chromaSum += mx - mn
			count++
		}
	}
	if count == 0 {
		return 0
	}
	mean := sum / float64(count)
	variance := sum2/float64(count) - mean*mean
	if variance < 0 {
		variance = 0
	}
	std := math.Sqrt(variance)
	chroma := chromaSum / float64(count)

	deficit := 0.0
	if std < 60 {
		deficit += (60 - std) * 1.1
	}
	if chroma < 26 {
		deficit += (26 - chroma) * 1.6
	}
	if deficit < 0 {
		deficit = 0
	}
	if deficit > 100 {
		deficit = 100
	}
	return deficit
}

// Apply 按参数处理图像，返回新图；原图不会被修改。
//
// 注意：本函数应当作用在「单张证件」而不是整张 A4 上。
// A4 画布九成是白底，把白底一起纳入直方图统计，自动色阶会被拉垮到几乎无效果。
func Apply(src image.Image, p Params) image.Image {
	if src == nil || p.IsIdentity() {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return src
	}

	// ---- 1) 采样到紧凑的 RGB 缓冲，顺便统计亮度直方图 ----
	buf := make([]byte, w*h*3)
	lum := make([]byte, w*h)
	for y := 0; y < h; y++ {
		rowBase := y * w
		for x := 0; x < w; x++ {
			r, g, bl, _ := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
			R, G, B := byte(r>>8), byte(g>>8), byte(bl>>8)
			if p.Mode == ModeGray {
				y8 := lumOf(R, G, B)
				R, G, B = y8, y8, y8
			}
			i := (rowBase + x) * 3
			buf[i], buf[i+1], buf[i+2] = R, G, B
			lum[rowBase+x] = lumOf(R, G, B)
		}
	}

	// ---- 2) 亮度/对比度：自动与手动合成一张 256 项查找表 ----
	lut := toneLUT(lum, p)

	// ---- 3) 查表 + 饱和度提升 ----
	// 「自动颜色增强」按每张图自己的统计推算强度，比统一给一个固定值更贴合实际
	enh := p.Enhance
	if p.AutoEnhance {
		enh = AutoEnhanceOf(src)
	}
	sat := 1.0
	if p.Mode == ModeColor && enh > 0 {
		sat = 1 + enh/100*1.6
	}
	out := make([]byte, len(buf))
	for i := 0; i < len(buf); i += 3 {
		r := float64(lut[buf[i]])
		g := float64(lut[buf[i+1]])
		bl := float64(lut[buf[i+2]])
		if sat != 1 {
			y8 := 0.299*r + 0.587*g + 0.114*bl
			r = y8 + (r-y8)*sat
			g = y8 + (g-y8)*sat
			bl = y8 + (bl-y8)*sat
		}
		out[i+0] = clampU8(r)
		out[i+1] = clampU8(g)
		out[i+2] = clampU8(bl)
	}

	// ---- 4) 锐化：老打印机/复印件字迹容易糊，按增强量做轻量 USM ----
	if enh > 0 {
		out = unsharp(out, w, h, enh/100*0.9)
	}

	// ---- 5) 输出为 RGBA ----
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		s := y * w * 3
		d := y * dst.Stride
		for x := 0; x < w; x++ {
			dst.Pix[d+x*4+0] = out[s+x*3+0]
			dst.Pix[d+x*4+1] = out[s+x*3+1]
			dst.Pix[d+x*4+2] = out[s+x*3+2]
			dst.Pix[d+x*4+3] = 255
		}
	}
	return dst
}

// ---------------------------------------------------------------- 色调映射

// toneLUT 把「自动色阶」和「手动亮度/对比度」合成成一张 256 项查找表。
//
// 自动部分只按亮度直方图求黑白场，再**均匀**地作用到三个通道——
// 逐通道各拉一份会在本来就偏色的照片上越拉越偏，身份证尤其明显。
func toneLUT(lum []byte, p Params) [256]byte {
	var lut [256]byte

	lo, hi := 0.0, 255.0
	if p.AutoBright || p.AutoContrast {
		aLo, aHi := autoLevels(lum)
		if p.AutoBright {
			lo = aLo
		}
		if p.AutoContrast {
			hi = aHi
		}
	}
	if hi-lo < 1 {
		lo, hi = 0, 255
	}

	// 手动亮度：-100..100 → ±255 平移
	add := p.Bright * 2.55
	// 手动对比度：沿用 Photoshop 的公式，c = 0 时 factor 恰好为 1
	c := p.Contrast * 2.55
	factor := (259 * (c + 255)) / (255 * (259 - c))

	for i := 0; i < 256; i++ {
		v := (float64(i) - lo) * 255.0 / (hi - lo) // 自动色阶
		v = (v-128)*factor + 128 + add             // 手动对比度 + 亮度
		lut[i] = clampU8(v)
	}
	return lut
}

// autoLevels 用亮度直方图的 0.5% / 99.5% 分位点当黑白场。
// 取分位点而不是最值，是为了避免个别噪点、折痕、高光反光把整幅的对比拉垮。
//
// 这里**刻意不再叠加 gamma 校正**：黑白场拉伸本身已经把中间调放到位了，
// 再按均值补一条 gamma 会与拉伸互相抵消（实测过亮图 gamma>1 压暗、
// 过暗图 gamma<1 提亮，正好把刚拉开的层次又压回去），属于重复修正。
func autoLevels(lum []byte) (lo, hi float64) {
	var hist [256]int
	for _, v := range lum {
		hist[v]++
	}
	total := len(lum)
	if total == 0 {
		return 0, 255
	}

	cut := int(float64(total) * 0.005)
	if cut < 1 {
		cut = 1
	}
	acc := 0
	for i := 0; i < 256; i++ {
		acc += hist[i]
		if acc >= cut {
			lo = float64(i)
			break
		}
	}
	acc = 0
	for i := 255; i >= 0; i-- {
		acc += hist[i]
		if acc >= cut {
			hi = float64(i)
			break
		}
	}
	// 两个分位点挨得太近，说明画面本来就没什么层次，
	// 这时强行拉伸只会放大噪声，不如干脆不动。
	if hi-lo < 16 {
		lo, hi = 0, 255
	}
	return
}

// ---------------------------------------------------------------- 锐化

// unsharp 用 3×3 可分离均值模糊做 USM（Unsharp Mask）。
// 半径固定为 1：证件照只有 1012×638，再大的半径会先糊掉底纹再锐回来，反而更脏。
func unsharp(px []byte, w, h int, amount float64) []byte {
	if amount <= 0 || w < 3 || h < 3 {
		return px
	}
	blur := boxBlur3(px, w, h)
	out := make([]byte, len(px))
	for i := range px {
		v := float64(px[i]) + amount*(float64(px[i])-float64(blur[i]))
		out[i] = clampU8(v)
	}
	return out
}

// boxBlur3 对紧凑 RGB 缓冲做 3×3 均值模糊，按通道独立处理，边界处夹取。
func boxBlur3(px []byte, w, h int) []byte {
	tmp := make([]byte, len(px))
	out := make([]byte, len(px))

	// 横向
	for y := 0; y < h; y++ {
		row := y * w * 3
		for c := 0; c < 3; c++ {
			for x := 0; x < w; x++ {
				l := px[row+idxClamp(x-1, w)*3+c]
				m := px[row+x*3+c]
				r := px[row+idxClamp(x+1, w)*3+c]
				tmp[row+x*3+c] = byte((int(l) + int(m) + int(r)) / 3)
			}
		}
	}
	// 纵向
	for y := 0; y < h; y++ {
		for c := 0; c < 3; c++ {
			up := idxClamp(y-1, h) * w * 3
			mid := y * w * 3
			dn := idxClamp(y+1, h) * w * 3
			for x := 0; x < w; x++ {
				v := (int(tmp[up+x*3+c]) + int(tmp[mid+x*3+c]) + int(tmp[dn+x*3+c])) / 3
				out[mid+x*3+c] = byte(v)
			}
		}
	}
	return out
}

func idxClamp(i, n int) int {
	if i < 0 {
		return 0
	}
	if i >= n {
		return n - 1
	}
	return i
}

// ---------------------------------------------------------------- 小工具

func lumOf(r, g, b byte) byte {
	return byte((int(r)*299 + int(g)*587 + int(b)*114) / 1000)
}

func clampU8(v float64) byte {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return byte(v + 0.5)
}

// AutoInfo 「自动」档实际算出来的量。
// 勾选自动后滑条会被禁用，如果界面什么都不显示，用户就无从知道算法到底取了多少，
// 所以这里把结果回传给界面展示。
type AutoInfo struct {
	Black   float64 // 自动黑场（亮度 0.5% 分位点）
	White   float64 // 自动白场（亮度 99.5% 分位点）
	Enhance float64 // 自动颜色增强强度 0~100
	Count   int     // 参与统计的卡片数，0 表示没有素材
}

// AutoReportAll 对多张卡片求自动档取值的平均值。
// 取平均是为了让界面上那个数字有代表性——逐张差异通常不大，
// 但只显示第一张会让人误以为只算了它。
func AutoReportAll(imgs []image.Image) AutoInfo {
	if len(imgs) == 0 {
		return AutoInfo{}
	}
	var b, w, e float64
	n := 0
	for _, im := range imgs {
		if im == nil {
			continue
		}
		lo, hi, _ := AutoReport(im)
		b += lo
		w += hi
		e += AutoEnhanceOf(im)
		n++
	}
	if n == 0 {
		return AutoInfo{}
	}
	return AutoInfo{
		Black:   b / float64(n),
		White:   w / float64(n),
		Enhance: e / float64(n),
		Count:   n,
	}
}

// AutoReport 返回「自动色阶」实际算出的黑白场与原始均值。
// 自检工具与界面显示都会用到。
func AutoReport(img image.Image) (lo, hi, mean float64) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	lum := make([]byte, w*h)
	sum := 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			l := lumOf(byte(r>>8), byte(g>>8), byte(bl>>8))
			lum[y*w+x] = l
			sum += int(l)
		}
	}
	lo, hi = autoLevels(lum)
	if n := w * h; n > 0 {
		mean = float64(sum) / float64(n)
	}
	return
}

// Stats 是画面统计信息，供界面显示自动调整的效果参考
type Stats struct {
	Min, Max, Mean float64
}

// ImageStats 统计亮度分布，用于界面上提示「自动调整前后」的差异
func ImageStats(img image.Image) Stats {
	b := img.Bounds()
	var hist [256]int
	sum, n := 0, 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			l := lumOf(byte(r>>8), byte(g>>8), byte(bl>>8))
			hist[l]++
			sum += int(l)
			n++
		}
	}
	if n == 0 {
		return Stats{}
	}
	lo, hi := 0, 255
	for i := range hist {
		if hist[i] > 0 {
			lo = i
			break
		}
	}
	for i := 255; i >= 0; i-- {
		if hist[i] > 0 {
			hi = i
			break
		}
	}
	return Stats{Min: float64(lo), Max: float64(hi), Mean: float64(sum) / float64(n)}
}
