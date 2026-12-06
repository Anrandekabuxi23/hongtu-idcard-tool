//go:build windows

// A4 排版预览窗口：先看到成品（可翻页看全部），再决定导出 JPG / PNG / PDF / 直接打印。

package main

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"idcardmerge/detect"
	"idcardmerge/imgproc"
)

// 预览画布宽度。高度按 A4 比例自动算出。
// 关键：预览**不**用成品的 2480×3508，否则每拖一下滑条都要重建并上传 870 万像素的纹理，
// 这正是「自动亮度/对比度很卡」的根因。
const previewW = 520

// previewScale 已废弃：卡片缩放比例必须跟随实际预览画布宽度（bigW/A4W），
// 写死成 previewW 的比例会在纸张自适应变窄后让证件显得偏大、预览变形。

// maxGap 上下间距可调上限。A4 高 3508、两张卡共 1276，
// 放到 1500 已远超「两张撑满一页」的需要，留足自由度。
const maxGap = 1500

// defaultGap 上下两张的默认间距（像素）
const defaultGap = 150

// previewH 纸张的「理想」显示高度 = previewW 宽度对应的 A4 高度。
// 实际显示尺寸会在开窗口时按屏幕可用高度往下调，屏幕小/页多时自动缩小，
// 保证整窗连同底部的导出/打印按钮一起落在屏幕内。
const previewH = previewW * detect.A4H / detect.A4W

// minPaperH 纸张缩到最小时的高度。再小就看不清排版效果了，
// 到这个下限后宁可让右侧设置区内部滚动，也不继续压纸张。
const minPaperH = 330

// paperWOf 由高度按 A4 比例反算宽度（保持 1:1.414 不变形）
func paperWOf(h int) int { return h * detect.A4W / detect.A4H }

// 导出格式过滤器
var (
	filterJPG = []fileFilter{{"JPEG 图片（*.jpg）", "*.jpg"}, {"所有文件", "*.*"}}
	filterPNG = []fileFilter{{"PNG 图片（*.png）", "*.png"}, {"所有文件", "*.*"}}
	filterPDF = []fileFilter{{"PDF 文档（*.pdf）", "*.pdf"}, {"所有文件", "*.*"}}
)

var errNoCard = errors.New("没有可预览的证件")

// ---------------------------------------------------------------- 合成

// enhancedPage 返回第 pi 页按显示顺序排好的、已应用画质的卡片图（原始分辨率）。
//
// 顺序规则：
//   - 一页内正好一正一反 → 按设置决定谁在上（默认正面在上）；
//   - 其余情况（同为正面、同为反面、面别未知、只有一张）→ 一律保持导入顺序，
//     因为这时没有「正反面」可言，按用户拖入的先后排才符合预期。
func (g *guiApp) enhancedPage(pi int) []image.Image {
	src := g.pages[pi].cards
	out := make([]image.Image, 0, len(src))

	if len(src) == 2 &&
		src[0].side != detect.SideUnknown && src[1].side != detect.SideUnknown &&
		src[0].side != src[1].side {
		first, second := src[0], src[1]
		top := detect.SideFront
		if g.backFirst {
			top = detect.SideBack
		}
		if first.side != top {
			first, second = second, first
		}
		out = append(out, imgproc.Apply(first.img, g.pp), imgproc.Apply(second.img, g.pp))
		return out
	}
	for _, c := range src {
		out = append(out, imgproc.Apply(c.img, g.pp))
	}
	return out
}

// buildAllPages 生成全部成品页（标准 A4 分辨率），供导出与打印使用。
func (g *guiApp) buildAllPages() ([]image.Image, error) {
	return g.buildPages(false)
}

