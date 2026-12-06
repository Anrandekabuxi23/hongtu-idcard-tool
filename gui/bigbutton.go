//go:build windows

// 大号「预览 A4」按钮。
//
// 主操作按钮和普通工具按钮一样大，用户要求把它放大一倍；
// widget.Button 的字号和内边距都来自主题，硬撑尺寸只会让文字孤零零居中，
// 所以自己画：实色蓝底 + 大字号 + 手型光标，hover/按下换底色。

package main

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
)

const (
	bigBtnText = 20 // 正常按钮约 14px，主按钮放大到 20px
	bigBtnIcon = float32(26)
)

type bigButton struct {
	widget.BaseWidget
	text  string
	icon  fyne.Resource
	onTap func()

	enabled bool

	bg  *canvas.Rectangle
	ico *canvas.Image
	lbl *canvas.Text
}

func newBigButton(text string, icon fyne.Resource, onTap func()) *bigButton {
	b := &bigButton{text: text, icon: icon, onTap: onTap, enabled: true}
	b.ExtendBaseWidget(b)
	b.bg = canvas.NewRectangle(cPrimary)
	b.ico = canvas.NewImageFromResource(icon)
	b.lbl = canvas.NewText(text, cOnPrimary)
	b.lbl.TextSize = bigBtnText
	b.lbl.TextStyle = fyne.TextStyle{Bold: true}
	return b
}

func (b *bigButton) Tapped(*fyne.PointEvent) {
	if b.enabled && b.onTap != nil {
		b.onTap()
	}
}

func (b *bigButton) Cursor() desktop.Cursor {
	if b.enabled {
		return desktop.PointerCursor
	}
	return desktop.DefaultCursor
}

func (b *bigButton) MouseIn(*fyne.PointEvent) {
	if b.enabled {
		b.bg.FillColor = cPriHover
		b.bg.Refresh()
	}
}

func (b *bigButton) MouseOut() {
	b.paint()
}

func (b *bigButton) SetEnabled(on bool) {
	if b.enabled == on {
		return
	}
	b.enabled = on
	b.paint()
}

func (b *bigButton) paint() {
	switch {
	case !b.enabled:
		b.bg.FillColor = cDisabled
		b.lbl.Color = mixColor(cOnPrimary, cDisabled, 0.6)
	default:
		b.bg.FillColor = cPrimary
		b.lbl.Color = cOnPrimary
	}
	b.bg.Refresh()
	b.lbl.Refresh()
}

func (b *bigButton) CreateRenderer() fyne.WidgetRenderer {
	// theme 图标的 MinSize 是图片固有像素尺寸，直接放进 HBox 会撑爆按钮，
	// 用 GridWrap 钉死成 26×26
	ico := container.NewGridWrap(fyne.NewSize(bigBtnIcon, bigBtnIcon), b.ico)
	row := container.NewHBox(ico, b.lbl)
	return widget.NewSimpleRenderer(container.NewStack(b.bg, container.NewCenter(row)))
}
