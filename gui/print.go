//go:build windows

// 真·打印：弹出 Windows 系统打印对话框让用户选打印机、份数、纸张，
// 拿到打印机 DC 后用 GDI 的 StretchDIBits 直接把位图送到打印机。
// 与之前 ShellExecute("print") 的区别：不再依赖 PDF 关联程序，
// 不产生任何中间文件，也不会被 Edge 之类的默认程序抢走打印行为。

package main

import (
	"errors"
	"fmt"
	"image"
	"runtime"
	"syscall"
	"unsafe"
)

// ---------------------------------------------------------------- 常量

const (
	// PRINTDLG / PRINTDLGEX 通用 Flags
	PD_ALLPAGES         = 0x00000000
	PD_NOSELECTION      = 0x00000004
	PD_NOPAGENUMS       = 0x00000008
	PD_RETURNDC         = 0x00000100 // 返回可直接打印的 DC
	PD_USEDEVMODECOPIES = 0x00040000 // 让对话框自己处理份数
	PD_HIDEPRINTTOFILE  = 0x00100000 // 隐藏"打印到文件"
	PD_NOWARNING        = 0x00800000

	// PRINTDLGEX 的结果（回写到 dwResultAction）
	PD_RESULT_CANCEL = 0
	PD_RESULT_PRINT  = 1
	PD_RESULT_APPLY  = 2

	// PRINTDLGEX 的 nStartPage 特殊值：从"常规"标签页开始
	START_PAGE_GENERAL = 0xFFFFFFFF

	// GetDeviceCaps 索引
	HORZRES    = 8  // 可打印区域宽度（设备像素）
	VERTRES    = 10 // 可打印区域高度
	LOGPIXELSX = 88
	LOGPIXELSY = 90

	// StretchDIBits
	DIB_RGB_COLORS = 0
	BI_RGB         = 0
	SRCCOPY        = 0x00CC0020
	GDI_ERROR      = 0xFFFFFFFF
)

var errPrintCancelled = errors.New("用户取消了打印")

// ---------------------------------------------------------------- 结构体
//
// 字段顺序与大小必须和 Win32 的 64 位布局一致。
// Go 编译器会在 uint16 后自动补 2 字节、在 uint32 后自动补 4 字节，
// 以保证后续 uintptr 按 8 字节对齐，这正好匹配 C 的同款对齐规则。

// PRINTPAGERANGE：打印页码范围，8 字节。
// PrintDlgEx 强制要求至少预置一个，即使不使用页码范围也要给。
type printPageRange struct {
	nFromPage uint32
	nToPage   uint32
}

// PRINTDLGEXW：64 位下 sizeof = 136。
// PrintDlgEx 弹出的是"打印属性表"（带 常规/布局/纸张质量 等标签页），
// 也就是 Win7 / Win10 时代大家熟悉的经典打印对话框样式。
type printDlgExW struct {
	lStructSize         uint32
	hwndOwner           uintptr
	hDevMode            uintptr
	hDevNames           uintptr
	hDC                 uintptr
	flags               uint32
	flags2              uint32
	exclusionFlags      uint32
	nPageRanges         uint32
	nMaxPageRanges      uint32
	lpPageRanges        uintptr
	nMinPage            uint32
	nMaxPage            uint32
	nCopies             uint32
	hInstance           uintptr
	lpPrintTemplateName uintptr
	lpCallback          uintptr
	nPropertyPages      uint32
	lphPropertyPages    uintptr
	nStartPage          uint32
	dwResultAction      uint32
}

// PRINTDLGW（旧式单页打印对话框，作为 PrintDlgEx 不可用时的后备）
// 64 位下 sizeof = 120
type printDlgW struct {
	lStructSize         uint32  // 0
	hwndOwner           uintptr // 8
	hDevMode            uintptr // 16
	hDevNames           uintptr // 24
	hDC                 uintptr // 32
	flags               uint32  // 40
	nFromPage           uint16  // 44
	nToPage             uint16  // 46
	nMinPage            uint16  // 48
	nMaxPage            uint16  // 50
	nCopies             uint16  // 52
	hInstance           uintptr // 56（前有 2 字节自动填充）
	lCustData           uintptr // 64
	lpfnPrintHook       uintptr // 72
	lpfnSetupHook       uintptr // 80
	lpPrintTemplateName uintptr // 88
	lpSetupTemplateName uintptr // 96
	hPrintTemplate      uintptr // 104
	hSetupTemplate      uintptr // 112
}