// buildPages 按纸张方向生成成品页：纵向 A4 上下排布，横向 A4 左右并排。
func (g *guiApp) buildPages(landscape bool) ([]image.Image, error) {
	if g.totalCards() == 0 {
		return nil, errNoCard
	}
	out := make([]image.Image, 0, len(g.pages))
	for pi := range g.pages {
		page := detect.ComposeA4Multi(g.enhancedPage(pi), g.gap)
		if landscape {
			// 横向：把排好的纵向 A4 整页顺时针转 90°，纸和内容一起转
			page = detect.Rotate90CW(page)
		}
		out = append(out, page)
	}
	return out, nil
}

// exportAllTo 把每一页写成「序号_姓名.jpg」到指定目录，返回文件名列表。
// 识别不到姓名时退回纯序号（001.jpg），不让导出失败。
func (g *guiApp) exportAllTo(folder string) ([]string, error) {
	pages, err := g.buildAllPages()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(pages))
	for i, im := range pages {
		data, e := encodeJPEG(im, 92)
		if e != nil {
			return names, fmt.Errorf("JPG 编码失败：%w", e)
		}
		name := fmt.Sprintf("%03d.jpg", i+1)
		if who := safeFileName(g.pageName(i)); who != "" {
			name = fmt.Sprintf("%03d_%s.jpg", i+1, who)
		}
		if e := writeFile(filepath.Join(folder, name), data); e != nil {
			return names, fmt.Errorf("保存失败：%w", e)
		}
		names = append(names, name)
	}
	return names, nil
}

// pageName 取某一页的姓名：优先人像面（SideFront）识别到的名字。
// 一页里通常就是同一个人的正反面，取不到时返回空串。
func (g *guiApp) pageName(pi int) string {
	if pi < 0 || pi >= len(g.pages) {
		return ""
	}
	fallback := ""
	for _, c := range g.pages[pi].cards {
		if c.name == "" {
			continue
		}
		if c.side == detect.SideFront {
			return c.name
		}
		if fallback == "" {
			fallback = c.name
		}
	}
	return fallback
}

// safeFileName 把姓名清洗成合法文件名：
// 去掉 Windows 非法字符、开头的点和空格，长度限制 30 个字符。
func safeFileName(name string) string {
	bad := `\\/:*?"<>|`
	clean := strings.Map(func(r rune) rune {
		if strings.ContainsRune(bad, r) {
			return -1
		}
		return r
	}, name)
	clean = strings.TrimSpace(strings.Trim(clean, ". "))
	rs := []rune(clean)
	if len(rs) > 30 {
		clean = string(rs[:30])
	}
	return clean
}

// scaleBox 面积平均降采样。
//
// 预览要把 1012×638 的卡片缩到约 1/5。若用双线性/双三次直接抽样，会漏掉大部分源像素，
// 产生锯齿与摩尔纹，看起来像画质被算法弄坏了——所以按目标像素对应的源区块取平均。
func scaleBox(src image.Image, scale float64) *image.RGBA {
	b := src.Bounds()
	if scale >= 1 {
		dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
		for y := 0; y < b.Dy(); y++ {
			for x := 0; x < b.Dx(); x++ {
				r, g, bb, a := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
				i := (y*b.Dx() + x) * 4
				dst.Pix[i+0] = byte(r >> 8)
				dst.Pix[i+1] = byte(g >> 8)
				dst.Pix[i+2] = byte(bb >> 8)
				dst.Pix[i+3] = byte(a >> 8)
			}
		}
		return dst
	}
	dw := int(float64(b.Dx())*scale + 0.5)
	dh := int(float64(b.Dy())*scale + 0.5)
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		y0 := b.Min.Y + int(float64(y)/scale)
		y1 := b.Min.Y + int(float64(y+1)/scale)
		if y1 <= y0 {
			y1 = y0 + 1
		}
		if y1 > b.Max.Y {
			y1 = b.Max.Y
		}
		for x := 0; x < dw; x++ {
			x0 := b.Min.X + int(float64(x)/scale)
			x1 := b.Min.X + int(float64(x+1)/scale)
			if x1 <= x0 {
				x1 = x0 + 1
			}
			if x1 > b.Max.X {
				x1 = b.Max.X
			}
			// 带 alpha 一起平均（RGBA 是预乘格式，直接平均就是正确结果），
			// 这样证件圆角处的透明像素不会把边角染灰
			var r, gg, bb, aa, n uint32
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					cr, cg, cb, ca := src.At(sx, sy).RGBA()
					r += cr
					gg += cg
					bb += cb
					aa += ca
					n++
				}
			}
			if n == 0 {
				n = 1
			}
			i := (y*dw + x) * 4
			dst.Pix[i+0] = byte(r / n >> 8)
			dst.Pix[i+1] = byte(gg / n >> 8)
			dst.Pix[i+2] = byte(bb / n >> 8)
			dst.Pix[i+3] = byte(aa / n >> 8)
		}
	}
	return dst
}

