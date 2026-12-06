//go:build windows

// 本文件用 Windows 原生 Common Item Dialog（IFileOpenDialog / IFileSaveDialog）
// 替换 Fyne 自绘的文件对话框，得到 Win11 风格（左侧快速访问、多选、最近使用、
// 搜索框、展开式大对话框）。全部走 COM vtable 直接调用，无需 CGO、无需头文件。
//
// 指针安全约定（go vet 的 unsafeptr 检查会盯这里）：
//   · COM 对象一律用 unsafe.Pointer 承载，不落回裸 uintptr
//   · 虚表按 uintptr 数组索引，避免 unsafe.Pointer(uintptr) 两步转换
//   · 读 COM 返回的字符串走 RtlMoveMemory 拷进 Go slice，不做跨地址空间指针转换

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// ---------------------------------------------------------------- 常量

const (
	COINIT_APARTMENTTHREADED = 0x2
	CLSCTX_INPROC_SERVER     = 0x1

	// SIGDN_FILESYSPATH：要求返回 Win32 文件系统路径（而非 "::{GUID}" 解析名）
	SIGDN_FILESYSPATH = 0x80058000

	FOS_OVERWRITEPROMPT   = 0x2
	FOS_NOCHANGEDIR       = 0x8
	FOS_ALLOWMULTISELECT  = 0x200
	FOS_FORCEFILESYSTEM   = 0x40
	FOS_PATHMUSTEXIST     = 0x800
	FOS_FILEMUSTEXIST     = 0x1000
	FOS_PICKFOLDERS       = 0x20       // 让「打开」对话框选文件夹而不是文件
	FOS_DEFAULTNOMINIMODE = 0x80000000 // 展开对话框（不进"精简"模式）

	SW_HIDE = 0
)

// HRESULT 判定：最高位为 1 才是失败（S_FALSE=1 也算成功）
func failed(hr uintptr) bool { return int32(uint32(hr)) < 0 }

// ---------------------------------------------------------------- GUID

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	clsidFileOpenDialog = guid{0xDC1C5A9C, 0xE88A, 0x4dde,
		[8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7}}
	clsidFileSaveDialog = guid{0xC0B4E2F3, 0xBA21, 0x4773,
		[8]byte{0x8D, 0xBA, 0x33, 0x5E, 0xC9, 0x46, 0xEB, 0x8B}}

	// IFileDialog：两者共有的基接口，用它创建对象即可
	iidIFileDialog = guid{0x42f85136, 0xdb7e, 0x439c,
		[8]byte{0x85, 0xf1, 0xe4, 0x07, 0x5d, 0x13, 0x5f, 0xc8}}
	// IShellItem
	iidIShellItem = guid{0x43826d1e, 0xe718, 0x42ee,
		[8]byte{0xbc, 0x55, 0xa1, 0xe2, 0x61, 0xc3, 0x7b, 0xfe}}
)

// ---------------------------------------------------------------- COM vtable 槽位
//
// IUnknown(0..2) → IModalWindow.Show(3) → IFileDialog(4..)

const (
	vtIModalWindowShow = 3

	vtIFileDialogSetFileTypes     = 4
	vtIFileDialogSetFileTypeIndex = 5
	vtIFileDialogSetOptions       = 9
	vtIFileDialogSetFolder        = 12
	vtIFileDialogSetFileName      = 15
	vtIFileDialogSetTitle         = 17
	vtIFileDialogGetResult        = 20
	vtIFileDialogSetDefExtension  = 22

	// IFileOpenDialog 专有
	vtIFileOpenDialogGetResults = 27

	// IShellItem：IUnknown(0..2) → BindToHandler(3) → GetParent(4) → GetDisplayName(5)
	vtIShellItemGetDisplayName = 5

	// IShellItemArray：... → GetCount(7) → GetItemAt(8)
	vtIShellItemArrayGetCount  = 7
	vtIShellItemArrayGetItemAt = 8
)

// ---------------------------------------------------------------- 系统调用

