// idcardmerge-gui：HongTu_IDcard_Tool 图形界面（Fyne v2.7.3 + Win11/Fluent 外观）
//
// 交互流程：
//
//	导入图片（按钮 或 鼠标拖入）→ 自动检测/矫正/判定正反面 → 按导入顺序分页排版
//	→ 预览（可翻页看全部）→ 选择 导出 JPG / PNG / PDF / 直接打印
package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"image"
	_ "image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"idcardmerge/assets"
	"idcardmerge/detect"
	"idcardmerge/imgproc"
)

// appicon.png 由 _re_work/gen_icon.py 生成（卡通身份证 + ID 字母）。
// 两个用途：① Fyne 窗口图标（标题栏/Alt-Tab）；② 与 .syso 资源一起决定任务栏图标。
//
//go:embed appicon.png
var appIconPNG []byte

const (
	// appName 窗口与打印文档标题
	appName = "HongTu IDcard Tool"
	// appID 决定偏好设置的存放位置，改名后会另起一份配置
	appID = "com.hongtu.idcardtool"
)

var (
	modelPath = assets.Path(assets.CardModel)
	dllPath   = assets.Path(assets.OnnxRuntime)
	ocrDll    = assets.Path(assets.RapidOcrDll)
	ocrModels = detect.OcrModels{
		Det:  assets.Path(assets.OcrDet),
		Cls:  assets.Path(assets.OcrCls),
		Rec:  assets.Path(assets.OcrRec),
		Keys: assets.Path(assets.OcrKeys),
	}
)

// 卡片缩略图尺寸已改为按张数自适应（cardSizeFor），不再用全局固定值。

// 导入对话框的过滤器
var imgFilters = []fileFilter{
	{"图片文件", "*.png;*.jpg;*.jpeg;*.bmp;*.webp"},
	{"PNG 图片", "*.png"},
	{"JPEG 图片", "*.jpg;*.jpeg"},
	{"所有文件", "*.*"},
}

// cardSlot 一张已矫正好的证件
type cardSlot struct {
	img        image.Image
	side       string
	name       string        // OCR 识别到的姓名（取不到为空），用于导出时命名
	exp        detect.Expiry // OCR 识别到的有效期（只有国徽面有；取不到时 Known=false）
	path       string
	fromSingle bool // 来自「一图一证」的逐张导入（用于判断要不要询问排版方式）
}

// cardPage 一张 A4 纸上放 1~2 张证件。
// 之所以显式分页而不是每次现算「两张一页」，是因为用户可以要求
// 「两张都是正面时分别放两张纸」，那时一页就只有 1 张。
type cardPage struct {
	cards []cardSlot
}

type guiApp struct {
	w     fyne.Window
	pages []cardPage // 按导入顺序排列的成品页
	det   *detect.Detector
	ocr   *detect.Ocr

	lastDir   string
	gap       int            // 页内上下两张之间的间距（像素）
	pp        imgproc.Params // 打印画质参数
	backFirst bool           // 正反面顺序：true = 反面在上

	btnPreviewBig *bigButton
	btnSettings   *widget.Button

	status *widget.Label
	grid   *fyne.Container

	// 过期警示条：只有存在已过期证件时才显示（红字加粗 + 浅红底）
	warnRow  fyne.CanvasObject
	warnText *canvas.Text

	// ---- 导入进度：转圈 + 百分比 + 当前阶段文字 ----
	spin      *spinner
	prog      *thinBar
	progLabel *widget.Label
	progRow   fyne.CanvasObject // 整行容器，空闲时隐藏

	// 任务计数。导入按钮/拖放回调跑在主线程、处理跑在后台协程，
	// 两边都会读写，所以必须用锁保护。
	pmu       sync.Mutex
	progTotal int
	progDone  int

	// 预览窗口引用（供调试抓图使用）
	previewWin fyne.Window
	// 自绘打印对话框引用（供调试抓图使用）
	printDlgWin fyne.Window
	// 预览窗口里的「打印」按钮（供调试钩子模拟点击）
	btnPreviewPrint *widget.Button

	jobs chan string // 导入任务队列，保证串行处理，避免并发冲突
}

// ---------------------------------------------------------------- 页/卡片访问

func (g *guiApp) totalCards() int {
	n := 0
	for _, p := range g.pages {
		n += len(p.cards)
	}
	return n
}

func (g *guiApp) flatCards() []cardSlot {
	out := make([]cardSlot, 0, g.totalCards())
	for _, p := range g.pages {
		out = append(out, p.cards...)
	}
	return out
}

// pagesSig 是页面结构的指纹（每页几张、各是什么面别）。
// 预览缓存用它判断是否失效——只比卡片总数的话，「一页拆成两页」这种变化会被漏掉。
func (g *guiApp) pagesSig() string {
	var sb strings.Builder
	for _, p := range g.pages {
		fmt.Fprintf(&sb, "%d:", len(p.cards))
		for _, c := range p.cards {
			sb.WriteString(c.side)
			sb.WriteByte(',')
		}
	}
	return sb.String()
}

// ---------------------------------------------------------------- 导入进度

