//go:build windows

// 自绘「打印图片」对话框，逐像素对照 Windows 照片查看器（Win7/10 同款）：
//
//	┌ 蓝色横幅：你希望如何打印图片？ ─────────────────────────┐
//	│ 打印机(R):            纸张大小(S):   质量(Q):        (?) │
//	│ [ppdfactory Pro7  ▼]  [A4        ▼]  [600x600   ▼]       │
//	│                        [选择打印机]                       │
//	│      ┌───────────────────┐      ┌─ 绿色版式列表 ─┐        │
//	│      │   页面预览（白底） │      │ 全页照片       │        │
//	│      └───────────────────┘      │ 13×18 厘米 (2) │        │
//	│           第 1 页(共 1 页) ◀ ▶   │ 20×25 厘米 (1) │        │
//	│ 每张图片的份数(C): [1]⊞⊟  ☑适应边框打印(F)   选项… 打印 取消│
//	└──────────────────────────────────────────────────────────┘
//
// 打印链路：EnumPrintersW 列出打印机 → OpenPrinterW + DocumentPropertiesW
// 拿默认 DEVMODE → 按界面选项改 dmPaperSize/dmPrintQuality/dmMediaType/dmCopies
// → 再用 DocumentPropertiesW(DM_IN_BUFFER|DM_OUT_BUFFER) 让驱动校验合并
// → CreateDCW("WINSPOOL", …) 得到打印 DC → 走 printPages 的 GDI 直出。
// 份数写进 DEVMODE 交给驱动复制（单遍送页），避免驱动复制 × 应用循环导致份数翻倍。

package main

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// ---------------------------------------------------------------- 常量

const (
	PRINTER_ENUM_LOCAL       = 2
	PRINTER_ENUM_CONNECTIONS = 4

	// 纸张编号（DEVMODE.dmPaperSize）
	dmPaperA4     = 9
	dmPaperA3     = 8
	dmPaperB5     = 13
	dmPaperLetter = 1
	dmPaperLegal  = 5

	// 质量档（DEVMODE.dmPrintQuality 的负值是标准档位，正值是驱动自定义 dpi）
	dmResHigh   = -4
	dmResMedium = -3
	dmResDraft  = -1

	// 纸张类型（DEVMODE.dmMediaType）
	dmMediaStandard = 1
	dmMediaGlossy   = 3

	// 方向（DEVMODE.dmOrientation）
	dmOrientPortrait  = 1
	dmOrientLandscape = 2

	dmFieldOrientation  = 0x00000001
	dmFieldPaperSize    = 0x00000002
	dmFieldCopies       = 0x00000100
	dmFieldPrintQuality = 0x00000400
	dmFieldMediaType    = 0x00008000

	propDMOutBuffer = 2
	propDMInBuffer  = 8
)

// devmodeW 是 Win64 的 DEVMODEW，总大小 220 字节。
// Go 的自动对齐规则（uint16 后补 2、uint32 后补 4）恰好和 C 的布局一致；
// dmFormName 从偏移 102 开始（非 8 对齐，但 uint16 数组只要求 2 对齐，Go 不会乱插）。
type devmodeW struct {
	dmDeviceName [32]uint16
	dmSpecVersion,
	dmDriverVersion,
	dmSize,
	dmDriverExtra uint16
	dmFields uint32
	dmOrientation,
	dmPaperSize,
	dmPaperLength,
	dmPaperWidth,
	dmScale,
	dmCopies,
	dmDefaultSource,
	dmPrintQuality int16
	dmColor,
	dmDuplex,
	dmYResolution,
	dmTTOption,
	dmCollate int16
	dmFormName  [32]uint16
	dmLogPixels uint16
	dmBitsPerPel,
	dmPelsWidth,
	dmPelsHeight,
	dmNup,
	dmDisplayFrequency,
	dmICMMethod,
	dmICMIntent,
	dmMediaType,
	dmDitherType,
	dmReserved1,
	dmReserved2,
	dmPanningWidth,
	dmPanningHeight uint32
}

// ---------------------------------------------------------------- API

var (
	modWinspool  = syscall.NewLazyDLL("winspool.drv")
	procEnumPrt  = modWinspool.NewProc("EnumPrintersW")
	procOpenPrt  = modWinspool.NewProc("OpenPrinterW")
	procClosePrt = modWinspool.NewProc("ClosePrinterW")
	procDocProp  = modWinspool.NewProc("DocumentPropertiesW")
	procGetDefP  = modWinspool.NewProc("GetDefaultPrinterW")
	procCreateDC = modGdi32.NewProc("CreateDCW")
)