var (
	modOle32   = syscall.NewLazyDLL("ole32.dll")
	procCoInit = modOle32.NewProc("CoInitializeEx")
	procCoUn   = modOle32.NewProc("CoUninitialize")
	procCoCre  = modOle32.NewProc("CoCreateInstance")
	procCoFree = modOle32.NewProc("CoTaskMemFree")

	modShell32 = syscall.NewLazyDLL("shell32.dll")
	procSHGet  = modShell32.NewProc("SHCreateItemFromParsingName")

	modUser32 = syscall.NewLazyDLL("user32.dll")
	procFGWin = modUser32.NewProc("GetForegroundWindow")

	modKernel32 = syscall.NewLazyDLL("kernel32.dll")
	procLStrLen = modKernel32.NewProc("lstrlenW")
	procMoveMem = modKernel32.NewProc("RtlMoveMemory")
)

// vtcall 调用 COM 对象的第 idx 个虚方法（this 由本函数自动前置）。
// COM 是两级指针，必须解引用两次：
//
//	obj（接口指针）──▶ 对象实例，其首字段是虚表指针 ──▶ 虚表（函数指针数组）
//
// 只解引用一级、把 obj 直接当虚表数组用，取到的是对象数据，
// 一调用必然访问违规（0xc0000005）—— 这正是"点导入就闪退"的根因。
func vtcall(obj unsafe.Pointer, idx int, a ...uintptr) (uintptr, uintptr, syscall.Errno) {
	vtPtr := (*unsafe.Pointer)(obj) // 第一级：取出虚表地址
	// 虚表本质是 uintptr 数组。用数组指针索引既能保证两级解引用正确，
	// 又能绕开 unsafe.Pointer(uintptr) 的两步转换（那会被 go vet 判为误用）。
	// 64 槽对 IFileDialog 系列足够。
	vt := (*[64]uintptr)(*vtPtr) // 第二级：把虚表地址按数组访问
	fn := vt[idx]

	args := make([]uintptr, 0, len(a)+1)
	args = append(args, uintptr(obj)) // this 指针
	args = append(args, a...)
	return syscall.SyscallN(fn, args...)
}

// utf16ptr 把 Go 字符串转成 NUL 结尾的 UTF-16。
// 返回的 slice 必须 KeepAlive 到 API 调用结束，否则会被 GC 回收。
func utf16ptr(s string) (*uint16, []uint16) {
	buf := utf16.Encode([]rune(s))
	buf = append(buf, 0)
	return &buf[0], buf
}

// ---------------------------------------------------------------- COM 生命周期

// coInit 初始化 COM，返回是否需要配对 CoUninitialize。
// 注意：GLFW 为支持文件拖放已在主线程 OleInitialize 过，
// 这里会拿到 S_FALSE 或 RPC_E_CHANGED_MODE，两种情况都不能再 Uninitialize。
func coInit() (uninit bool) {
	hr, _, _ := syscall.SyscallN(procCoInit.Addr(), 0, COINIT_APARTMENTTHREADED, 0)
	return hr == 0 // S_OK = 本次真实初始化
}

func coFree(p uintptr) {
	if p != 0 {
		syscall.SyscallN(procCoFree.Addr(), p)
	}
}

func foregroundHWND() uintptr {
	// 优先挂到当前前台窗口，避免对话框弹到其它窗口后面
	if hw, _, _ := syscall.SyscallN(procFGWin.Addr()); hw != 0 {
		return hw
	}
	return 0
}

// releaseCOM 释放一个 COM 对象（IUnknown::Release，槽位 2）
func releaseCOM(obj unsafe.Pointer) {
	if obj != nil {
		vtcall(obj, 2)
	}
}

// ---------------------------------------------------------------- 公共 API

// fileFilter 描述一个文件类型过滤项，如 {"PNG 图片", "*.png"}
type fileFilter struct {
	Name string
	Spec string
}