// beginBatch 登记一批待处理文件。
// 只动计数、不碰 UI：调用方（导入按钮、拖放回调）跑在主线程，
// 而 fyne.DoAndWait 明确禁止从 main goroutine 调用。
// 真正的界面刷新由后台 worker 在 processOne 里触发。
func (g *guiApp) beginBatch(n int) {
	if n <= 0 {
		return
	}
	g.pmu.Lock()
	g.progTotal += n
	g.pmu.Unlock()
}

// taskBase 返回当前任务之前已完成的任务数（不含正在处理的这一个）
func (g *guiApp) taskBase() int {
	g.pmu.Lock()
	defer g.pmu.Unlock()
	return g.progDone
}

// setStage 更新进度：frac 是当前任务内部的完成度 0~1，
// 整体进度 =（已完成的 + 当前任务的部分）/ 总数。
// 全程在后台 worker goroutine 里调用，DoAndWait 在这里是正确用法。
func (g *guiApp) setStage(text string, frac float64) {
	if frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	base := g.taskBase()
	g.pmu.Lock()
	total := g.progTotal
	g.pmu.Unlock()
	if total < 1 {
		total = 1
	}
	v := (float64(base) + frac) / float64(total)
	if v > 1 {
		v = 1
	}
	pct := int(v*100 + 0.5)
	// 正在处理的是「已完成数 + 1」这一个文件
	cur := base + 1
	if cur > total {
		cur = total
	}
	fyne.DoAndWait(func() {
		g.progRow.Show()
		g.spin.Start()
		g.prog.SetValue(v)
		g.progLabel.SetText(fmt.Sprintf("%d%%　%s（第 %d/%d 个文件）",
			pct, text, cur, total))
	})
}

// finishTask 一个文件处理完毕
func (g *guiApp) finishTask() {
	g.pmu.Lock()
	g.progDone++
	finished := g.progDone >= g.progTotal
	g.pmu.Unlock()
	if !finished {
		return
	}
	// 一批全部做完（且队列里没有下一批）才收起进度行
	fyne.DoAndWait(func() {
		g.spin.Stop()
		g.prog.SetValue(1)
		g.progRow.Hide()
	})
}

// ---------------------------------------------------------------- 任务队列

// enqueue 提交一个导入任务。
// 注意：可能从主线程（按钮/拖放回调）被调用，因此内部绝不触碰 UI、也绝不使用
// fyne.DoAndWait（DoAndWait 只允许在自建 goroutine 中调用）。
func (g *guiApp) enqueue(path string) {
	select {
	case g.jobs <- path:
	default:
		// 队列满时交给后台协程等待空位，保证主线程永不阻塞、任务不丢
		go func() { g.jobs <- path }()
	}
}

// importWorker 串行处理导入任务（检测 + 矫正 + OCR 均在后台 goroutine）
func (g *guiApp) importWorker() {
	for path := range g.jobs {
		g.processOne(path)
	}
}

// isSupported 判断扩展名是否为支持的图片格式
func isSupported(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".bmp", ".webp":
		return true
	}
	return false
}

// ---------------------------------------------------------------- 主窗口

