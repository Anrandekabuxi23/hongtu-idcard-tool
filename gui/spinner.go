//go:build windows

// 加载转圈控件。
//
// Fyne 没有内置 spinner，widget.ProgressBarInfinite 只是一条来回走的横条，
// 在「正在识别」这种场景里既不显眼也不像加载指示器。
// 这里用 12 个圆点围成一圈、按环形依次点亮的方式做一个真正的转圈，
// 视觉上和 Win11 / Material 的加载圈一致。

package main

import (
	"image/color"
	"math"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

const (
	spinDots    = 12
	spinDotSize = float32(4)  // 单个圆点直径
	spinSize    = float32(20) // 整圈尺寸
	spinDelay   = 90 * time.Millisecond
)

// spinner 环形加载指示器。不用时务必 Stop()，否则 ticker 会一直跑下去。
type spinner struct {
	widget.BaseWidget
	dots    []*canvas.Circle
	idx     int
	tick    *time.Ticker
	stopC   chan struct{}
	running bool
}

func newSpinner() *spinner {
	s := &spinner{stopC: make(chan struct{})}
	s.ExtendBaseWidget(s)
	for i := 0; i < spinDots; i++ {
		c := canvas.NewCircle(cPrimary)
		c.StrokeWidth = 0
		s.dots = append(s.dots, c)
	}
	return s
}

// Start 开始转动。重复调用安全。
func (s *spinner) Start() {
	if s.running {
		return
	}
	s.running = true
	s.tick = time.NewTicker(spinDelay)
	s.paint()
	go func() {
		for {
			select {
			case <-s.stopC:
				return
			case <-s.tick.C:
				s.advance()
			}
		}
	}()
}

// Stop 停止转动并把所有点重置为同一亮度
func (s *spinner) Stop() {
	if !s.running {
		return
	}
	s.running = false
	if s.tick != nil {
		s.tick.Stop()
	}
	select {
	case s.stopC <- struct{}{}:
	default:
	}
}

func (s *spinner) advance() {
	s.idx = (s.idx + 1) % spinDots
	// ticker 在自建 goroutine 里，这里用 DoAndWait 回 UI 线程改颜色是合规的
	// （反过来从 main goroutine 调 DoAndWait 才会报错）
	fyne.DoAndWait(s.paint)
}

// paint 按当前 idx 给每个点配色：越靠近游标越亮，形成拖尾效果
func (s *spinner) paint() {
	for i, cc := range s.dots {
		d := (i - s.idx + spinDots) % spinDots
		t := float64(spinDots-d) / float64(spinDots)
		cc.FillColor = mixColor(cDisabled, cPrimary, t)
		cc.Refresh()
	}
}

func (s *spinner) CreateRenderer() fyne.WidgetRenderer {
	objs := make([]fyne.CanvasObject, 0, spinDots)
	for _, d := range s.dots {
		objs = append(objs, d)
	}
	return widget.NewSimpleRenderer(container.New(ringLayout{}, objs...))
}

// ringLayout 把子元素沿圆周均匀摆放
type ringLayout struct{}

func (ringLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	cx, cy := size.Width/2, size.Height/2
	r := float32(math.Min(float64(cx), float64(cy))) - spinDotSize/2
	if r < 1 {
		r = 1
	}
	for i, o := range objs {
		ang := 2 * math.Pi * float64(i) / float64(len(objs))
		o.Resize(fyne.NewSize(spinDotSize, spinDotSize))
		o.Move(fyne.NewPos(cx+r*float32(math.Cos(ang))-spinDotSize/2,
			cy+r*float32(math.Sin(ang))-spinDotSize/2))
	}
}

func (ringLayout) MinSize([]fyne.CanvasObject) fyne.Size {
	return fyne.NewSize(spinSize, spinSize)
}

// mixColor 在 a、b 之间线性插值（t=0 取 a，t=1 取 b）
func mixColor(a, b color.Color, t float64) color.Color {
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	ar, ag, ab, aa := a.RGBA()
	br, bg, bb, ba := b.RGBA()
	m := func(x, y uint32) uint8 {
		v := float64(x)*(1-t) + float64(y)*t
		return uint8(v / 256)
	}
	return color.NRGBA{R: m(ar, br), G: m(ag, bg), B: m(ab, bb), A: m(aa, ba)}
}

// ---------------------------------------------------------------- 细进度条

// thinBar 细进度条。
//
// 不用 widget.ProgressBar：它的轨道颜色是源码里硬编码的「Primary 减半透明」
// （progressBlendColor），而本机 Fyne 渲染半透明矩形会变色——
// 低 alpha 的浅蓝 chip 曾被渲染成刺眼纯红，这次的半透明蓝轨道被渲染成了绿色。
// 自绘就没这个问题：轨道用实色浅灰，进度用实色主蓝，还能顺手做薄一点。
type thinBar struct {
	widget.BaseWidget
	track, fill *canvas.Rectangle
	value       float64
}

func newThinBar() *thinBar {
	b := &thinBar{
		track: canvas.NewRectangle(cDisBg),
		fill:  canvas.NewRectangle(cPrimary),
	}
	b.ExtendBaseWidget(b)
	return b
}

// SetValue 设置完成度 0~1
func (b *thinBar) SetValue(v float64) {
	if v < 0 {
		v = 0
	}
	if v > 1 {
		v = 1
	}
	b.value = v
	b.Refresh()
}

func (b *thinBar) CreateRenderer() fyne.WidgetRenderer {
	return &thinBarRenderer{b: b}
}

type thinBarRenderer struct{ b *thinBar }

func (r *thinBarRenderer) Layout(size fyne.Size) {
	// 先 track 铺满，再按比例铺 fill（Objects 顺序即绘制顺序，fill 在上）
	r.b.track.Resize(size)
	r.b.fill.Resize(fyne.NewSize(size.Width*float32(r.b.value), size.Height))
}

func (r *thinBarRenderer) MinSize() fyne.Size {
	return fyne.NewSize(100, 8) // 8px 高：够看清、又不抢整行的高度
}

func (r *thinBarRenderer) Refresh() {
	r.Layout(r.b.Size())
	r.b.track.Refresh()
	r.b.fill.Refresh()
}

func (r *thinBarRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.b.track, r.b.fill}
}

func (r *thinBarRenderer) Destroy() {}