// showNativeOpen 弹出 Win11 原生「打开」对话框。
func showNativeOpen(title, initDir string, filters []fileFilter, multi bool) (paths []string, cancelled bool) {
	if coInit() {
		defer syscall.SyscallN(procCoUn.Addr())
	}

	pobj := new(unsafe.Pointer)
	hr, _, _ := syscall.SyscallN(procCoCre.Addr(),
		uintptr(unsafe.Pointer(&clsidFileOpenDialog)),
		0,
		CLSCTX_INPROC_SERVER,
		uintptr(unsafe.Pointer(&iidIFileDialog)),
		uintptr(unsafe.Pointer(pobj)),
	)
	if failed(hr) || *pobj == nil {
		return nil, true
	}
	obj := *pobj
	defer releaseCOM(obj)

	opts := uint32(FOS_FORCEFILESYSTEM | FOS_PATHMUSTEXIST | FOS_FILEMUSTEXIST |
		FOS_NOCHANGEDIR | FOS_DEFAULTNOMINIMODE)
	if multi {
		opts |= FOS_ALLOWMULTISELECT
	}
	vtcall(obj, vtIFileDialogSetOptions, uintptr(opts))

	if len(filters) > 0 {
		setFilters(obj, filters)
	}
	if title != "" {
		p, keep := utf16ptr(title)
		vtcall(obj, vtIFileDialogSetTitle, uintptr(unsafe.Pointer(p)))
		runtime.KeepAlive(keep)
	}
	setInitFolder(obj, initDir)

	// 0x800704C7 = ERROR_CANCELLED，用户点了取消
	showHWND := foregroundHWND()
	fmt.Fprintln(os.Stderr, "[open] 准备 Show，hwnd =", showHWND)

	// 调试用（IDM_DRYOPEN=1）：跳过真正的弹窗，只验证前面的 COM 调用，
	// 这样可以在无人值守的情况下冒烟测试整条准备链路。
	if os.Getenv("IDM_DRYOPEN") != "" {
		fmt.Fprintln(os.Stderr, "[open] DRY 模式：跳过 Show")
		return nil, true
	}

	if hr, _, _ := vtcall(obj, vtIModalWindowShow, showHWND); failed(hr) {
		fmt.Fprintf(os.Stderr, "[open] Show 返回失败 hr=%#x\n", hr)
		return nil, true
	}
	fmt.Fprintln(os.Stderr, "[open] Show 成功返回，开始取结果")

	if multi {
		paths = collectResults(obj)
	} else if p, ok := collectSingle(obj); ok {
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		return nil, true
	}
	return paths, false
}

// showNativePickFolder 弹出原生「选择文件夹」对话框。
// 实现方式就是 FileOpenDialog 加 FOS_PICKFOLDERS——
// 同一个对话框选出来的是文件夹而不是文件，左侧快速访问、新建文件夹都照常可用。
func showNativePickFolder(title, initDir string) (folder string, cancelled bool) {
	if coInit() {
		defer syscall.SyscallN(procCoUn.Addr())
	}

	pobj := new(unsafe.Pointer)
	hr, _, _ := syscall.SyscallN(procCoCre.Addr(),
		uintptr(unsafe.Pointer(&clsidFileOpenDialog)),
		0,
		CLSCTX_INPROC_SERVER,
		uintptr(unsafe.Pointer(&iidIFileDialog)),
		uintptr(unsafe.Pointer(pobj)),
	)
	if failed(hr) || *pobj == nil {
		return "", true
	}
	obj := *pobj
	defer releaseCOM(obj)

	opts := uint32(FOS_PICKFOLDERS | FOS_FORCEFILESYSTEM | FOS_PATHMUSTEXIST |
		FOS_NOCHANGEDIR | FOS_DEFAULTNOMINIMODE)
	vtcall(obj, vtIFileDialogSetOptions, uintptr(opts))

	if title != "" {
		p, keep := utf16ptr(title)
		vtcall(obj, vtIFileDialogSetTitle, uintptr(unsafe.Pointer(p)))
		runtime.KeepAlive(keep)
	}
	setInitFolder(obj, initDir)

	if hr, _, _ := vtcall(obj, vtIModalWindowShow, foregroundHWND()); failed(hr) {
		return "", true
	}
	folder, ok := collectSingle(obj)
	if !ok || folder == "" {
		return "", true
	}
	return folder, false
}