func main() {
	a := app.NewWithID(appID)
	a.Settings().SetTheme(newFluentTheme())
	icon := fyne.NewStaticResource("appicon.png", appIconPNG)
	a.SetIcon(icon)

	w := a.NewWindow(appName)
	w.SetIcon(icon)
	w.Resize(fyne.NewSize(940, 720))

	// status / grid 必须先于任何可能触发回调的控件创建
	g := &guiApp{w: w, jobs: make(chan string, 64)}
	g.status = widget.NewLabel("就绪 · 请导入身份证照片")
	g.grid = container.NewAdaptiveGrid(2)
	g.lastDir = a.Preferences().StringWithFallback("lastDir", "")
	g.gap = a.Preferences().IntWithFallback("gap", defaultGap)
	g.backFirst = a.Preferences().BoolWithFallback("backFirst", false)
	g.loadEnhance()
	go g.importWorker()

	// 支持鼠标直接把图片拖到窗口里（可多选）；必须在 ShowAndRun 之前注册
	w.SetOnDropped(func(pos fyne.Position, uris []fyne.URI) {
		g.onDropped(uris)
	})

	// 初始化引擎
	if miss := assets.Missing(); len(miss) > 0 {
		msg := "缺少运行时文件（" + strings.Join(miss, "、") + "），请放入 " + assets.Dir()
		g.status.SetText(msg)
		fmt.Fprintln(os.Stderr, msg)
	} else {
		det, err := detect.NewDetector(modelPath, dllPath)
		if err != nil {
			g.status.SetText("检测引擎初始化失败: " + err.Error())
			fmt.Fprintln(os.Stderr, err)
		} else {
			g.det = det
		}
		ocr, err := detect.NewOcr(ocrDll, ocrModels)
		if err != nil {
			fmt.Fprintln(os.Stderr, "OCR 初始化失败:", err)
		} else {
			g.ocr = ocr
		}
	}
	if g.det != nil {
		defer g.det.Destroy()
	}
	if g.ocr != nil {
		defer g.ocr.Destroy()
	}

	// ---- 识别方式：只有自动识别一种 ----
	// 用淡蓝圆角底衬一下，做成 Win11 那种「信息标签」，比一行纯文字显眼
	modeLine := canvas.NewText("识别方式：自动识别（支持一图双证和一图一证）", cPrimary)
	modeLine.TextSize = 13
	modeLine.TextStyle = fyne.TextStyle{Bold: true}
	modeChipBg := canvas.NewRectangle(cPriChip)
	modeChip := container.NewStack(modeChipBg, container.NewPadded(modeLine))

	// ---- 工具按钮 ----
	btnImport := widget.NewButtonWithIcon("导入图片", theme.FolderOpenIcon(), func() {
		guard("导入图片", func() {
			// 用 Win11 原生 Common Item Dialog（多选）
			paths, cancelled := showNativeOpen("选择身份证照片", g.lastDir, imgFilters, true)
			if cancelled {
				return
			}
			for _, p := range paths {
				g.lastDir = filepath.Dir(p)
				g.enqueue(p)
			}
			g.beginBatch(len(paths))
			a.Preferences().SetString("lastDir", g.lastDir)
		})
	})
	btnImport.Importance = widget.HighImportance

	btnSwap := widget.NewButtonWithIcon("反转页内顺序", theme.MediaReplayIcon(), func() {
		if g.totalCards() == 0 {
			g.status.SetText("还没有导入任何证件")
			return
		}
		for pi := range g.pages {
			c := g.pages[pi].cards
			for i, j := 0, len(c)-1; i < j; i, j = i+1, j-1 {
				c[i], c[j] = c[j], c[i]
			}
		}
		g.refreshGrid()
		g.status.SetText("已反转每一页内的上下顺序")
	})

	btnClear := widget.NewButtonWithIcon("清空", theme.DeleteIcon(), func() {
		g.pages = nil
		g.refreshGrid()
		g.status.SetText("已清空")
	})

	g.btnSettings = widget.NewButtonWithIcon("设置", theme.SettingsIcon(), func() {
		g.showSettings()
	})

	// 主操作按钮放大一倍（约 190×62，原普通按钮约 110×36）：
	// 这是整个工具最重要的一个动作，做成实色大按钮更醒目
	g.btnPreviewBig = newBigButton("预览 A4", theme.VisibilityIcon(), func() {
		g.showPreview()
	})
	bigPreviewBox := container.NewGridWrap(fyne.NewSize(190, 62), g.btnPreviewBig)

	toolbar := container.NewBorder(nil, nil,
		container.NewHBox(btnImport, btnSwap, btnClear, g.btnSettings),
		bigPreviewBox)

	// widget.Label 没有 TextSize 字段（字号由主题统一控制），需要独立字号时用 canvas.Text
	header := canvas.NewText(appName, cForeground)
	header.TextSize = 18
	header.TextStyle = fyne.TextStyle{Bold: true}
	sub := canvas.NewText("证件排版工具 · 全程本地处理，不联网、不上传", cSecondary)
	sub.TextSize = 11
	hint := widget.NewLabel("把身份证照片拖进本窗口或点击『导入图片』｜支持多人，按导入顺序依次排版，每张 A4 放两张")

	// ---- 导入进度行 ----
	// 放在工具区正下方：处理期间要能一直看到，滚动区里不行。
	// 空闲时整体隐藏，不留空白。
	g.spin = newSpinner()
	g.prog = newThinBar()
	g.progLabel = widget.NewLabel("0%")
	g.progRow = roundedPanel(cPriChip, cBorder, container.NewPadded(
		container.NewBorder(nil, nil,
			container.NewGridWrap(fyne.NewSize(20, 20), g.spin),
			nil,
			container.NewVBox(
				g.progLabel,
				g.prog,
			))))
	g.progRow.Hide()

	// ---- 过期警示条 ----
	// 位置：紧贴滚动区上沿（导入区与卡片列表之间）。
	// 理由：它是「这批材料有问题」的结论，必须紧跟在下方的卡片上方才说得通；
	// 放顶部大标题区会被误读成软件级提示，放底部状态栏又会被下一条状态刷掉。
	// 只有真的识别到过期时才出现，平时完全不占高度。
	g.warnText = canvas.NewText("", cError)
	g.warnText.TextSize = 14
	g.warnText.TextStyle = fyne.TextStyle{Bold: true}
	g.warnRow = roundedPanel(cErrorBg, cErrorLine, container.NewPadded(g.warnText))
	g.warnRow.Hide()

	top := container.NewVBox(
		container.NewPadded(container.NewVBox(header, sub)),
		container.NewPadded(modeChip),
		container.NewPadded(toolbar),
		container.NewPadded(g.progRow),
		container.NewPadded(hint),
		container.NewPadded(g.warnRow),
		widget.NewSeparator(),
	)

	w.SetContent(container.NewBorder(top, container.NewVBox(widget.NewSeparator(),
		container.NewPadded(g.status)), nil, nil,
		container.NewPadded(container.NewScroll(g.grid))))

	g.refreshGrid()
	g.status.SetText("就绪 · 请导入身份证照片（支持一图双证和一图一证，可连续导入多人）")

	// 调试钩子（不设环境变量则完全不触发）：
	//   IDM_IMPORT=路径1;路径2  启动时自动导入
	//   IDM_GAP=150            页内上下间距
	//   IDM_ENH_MODE=gray      黑白模式
	//   IDM_ENH_ENH=50         颜色增强
	//   IDM_ENH_AUTO=1|2|3     1=自动亮度 2=自动对比度 3=两者
	//   IDM_ENH_AUTOE=1        自动颜色增强
	//   IDM_PREVIEW=1          自动打开 A4 预览窗口
	//   IDM_SHOT=路径           延时截取界面并保存 PNG 后退出（用于外观自检）
	//   IDM_STRUCT=1           打印 Win32 结构体布局自检后退出
	installDebugHooks(g, w)

	w.ShowAndRun()
}