// ---------------------------------------------------------------- 预览窗口

func (g *guiApp) showPreview() {
	if g.totalCards() == 0 {
		g.status.SetText(errNoCard.Error())
		return
	}

	// 预览窗口已开着就直接激活，避免点一次开一个新窗口
	if g.previewWin != nil {
		g.previewWin.RequestFocus()
		return
	}

	total := len(g.pages)
	cur := 0

	pw := fyne.CurrentApp().NewWindow("A4 排版预览 · " + appName)
	pw.SetOnClosed(func() { g.previewWin = nil })
	g.previewWin = pw

	// ---- 画质结果缓存 ----
	// 画质参数与页面结构没变时不必重跑 imgproc.Apply（自动色阶 + USM 是重活），
	// 拖间距滑条只重新排版即可 —— 这是解决卡顿的第二把钥匙。
	var cacheSig string
	var cachePrev [][]image.Image

	// 大图尺寸先给理想值，等算完屏幕可用高度再下调。
	// composePrev 通过闭包读 bigW/bigScale，改完值调一次 refreshAll 就全生效。
	bigW := previewW
	bigScale := float64(bigW) / float64(detect.A4W)

	refreshCache := func() {
		// 指纹里必须带上 bigW：卡片缩放比例跟着预览画布宽度走，
		// 否则纸张自适应变窄（520→354）后卡片还按老比例缩，
		// 画出来比真实排版偏大一截，整个预览看起来就是「变形」的。
		// 卡片必须始终占 A4 宽度的 1012/2480 ≈ 40.8%，和成品完全一致。
		sig := g.pp.Sig() + "|" + g.pagesSig() + fmt.Sprintf("|%v|%d", g.backFirst, bigW)
		if cachePrev != nil && sig == cacheSig {
			return
		}
		cachePrev = make([][]image.Image, len(g.pages))
		for pi := range g.pages {
			full := g.enhancedPage(pi)
			prev := make([]image.Image, len(full))
			for i, im := range full {
				prev[i] = scaleBox(im, bigScale)
			}
			cachePrev[pi] = prev
		}
		cacheSig = sig
	}
	refreshCache()

	composePrev := func(pi int) image.Image {
		return detect.ComposeA4Scaled(cachePrev[pi], int(float64(g.gap)*bigScale), bigW)
	}

	// ---- 纸张 ----
	img := canvas.NewImageFromImage(composePrev(0))
	img.FillMode = canvas.ImageFillContain
	img.ScaleMode = canvas.ImageScaleSmooth

	bg := canvas.NewRectangle(color.White)
	bg.StrokeWidth = 1
	bg.StrokeColor = cBorder
	sheet := container.NewStack(bg, container.NewPadded(img))

	// ---- 上下间距 ----
	// 滑条 0~1500 步长 1（自由拖动），旁边再给一个输入框，允许直接敲精确数值
	gapEntry := widget.NewEntry()
	gapEntry.SetText(strconv.Itoa(g.gap))
	gapSlider := widget.NewSlider(0, maxGap)
	gapSlider.Value = float64(g.gap)
	gapSlider.Step = 1

	var lastHeavy time.Time
	// 前向声明：间距变了要连带重建缩略条，而 refreshAll 依赖下面才建好的缩略图控件
	var refreshAll func()

	applyGap := func(v float64) {
		n := int(v)
		if n < 0 {
			n = 0
		}
		if n > maxGap {
			n = maxGap
		}
		g.gap = n
		s := strconv.Itoa(n)
		if gapEntry.Text != s {
			gapEntry.SetText(s)
		}
		refreshAll()
		fyne.CurrentApp().Preferences().SetInt("gap", g.gap)
	}
	gapSlider.OnChanged = func(v float64) {
		// 预览画布只有 520×735，重建很轻，节流时间可以比之前短得多
		if time.Since(lastHeavy) < 50*time.Millisecond {
			return
		}
		lastHeavy = time.Now()
		applyGap(v)
	}
	gapSlider.OnChangeEnded = applyGap
	gapEntry.OnSubmitted = func(s string) {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil {
			gapEntry.SetText(strconv.Itoa(g.gap))
			return
		}
		if n < 0 {
			n = 0
		}
		if n > maxGap {
			n = maxGap
		}
		gapSlider.Value = float64(n)
		gapSlider.Refresh()
		applyGap(float64(n))
	}

	gapHint := widget.NewLabel("可调 0 ~ 1500 px，也可在右侧直接输入精确数值后回车")
	gapHint.Wrapping = fyne.TextWrapWord

	gapRow := container.NewBorder(nil, nil,
		container.NewGridWrap(fyne.NewSize(76, 36), container.NewCenter(widget.NewLabel("上下间距"))),
		container.NewGridWrap(fyne.NewSize(112, 36),
			container.NewHBox(gapEntry, widget.NewLabel("px"))),
		gapSlider)

	// ---- 全部页缩略条 ----
	// 不再用「上一页/下一页」翻页：所有成品页一次排出来，点哪张就把哪张放大到上面看。
	// 缩略图由已经排好的预览页再降采样得到，成本很低。
	var thumbs []*thumbView
	strip := container.NewHBox()

	updatePage := func() {
		img.Image = composePrev(cur)
		img.Refresh()
		for i, t := range thumbs {
			t.SetSelected(i == cur)
		}
	}

	buildStrip := func() {
		strip.RemoveAll()
		thumbs = thumbs[:0]
		for i := 0; i < total; i++ {
			idx := i
			small := scaleBox(composePrev(i), float64(thumbW)/float64(bigW))
			t := newThumbView(small, fmt.Sprintf("第 %d 页", i+1), func() {
				cur = idx
				updatePage()
			})
			t.SetSelected(idx == cur)
			thumbs = append(thumbs, t)
			strip.Add(t)
		}
		strip.Refresh()
	}
	buildStrip()

	// 缩略条只占右侧那么宽，页多了横向滚动。
	// 它会被塞进右侧设置区下方而不是横跨整窗单独占一层：
	// 独占一层时多页要多吃掉 250px 高度，纸张被压到 288×408 那么小，
	// 和右侧共用高度后这部分空间就还给纸张了。
	// 不再额外加「全部页」标题行：每张缩略图下面本来就写着「第 N 页」，
	// 鼠标移上去也是手型光标，够说明它能点了，省下的 35px 留给纸张。
	// 单页时**也照常显示**（就一张「第 1 页」）：缩略图高度只有 163，
	// 比左边的间距卡片还矮，横着放并不占额外高度，但能让用户一眼确认共有几页。
	stripBox := fyne.CanvasObject(container.NewPadded(
		container.NewHScroll(strip)))

	// 画质参数或间距变了 → 重算缓存、重建缩略条、刷新大图
	refreshAll = func() {
		refreshCache()
		buildStrip()
		updatePage()
	}

	// ---- 自动档实际取值 ----
	// 勾选「自动」后滑条会禁用，界面必须把程序实际取到的量显示出来，
	// 否则用户只能看到一行灰掉的控件，完全不知道发生了什么。
	var autoInfo imgproc.AutoInfo
	var autoSig string
	autoStats := func() imgproc.AutoInfo {
		sig := g.pagesSig()
		if autoInfo.Count > 0 && sig == autoSig {
			return autoInfo
		}
		srcs := make([]image.Image, 0, g.totalCards())
		for _, p := range g.pages {
			for _, c := range p.cards {
				srcs = append(srcs, c.img)
			}
		}
		autoInfo = imgproc.AutoReportAll(srcs)
		autoSig = sig
		return autoInfo
	}

	// ---- 打印画质 ----
	enhBox := g.buildEnhancePanel(
		func() { // 参数变了 → 重算画质并刷新大图与缩略条
			refreshAll()
		},
		func() { // 恢复默认 → 间距也要一起复位，否则只重置了一半
			gapSlider.Value = float64(defaultGap)
			gapSlider.Refresh()
			applyGap(float64(defaultGap))
		},
		autoStats)

	// ---- 信息 ----
	orderText := "正面在上"
	if g.backFirst {
		orderText = "反面在上"
	}
	info := widget.NewLabel(fmt.Sprintf(
		"A4 · 21.0 × 29.7 cm（%d × %d px @300 DPI）· 共 %d 张 / %d 页 · %s",
		detect.A4W, detect.A4H, g.totalCards(), total, orderText))
	info.Alignment = fyne.TextAlignCenter

	// 顶栏第二行：过期警示。
	// 放在这里是因为这是「最后一次看得见的机会」—— 再往下点导出/打印，
	// 过期证件就随成品一起流出去了。没有过期时整行不加，不占高度。
	topBar := container.NewVBox(container.NewPadded(info))
	if msg, _ := g.expirySummary(); msg != "" {
		warn := canvas.NewText(msg, cError)
		warn.TextSize = 14
		warn.TextStyle = fyne.TextStyle{Bold: true}
		warn.Alignment = fyne.TextAlignCenter
		topBar.Add(container.NewPadded(warn))
	}

	// ---- 操作 ----
	tip := widget.NewLabel("")
	// 提示挪到按钮条右侧后就靠右对齐，否则会出现在窗口正中、和按钮脱节
	tip.Alignment = fyne.TextAlignTrailing

	saveAndEncode := func(ext string, enc func(image.Image) ([]byte, error)) {
		filters := filterJPG
		if ext == "png" {
			filters = filterPNG
		}
		defName := "IDCard_A4." + ext
		if len(g.pages) == 1 {
			if who := safeFileName(g.pageName(0)); who != "" {
				defName = fmt.Sprintf("001_%s.%s", who, ext)
			}
		}
		p, cancelled := showNativeSave("导出 "+strings.ToUpper(ext), g.lastDir,
			defName, ext, filters)
		if cancelled {
			return
		}
		g.lastDir = filepath.Dir(p)
		pages, err := g.buildAllPages()
		if err != nil {
			tip.SetText(err.Error())
			return
		}
		for i, im := range pages {
			data, e := enc(im)
			if e != nil {
				tip.SetText(strings.ToUpper(ext) + " 编码失败：" + e.Error())
				return
			}
			if e := writeFile(pagePath(p, i, len(pages)), data); e != nil {
				tip.SetText("保存失败：" + e.Error())
				return
			}
		}
		if len(pages) == 1 {
			tip.SetText("已保存 " + strings.ToUpper(ext) + "：" + p)
		} else {
			tip.SetText(fmt.Sprintf("已保存 %d 个 %s 文件：%s",
				len(pages), strings.ToUpper(ext), describePages(p, len(pages))))
		}
	}

	btnJPG := widget.NewButtonWithIcon("导出 JPG", theme.DocumentSaveIcon(), func() {
		saveAndEncode("jpg", func(im image.Image) ([]byte, error) { return encodeJPEG(im, 92) })
	})
	btnJPG.Importance = widget.HighImportance

	btnPNG := widget.NewButtonWithIcon("导出 PNG", theme.DocumentSaveIcon(), func() {
		saveAndEncode("png", encodePNG)
	})

	btnPDF := widget.NewButtonWithIcon("导出 PDF", theme.DocumentSaveIcon(), func() {
		p, cancelled := showNativeSave("导出 PDF", g.lastDir, "IDCard_A4.pdf", "pdf", filterPDF)
		if cancelled {
			return
		}
		g.lastDir = filepath.Dir(p)
		pages, err := g.buildAllPages()
		if err != nil {
			tip.SetText(err.Error())
			return
		}
		data, err := buildPDFMulti(pages, 92)
		if err != nil {
			tip.SetText("PDF 生成失败：" + err.Error())
			return
		}
		if err := writeFile(p, data); err != nil {
			tip.SetText("保存失败：" + err.Error())
			return
		}
		if len(pages) == 1 {
			tip.SetText("已保存 PDF：" + p)
		} else {
			tip.SetText(fmt.Sprintf("已保存 PDF（%d 页）：%s", len(pages), p))
		}
	})

	// 真·打印：弹照片查看器样式的「打印图片」窗口（打印机/纸张/质量/份数/版式），
	// 确认后 GDI 直出，不经过 PDF
	btnPrint := widget.NewButtonWithIcon("打印", theme.DocumentPrintIcon(), func() {
		pages, err := g.buildAllPages()
		if err != nil {
			tip.SetText(err.Error())
			return
		}
		if _, err := g.showPrintDialog(pages, "身份证 A4 排版"); err != nil {
			tip.SetText("打印失败：" + err.Error())
		}
	})
	g.btnPreviewPrint = btnPrint

	btnClose := widget.NewButton("关闭", func() { pw.Close() })

	// 一键导出：选一个文件夹，所有页按 001.jpg / 002.jpg / … 落盘。
	// 多人的时候逐个「导出 JPG」要弹 N 次另存为，这个按钮一次搞定。
	btnBatch := widget.NewButtonWithIcon("一键导出（001_姓名）", theme.FolderOpenIcon(), func() {
		folder, cancelled := showNativePickFolder("选择导出位置（文件将命名为 001_姓名.jpg）", g.lastDir)
		if cancelled {
			return
		}
		g.lastDir = filepath.Dir(filepath.Join(folder, "x"))
		names, err := g.exportAllTo(folder)
		if err != nil {
			tip.SetText(err.Error())
			return
		}
		if len(names) == 1 {
			tip.SetText("已导出：" + filepath.Join(folder, names[0]))
		} else if len(names) > 1 {
			tip.SetText(fmt.Sprintf("已导出 %d 个 JPG 到 %s（%s ~ %s）",
				len(names), folder, names[0], names[len(names)-1]))
		} else {
			tip.SetText("没有可导出的页面")
		}
	})
	btnBatch.Importance = widget.HighImportance

	// 操作区单独包成一张浅底卡片。这一排是主功能区，
	// 混在普通控件里时窗口一被压缩就看不出哪里能点了。
	// 一键导出放在最左（最先做的动作），接下来按 JPG/PDF/PNG/打印 排开。
	barBox := roundedPanel(cSurface, cBorder, container.NewPadded(
		container.NewHBox(btnBatch, btnJPG, btnPDF, btnPNG, btnPrint, btnClose)))

	// 「排版」（间距）单独成卡，和缩略条一起放在底部：
	// 它和画质卡片叠在右侧时，右侧有 700 多高，屏幕稍矮就得让右侧滚动，
	// 而缩略条一旦被卷进滚动区就等于「看全部页」的功能没了。
	// 挪到固定不动的底部行后，间距、缩略条、按钮三者永远都看得见。
	layoutCard := sheetCard("排版", container.NewVBox(
		container.NewPadded(gapRow),
		container.NewPadded(gapHint),
	))
	rightPanel := sheetCard("打印画质", enhBox)
	rightW := sizeW(rightPanel.MinSize())

	// 底部行：左边间距卡片（固定宽），右边全部页缩略条
	bottomRow := container.NewBorder(nil, nil,
		container.NewGridWrap(
			fyne.NewSize(320, float32(sizeH(layoutCard.MinSize()))), layoutCard),
		nil, stripBox)

	// 按钮条靠左、操作提示靠右并成一行，省下一整行高度给纸张。
	// 之前按钮被挤到右边（Border 的 right 位），主操作区贴着窗口边缘，
	// 看着不像「这一排是主要动作」，现在回到左侧、和上面的内容左对齐。
	actionRow := container.NewBorder(nil, nil, barBox, nil,
		container.NewGridWrap(fyne.NewSize(300, 40), tip))

	// 顶栏、底部行、按钮行都放在 Border 的固定区，高度不够时也不参与滚动
	// midMaxH > 0 表示中间区也放不下，只能让这一块内部滚动。
	// 这是留给小屏（比如 1080p 开 150% 缩放）的兜底，
	// 顶栏、缩略条、按钮条依然在 Border 固定区，不受影响。
	buildContent := func(paperW, paperH, rightMaxH, midMaxH int) fyne.CanvasObject {
		rp := fyne.CanvasObject(rightPanel)
		if rightMaxH > 0 && sizeH(rightPanel.MinSize()) > rightMaxH {
			// 屏幕太矮时只让右侧设置区内部滚动，纸张和底部按钮保持原样
			rp = container.NewGridWrap(fyne.NewSize(float32(rightW), float32(rightMaxH)),
				container.NewScroll(rightPanel))
		}
		mid := container.NewBorder(nil, nil,
			container.NewCenter(container.NewGridWrap(
				fyne.NewSize(float32(paperW), float32(paperH)), sheet)),
			nil, rp)
		if midMaxH > 0 {
			mid = container.NewGridWrap(
				fyne.NewSize(float32(previewW+rightW+48), float32(midMaxH)),
				container.NewScroll(mid))
		}
		return container.NewBorder(
			container.NewVBox(
				topBar,
				widget.NewSeparator(),
			),
			container.NewVBox(
				widget.NewSeparator(),
				container.NewPadded(bottomRow),
				widget.NewSeparator(),
				container.NewPadded(actionRow),
			),
			nil, nil,
			container.NewPadded(mid),
		)
	}

	// ---- 按屏幕可用高度定纸张尺寸（两遍布局）----
	// 第一遍：用理想尺寸拼一次，量出「顶栏 + 缩略条 + 底部按钮条 + 各处内边距」的固定高度，
	// 剩下的才是纸张能用的高度。
	// 之前直接拿内容 MinSize 开窗口，内容一超屏，Border 就把最底下的按钮挤没了——
	// 这正是一打开就看不到「打印」的原因。
	availH := availContentHeight(g.w.Canvas().Scale())
	pw.SetContent(buildContent(previewW, previewH, 0, 0))
	measure := pw.Content().MinSize()

	rightH := sizeH(rightPanel.MinSize()) // 右侧设置区的自然高度
	midH := previewH
	if rightH > midH {
		midH = rightH
	}
	maxMidH := availH - (sizeH(measure) - midH)
	if os.Getenv("IDM_LAYOUTDBG") != "" {
		fmt.Fprintf(os.Stderr, "[layout] 右侧画质卡=%d 缩略条=%d 底部行=%d 纸张自然=%d\n",
			sizeH(rightPanel.MinSize()), sizeH(stripBox.MinSize()),
			sizeH(bottomRow.MinSize()), previewH)
	}

	paperH := previewH
	rightMaxH := 0
	if previewH > maxMidH {
		paperH = maxMidH
		if paperH < minPaperH {
			paperH = minPaperH
		}
	}
	if rightH > maxMidH {
		rightMaxH = maxMidH
	}
	if paperH != previewH || rightMaxH > 0 {
		pw.SetContent(buildContent(paperWOf(paperH), paperH, rightMaxH, 0))
		// 大图按新尺寸重排：间距也会跟着等比缩放，预览和成品保持一致
		bigW = paperWOf(paperH)
		bigScale = float64(bigW) / float64(detect.A4W)
		refreshAll()
	}

	need := pw.Content().MinSize()
	winW := sizeW(need) + 24
	if winW < 960 {
		winW = 960
	}
	winH := sizeH(need) + 24
	if sizeH(need) > availH {
		// 纸张已经缩到下限还是装不下：只让中间区内部滚动，
		// 顶栏、缩略条、按钮条始终留在原位、永远点得到。
		// 注意比的是 need 而不是 need+24：那 24 是留给窗口装饰的，
		// 拿它去和可用高度比会让这个分支每次都满足，纸张白白被压到最小。
		pw.SetContent(buildContent(paperWOf(minPaperH), minPaperH, maxMidH, maxMidH))
		winH = sizeH(pw.Content().MinSize()) + 24
	}
	if os.Getenv("IDM_LAYOUTDBG") != "" {
		fmt.Fprintf(os.Stderr,
			"[layout] 屏幕可用=%d 自然=%d 固定=%d 中间区上限=%d → 纸张 %dx%d 右侧限高=%d 窗口 %dx%d\n",
			availH, midH, sizeH(measure)-midH, maxMidH,
			paperWOf(paperH), paperH, rightMaxH, winW, winH)
	}
	pw.Resize(fyne.NewSize(float32(winW), float32(winH)))
	pw.CenterOnScreen()
	pw.Show()

	// Show 之后窗口才有 HWND，这时再按工作区重新摆一次位置，
	// 否则 CenterOnScreen 会把窗口底边压到任务栏底下，按钮看着就像「没了」
	centerInWorkArea(pw.Title())

	if os.Getenv("IDM_LAYOUTDBG") != "" {
		// 纸张是真正显示出来的尺寸（可能被兜底分支改小过），
		// 打印在布局阶段用的是算出的值，两者不一致时说明兜底被误触发了
		fmt.Fprintf(os.Stderr, "[layout] 最终纸张 %dx%d 窗口 %dx%d\n",
			int(sheet.Size().Width+0.5), int(sheet.Size().Height+0.5), winW, winH)
	}
}