// showNativeSave 弹出 Win11 原生「另存为」对话框。
// defExt 不带点，如 "jpg"。
func showNativeSave(title, initDir, fileName, defExt string, filters []fileFilter) (path string, cancelled bool) {
	if coInit() {
		defer syscall.SyscallN(procCoUn.Addr())
	}

	pobj := new(unsafe.Pointer)
	hr, _, _ := syscall.SyscallN(procCoCre.Addr(),
		uintptr(unsafe.Pointer(&clsidFileSaveDialog)),
		0,
		CLSCTX_INPROC_SERVER,
		uintptr(unsafe.Pointer(&iidIFileDialog)),
		uintptr(unsafe.Pointer(pobj)),
	)
	if failed(hr) || *pobj == nil {
		return "", true
	}
	obj := *pobj
	defer releaseCOM(obj)

	// 保存对话框只用基接口 IFileDialog 的方法即可，无需 QueryInterface 到 IFileSaveDialog
	opts := uint32(FOS_OVERWRITEPROMPT | FOS_PATHMUSTEXIST | FOS_FORCEFILESYSTEM |
		FOS_NOCHANGEDIR | FOS_DEFAULTNOMINIMODE)
	vtcall(obj, vtIFileDialogSetOptions, uintptr(opts))

	if len(filters) > 0 {
		setFilters(obj, filters)
	}
	if title != "" {
		p, keep := utf16ptr(title)
		vtcall(obj, vtIFileDialogSetTitle, uintptr(unsafe.Pointer(p)))
		runtime.KeepAlive(keep)
	}
	if fileName != "" {
		p, keep := utf16ptr(fileName)
		vtcall(obj, vtIFileDialogSetFileName, uintptr(unsafe.Pointer(p)))
		runtime.KeepAlive(keep)
	}
	if defExt != "" {
		p, keep := utf16ptr(defExt)
		vtcall(obj, vtIFileDialogSetDefExtension, uintptr(unsafe.Pointer(p)))
		runtime.KeepAlive(keep)
	}
	setInitFolder(obj, initDir)

	if hr, _, _ := vtcall(obj, vtIModalWindowShow, foregroundHWND()); failed(hr) {
		return "", true
	}

	p, ok := collectSingle(obj)
	if !ok {
		return "", true
	}
	// 用户没敲扩展名时补上，避免拿到无后缀路径
	if filepath.Ext(p) == "" && defExt != "" {
		p += "." + defExt
	}
	return p, false
}

// ---------------------------------------------------------------- 内部辅助

// COMDLG_FILTERSPEC = {pszName, pszSpec}，两个指针共 16 字节
type comFilterSpec struct {
	name *uint16
	spec *uint16
}

func setFilters(obj unsafe.Pointer, filters []fileFilter) {
	arr := make([]comFilterSpec, len(filters))
	keepName := make([][]uint16, len(filters))
	keepSpec := make([][]uint16, len(filters))
	for i, f := range filters {
		np, nk := utf16ptr(f.Name)
		sp, sk := utf16ptr(f.Spec)
		arr[i] = comFilterSpec{np, sp}
		keepName[i] = nk
		keepSpec[i] = sk
	}
	vtcall(obj, vtIFileDialogSetFileTypes, uintptr(len(filters)), uintptr(unsafe.Pointer(&arr[0])))
	vtcall(obj, vtIFileDialogSetFileTypeIndex, 1)
	runtime.KeepAlive(arr)
	runtime.KeepAlive(keepName)
	runtime.KeepAlive(keepSpec)
}

