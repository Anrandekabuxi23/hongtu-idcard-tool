//go:build windows

package main

import (
	"os"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

// SPI_GETWORKAREA：取主显示器的「工作区」，即屏幕减去任务栏后的可用矩形。
// 必须用它而不是 SM_CYSCREEN，否则算出来的可用高度会把任务栏也算进去，
// 预览窗口开到那个高度时，最底下的按钮正好被任务栏盖住 —— 用户看到的就是「打印按钮没了」。
const spiGetWorkArea = 0x0030

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

// workAreaHeightPx 返回主显示器工作区高度（物理像素）。
// 取不到时返回 1040（1080p 屏幕减去任务栏后的常见值）作为兜底，
// 保证后续布局计算永远有个合理基数，不会因为 0 把窗口压没。
func workAreaHeightPx() int {
	user32 := syscall.NewLazyDLL("user32.dll")
	proc := user32.NewProc("SystemParametersInfoW")
	if proc == nil || proc.Find() != nil {
		return 1040
	}
	// IDM_SCREENH：调布局时用来假装自己是一台矮笔记本（比如 768），
	// 不用真去换显示器就能验证小屏下的自适应
	if s := os.Getenv("IDM_SCREENH"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 300 {
			return n
		}
	}
	var r winRect
	ret, _, _ := proc.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&r)), 0)
	if ret == 0 {
		return 1040
	}
	h := int(r.Bottom - r.Top)
	if h < 300 {
		return 1040
	}
	return h
}

// workAreaRect 返回主显示器工作区矩形（物理像素，已排除任务栏）
func workAreaRect() (winRect, bool) {
	user32 := syscall.NewLazyDLL("user32.dll")
	proc := user32.NewProc("SystemParametersInfoW")
	if proc == nil || proc.Find() != nil {
		return winRect{}, false
	}
	var r winRect
	ret, _, _ := proc.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&r)), 0)
	return r, ret != 0
}

// windowRectByTitle 按标题找到窗口，返回它在屏幕上的矩形（物理像素）。
// 只给自检用：判断窗口是不是真的完整落在工作区里，
// 光看 Fyne 的逻辑尺寸不算数——高 DPI 下它和真实像素差着一截。
func windowRectByTitle(title string) (winRect, bool) {
	user32 := syscall.NewLazyDLL("user32.dll")
	find := user32.NewProc("FindWindowW")
	get := user32.NewProc("GetWindowRect")
	if find == nil || get == nil || find.Find() != nil || get.Find() != nil {
		return winRect{}, false
	}
	p, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return winRect{}, false
	}
	hwnd, _, _ := find.Call(0, uintptr(unsafe.Pointer(p)))
	if hwnd == 0 {
		return winRect{}, false
	}
	var r winRect
	ret, _, _ := get.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	if ret == 0 {
		return winRect{}, false
	}
	return r, true
}

// centerInWorkArea 把窗口摆到「工作区」正中，而不是整个屏幕正中。
//
// Fyne 自带的 CenterOnScreen 是按整个屏幕高度居中的，任务栏那一截也被算进去，
// 结果窗口底部正好压在任务栏下面 —— 实测窗口底边跑到 1613，而工作区只到 1540，
// 最底下的导出/打印按钮就这么被任务栏盖住了。所以这里用 SetWindowPos 自己摆。
func centerInWorkArea(title string) {
	// 刚 Show 完 HWND 未必已经建好，放到后台重试，最多等 1 秒。
	// 放在 goroutine 里是为了不卡住界面刷新
	go func() {
		for i := 0; i < 20; i++ {
			if moveToWorkAreaCenter(title) {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
}

func moveToWorkAreaCenter(title string) bool {
	user32 := syscall.NewLazyDLL("user32.dll")
	find := user32.NewProc("FindWindowW")
	pos := user32.NewProc("SetWindowPos")
	if find == nil || pos == nil || find.Find() != nil || pos.Find() != nil {
		return false
	}
	p, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return false
	}
	hwnd, _, _ := find.Call(0, uintptr(unsafe.Pointer(p)))
	if hwnd == 0 {
		return false
	}
	var r winRect
	if ret, _, _ := getWindowRect(hwnd, &r); ret == 0 {
		return false
	}
	wa, ok := workAreaRect()
	if !ok {
		return false
	}
	w, h := r.Right-r.Left, r.Bottom-r.Top
	waW, waH := wa.Right-wa.Left, wa.Bottom-wa.Top
	x := wa.Left + (waW-w)/2
	y := wa.Top + (waH-h)/2
	// 窗口比工作区还高时优先保住顶部，至少标题栏和上半部分能看见
	if h > waH {
		y = wa.Top
	}
	if x < wa.Left {
		x = wa.Left
	}
	// SWP_NOSIZE|SWP_NOZORDER|SWP_NOACTIVATE
	ret, _, _ := pos.Call(hwnd, 0, uintptr(x), uintptr(y), 0, 0, 0x0001|0x0004|0x0010)
	return ret != 0
}

func getWindowRect(hwnd uintptr, r *winRect) (uintptr, uintptr, error) {
	user32 := syscall.NewLazyDLL("user32.dll")
	proc := user32.NewProc("GetWindowRect")
	return proc.Call(hwnd, uintptr(unsafe.Pointer(r)))
}

// winChromeH 窗口非客户区占用的高度（标题栏 + 上下边框 + 阴影）。
// 这是经验值：拿精确值要 AdjustWindowRectEx 且需要真实 HWND，成本远高于收益。
// 取 110 而不取实际约 90，是故意多留一截——
// 实测 Resize(946) 得到的画布是 951，Fyne 与 Win32 之间有约 5px 的舍入差，
// 不多留余量窗口就会贴着屏幕边缘，任务栏一压还是会把最底下的按钮盖住。
const winChromeH = 110

// availContentHeight 返回内容区最大可用高度（Fyne 逻辑单位）。
//
// 注意 Fyne 用的是 DPI 缩放后的逻辑像素，而 Windows API 返回物理像素，
// 直接相减在 125%/150% 缩放的机器上会算错一大截，所以必须除以缩放系数。
//
// canvasScale 由调用方传主窗口的 Canvas().Scale()：预览窗口刚创建时它自己
// 的 Scale 可能还没定，用主窗口的更稳。
func availContentHeight(canvasScale float32) int {
	s := float64(canvasScale)
	if s < 0.5 || s > 4 {
		s = 1
	}
	h := int(float64(workAreaHeightPx())/s) - winChromeH - 24
	if h < 460 {
		h = 460
	}
	return h
}