// installDebugHooks 用于无人值守地截取界面外观。
// 抓图走 Fyne 官方的 Canvas().Capture()，比屏幕拷贝更精确。
func installDebugHooks(g *guiApp, w fyne.Window) {
	if s := os.Getenv("IDM_GAP"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 0 {
			g.gap = n
		}
	}
	if os.Getenv("IDM_ENH_MODE") == "gray" {
		g.pp.Mode = imgproc.ModeGray
	}
	if s := os.Getenv("IDM_ENH_ENH"); s != "" {
		if n, err := strconv.ParseFloat(s, 64); err == nil {
			g.pp.Enhance = n
		}
	}
	if s := os.Getenv("IDM_ENH_AUTO"); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			g.pp.AutoBright = n&1 != 0
			g.pp.AutoContrast = n&2 != 0
		}
	}
	if os.Getenv("IDM_ENH_AUTOE") != "" {
		g.pp.AutoEnhance = true
	}
	if list := os.Getenv("IDM_IMPORT"); list != "" {
		paths := strings.Split(list, ";")
		g.beginBatch(len(paths))
		for _, p := range strings.Split(list, ";") {
			if p != "" {
				g.enqueue(p)
			}
		}
	}
	if os.Getenv("IDM_STRUCT") != "" {
		structLayoutReport()
		os.Exit(0)
	}
	// 调试：自动触发一次「导入图片」的完整路径（含原生文件对话框），
	// 配合 IDM_DRYOPEN 可只跑准备阶段、不弹窗
	if os.Getenv("IDM_OPENFILE") != "" {
		go func() {
			time.Sleep(2 * time.Second)
			fyne.DoAndWait(func() {
				paths, cancelled := showNativeOpen("选择身份证照片", g.lastDir, imgFilters, true)
				fmt.Fprintln(os.Stderr, "[open] 返回 paths =", paths, " cancelled =", cancelled)
				for _, p := range paths {
					g.lastDir = filepath.Dir(p)
					g.enqueue(p)
				}
			})
		}()
	}
	shot := os.Getenv("IDM_SHOT")
	saveA4 := os.Getenv("IDM_SAVEA4")
	exportAll := os.Getenv("IDM_EXPORTALL")
	if shot == "" && saveA4 == "" && exportAll == "" {
		return
	}
	wait := 6
	if s := os.Getenv("IDM_WAIT"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			wait = n
		}
	}
	go func() {
		time.Sleep(time.Duration(wait) * time.Second)
		if os.Getenv("IDM_PREVIEW") != "" {
			fyne.DoAndWait(func() { g.showPreview() })
			time.Sleep(3 * time.Second)
		}
		// IDM_TAPPRINT=1：模拟点预览窗口里的「打印」按钮（验证打印入口走的是自绘对话框）
		if os.Getenv("IDM_TAPPRINT") != "" {
			fyne.DoAndWait(func() {
				if g.btnPreviewPrint != nil {
					g.btnPreviewPrint.Tapped(&fyne.PointEvent{})
				}
			})
			time.Sleep(2 * time.Second)
		}
		// IDM_PRINTDLG=1：顺手弹出自绘打印对话框，供外观自检
		if os.Getenv("IDM_PRINTDLG") != "" {
			fyne.DoAndWait(func() {
				pages, err := g.buildAllPages()
				if err == nil {
					g.showPrintDialog(pages, "身份证 A4 排版")
				}
			})
			time.Sleep(2 * time.Second)
		}
		// IDM_EXPORTALL=目录：走「一键导出」同一条实现，校验 001_姓名.jpg 命名
		if exportAll != "" {
			fyne.DoAndWait(func() {
				names, err := g.exportAllTo(exportAll)
				if err != nil {
					fmt.Fprintln(os.Stderr, "[exportAll] 失败:", err.Error())
					return
				}
				fmt.Fprintln(os.Stderr, "[exportAll] 已导出:", strings.Join(names, ", "))
			})
		}
		// 导出全部成品页，用于校验排版（上下 / 居中 / 间距）
		if saveA4 != "" {
			fyne.DoAndWait(func() {
				pages, err := g.buildAllPages()
				if err != nil {
					fmt.Fprintln(os.Stderr, "[saveA4] 失败:", err)
					return
				}
				for i, im := range pages {
					p := saveA4
					if len(pages) > 1 {
						ext := filepath.Ext(saveA4)
						p = strings.TrimSuffix(saveA4, ext) + fmt.Sprintf("_p%d", i+1) + ext
					}
					f, e := os.Create(p)
					if e != nil {
						fmt.Fprintln(os.Stderr, "[saveA4] 创建失败:", e)
						return
					}
					encErr := png.Encode(f, im)
					f.Close()
					if encErr != nil {
						fmt.Fprintln(os.Stderr, "[saveA4] 编码失败:", encErr)
						return
					}
					fmt.Fprintln(os.Stderr, "[saveA4] 已保存", p,
						im.Bounds().Dx(), "x", im.Bounds().Dy(), " 间距 =", g.gap)
				}
			})
		}
		if shot == "" {
			os.Exit(0)
		}
		fmt.Fprintln(os.Stderr, "[shot] 目标路径 =", shot)
		target := w
		if g.printDlgWin != nil {
			target = g.printDlgWin // 抓打印对话框
		} else if g.previewWin != nil {
			target = g.previewWin // 抓预览窗口而非主窗口
		}
		fyne.DoAndWait(func() {
			fmt.Fprintf(os.Stderr, "[shot] 页数 = %d 卡片数 = %d 状态 = %s\n",
				len(g.pages), g.totalCards(), g.status.Text)
			for pi, p := range g.pages {
				for ci, c := range p.cards {
					bd := c.img.Bounds()
					fmt.Fprintf(os.Stderr, "[shot]   页%d#%d %s %dx%d 姓名=%q 有效期=%q 已过期=%v %s\n",
						pi+1, ci, c.side, bd.Dx(), bd.Dy(), c.name, c.exp.Text(),
						c.exp.Expired(time.Now()), filepath.Base(c.path))
				}
			}
			fmt.Fprintf(os.Stderr, "[shot] 抓图目标 = %q 内容尺寸 = %v 窗口尺寸 = %v\n",
				target.Title(), target.Content().Size(), target.Canvas().Size())
			if os.Getenv("IDM_LAYOUTDBG") != "" {
				// 用真实物理像素复核一次：窗口矩形必须整个落在工作区内
				if r, ok := windowRectByTitle(target.Title()); ok {
					if wa, ok2 := workAreaRect(); ok2 {
						fmt.Fprintf(os.Stderr,
							"[fit] 窗口 %dx%d 物理 位于 y=%d..%d | 工作区 y=%d..%d | 完整在屏内=%v\n",
							r.Right-r.Left, r.Bottom-r.Top, r.Top, r.Bottom,
							wa.Top, wa.Bottom,
							r.Top >= wa.Top && r.Bottom <= wa.Bottom)
					}
				}
			}
		})
		fyne.DoAndWait(func() {
			img := target.Canvas().Capture()
			if img == nil {
				fmt.Fprintln(os.Stderr, "[shot] Capture() 返回 nil")
				return
			}
			fb, err := os.Create(shot)
			if err != nil {
				fmt.Fprintln(os.Stderr, "[shot] 创建文件失败:", err)
				return
			}
			defer fb.Close()
			if err := png.Encode(fb, img); err != nil {
				fmt.Fprintln(os.Stderr, "[shot] 编码失败:", err)
				return
			}
			fmt.Fprintln(os.Stderr, "[shot] 已保存", img.Bounds().Dx(), "x", img.Bounds().Dy())
		})
		os.Exit(0)
	}()
}