// sizeW / sizeH 把 Fyne 的 float32 尺寸取整成像素。
// 布局计算全程用整数，混用 float32 会到处是类型转换，读起来很累。
func sizeW(s fyne.Size) int { return int(s.Width + 0.5) }

func sizeH(s fyne.Size) int { return int(s.Height + 0.5) }

// ---------------------------------------------------------------- 文件命名

// pagePath 多页导出时给文件加 _pN 后缀，单页则原样返回
func pagePath(base string, i, n int) string {
	if n <= 1 {
		return base
	}
	ext := filepath.Ext(base)
	return strings.TrimSuffix(base, ext) + fmt.Sprintf("_p%d", i+1) + ext
}

// describePages 生成多文件导出的简短说明（首个文件名 + 等 N 个）
func describePages(base string, n int) string {
	return fmt.Sprintf("%s 等 %d 个", filepath.Base(pagePath(base, 0, n)), n)
}

// ---------------------------------------------------------------- 编码

// encodePNG 无损 PNG 编码。
// 注意：必须用最快压缩等级，否则 2480×3508 的 BestCompression 会很慢（数秒）。
func encodePNG(im image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, im); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// savePNG 保留给调试路径：直接写 PNG 文件
func (g *guiApp) savePNG(path string, im image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(f, im); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	return f.Close()
}