// DOCINFOW：64 位下 sizeof = 40
type docInfoW struct {
	cbSize       int32   // 0
	lpszDocName  uintptr // 8（前有 4 字节自动填充）
	lpszOutput   uintptr // 16
	lpszDatatype uintptr // 24
	fwType       uint32  // 32
}

// BITMAPINFOHEADER：40 字节
type bitmapInfoHeader struct {
	biSize          uint32
	biWidth         int32
	biHeight        int32
	biPlanes        uint16
	biBitCount      uint16
	biCompression   uint32
	biSizeImage     uint32
	biXPelsPerMeter int32
	biYPelsPerMeter int32
	biClrUsed       uint32
	biClrImportant  uint32
}

// BITMAPINFO = 头 + 1 个 RGBQUAD，共 44 字节
type bitmapInfo struct {
	bmiHeader bitmapInfoHeader
	bmiColors [4]byte
}

// ---------------------------------------------------------------- 系统调用

var (
	modComDlg32    = syscall.NewLazyDLL("comdlg32.dll")
	procPrintDlgEx = modComDlg32.NewProc("PrintDlgExW")
	procPrintDlg   = modComDlg32.NewProc("PrintDlgW")
	procCDErr      = modComDlg32.NewProc("CommDlgExtendedError")

	modGdi32      = syscall.NewLazyDLL("gdi32.dll")
	procStartDoc  = modGdi32.NewProc("StartDocW")
	procStartPage = modGdi32.NewProc("StartPage")
	procEndPage   = modGdi32.NewProc("EndPage")
	procEndDoc    = modGdi32.NewProc("EndDoc")
	procStretch   = modGdi32.NewProc("StretchDIBits")
	procDevCaps   = modGdi32.NewProc("GetDeviceCaps")
	procDeleteDC  = modGdi32.NewProc("DeleteDC")

	procGlobalFree = modKernel32.NewProc("GlobalFree")
)

func commDlgExtendedError() uintptr {
	r, _, _ := syscall.SyscallN(procCDErr.Addr())
	return r
}

// ---------------------------------------------------------------- 自检

