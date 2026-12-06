// 边框渲染对照实验：确认 Fyne 的 Rectangle.StrokeColor 在不同 CornerRadius/宽度下的实际颜色。
package main

import (
	"image/png"
	"os"
	"time"
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

func mk(label string, stroke color.Color, radius float32, w float32) fyne.CanvasObject {
	r := canvas.NewRectangle(color.White)
	r.CornerRadius = radius
	r.StrokeWidth = w
	r.StrokeColor = stroke
	return container.NewVBox(widget.NewLabel(label), container.NewGridWrap(fyne.NewSize(220, 80), r))
}

func main() {
	a := app.NewWithID("stroketest")
	w := a.NewWindow("stroke test")
	w.Resize(fyne.NewSize(760, 560))

	w.SetContent(container.NewVBox(
		mk("仅填充 r=8 无描边", color.White, 8, 0),
		mk("仅填充 r=8 浅蓝", color.NRGBA{R: 0xE8, G: 0xF1, B: 0xFB, A: 0xFF}, 8, 0),
		mk("描边 r=8 w=1 灰", color.NRGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0xFF}, 8, 1),
		mk("描边 r=0 w=1 灰", color.NRGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0xFF}, 0, 1),
		mk("描边 r=8 w=3 灰", color.NRGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0xFF}, 8, 3),
	))

	// 只截自己的窗口（Canvas.Capture），绝不抓整个屏幕
	go func() {
		for i := 0; i < 40; i++ {
			fyne.DoAndWait(func() {
				img := w.Canvas().Capture()
				if img == nil {
					return
				}
				f, err := os.Create(os.Args[1])
				if err != nil {
					return
				}
				defer f.Close()
				_ = png.Encode(f, img)
			})
			if fi, err := os.Stat(os.Args[1]); err == nil && fi.Size() > 1000 {
				os.Exit(0)
			}
			time.Sleep(250 * time.Millisecond)
		}
		os.Exit(0)
	}()
	w.ShowAndRun()
}
