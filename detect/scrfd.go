// Package detect 实现 SCRFD 卡片检测（多目标）与透视矫正。
//
// 关键参数为实测标定结果（2026-10-17，与 Python 原型逐像素对齐）：
//   - 输入 640x640，letterbox 预处理（等比缩放贴左上角，其余填 0）
//   - 三个检测头 stride 8/16/32，每位置 4 个 anchor 共享 center
//   - anchor 索引 idx = pos*4 + a，pos = y*W + x
//   - distance 输出需乘 stride 才是像素距离
package detect

import (
	"fmt"
	"math"
	"sort"

	ort "github.com/yalue/onnxruntime_go"
)

const (
	inputSize  = 640
	numAnchors = 4
)

var strides = [3]int{8, 16, 32}
var featHW = [3][2]int{{80, 80}, {40, 40}, {20, 20}}

// Detection 是一次检测得到的单张卡片
type Detection struct {
	Score float64
	BBox  [4]float64 // x1,y1,x2,y2（原图坐标）
	Kps   [4][2]float64
}

// SortByLayout 按版面位置就地把检测结果排序：横排从左到右、竖排从上到下。
// DetectMulti 的输出是按分数从高到低排的，直接呈现会让卡片顺序在多次导入间跳变，
// 排版到 A4 时左右位置也随之不稳定。
func SortByLayout(dets []Detection) {
	if len(dets) < 2 {
		return
	}
	center := func(d Detection) (float64, float64) {
		return (d.BBox[0] + d.BBox[2]) / 2, (d.BBox[1] + d.BBox[3]) / 2
	}
	// 用前两张判断版面走向：中心点在 x 方向分得更开就是横排
	cx0, cy0 := center(dets[0])
	cx1, cy1 := center(dets[1])
	horizontal := math.Abs(cx1-cx0) > math.Abs(cy1-cy0)

	sort.SliceStable(dets, func(i, j int) bool {
		xi, yi := center(dets[i])
		xj, yj := center(dets[j])
		if horizontal {
			return xi < xj
		}
		return yi < yj
	})
}

// Detector 封装 SCRFD 会话
type Detector struct {
	session *ort.DynamicSession[float32, float32]
	outputs []*ort.Tensor[float32] // 预分配输出（输出形状固定）
}

// NewDetector 加载模型并初始化会话。dllPath 为 onnxruntime.dll 完整路径。
func NewDetector(modelPath, dllPath string) (*Detector, error) {
	ort.SetSharedLibraryPath(dllPath)
	if err := ort.InitializeEnvironment(); err != nil {
		return nil, fmt.Errorf("初始化 onnxruntime: %w", err)
	}
	inputNames := []string{"input.1"}
	outputNames := []string{
		"1401", "1455", "1507", // score: stride 8/16/32
		"1408", "1461", "1513", // bbox
		"1415", "1467", "1519", // kps
	}
	s, err := ort.NewDynamicSession[float32, float32](modelPath, inputNames, outputNames)
	if err != nil {
		return nil, fmt.Errorf("创建会话: %w", err)
	}
	sizes := []int64{25600, 6400, 1600, 25600, 6400, 1600, 25600, 6400, 1600}
	chans := []int64{1, 1, 1, 4, 4, 4, 8, 8, 8}
	var outputs []*ort.Tensor[float32]
	for i := range outputNames {
		t, err := ort.NewTensor[float32](
			ort.NewShape(1, sizes[i], chans[i]), make([]float32, sizes[i]*chans[i]))
		if err != nil {
			return nil, fmt.Errorf("分配输出 %s: %w", outputNames[i], err)
		}
		outputs = append(outputs, t)
	}
	return &Detector{session: s, outputs: outputs}, nil
}

// Destroy 释放会话与输出张量
func (d *Detector) Destroy() {
	if d.session != nil {
		d.session.Destroy()
		d.session = nil
	}
	for _, o := range d.outputs {
		o.Destroy()
	}
	d.outputs = nil
}