// structLayoutReport 输出结构体布局，核对是否与 Win32 的 64 位布局一致。
// 结构体差一个字节，PrintDlgW 就会读到垃圾甚至崩溃，所以这一步值得单独验证。
func structLayoutReport() {
	var pd printDlgW
	var pdx printDlgExW
	var pr printPageRange
	var di docInfoW
	var bi bitmapInfo

	// PRINTDLGEXW 是最容易出错的一个：结构体尺寸写错，对话框会直接崩溃而不是报错
	fmt.Printf("PRINTDLGEXW size=%d (期望 136)\n", unsafe.Sizeof(pdx))
	fmt.Printf("  lStructSize@%d hwndOwner@%d hDevMode@%d hDevNames@%d hDC@%d flags@%d flags2@%d\n",
		unsafe.Offsetof(pdx.lStructSize), unsafe.Offsetof(pdx.hwndOwner),
		unsafe.Offsetof(pdx.hDevMode), unsafe.Offsetof(pdx.hDevNames),
		unsafe.Offsetof(pdx.hDC), unsafe.Offsetof(pdx.flags), unsafe.Offsetof(pdx.flags2))
	fmt.Printf("  exclusionFlags@%d nPageRanges@%d nMaxPageRanges@%d lpPageRanges@%d\n",
		unsafe.Offsetof(pdx.exclusionFlags), unsafe.Offsetof(pdx.nPageRanges),
		unsafe.Offsetof(pdx.nMaxPageRanges), unsafe.Offsetof(pdx.lpPageRanges))
	fmt.Printf("  nMinPage@%d nMaxPage@%d nCopies@%d hInstance@%d lpPrintTemplateName@%d lpCallback@%d\n",
		unsafe.Offsetof(pdx.nMinPage), unsafe.Offsetof(pdx.nMaxPage),
		unsafe.Offsetof(pdx.nCopies), unsafe.Offsetof(pdx.hInstance),
		unsafe.Offsetof(pdx.lpPrintTemplateName), unsafe.Offsetof(pdx.lpCallback))
	fmt.Printf("  nPropertyPages@%d lphPropertyPages@%d nStartPage@%d dwResultAction@%d\n",
		unsafe.Offsetof(pdx.nPropertyPages), unsafe.Offsetof(pdx.lphPropertyPages),
		unsafe.Offsetof(pdx.nStartPage), unsafe.Offsetof(pdx.dwResultAction))
	fmt.Printf("PRINTPAGERANGE size=%d (期望 8)\n", unsafe.Sizeof(pr))

	fmt.Printf("PRINTDLGW size=%d (期望 120)\n", unsafe.Sizeof(pd))
	fmt.Printf("  lStructSize@%d hwndOwner@%d hDevMode@%d hDevNames@%d hDC@%d flags@%d\n",
		unsafe.Offsetof(pd.lStructSize), unsafe.Offsetof(pd.hwndOwner),
		unsafe.Offsetof(pd.hDevMode), unsafe.Offsetof(pd.hDevNames),
		unsafe.Offsetof(pd.hDC), unsafe.Offsetof(pd.flags))
	fmt.Printf("  nFromPage@%d nToPage@%d nMinPage@%d nMaxPage@%d nCopies@%d hInstance@%d\n",
		unsafe.Offsetof(pd.nFromPage), unsafe.Offsetof(pd.nToPage),
		unsafe.Offsetof(pd.nMinPage), unsafe.Offsetof(pd.nMaxPage),
		unsafe.Offsetof(pd.nCopies), unsafe.Offsetof(pd.hInstance))
	fmt.Printf("  lCustData@%d lpfnPrintHook@%d lpfnSetupHook@%d lpPrintTemplateName@%d\n",
		unsafe.Offsetof(pd.lCustData), unsafe.Offsetof(pd.lpfnPrintHook),
		unsafe.Offsetof(pd.lpfnSetupHook), unsafe.Offsetof(pd.lpPrintTemplateName))
	fmt.Printf("  lpSetupTemplateName@%d hPrintTemplate@%d hSetupTemplate@%d\n",
		unsafe.Offsetof(pd.lpSetupTemplateName), unsafe.Offsetof(pd.hPrintTemplate),
		unsafe.Offsetof(pd.hSetupTemplate))

	fmt.Printf("DOCINFOW size=%d (期望 40) cbSize@%d lpszDocName@%d lpszOutput@%d lpszDatatype@%d fwType@%d\n",
		unsafe.Sizeof(di), unsafe.Offsetof(di.cbSize), unsafe.Offsetof(di.lpszDocName),
		unsafe.Offsetof(di.lpszOutput), unsafe.Offsetof(di.lpszDatatype), unsafe.Offsetof(di.fwType))

	fmt.Printf("BITMAPINFOHEADER size=%d (期望 40) biSize@%d biWidth@%d biHeight@%d biSizeImage@%d\n",
		unsafe.Sizeof(bi.bmiHeader), unsafe.Offsetof(bi.bmiHeader.biSize),
		unsafe.Offsetof(bi.bmiHeader.biWidth), unsafe.Offsetof(bi.bmiHeader.biHeight),
		unsafe.Offsetof(bi.bmiHeader.biSizeImage))
	fmt.Printf("BITMAPINFO size=%d (期望 44)\n", unsafe.Sizeof(bi))

	// API 能否加载（LazyDLL 只有 Find() 才真正去解析导出表）
	for _, p := range []*syscall.LazyProc{
		procPrintDlgEx, procPrintDlg, procCDErr, procStartDoc, procStartPage,
		procEndPage, procEndDoc, procStretch, procDevCaps, procDeleteDC, procGlobalFree,
	} {
		if err := p.Find(); err != nil {
			fmt.Printf("  API 加载失败: %v\n", err)
		}
	}
	fmt.Printf("  API 全部加载完成\n")
}

// ---------------------------------------------------------------- 版式

// pageLayout 描述一个打印版式（对应照片查看器右侧的「全页照片 / 13 × 18 厘米 (2)」列表）。
// cellW/cellH 是每张成品页在纸上的占位（厘米）；perPage 是一页纸放几张。
type pageLayout struct {
	name    string
	perPage int
	cellW   float64
	cellH   float64
}

// 全页版式：整张 A4 铺满可打印区
var fullPageLayout = pageLayout{name: "全页照片", perPage: 1, cellW: 21.0, cellH: 29.7}

// pageLayouts 与照片查看器一致的三种版式
var pageLayouts = []pageLayout{
	fullPageLayout,
	{name: "13 × 18 厘米 (2)", perPage: 2, cellW: 18.0, cellH: 13.0},
	{name: "20 × 25 厘米 (1)", perPage: 1, cellW: 20.0, cellH: 25.0},
}