// listPrinters 枚举本机已连接的打印机（含网络连接）。
// 用 Level 4 的 PRINTER_INFO_4W：不需要打开每台打印机，速度最快。
func listPrinters() []string {
	if err := procEnumPrt.Find(); err != nil {
		return nil
	}
	flags := uintptr(PRINTER_ENUM_LOCAL | PRINTER_ENUM_CONNECTIONS)
	var needed, returned uint32
	// 第一遍：拿需要的缓冲区大小
	procEnumPrt.Call(flags, 0, 4, 0, 0,
		uintptr(unsafe.Pointer(&needed)), uintptr(unsafe.Pointer(&returned)))
	if needed == 0 {
		return nil
	}
	buf := make([]byte, needed)
	ret, _, _ := procEnumPrt.Call(flags, 0, 4, uintptr(unsafe.Pointer(&buf[0])),
		uintptr(needed), uintptr(unsafe.Pointer(&needed)),
		uintptr(unsafe.Pointer(&returned)))
	if ret == 0 {
		return nil
	}

	out := make([]string, 0, int(returned))
	for i := uint32(0); i < returned; i++ {
		// PRINTER_INFO_4W（64 位）：pPrinterName @0、pServerName @8、Attributes @16
		rec := buf[i*24 : (i+1)*24]
		namePtr := *(*uintptr)(unsafe.Pointer(&rec[0]))
		if namePtr != 0 {
			if s := utf16ToString(namePtr); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

// defaultPrinter 取系统默认打印机名（没有返回空串）。
func defaultPrinter() string {
	if err := procGetDefP.Find(); err != nil {
		return ""
	}
	var n uint32
	procGetDefP.Call(0, uintptr(unsafe.Pointer(&n)))
	if n == 0 {
		return ""
	}
	buf := make([]uint16, n)
	ret, _, _ := procGetDefP.Call(uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&n)))
	if ret == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

// openPrinterDC 打开打印机并按 opts 应用设置，返回可直接绘制的 DC。
// 传给 opts 的任何一项为 0 表示「保持驱动默认」。
func openPrinterDC(name string, paper, quality, media, orient, copies int) (uintptr, func(), error) {
	name16, keep := utf16ptr(name)
	var h uintptr
	ret, _, _ := procOpenPrt.Call(uintptr(unsafe.Pointer(name16)),
		uintptr(unsafe.Pointer(&h)), 0)
	runtime.KeepAlive(keep)
	if ret == 0 || h == 0 {
		return 0, func() {}, fmt.Errorf("无法连接打印机 %s", name)
	}
	closeAll := func() {
		procClosePrt.Call(h)
	}

	// 取驱动默认 DEVMODE
	sz, _, _ := procDocProp.Call(0, h, uintptr(unsafe.Pointer(name16)), 0, 0, 0)
	if sz == 0 {
		return 0, closeAll, fmt.Errorf("读取打印机设置失败（%s）", name)
	}
	buf := make([]byte, sz)
	dm := (*devmodeW)(unsafe.Pointer(&buf[0]))
	procDocProp.Call(0, h, uintptr(unsafe.Pointer(name16)),
		uintptr(unsafe.Pointer(dm)), 0, propDMOutBuffer)

	if dm.dmSize == 0 {
		dm.dmSize = uint16(unsafe.Sizeof(*dm)) // DEVMODEW 总大小 220
	}
	if dm.dmSpecVersion == 0 {
		dm.dmSpecVersion = 0x0400 // DM_SPECVERSION
	}

	// 按界面选项改字段；改了哪个就把对应 DM_* 标志置上
	if paper != 0 {
		dm.dmPaperSize = int16(paper)
		dm.dmFields |= dmFieldPaperSize
	}
	if orient != 0 {
		dm.dmOrientation = int16(orient)
		dm.dmFields |= dmFieldOrientation
	}
	if quality != 0 {
		dm.dmPrintQuality = int16(quality)
		dm.dmFields |= dmFieldPrintQuality
	}
	if media != 0 {
		dm.dmMediaType = uint32(media)
		dm.dmFields |= dmFieldMediaType
	}
	if copies > 0 {
		dm.dmCopies = int16(copies)
		dm.dmFields |= dmFieldCopies
	}

	// 交给驱动校验合并：它会把改不动的字段纠正回驱动支持的值
	procDocProp.Call(0, h, uintptr(unsafe.Pointer(name16)),
		uintptr(unsafe.Pointer(dm)), uintptr(unsafe.Pointer(dm)),
		propDMInBuffer|propDMOutBuffer)

	dc, _, _ := procCreateDC.Call(uintptr(unsafe.Pointer(wcharPtr("WINSPOOL"))),
		uintptr(unsafe.Pointer(name16)), 0, uintptr(unsafe.Pointer(dm)))
	runtime.KeepAlive(keep)
	if dc == 0 {
		return 0, closeAll, fmt.Errorf("打开打印机设备失败（%s）", name)
	}
	cleanup := func() {
		procDeleteDC.Call(dc)
		procClosePrt.Call(h)
	}
	return dc, cleanup, nil
}

func wcharPtr(s string) *uint16 {
	p, _ := utf16ptr(s)
	return p
}

// ---------------------------------------------------------------- 配色

// printOption 描述一个下拉选项
type printOption struct {
	label string
	value int
}

var (
	// Win7 的照片打印框里纸张只写短名（A4 / A3 …），完整尺寸放在括号外反而撑爆控件
	paperOptions = []printOption{
		{"A4", dmPaperA4},
		{"A3", dmPaperA3},
		{"B5", dmPaperB5},
		{"Letter", dmPaperLetter},
		{"Legal", dmPaperLegal},
	}
	// Win7 原生对话框的质量下拉显示的是具体分辨率（如 600 x 600），
	// 写进 DEVMODE 用正值 dpi；个别驱动不支持时 DocumentPropertiesW 会自动纠正回默认档
	qualityOptions = []printOption{
		{"600 x 600", 600},
		{"1200 x 1200", 1200},
		{"300 x 300", 300},
		{"草稿", dmResDraft},
	}
	mediaOptions = []printOption{
		{"普通纸", dmMediaStandard},
		{"照片纸（光面）", dmMediaGlossy},
	}
	// 纸张方向：原生打印框把它藏在打印机属性里，这里直接摆出来更好用
	orientOptions = []printOption{
		{"纵向", dmOrientPortrait},
		{"横向", dmOrientLandscape},
	}
)

// 版式列表的配色（对应照片查看器的绿色选中条）
var (
	layoutBg    = color.NRGBA{R: 0xE9, G: 0xF4, B: 0xDF, A: 0xFF} // 列表浅绿底
	layoutSelBg = color.NRGBA{R: 0xC3, G: 0xE0, B: 0xA8, A: 0xFF} // 选中项深绿

	dlgBg      = color.NRGBA{R: 0xF0, G: 0xF0, B: 0xF0, A: 0xFF} // 对话框灰底
	bannerBg   = color.NRGBA{R: 0xDD, G: 0xEB, B: 0xF8, A: 0xFF} // 横幅浅蓝
	bannerRim  = color.NRGBA{R: 0xC2, G: 0xD6, B: 0xE8, A: 0xFF} // 横幅下边线
	bannerFg   = color.NRGBA{R: 0x14, G: 0x4B, B: 0x7A, A: 0xFF} // 横幅深蓝字
	navBtnRim  = color.NRGBA{R: 0xB8, G: 0xB8, B: 0xB8, A: 0xFF}
	transClear = color.NRGBA{}
)

// fitImage 把图像等比缩放放进 w×h：contain（留白）或 cover（铺满，超出裁掉）
func fitImage(im image.Image, w, h int, cover bool) *image.RGBA {
	b := im.Bounds()
	s := float64(w) / float64(b.Dx())
	hh := float64(h) / float64(b.Dy())
	if cover {
		if hh > s {
			s = hh
		}
	} else if hh < s {
		s = hh
	}
	return scaleBox(im, s)
}

// composeLayoutPreview 按版式合成第 pageIdx 张纸的预览（白底 A4 比例画布）。
// 与打印端 cellRects 用的是同一套矩形计算，保证所见即所得。
func composeLayoutPreview(imgs []image.Image, l pageLayout, pageIdx int, fit bool) image.Image {
	// 画布比例必须跟着页面走：横向页（3508×2480）如果塞进竖向画布，
	// 会被等比缩到 70% 再居中，看起来就是「横向打印图片变小了」
	W, H := 744, 1052 // A4 纵向预览画布
	if len(imgs) > 0 {
		if b := imgs[0].Bounds(); b.Dx() > b.Dy() {
			W, H = 1052, 744 // A4 横向
		}
	}
	cv := image.NewRGBA(image.Rect(0, 0, W, H))
	draw.Draw(cv, cv.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)

	start := pageIdx * l.perPage
	if start >= len(imgs) {
		return cv
	}
	end := start + l.perPage
	if end > len(imgs) {
		end = len(imgs)
	}
	slice := imgs[start:end]
	rects := cellRects(l, len(slice))
	for j, im := range slice {
		rect := rects[j]
		cx := int(float64(W) * float64(rect[0]))
		cy := int(float64(H) * float64(rect[1]))
		cw := int(float64(W) * float64(rect[2]))
		ch := int(float64(H) * float64(rect[3]))
		scaled := fitImage(im, cw, ch, fit)
		sw, sh := scaled.Bounds().Dx(), scaled.Bounds().Dy()
		draw.Draw(cv, image.Rect(cx+(cw-sw)/2, cy+(ch-sh)/2, cx+(cw+sw)/2, cy+(ch+sh)/2),
			scaled, image.Pt(0, 0), draw.Src)
	}
	return cv
}

// layoutItem 版式列表里的一行：缩略图 + 名称，点一下切换版式
type layoutItem struct {
	widget.BaseWidget
	l     pageLayout
	onTap func()
	bg    *canvas.Rectangle
	thumb *canvas.Image
	lbl   *canvas.Text
}

func newLayoutItem(l pageLayout, thumbSrc image.Image, onTap func()) *layoutItem {
	it := &layoutItem{l: l, onTap: onTap}
	it.ExtendBaseWidget(it)
	it.bg = canvas.NewRectangle(layoutBg)
	it.thumb = canvas.NewImageFromImage(fitImage(thumbSrc, 88, 96, false))
	it.thumb.ScaleMode = canvas.ImageScaleSmooth
	it.lbl = canvas.NewText(l.name, cForeground)
	it.lbl.TextSize = 11
	it.lbl.Alignment = fyne.TextAlignCenter
	return it
}

func (it *layoutItem) Tapped(*fyne.PointEvent) {
	if it.onTap != nil {
		it.onTap()
	}
}

func (it *layoutItem) Cursor() desktop.Cursor { return desktop.PointerCursor }

func (it *layoutItem) SetSelected(on bool) {
	if on {
		it.bg.FillColor = layoutSelBg
	} else {
		it.bg.FillColor = layoutBg
	}
	it.Refresh()
}

func (it *layoutItem) CreateRenderer() fyne.WidgetRenderer {
	// 缩略图外面套一圈白底细边，和原生列表里的小照片一致
	photo := roundedPanel(color.White, navBtnRim,
		container.NewGridWrap(fyne.NewSize(92, 100), it.thumb))
	body := container.NewVBox(container.NewCenter(photo), it.lbl)
	return widget.NewSimpleRenderer(container.NewStack(it.bg, body))
}

// ---------------------------------------------------------------- 对话框

// comboCtl 仿 Win7 组合框。
//
// 直接用 widget.Button 来当外观：本机 Fyne 的 Rectangle 描边渲染不可靠
// （自绘边框会缺边、整块消失），而 Button 自带的白底 + 圆角边框渲染是正常的，
// 正好也是「白底方框 + 右侧箭头」的原生组合框观感。
// 状态（当前值 / 选项表）由 comboCtl 自己持有，点击按钮弹出 PopUpMenu。
type comboCtl struct {
	options   []string
	selected  string
	onChanged func(string)
	btn       *widget.Button
}

func newComboCtl(options []string, sel string, onChanged func(string)) *comboCtl {
	c := &comboCtl{options: options, selected: sel, onChanged: onChanged}
	c.btn = widget.NewButtonWithIcon("", theme.MenuDropDownIcon(), nil)
	c.btn.Alignment = widget.ButtonAlignLeading
	c.btn.IconPlacement = widget.ButtonIconTrailingText
	c.btn.OnTapped = func() {
		items := make([]*fyne.MenuItem, 0, len(c.options))
		for _, o := range c.options {
			oo := o
			items = append(items, fyne.NewMenuItem(oo, func() {
				c.SetSelected(oo)
				if c.onChanged != nil {
					c.onChanged(oo)
				}
			}))
		}
		pop := widget.NewPopUpMenu(fyne.NewMenu("", items...),
			fyne.CurrentApp().Driver().CanvasForObject(c.btn))
		pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(c.btn)
		pop.ShowAtPosition(fyne.NewPos(pos.X, pos.Y+c.btn.Size().Height))
	}
	c.SetSelected(sel)
	return c
}

func (c *comboCtl) SetSelected(s string) {
	c.selected = s
	c.btn.SetText(s)
}

// CanvasObject 返回要放进布局的那个控件
func (c *comboCtl) CanvasObject() fyne.CanvasObject { return c.btn }

// optRow 一列「标签 + 下拉」。
// 宽度只卡在下拉上（按钮高度不压），否则按钮会被压扁、文字溢出边框。
func optRow(name string, c fyne.CanvasObject, w float32) fyne.CanvasObject {
	l := widget.NewLabel(name)
	return container.NewVBox(
		container.NewPadded(l),
		container.NewGridWrap(fyne.NewSize(w, 38), c),
	)
}

// linkLabel 蓝字链接（“选项…”）
func linkLabel(text string, onTap func()) fyne.CanvasObject {
	t := canvas.NewText(text, cPrimary)
	t.TextSize = 12.5
	t.TextStyle = fyne.TextStyle{Underline: true}
	la := &linkArea{text: t, onTap: onTap}
	la.ExtendBaseWidget(la)
	return la
}

type linkArea struct {
	widget.BaseWidget
	text  *canvas.Text
	onTap func()
}

func (l *linkArea) Tapped(*fyne.PointEvent) {
	if l.onTap != nil {
		l.onTap()
	}
}

func (l *linkArea) Cursor() desktop.Cursor { return desktop.PointerCursor }

func (l *linkArea) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(l.text)
}

// helpCircle 原生打印框右上角的蓝色圆形问号
type helpCircle struct {
	widget.BaseWidget
	onTap func()
}

func newHelpCircle(onTap func()) *helpCircle {
	h := &helpCircle{onTap: onTap}
	h.ExtendBaseWidget(h)
	return h
}

func (h *helpCircle) Tapped(*fyne.PointEvent) {
	if h.onTap != nil {
		h.onTap()
	}
}

func (h *helpCircle) Cursor() desktop.Cursor { return desktop.PointerCursor }

func (h *helpCircle) CreateRenderer() fyne.WidgetRenderer {
	ball := canvas.NewCircle(cPrimary)
	q := canvas.NewText("?", color.White)
	q.TextSize = 12
	q.TextStyle = fyne.TextStyle{Bold: true}
	q.Alignment = fyne.TextAlignCenter
	return widget.NewSimpleRenderer(container.NewCenter(container.NewStack(
		container.NewGridWrap(fyne.NewSize(21, 21), ball),
		container.NewGridWrap(fyne.NewSize(21, 21), q),
	)))
}

// showPrintDialog 弹出仿 Windows 照片查看器「打印图片」的对话框并完成打印。
// imgs 是已排版的 A4 成品页（预览窗口直接用 buildAllPages 的结果）。
func (g *guiApp) showPrintDialog(imgs []image.Image, docName string) (string, error) {
	if len(imgs) == 0 {
		return "", fmt.Errorf("没有可打印的页面")
	}
	printers := listPrinters()
	if len(printers) == 0 {
		return "", fmt.Errorf("没有检测到可用打印机，请先在系统中添加")
	}

	dlg := fyne.CurrentApp().NewWindow("打印图片")

	// ---- 顶部蓝色横幅 ----
	banner := canvas.NewRectangle(bannerBg)
	bannerLine := canvas.NewRectangle(bannerRim)
	bannerLine.SetMinSize(fyne.NewSize(1, 1))
	bannerText := canvas.NewText("你希望如何打印图片？", bannerFg)
	bannerText.TextSize = 15
	bannerText.TextStyle = fyne.TextStyle{Bold: true}
	bannerPad := canvas.NewRectangle(transClear)
	bannerPad.SetMinSize(fyne.NewSize(6, 46))
	head := container.NewStack(banner, bannerPad,
		container.NewBorder(nil, bannerLine, container.NewPadded(bannerText), nil, bannerPad))

	// 前向声明：下拉切换 / 翻页 / 勾选都要触发预览刷新，而它定义在后面
	var refreshPreview func()

	// 横向页面按需合成（3508×2480，比较重），只在第一次切到横向时算一遍
	var landPages []image.Image
	getPages := func(land bool) []image.Image {
		if !land {
			return imgs
		}
		if landPages == nil {
			if ps, err := g.buildPages(true); err == nil {
				landPages = ps
			}
		}
		if landPages == nil {
			return imgs
		}
		return landPages
	}

	// ---- 下拉：打印机 / 纸张大小 / 质量 / 方向 ----
	selPrinter := newComboCtl(printers, printers[0], nil)

	optLabels := func(opts []printOption) []string {
		labels := make([]string, len(opts))
		for i, o := range opts {
			labels[i] = o.label
		}
		return labels
	}
	selPaper := newComboCtl(optLabels(paperOptions), paperOptions[0].label, nil)
	selQuality := newComboCtl(optLabels(qualityOptions), qualityOptions[0].label, nil) // 默认 600 x 600，与 Win7 原生一致

	// 方向切换要立刻重画预览（横向时整页旋转 90°）
	selOrient := newComboCtl(optLabels(orientOptions), orientOptions[0].label, func(string) {
		if refreshPreview != nil {
			refreshPreview()
		}
	})
	if os.Getenv("IDM_PRINTLAND") != "" { // 调试：外观自检时直接打开横向
		selOrient.SetSelected(orientOptions[1].label)
	}

	printerCol := optRow("打印机(R):", selPrinter.CanvasObject(), 210)
	paperCol := optRow("纸张大小(S):", selPaper.CanvasObject(), 118)
	qualCol := optRow("质量(Q):", selQuality.CanvasObject(), 128)
	orientCol := optRow("方向(O):", selOrient.CanvasObject(), 104)

	// 右上角的蓝色圆形「?」，点开看用法（原生打印框同位置）
	var helpCircleW *helpCircle
	helpCircleW = newHelpCircle(func() {
		pop := widget.NewPopUpMenu(fyne.NewMenu("",
			fyne.NewMenuItem("· 左侧是实际打印效果预览", nil),
			fyne.NewMenuItem("· 右侧可选单页 / 双联版式", nil),
			fyne.NewMenuItem("· 「适应边框打印」会把照片铺满整张纸", nil),
		), dlg.Canvas())
		pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(helpCircleW)
		pop.ShowAtPosition(fyne.NewPos(pos.X-200, pos.Y+26))
	})
	helpBox := container.NewGridWrap(fyne.NewSize(30, 30), helpCircleW)

	gap := func(w float32) fyne.CanvasObject {
		r := canvas.NewRectangle(transClear)
		r.SetMinSize(fyne.NewSize(w, 1))
		return r
	}
	selectRow := container.NewBorder(nil, nil,
		container.NewHBox(printerCol, gap(8), paperCol, gap(8), qualCol, gap(8), orientCol),
		container.NewCenter(helpBox))

	// ---- 中部：左预览 + 右版式列表 ----
	curLayout := 0
	curPage := 0

	// 纵向 / 横向各准备一张画布：A4 是 210×297，横向时纸张比例反过来，
	// 用一个固定框会把页面缩得很小，所以按方向切换不同尺寸的框
	newPrev := func() *canvas.Image {
		p := canvas.NewImageFromImage(nil)
		p.FillMode = canvas.ImageFillContain
		p.ScaleMode = canvas.ImageScaleSmooth
		return p
	}
	prevP, prevL := newPrev(), newPrev()
	boxP := container.NewGridWrap(fyne.NewSize(250, 354),
		roundedPanel(color.White, navBtnRim, container.NewPadded(prevP)))
	boxL := container.NewGridWrap(fyne.NewSize(354, 250),
		roundedPanel(color.White, navBtnRim, container.NewPadded(prevL)))
	boxL.Hide()
	previewBox := container.NewStack(boxP, boxL)

	// 「选择打印机」小按钮（原生在纸张大小下方、预览区右上方）
	var pickBtn *widget.Button
	pickBtn = widget.NewButton("选择打印机", func() {
		items := make([]*fyne.MenuItem, 0, len(printers))
		for _, p := range printers {
			pp := p
			items = append(items, fyne.NewMenuItem(pp, func() {
				selPrinter.SetSelected(pp)
			}))
		}
		pop := widget.NewPopUpMenu(fyne.NewMenu("", items...), dlg.Canvas())
		pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(pickBtn)
		pop.ShowAtPosition(fyne.NewPos(pos.X, pos.Y+pickBtn.Size().Height))
	})
	pickBtn.Importance = widget.MediumImportance

	pageLbl := widget.NewLabel("")
	navPrev := widget.NewButtonWithIcon("", theme.NavigateBackIcon(), func() {
		if curPage > 0 {
			curPage--
			refreshPreview()
		}
	})
	navPrev.Importance = widget.LowImportance
	navNext := widget.NewButtonWithIcon("", theme.NavigateNextIcon(), func() {
		if l := pageLayouts[curLayout]; curPage < outPageCount(l, len(imgs))-1 {
			curPage++
			refreshPreview()
		}
	})
	navNext.Importance = widget.LowImportance

	navRow := container.NewHBox(pageLbl,
		container.NewGridWrap(fyne.NewSize(30, 26), navPrev),
		container.NewGridWrap(fyne.NewSize(30, 26), navNext))

	previewCol := container.NewVBox(
		container.NewHBox(layout.NewSpacer(), pickBtn, gap(10)),
		container.NewCenter(previewBox),
		container.NewCenter(navRow),
	)

	layoutItems := make([]*layoutItem, len(pageLayouts))
	listBox := container.NewVBox()
	for i, l := range pageLayouts {
		idx := i
		it := newLayoutItem(l, imgs[0], func() {
			curLayout = idx
			curPage = 0
			refreshPreview()
		})
		layoutItems[i] = it
		listBox.Add(it)
	}
	// 版式多了可以滚，和原生右侧竖条一致
	listPanel := container.NewVScroll(roundedPanel(layoutBg, navBtnRim,
		container.NewPadded(listBox)))
	listPanel.SetMinSize(fyne.NewSize(146, 300))

	// ---- 底部：份数（带上下按钮，原生是 UpDown 数字框）----
	// 不用 Validator：它会让输入框右侧多出一个 ✓ 提交图标，
	// 直接在 OnChanged 里过滤非数字更干净
	copiesEntry := widget.NewEntry()
	copiesEntry.SetText("1")
	copiesEntry.OnChanged = func(s string) {
		clean := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, s)
		if clean != s {
			copiesEntry.SetText(clean)
		}
	}
	bumpCopies := func(d int) {
		n := 1
		fmt.Sscanf(strings.TrimSpace(copiesEntry.Text), "%d", &n)
		n += d
		if n < 1 {
			n = 1
		}
		if n > 99 {
			n = 99
		}
		copiesEntry.SetText(strconv.Itoa(n))
	}
	spin := container.NewVBox(
		container.NewGridWrap(fyne.NewSize(24, 18),
			widget.NewButtonWithIcon("", theme.ContentAddIcon(), func() { bumpCopies(1) })),
		container.NewGridWrap(fyne.NewSize(24, 18),
			widget.NewButtonWithIcon("", theme.ContentRemoveIcon(), func() { bumpCopies(-1) })),
	)
	copiesSpin := container.NewHBox(container.NewGridWrap(fyne.NewSize(58, 36), copiesEntry), spin)

	chkFit := widget.NewCheck("适应边框打印(F)", func(bool) { refreshPreview() })
	chkFit.SetChecked(false)

	tip := widget.NewLabel("")
	tip.Wrapping = fyne.TextWrapWord
	// 没有状态文字时把提示行藏起来，把高度让给右侧版式列表
	setTip := func(msg string) {
		tip.SetText(msg)
		if msg == "" {
			tip.Hide()
		} else {
			tip.Show()
		}
	}
	setTip("")

	lookup := func(opts []printOption, label string) int {
		for _, o := range opts {
			if o.label == label {
				return o.value
			}
		}
		return 0
	}

	// 预览随版式/页码/适应边框刷新；列表同步高亮
	refreshPreview = func() {
		l := pageLayouts[curLayout]
		sheets := outPageCount(l, len(imgs))
		if curPage >= sheets {
			curPage = sheets - 1
		}
		if curPage < 0 {
			curPage = 0
		}
		land := selOrient.selected == orientOptions[1].label
		page := composeLayoutPreview(getPages(land), l, curPage, chkFit.Checked)
		if land {
			prevL.Image = page
			prevL.Refresh()
			boxP.Hide()
			boxL.Show()
		} else {
			prevP.Image = page
			prevP.Refresh()
			boxL.Hide()
			boxP.Show()
		}
		pageLbl.SetText(fmt.Sprintf("第 %d 页(共 %d 页)", curPage+1, sheets))
		for i, it := range layoutItems {
			it.SetSelected(i == curLayout)
		}
	}
	refreshPreview()

	// 「选项…」：原生这里放纸张类型等驱动选项，这里给出纸张类型的快捷切换
	// （先声明后赋值，闭包里要拿它自己的绝对位置）
	var optLink fyne.CanvasObject
	optLink = linkLabel("选项…", func() {
		items := make([]*fyne.MenuItem, 0, len(mediaOptions))
		for _, o := range mediaOptions {
			oo := o
			items = append(items, fyne.NewMenuItem(oo.label, func() {
				setTip("纸张类型：" + oo.label)
			}))
		}
		pop := widget.NewPopUpMenu(fyne.NewMenu("纸张类型", items...), dlg.Canvas())
		pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(optLink)
		pop.ShowAtPosition(fyne.NewPos(pos.X-60, pos.Y-pop.Size().Height-4))
	})

	// 先声明再赋值：按钮自己的回调里要 Disable/Enable 自己，
	// 而短变量声明（:=）的作用域从语句末尾才开始，闭包里直接引用会报 undefined
	var btnPrint *widget.Button
	btnPrint = widget.NewButton("打印(P)", func() {
		if _, err := g.buildAllPages(); err != nil {
			setTip(err.Error())
			return
		}
		copies := 1
		if n, e := fmt.Sscanf(strings.TrimSpace(copiesEntry.Text), "%d", &copies); e != nil || n != 1 || copies < 1 {
			copies = 1
		}
		if copies > 99 {
			copies = 99
		}
		printer := selPrinter.selected
		if printer == "" {
			setTip("请选择打印机")
			return
		}
		btnPrint.Disable()
		setTip("正在发送到打印机…")
		go func() {
			landscape := selOrient.selected == orientOptions[1].label
			send := getPages(landscape)
			dc, cleanup, err := openPrinterDC(printer,
				lookup(paperOptions, selPaper.selected),
				lookup(qualityOptions, selQuality.selected),
				0, // 纸张类型保持驱动默认（在「选项…」里改）
				lookup(orientOptions, selOrient.selected),
				copies)
			if err != nil {
				fyne.DoAndWait(func() { setTip(err.Error()); btnPrint.Enable() })
				return
			}
			note := ""
			if landscape && !dcIsLandscape(dc) {
				// 驱动没接受横向设置：退回纵向页面，至少保证打印尺寸正确
				send = imgs
				note = "（打印机未接受横向，已按纵向输出）"
			}
			msg, perr := printPages(dc, send, docName, pageLayouts[curLayout], chkFit.Checked, copies)
			msg += note
			cleanup()
			fyne.DoAndWait(func() {
				setTip(msg)
				btnPrint.Enable()
				if perr == nil {
					// 记住这台打印机，下次默认选它
					fyne.CurrentApp().Preferences().SetString("lastPrinter", printer)
				}
			})
		}()
	})
	btnPrint.Importance = widget.MediumImportance

	btnCancel := widget.NewButton("取消", func() { dlg.Close() })

	// 记住的打印机优先，其次系统默认打印机
	prefer := fyne.CurrentApp().Preferences().StringWithFallback("lastPrinter", "")
	if prefer == "" {
		prefer = defaultPrinter()
	}
	if prefer != "" {
		for _, p := range printers {
			if p == prefer {
				selPrinter.SetSelected(prefer)
				break
			}
		}
	}

	footLeft := container.NewHBox(
		widget.NewLabel("每张图片的份数(C):"), copiesSpin, gap(16), chkFit)
	footRight := container.NewHBox(optLink, gap(18), btnPrint, btnCancel)
	foot := container.NewBorder(nil, nil, footLeft, footRight)

	// 预览行吃掉剩余高度，横幅/下拉/底部固定；右侧绿色版式列表顶满整列
	// 左栏用固定宽度把预览列框住，这样「选择打印机」才会贴着预览区右上角，
	// 而不是被拉到整行最右边
	leftCol := container.NewGridWrap(fyne.NewSize(372, 440), container.NewPadded(previewCol))
	center := container.NewBorder(container.NewPadded(selectRow), nil,
		nil, container.NewPadded(listPanel), container.NewCenter(leftCol))

	// 用 Border 让中间区吃掉剩余高度，横幅与底栏固定 —— 否则 VBox 只给最小高度，
	// 版式列表会被截掉一截、底部还会空出一大块
	bottom := container.NewVBox(
		container.NewPadded(tip),
		widget.NewSeparator(),
		container.NewPadded(foot),
	)
	content := container.NewStack(canvas.NewRectangle(dlgBg),
		container.NewBorder(head, bottom, nil, nil, center))
	dlg.SetContent(content)
	dlg.Resize(fyne.NewSize(772, 800))
	dlg.SetOnClosed(func() { g.printDlgWin = nil })
	g.printDlgWin = dlg
	dlg.Show()
	centerInWorkArea(dlg.Title())

	return "打印对话框已打开", nil
}