// DetectMulti 对单张图检测至多 maxN 张卡片。
// imgW/imgH 为原图尺寸，rgba 为原图像素（用于 letterbox 缩放）。
// scoreThresh 与 nmsThresh 为后处理阈值。
func (d *Detector) DetectMulti(imgW, imgH int, rgba []uint8, scoreThresh, nmsThresh float64, maxN int) ([]Detection, error) {
	blob, scale := letterboxNCHW(imgW, imgH, rgba)
	in, err := ort.NewTensor(ort.NewShape(1, 3, inputSize, inputSize), blob)
	if err != nil {
		return nil, err
	}
	defer in.Destroy()
	if err := d.session.Run([]*ort.Tensor[float32]{in}, d.outputs); err != nil {
		return nil, err
	}

	var scores [3][]float32
	var bboxes [3][]float32
	var kps [3][]float32
	for i, t := range d.outputs {
		// outputs 顺序: 0-2 score, 3-5 bbox, 6-8 kps（每个按 stride 8/16/32）
		switch {
		case i < 3:
			scores[i] = t.GetData()
		case i < 6:
			bboxes[i-3] = t.GetData()
		default:
			kps[i-6] = t.GetData()
		}
	}

	type cand struct {
		box [4]float64
		kps [4][2]float64
		sc  float64
	}
	var cands []cand

	for hi, stride := range strides {
		h, w := featHW[hi][0], featHW[hi][1]
		total := h * w * numAnchors
		// 预生成 anchor centers（按 idx = pos*4+a 重复）
		for idx := 0; idx < total; idx++ {
			sc := float64(scores[hi][idx])
			if sc < scoreThresh {
				continue
			}
			pos := idx / numAnchors
			cx := float64((pos % w) * stride)
			cy := float64((pos / w) * stride)
			b := bboxes[hi][idx*4 : idx*4+4]
			x1 := cx - float64(b[0])*float64(stride)
			y1 := cy - float64(b[1])*float64(stride)
			x2 := cx + float64(b[2])*float64(stride)
			y2 := cy + float64(b[3])*float64(stride)
			var kp [4][2]float64
			for k := 0; k < 4; k++ {
				kp[k][0] = cx + float64(kps[hi][idx*8+k*2])*float64(stride)
				kp[k][1] = cy + float64(kps[hi][idx*8+k*2+1])*float64(stride)
			}
			cands = append(cands, cand{
				box: [4]float64{x1, y1, x2, y2}, kps: kp, sc: sc,
			})
		}
	}

	// 按分数降序
	for i := 1; i < len(cands); i++ {
		for j := i; j > 0 && cands[j].sc > cands[j-1].sc; j-- {
			cands[j], cands[j-1] = cands[j-1], cands[j]
		}
	}

	// 映射回原图坐标（letterbox）
	inv := 1.0 / scale
	var picked []cand
	for _, c := range cands {
		c.box = [4]float64{c.box[0] * inv, c.box[1] * inv, c.box[2] * inv, c.box[3] * inv}
		for k := range c.kps {
			c.kps[k][0] *= inv
			c.kps[k][1] *= inv
		}
		suppressed := false
		for _, p := range picked {
			if iou(c.box, p.box) > nmsThresh {
				suppressed = true
				break
			}
		}
		if !suppressed {
			picked = append(picked, c)
			if len(picked) >= maxN {
				break
			}
		}
	}

	out := make([]Detection, 0, len(picked))
	for _, c := range picked {
		out = append(out, Detection{Score: c.sc, BBox: c.box, Kps: c.kps})
	}
	return out, nil
}

func iou(a, b [4]float64) float64 {
	xx1 := math.Max(a[0], b[0])
	yy1 := math.Max(a[1], b[1])
	xx2 := math.Min(a[2], b[2])
	yy2 := math.Min(a[3], b[3])
	w := math.Max(0, xx2-xx1)
	h := math.Max(0, yy2-yy1)
	inter := w * h
	areaA := (a[2] - a[0]) * (a[3] - a[1])
	areaB := (b[2] - b[0]) * (b[3] - b[1])
	union := areaA + areaB - inter
	if union <= 0 {
		return 0
	}
	return inter / union
}

// letterboxNCHW 把 RGBA 像素等比缩放放入 640x640（左上角对齐），输出 NCHW float32，
// 归一化 (v-127.5)/128，返回 (blob, scale)
func letterboxNCHW(imgW, imgH int, rgba []uint8) ([]float32, float64) {
	scale := math.Min(float64(inputSize)/float64(imgW), float64(inputSize)/float64(imgH))
	nw := int(math.Round(float64(imgW) * scale))
	nh := int(math.Round(float64(imgH) * scale))
	if nw > inputSize {
		nw = inputSize
	}
	if nh > inputSize {
		nh = inputSize
	}
	const plane = inputSize * inputSize
	blob := make([]float32, 3*plane)
	invW := float64(imgW) / float64(nw)
	invH := float64(imgH) / float64(nh)
	for y := 0; y < nh; y++ {
		sy := (float64(y)+0.5)*invH - 0.5
		sy0 := int(math.Floor(sy))
		fy := sy - float64(sy0)
		sy0c := clampi(sy0, 0, imgH-1)
		sy1c := clampi(sy0+1, 0, imgH-1)
		for x := 0; x < nw; x++ {
			sx := (float64(x)+0.5)*invW - 0.5
			sx0 := int(math.Floor(sx))
			fx := sx - float64(sx0)
			sx0c := clampi(sx0, 0, imgW-1)
			sx1c := clampi(sx0+1, 0, imgW-1)
			i00 := (sy0c*imgW + sx0c) * 4
			i10 := (sy0c*imgW + sx1c) * 4
			i01 := (sy1c*imgW + sx0c) * 4
			i11 := (sy1c*imgW + sx1c) * 4
			for c := 0; c < 3; c++ {
				v00 := float64(rgba[i00+c])
				v10 := float64(rgba[i10+c])
				v01 := float64(rgba[i01+c])
				v11 := float64(rgba[i11+c])
				v := v00*(1-fx)*(1-fy) + v10*fx*(1-fy) + v01*(1-fx)*fy + v11*fx*fy
				blob[c*plane+y*inputSize+x] = float32((v - 127.5) / 128.0)
			}
		}
	}
	return blob, scale
}

func clampi(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
