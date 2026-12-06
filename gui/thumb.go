//go:build windows

// 可点击的 A4 缩略图，用于预览窗口底部的「全部页」条。
//
// canvas.Image 不支持点击；widget.Button 又没法自由控制图片尺寸，
// 所以这里实现一个最小的 Tappable 控件（只需 Tapped + CreateRenderer）。

package main

import (
	"image"
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
)

// thumbW / thumbH 单张缩略图尺寸（保持 A4 的 1:1.414 比例）。
// 尺寸刻意取小：缩略条每长高 1px，上方的 A4 纸张就得短 1px。
// 104×147 时整条要占 240px，缩到 88×124 后省下的高度全部还给纸张。
const (
	thumbW = 88
	thumbH = 124
)

type thumbView struct {
	widget.BaseWidget
	img     image.Image
	caption string
	onTap   func()
	border  *canvas.Rectangle
}

func newThumbView(im image.Image, caption string, onTap func()) *thumbView {
	t := &thumbView{img: im, caption: caption, onTap: onTap}
	t.ExtendBaseWidget(t)
	return t
}

// Tapped 点一下就把这一页切到上方的大图
func (t *thumbView) Tapped(*fyne.PointEvent) {
	if t.onTap != nil {
		t.onTap()
	}
}

// Cursor 让鼠标移上去变成手型，暗示可以点
func (t *thumbView) Cursor() desktop.Cursor { return desktop.PointerCursor }

func (t *thumbView) CreateRenderer() fyne.WidgetRenderer {
	ci := canvas.NewImageFromImage(t.img)
	ci.FillMode = canvas.ImageFillContain
	ci.ScaleMode = canvas.ImageScaleSmooth

	t.border = canvas.NewRectangle(color.White)
	t.border.StrokeWidth = 1
	t.border.StrokeColor = cBorder

	sheet := container.NewStack(t.border,
		container.NewGridWrap(fyne.NewSize(thumbW, thumbH), ci))

	cap := canvas.NewText(t.caption, cSecondary)
	cap.TextSize = 11
	cap.Alignment = fyne.TextAlignCenter

	return widget.NewSimpleRenderer(container.NewVBox(sheet, cap))
}

// SetSelected 高亮/取消高亮当前选中页
func (t *thumbView) SetSelected(on bool) {
	if t.border == nil {
		return
	}
	if on {
		t.border.StrokeWidth = 2
		t.border.StrokeColor = cPrimary
	} else {
		t.border.StrokeWidth = 1
		t.border.StrokeColor = cBorder
	}
	t.border.Refresh()
}