// ---------------------------------------------------------------- 设置

// showSettings 打开设置窗口。
func (g *guiApp) showSettings() {
	order := widget.NewRadioGroup([]string{"正面在上（默认）", "反面在上"}, nil)
	if g.backFirst {
		order.SetSelected("反面在上")
	} else {
		order.SetSelected("正面在上（默认）")
	}
	order.OnChanged = func(s string) {
		g.backFirst = strings.HasPrefix(s, "反面")
		fyne.CurrentApp().Preferences().SetBool("backFirst", g.backFirst)
	}

	note := widget.NewLabel("仅对「一页内正好一张正面 + 一张反面」生效；" +
		"两张同为正面或同为反面时，始终按导入的先后顺序排。")
	note.Wrapping = fyne.TextWrapWord

	sw := fyne.CurrentApp().NewWindow("设置")
	sw.Resize(fyne.NewSize(460, 220))
	sw.SetContent(container.NewPadded(container.NewVBox(
		widget.NewLabel("正反面上下顺序"),
		order,
		widget.NewSeparator(),
		note,
	)))
	sw.Show()
}

// ---------------------------------------------------------------- 导入处理

// processOne 处理单个导入任务（串行，由 importWorker 在后台 goroutine 调用）
func (g *guiApp) processOne(path string) {
	// 无论成功失败都要收尾，否则有一张失败时进度条会永远停在那儿
	defer g.finishTask()

	name := filepath.Base(path)
	if g.det == nil {
		fyne.DoAndWait(func() { g.status.SetText("检测引擎未就绪") })
		return
	}
	if !isSupported(path) {
		fyne.DoAndWait(func() {
			g.status.SetText("不支持的格式: " + filepath.Base(path) + "（仅支持 png/jpg/jpeg/bmp/webp）")
		})
		return
	}
	g.setStage("读取图片 "+name, 0.05)
	fyne.DoAndWait(func() { g.status.SetText("正在处理: " + filepath.Base(path)) })
	f, err := os.Open(path)
	if err != nil {
		fyne.DoAndWait(func() { g.status.SetText("打开失败: " + err.Error()) })
		return
	}
	img, _, err := image.Decode(f)
	f.Close()
	if err != nil {
		fyne.DoAndWait(func() { g.status.SetText("解码失败: " + err.Error()) })
		return
	}
	b := img.Bounds()
	rgba := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			rgba.Set(x, y, img.At(b.Min.X+x, b.Min.Y+y))
		}
	}

	// 自动识别：一律按多目标检测，检出几张算几张
	g.setStage("寻找证件轮廓 "+name, 0.20)
	res, err := g.det.DetectMulti(b.Dx(), b.Dy(), rgba.Pix, 0.3, 0.4, 2)
	if err != nil {
		fyne.DoAndWait(func() { g.status.SetText("检测失败: " + err.Error()) })
		return
	}

	// 兜底：双拼图上两张卡的得分常常不均衡（一张正对、一张偏斜或偏暗），
	// 0.3 阈值会漏掉较弱的那张，于是被当成单面照。
	// 实测（阈值扫描）：**必须同时放宽 NMS 到 0.6**，只降分数阈值是无效的 ——
	// 弱卡候选与强卡候选重叠度高，不放宽 NMS 会被直接抑制掉。
	if len(res) < 2 {
		g.setStage("复检较暗的一张 "+name, 0.32)
		if res2, e := g.det.DetectMulti(b.Dx(), b.Dy(), rgba.Pix, 0.2, 0.6, 2); e == nil && len(res2) > len(res) {
			res = res2
		}
	}
	if len(res) == 0 {
		fyne.DoAndWait(func() { g.status.SetText("未检测到证件: " + filepath.Base(path)) })
		return
	}

	// 多卡时按版面位置排序（横排从左到右、竖排从上到下），
	// 检测结果是按分数排的，直接用的话卡片顺序会跳来跳去
	detect.SortByLayout(res)

	single := len(res) == 1 // 一图一证
	slots := make([]cardSlot, 0, len(res))
	for i, r := range res {
		g.setStage(fmt.Sprintf("矫正并识别第 %d/%d 张（%s）", i+1, len(res), name),
			0.45+0.5*float64(i)/float64(len(res)))
		card := detect.Rectify(img, r.Kps, detect.CardWidthPx, detect.CardHeightPx)
		side := detect.SideUnknown
		who := ""
		var exp detect.Expiry
		if g.ocr != nil {
			var buf bytes.Buffer
			png.Encode(&buf, card)
			if blocks, e := g.ocr.Recognize(buf.Bytes()); e == nil {
				side = detect.ClassifySide(blocks)
				// 个人信息都在人像面；国徽面没有「姓名」，这里会返回空
				who = detect.ExtractName(blocks)
				// 有效期只印在国徽面。人像面上有「出生」日期，跟着一起解析
				// 有把出生日误当有效期的风险，所以正面直接跳过。
				if side != detect.SideFront {
					exp = detect.ExtractExpiry(blocks)
				}
			}
		}
		slots = append(slots, cardSlot{img: card, side: side, name: who, exp: exp, path: path, fromSingle: single})
	}

	fyne.DoAndWait(func() {
		lastPage := -1
		if len(slots) >= 2 {
			// 一图双证：这张图里的卡片两两成页
			for i := 0; i < len(slots); i += 2 {
				end := i + 2
				if end > len(slots) {
					end = len(slots)
				}
				g.pages = append(g.pages, cardPage{cards: slots[i:end]})
				lastPage = len(g.pages) - 1
			}
		} else {
			// 一图一证：接在最后一页后面，满了就另起一页
			if n := len(g.pages); n > 0 && len(g.pages[n-1].cards) < 2 {
				g.pages[n-1].cards = append(g.pages[n-1].cards, slots...)
				lastPage = n - 1
			} else {
				g.pages = append(g.pages, cardPage{cards: slots})
				lastPage = len(g.pages) - 1
			}
		}
		g.applyFallbackSides()
		g.refreshGrid()

		var info string
		switch {
		case len(slots) >= 2:
			info = fmt.Sprintf("自动识别：一图双证，已拆出 %d 张", len(slots))
		case g.totalCards()%2 == 0:
			info = fmt.Sprintf("自动识别：已收 %d 张（%d 页），可以预览 A4 了",
				g.totalCards(), len(g.pages))
		default:
			info = fmt.Sprintf("自动识别：单面照（已收 %d 张，%d 页），可继续导入",
				g.totalCards(), len(g.pages))
		}
		g.status.SetText(info)

		// 逐张拖入却拼成两张同面时，用户意图无法推断，必须问一句
		g.maybeAskSameSide(lastPage)
	})
}