// outPageCount 一个版式下，n 张成品页要打几张纸
func outPageCount(l pageLayout, n int) int {
	return (n + l.perPage - 1) / l.perPage
}

// cellRects 返回某张纸上每张成品页的占位矩形，分量 = 相对可打印区的比例
// {x, y, w, h}。整页版式恒为 {0,0,1,1}；多张版式竖排、水平与垂直都居中。
func cellRects(l pageLayout, count int) [][4]float64 {
	if l.perPage <= 1 {
		return [][4]float64{{0, 0, 1, 1}}
	}
	w := l.cellW / 21.0
	h := l.cellH / 29.7
	if w > 1 {
		w = 1
	}
	// 高度放不下时均匀压缩，保证 count 张都完整落在纸上
	if h*float64(count) > 0.96 {
		h = 0.96 / float64(count)
	}
	gap := 0.5 / 29.7 // 格间距固定 5 毫米
	total := float64(count)*h + float64(count-1)*gap
	if total > 1 {
		total = 1
	}
	top := (1 - total) / 2
	out := make([][4]float64, count)
	for j := range out {
		out[j] = [4]float64{0.5 - w/2, top + float64(j)*(h+gap), w, h}
	}
	return out
}

// ---------------------------------------------------------------- 打印

// printerDC 包住打印对话框返回的打印机资源，统一负责释放。
type printerDC struct {
	hdc                 uintptr
	copies              int
	hDevMode, hDevNames uintptr
}

func (p *printerDC) Release() {
	if p.hdc != 0 {
		syscall.SyscallN(procDeleteDC.Addr(), p.hdc)
		p.hdc = 0
	}
	if p.hDevMode != 0 {
		syscall.SyscallN(procGlobalFree.Addr(), p.hDevMode)
		p.hDevMode = 0
	}
	if p.hDevNames != 0 {
		syscall.SyscallN(procGlobalFree.Addr(), p.hDevNames)
		p.hDevNames = 0
	}
}

// pickPrinterDC 弹出打印对话框，返回可用的打印机 DC。
//
// 优先用 **PrintDlgExW**：它弹的是"打印属性表"（带 常规 / 布局 / 纸张质量 标签页），
// 也就是 Win7 / Win10 的经典打印对话框样式；万一它不可用（比如某些精简环境
// comdlg32 里没有导出），再退回单页的 PrintDlgW。
func pickPrinterDC() (*printerDC, error) {
	// PrintDlgEx 内部依赖 COM，必须先初始化
	if coInit() {
		defer syscall.SyscallN(procCoUn.Addr())
	}

	// ---- 首选：PrintDlgExW（经典属性表）----
	if procPrintDlgEx.Find() == nil {
		pr := printPageRange{nFromPage: 1, nToPage: 1} // 必须预置，否则对话框不弹
		var pdx printDlgExW
		pdx.lStructSize = uint32(unsafe.Sizeof(pdx))
		pdx.hwndOwner = foregroundHWND()
		pdx.flags = PD_RETURNDC | PD_NOPAGENUMS | PD_NOSELECTION |
			PD_USEDEVMODECOPIES | PD_HIDEPRINTTOFILE
		pdx.nPageRanges = 1
		pdx.nMaxPageRanges = 1
		pdx.lpPageRanges = uintptr(unsafe.Pointer(&pr))
		pdx.nMinPage = 1
		pdx.nMaxPage = 1
		pdx.nCopies = 1
		pdx.nStartPage = START_PAGE_GENERAL

		// PrintDlgEx 返回 HRESULT（成功为 0），与 PrintDlg 的 BOOL 不同，别搞混
		hr, _, _ := syscall.SyscallN(procPrintDlgEx.Addr(), uintptr(unsafe.Pointer(&pdx)))
		runtime.KeepAlive(pr)

		if hr == 0 { // S_OK
			out := &printerDC{
				hdc:       pdx.hDC,
				copies:    int(pdx.nCopies),
				hDevMode:  pdx.hDevMode,
				hDevNames: pdx.hDevNames,
			}
			switch pdx.dwResultAction {
			case PD_RESULT_PRINT:
				if out.hdc == 0 {
					out.Release()
					return nil, errors.New("未能获取打印机设备上下文")
				}
				if out.copies < 1 {
					out.copies = 1
				}
				return out, nil
			default: // 取消 / 应用后取消
				out.Release()
				return nil, errPrintCancelled
			}
		}
		// PrintDlgEx 失败 → 落回 PrintDlg
	}

	// ---- 后备：PrintDlgW（单页）----
	var pd printDlgW
	pd.lStructSize = uint32(unsafe.Sizeof(pd))
	pd.hwndOwner = foregroundHWND()
	pd.flags = PD_RETURNDC | PD_NOPAGENUMS | PD_NOSELECTION |
		PD_USEDEVMODECOPIES | PD_HIDEPRINTTOFILE
	pd.nCopies = 1

	ret, _, _ := syscall.SyscallN(procPrintDlg.Addr(), uintptr(unsafe.Pointer(&pd)))
	if ret == 0 {
		if code := commDlgExtendedError(); code != 0 {
			return nil, fmt.Errorf("打印对话框打开失败（错误码 %d）", code)
		}
		return nil, errPrintCancelled
	}
	if pd.hDC == 0 {
		return nil, errors.New("未能获取打印机设备上下文")
	}
	copies := int(pd.nCopies)
	if copies < 1 {
		copies = 1
	}
	return &printerDC{
		hdc:       pd.hDC,
		copies:    copies,
		hDevMode:  pd.hDevMode,
		hDevNames: pd.hDevNames,
	}, nil
}