// setInitFolder 设置初始目录，路径不存在时静默忽略
func setInitFolder(obj unsafe.Pointer, dir string) {
	if dir == "" {
		return
	}
	dir = filepath.Clean(dir)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return
	}
	psi := new(unsafe.Pointer)
	p, keep := utf16ptr(dir)
	hr, _, _ := syscall.SyscallN(procSHGet.Addr(),
		uintptr(unsafe.Pointer(p)), 0,
		uintptr(unsafe.Pointer(&iidIShellItem)),
		uintptr(unsafe.Pointer(psi)),
	)
	runtime.KeepAlive(keep)
	if failed(hr) || *psi == nil {
		return
	}
	vtcall(obj, vtIFileDialogSetFolder, uintptr(*psi))
	releaseCOM(*psi)
}

// collectSingle 取单选结果（IFileDialog::GetResult）
func collectSingle(obj unsafe.Pointer) (string, bool) {
	psi := new(unsafe.Pointer)
	hr, _, _ := vtcall(obj, vtIFileDialogGetResult, uintptr(unsafe.Pointer(psi)))
	if failed(hr) || *psi == nil {
		return "", false
	}
	path := shellItemPath(*psi)
	releaseCOM(*psi)
	return path, path != ""
}

// collectResults 取多选结果（IFileOpenDialog::GetResults → IShellItemArray 遍历）
func collectResults(obj unsafe.Pointer) []string {
	psia := new(unsafe.Pointer)
	hr, _, _ := vtcall(obj, vtIFileOpenDialogGetResults, uintptr(unsafe.Pointer(psia)))
	if failed(hr) || *psia == nil {
		// 多选接口不可用时退回单选
		if p, ok := collectSingle(obj); ok {
			return []string{p}
		}
		return nil
	}
	arr := *psia
	defer releaseCOM(arr)

	count := new(uint32)
	vtcall(arr, vtIShellItemArrayGetCount, uintptr(unsafe.Pointer(count)))

	out := make([]string, 0, int(*count))
	for i := uint32(0); i < *count; i++ {
		psi := new(unsafe.Pointer)
		hr, _, _ := vtcall(arr, vtIShellItemArrayGetItemAt, uintptr(i), uintptr(unsafe.Pointer(psi)))
		if failed(hr) || *psi == nil {
			continue
		}
		if p := shellItemPath(*psi); p != "" {
			out = append(out, p)
		}
		releaseCOM(*psi)
	}
	runtime.KeepAlive(count)
	return out
}

// shellItemPath 取 IShellItem 的文件系统路径，并释放返回的 CoTaskMem 字符串
func shellItemPath(psi unsafe.Pointer) string {
	ppsz := new(uintptr)
	hr, _, _ := vtcall(psi, vtIShellItemGetDisplayName, SIGDN_FILESYSPATH, uintptr(unsafe.Pointer(ppsz)))
	if failed(hr) || *ppsz == 0 {
		return ""
	}
	s := utf16ToString(*ppsz)
	coFree(*ppsz)
	return s
}

// utf16ToString 读取 COM 侧分配的 UTF-16 字符串。
// 用 lstrlenW 取长度 + RtlMoveMemory 拷进 Go slice，
// 全程不把 uintptr 转成 unsafe.Pointer，避免跨地址空间的指针误用。
func utf16ToString(addr uintptr) string {
	if addr == 0 {
		return ""
	}
	n, _, _ := syscall.SyscallN(procLStrLen.Addr(), addr)
	if n == 0 || n > 32767 { // MAX_PATH 远小于此，超长直接判为异常
		return ""
	}
	buf := make([]uint16, n+1)
	syscall.SyscallN(procMoveMem.Addr(),
		uintptr(unsafe.Pointer(&buf[0])), addr, uintptr(n*2))
	buf[n] = 0
	return string(utf16.Decode(buf[:n]))
}

// 打印已移到 print.go：走 PrintDlgW 选打印机 + GDI 直出，
// 不再用 ShellExecute 转交给 PDF 关联程序。