// applyFallbackSides OCR 判不出面别时的兜底：
// 一页里两张都未知 → 第一张算正面；只缺一张 → 补成另一面。
func (g *guiApp) applyFallbackSides() {
	for pi := range g.pages {
		if len(g.pages[pi].cards) != 2 {
			continue
		}
		a := &g.pages[pi].cards[0]
		b := &g.pages[pi].cards[1]
		switch {
		case a.side == detect.SideUnknown && b.side == detect.SideUnknown:
			a.side, b.side = detect.SideFront, detect.SideBack
		case a.side == detect.SideUnknown && b.side == detect.SideFront:
			a.side = detect.SideBack
		case a.side == detect.SideUnknown && b.side == detect.SideBack:
			a.side = detect.SideFront
		case b.side == detect.SideUnknown && a.side == detect.SideFront:
			b.side = detect.SideBack
		case b.side == detect.SideUnknown && a.side == detect.SideBack:
			b.side = detect.SideFront
		}
	}
}

// maybeAskSameSide 逐张拖入却拼成了「两张都是正面」或「两张都是反面」时，
// 这不是常规的一正一反，必须让用户自己选。
//
// 两个按钮都用文字明确写出结果，避免误判：
//
//	确认 = 分别放在两张纸上（一人一页）
//	取消 = 放在同一张纸上（上下排）
func (g *guiApp) maybeAskSameSide(pi int) {
	if pi < 0 || pi >= len(g.pages) {
		return
	}
	c := g.pages[pi].cards
	if len(c) != 2 {
		return
	}
	if !c[0].fromSingle || !c[1].fromSingle {
		return // 一图双证本来就在一张照片上，默认就放一张纸
	}
	if c[0].side == detect.SideUnknown || c[1].side == detect.SideUnknown {
		return
	}
	if c[0].side != c[1].side {
		return
	}

	msg := widget.NewLabel(fmt.Sprintf(
		"识别到两张都是「%s」，不是一正一反。请选择排版方式：", sideName(c[0].side)))
	msg.Wrapping = fyne.TextWrapWord
	sub := widget.NewLabel("· 放在同一张纸上：两张上下排在一张 A4\n" +
		"· 分别放在两张纸上：一人一张 A4")
	sub.Wrapping = fyne.TextWrapWord

	d := dialog.NewCustomConfirm("排版方式", "分别放在两张纸上", "放在同一张纸上",
		container.NewVBox(msg, sub),
		func(split bool) {
			if split {
				g.splitPage(pi)
			} else {
				g.status.SetText("已按「两张放在同一张纸上」排版")
			}
		}, g.w)
	d.Show()
}