// dib 是 GDI StretchDIBits 需要的位图：24bpp BGR、自下而上、每行按 4 字节对齐。
type dib struct {
	pix     []byte
	info    bitmapInfo
	w, h    int
	rowSize int
}

// toDIB 把图像转成 GDI 要的 DIB 布局。
func toDIB(img image.Image) dib {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	rowSize := (w*3 + 3) / 4 * 4 // 每行按 4 字节对齐
	pix := make([]byte, rowSize*h)
	for y := 0; y < h; y++ {
		// biHeight 为正表示 DIB 是自下而上的，所以第 0 行放原图最后一行
		srcY := b.Min.Y + (h - 1 - y)
		dst := pix[y*rowSize:]
		for x := 0; x < w; x++ {
			r, g, bb, _ := img.At(b.Min.X+x, srcY).RGBA()
			dst[x*3+0] = byte(bb >> 8) // B
			dst[x*3+1] = byte(g >> 8)  // G
			dst[x*3+2] = byte(r >> 8)  // R
		}
	}
	var bi bitmapInfo
	bi.bmiHeader.biSize = uint32(unsafe.Sizeof(bi.bmiHeader))
	bi.bmiHeader.biWidth = int32(w)
	bi.bmiHeader.biHeight = int32(h) // 正数 = 自下而上
	bi.bmiHeader.biPlanes = 1
	bi.bmiHeader.biBitCount = 24
	bi.bmiHeader.biCompression = BI_RGB
	bi.bmiHeader.biSizeImage = uint32(rowSize * h)
	return dib{pix: pix, info: bi, w: w, h: h, rowSize: rowSize}
}

// dcIsLandscape 判断驱动实际给出的页面是不是横向。
// 个别驱动会无视 DEVMODE.dmOrientation，这时若仍把「已旋转的横向页」送进去，
// 会被等比缩到 70% 居中——用户看到的就是「横向打印图片变小了」。
func dcIsLandscape(hdc uintptr) bool {
	h, _, _ := syscall.SyscallN(procDevCaps.Addr(), hdc, HORZRES)
	v, _, _ := syscall.SyscallN(procDevCaps.Addr(), hdc, VERTRES)
	return h > v
}

// printImagesDirect 弹出打印对话框并把多张 A4 依次打印到所选打印机。
//
// 只 StartDoc 一次、每页各自 StartPage/EndPage —— 这正是「一个打印任务里有多页」的做法，
// 若每页都重新 StartDoc，驱动会拆成多个独立作业，页序和份数都可能出问题。
// 返回 (提示语, error)；用户取消时返回 errPrintCancelled。
func printImagesDirect(imgs []image.Image, docName string) (string, error) {
	if len(imgs) == 0 {
		return "", errors.New("没有可打印的页面")
	}
	pd, err := pickPrinterDC()
	if err != nil {
		return "", err
	}
	defer pd.Release()
	return printPages(pd.hdc, imgs, docName, fullPageLayout, false, pd.copies)
}