// splitPage 把一页里的两张拆成各自一页
func (g *guiApp) splitPage(pi int) {
	if pi < 0 || pi >= len(g.pages) || len(g.pages[pi].cards) != 2 {
		return
	}
	a, b := g.pages[pi].cards[0], g.pages[pi].cards[1]
	np := []cardPage{{cards: []cardSlot{a}}, {cards: []cardSlot{b}}}
	out := append([]cardPage{}, g.pages[:pi]...)
	out = append(out, np...)
	out = append(out, g.pages[pi+1:]...)
	g.pages = out
	g.refreshGrid()
	g.status.SetText(fmt.Sprintf("已拆成两张纸（各 %s 一张）", sideName(a.side)))
}

// ---------------------------------------------------------------- 拖放

// onDropped 处理鼠标拖入的文件/文件夹（运行在主线程，直接改 UI）
func (g *guiApp) onDropped(uris []fyne.URI) {
	got, skipped := 0, 0
	for _, u := range uris {
		p := u.Path()
		if p == "" {
			continue
		}
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			// 拖入文件夹：收集一层内的图片
			entries, e := os.ReadDir(p)
			if e != nil {
				skipped++
				continue
			}
			for _, en := range entries {
				cp := filepath.Join(p, en.Name())
				if isSupported(cp) {
					g.enqueue(cp)
					got++
				}
			}
			continue
		}
		if isSupported(p) {
			g.lastDir = filepath.Dir(p)
			g.enqueue(p)
			got++
		} else {
			skipped++
		}
	}
	// 这里运行在主线程（GLFW drop 回调），直接更新 UI，不能再包 fyne.DoAndWait
	switch {
	case got == 0 && skipped == 0:
		g.status.SetText("没有拖入任何文件")
	case got == 0:
		g.status.SetText(fmt.Sprintf("忽略 %d 个非图片文件（仅支持 png/jpg/jpeg/bmp/webp）", skipped))
	case skipped > 0:
		g.status.SetText(fmt.Sprintf("已加入 %d 个任务，忽略 %d 个非图片", got, skipped))
	default:
		g.status.SetText(fmt.Sprintf("已加入 %d 个任务，开始处理…", got))
	}
	g.beginBatch(got) // 只登记计数，UI 由后台 worker 刷新
}

// ---------------------------------------------------------------- 视图

func (g *guiApp) refreshGrid() {
	g.grid.RemoveAll()
	size := cardSizeFor(g.totalCards())
	for pi, p := range g.pages {
		for _, c := range p.cards {
			label := fmt.Sprintf("第 %d 页 / 共 %d 页", pi+1, len(g.pages))
			if c.name != "" {
				label += " · " + c.name
			}
			g.grid.Add(makeCard(c, label, size))
		}
	}
	if g.totalCards() == 0 {
		ph := widget.NewLabel("尚未导入图片\n\n把身份证照片拖进本窗口，或点击『导入图片』\n" +
			"拍在一张上的正反面、分开拍的单张，都会自动识别；可连续导入多人")
		ph.Alignment = fyne.TextAlignCenter
		g.grid.Add(container.NewCenter(container.NewPadded(ph)))
	}
	g.grid.Refresh()

	// 页面结构一变（导入/清空/反转），过期结论就可能变，警示条跟着刷
	g.refreshWarn()

	if g.btnPreviewBig != nil {
		g.btnPreviewBig.SetEnabled(g.totalCards() > 0)
	}
}

// ---------------------------------------------------------------- 有效期 / 过期警示