// printPages 把多张 A4 成品页按版式送到一台已打开的打印机 DC。
//
// l 决定一张纸上放几张、每张占多大（照片查看器的「全页照片 / 13 × 18 (2)」）。
// 份数优先交给驱动（DEVMODE.dmCopies），绝大多数驱动都支持；
// 应用层只送一遍，避免驱动复制 × 应用循环 = 份数翻倍。
// fitBorder=false 等比缩放放进格子并居中（留白）；true 则放大到铺满格子、超出裁掉
// （即照片查看器里那个「适应边框打印」的行为）。
func printPages(hdc uintptr, imgs []image.Image, docName string, l pageLayout, fitBorder bool, copies int) (string, error) {
	if docName == "" {
		docName = "A4 证件排版"
	}
	namePtr, keepName := utf16ptr(docName)
	var di docInfoW
	di.cbSize = int32(unsafe.Sizeof(di))
	di.lpszDocName = uintptr(unsafe.Pointer(namePtr))

	r, _, _ := syscall.SyscallN(procStartDoc.Addr(), hdc, uintptr(unsafe.Pointer(&di)))
	runtime.KeepAlive(keepName)
	if r <= 0 {
		return "", errors.New("StartDoc 失败，打印任务未能开始")
	}

	horzRes, _, _ := syscall.SyscallN(procDevCaps.Addr(), hdc, HORZRES)
	vertRes, _, _ := syscall.SyscallN(procDevCaps.Addr(), hdc, VERTRES)
	if horzRes == 0 || vertRes == 0 {
		// 取不到可打印区就按 2480×3508 的 1:1 输出兜底
		horzRes, vertRes = 2480, 3508
	}

	lastScale := 1.0
	failed := false
	sheets := outPageCount(l, len(imgs))
	for p := 0; p < sheets && !failed; p++ {
		start := p * l.perPage
		end := start + l.perPage
		if end > len(imgs) {
			end = len(imgs)
		}
		slice := imgs[start:end]
		rects := cellRects(l, len(slice))

		r, _, _ = syscall.SyscallN(procStartPage.Addr(), hdc)
		if r <= 0 {
			failed = true
			break
		}

		for j, img := range slice {
			d := toDIB(img)
			rect := rects[j]
			cx := int(float64(horzRes) * float64(rect[0]))
			cy := int(float64(vertRes) * float64(rect[1]))
			cw := int(float64(horzRes) * float64(rect[2]))
			ch := int(float64(vertRes) * float64(rect[3]))

			// 缩放：contain（留白）或 cover（适应边框，超出部分被页面边界裁掉）
			scale := float64(cw) / float64(d.w)
			if s2 := float64(ch) / float64(d.h); s2 < scale {
				scale = s2
			}
			if fitBorder {
				scale = float64(cw) / float64(d.w)
				if s2 := float64(ch) / float64(d.h); s2 > scale {
					scale = s2
				}
			}
			lastScale = scale
			dw := int(float64(d.w) * scale)
			dh := int(float64(d.h) * scale)
			dx := cx + (cw-dw)/2
			dy := cy + (ch-dh)/2

			// 12 个参数：目标 x/y/w/h + 源 x/y/w/h + 位数据 + 位图信息 + 用法 + ROP
			sret, _, _ := syscall.SyscallN(procStretch.Addr(),
				hdc,
				uintptr(dx), uintptr(dy), uintptr(dw), uintptr(dh),
				0, 0, uintptr(d.w), uintptr(d.h),
				uintptr(unsafe.Pointer(&d.pix[0])),
				uintptr(unsafe.Pointer(&d.info)),
				DIB_RGB_COLORS,
				SRCCOPY,
			)
			if sret == GDI_ERROR {
				failed = true
				break
			}
		}
		syscall.SyscallN(procEndPage.Addr(), hdc)
	}
	syscall.SyscallN(procEndDoc.Addr(), hdc)

	if failed {
		return "", errors.New("送页失败，打印任务未完整送出")
	}

	if copies < 1 {
		copies = 1
	}
	if sheets > 1 {
		return fmt.Sprintf("已发送到打印机（%d 页 · %d 份 · 缩放 %.0f%%）",
			sheets, copies, lastScale*100), nil
	}
	if copies > 1 {
		return fmt.Sprintf("已发送到打印机（%d 份 · 缩放 %.0f%%）", copies, lastScale*100), nil
	}
	return fmt.Sprintf("已发送到打印机（缩放 %.0f%%）", lastScale*100), nil
}