// expirySummary 汇总所有已过期的卡片，返回 (文案, 张数)。
// 没有任何过期时文案为空串 —— 警示条据此决定显示还是隐藏。
//
// 同一页只报一次（正常一页只有一张国徽面，重复导入时才可能出现两张）。
// 名单最多列两页：canvas.Text 不换行，超过两页会顶出窗口宽度，
// 那种情况改成一句「详见各卡片」，具体的到期日卡片上本来就是红字。
func (g *guiApp) expirySummary() (string, int) {
	now := time.Now()
	var items []string
	n := 0
	for pi, p := range g.pages {
		var first *cardSlot
		for ci := range p.cards {
			c := &p.cards[ci]
			if !c.exp.Expired(now) {
				continue
			}
			n++
			if first == nil {
				first = c
			}
		}
		if first == nil {
			continue
		}
		// 姓名印在人像面，而有效期只在国徽面 —— 过期的那张卡片本身没有名字，
		// 所以这里按「页」取名字（pageName 会优先取正面的姓名）
		who := g.pageName(pi)
		if who == "" {
			who = first.name
		}
		if who == "" {
			who = "未识别姓名"
		}
		items = append(items, fmt.Sprintf("第 %d 页 %s（%s 到期）",
			pi+1, who, first.exp.End.Format("2006.01.02")))
	}
	if n == 0 {
		return "", 0
	}
	const head = "注意：有 %d 张身份证已过期，请勿用于办理业务"
	if len(items) <= 2 {
		return fmt.Sprintf(head+" —— %s", n, strings.Join(items, "；")), n
	}
	return fmt.Sprintf(head+"（各张到期日见卡片上的红字）", n), n
}

// refreshWarn 按当前页面刷新顶部过期警示条（无过期则整条隐藏）
func (g *guiApp) refreshWarn() {
	if g.warnRow == nil || g.warnText == nil {
		return
	}
	msg, _ := g.expirySummary()
	if msg == "" {
		g.warnRow.Hide()
		return
	}
	g.warnText.Text = msg
	g.warnText.Refresh()
	g.warnRow.Show()
	g.warnRow.Refresh()
}

// cardSizeFor 按已导入张数决定网格卡片的显示尺寸。
// 卡片比例恒等于证件 (1012×638 ≈ 1.586)，不变形；
// 张数越多卡片越小——用户明确要求「窗口大小不变的情况下，缩小预览图片」，
// 否则多人的时候一屏只能看到两三张，来回滚动很难受。
func cardSizeFor(n int) fyne.Size {
	switch {
	case n <= 2:
		return fyne.NewSize(400, 252) // 只有一两个人时保持原大小
	case n <= 4:
		return fyne.NewSize(290, 183)
	case n <= 8:
		return fyne.NewSize(226, 143)
	default:
		return fyne.NewSize(186, 117)
	}
}

// makeCard 造一张卡片（正面/反面缩略图 + 说明文字）。
// 注意：widget.Card 只画阴影、不画背景（它没有独立的背景色），
// 直接放进窗口会透出灰底，看不出卡片边界，所以这里自己垫白底 + 圆角 + 细边。
func makeCard(c cardSlot, pageLabel string, size fyne.Size) fyne.CanvasObject {
	ci := canvas.NewImageFromImage(c.img)
	ci.FillMode = canvas.ImageFillContain
	ci.ScaleMode = canvas.ImageScaleSmooth

	title := canvas.NewText(sideName(c.side), cForeground)
	title.TextSize = 14
	title.TextStyle = fyne.TextStyle{Bold: true}

	sub := canvas.NewText(pageLabel+" · "+filepath.Base(c.path), cSecondary)
	sub.TextSize = 11

	body := container.NewVBox(title, sub)
	if el := expiryLine(c); el != nil {
		body.Add(el)
	}
	body.Add(container.NewGridWrap(size, ci))

	// Fyne 的圆角矩形会忽略 StrokeColor（画成黑色），所以用 roundedPanel 叠层模拟描边
	return roundedPanel(cSurface, cBorder, container.NewPadded(body))
}

// expiryLine 生成卡片上的有效期提示：
//
//	已过期 → 红字加粗，并把到期日写出来（这是要人立刻看见的那一句）
//	正常   → 灰字小号，只作核对用，不抢注意力
//	没认出来 → 不显示（人像面本来就没有有效期，不能凭空写「有效」）
func expiryLine(c cardSlot) fyne.CanvasObject {
	if !c.exp.Known {
		return nil
	}
	if c.exp.Expired(time.Now()) {
		t := canvas.NewText("已过期 · "+c.exp.End.Format("2006.01.02")+" 到期", cError)
		t.TextSize = 13
		t.TextStyle = fyne.TextStyle{Bold: true}
		return t
	}
	if c.exp.LongTerm {
		t := canvas.NewText("有效期：长期", cSecondary)
		t.TextSize = 11
		return t
	}
	t := canvas.NewText("有效期至 "+c.exp.End.Format("2006.01.02"), cSecondary)
	t.TextSize = 11
	return t
}

func sideName(s string) string {
	switch s {
	case detect.SideFront:
		return "正面（人像页）"
	case detect.SideBack:
		return "反面（国徽页）"
	}
	return "未判定"
}
