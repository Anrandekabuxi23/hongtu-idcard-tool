//go:build windows

// 崩溃防护：UI 回调里任何 panic 都记录下来并提示用户，而不是让整个程序消失。
//
// 为什么需要：本程序大量使用 syscall 直接调 Windows API（COM 对话框、GDI 打印），
// 这类调用一旦结构体布局或参数有误，Go 的 panic 不会自带可读信息，
// 而 windowsgui 子系统又没有控制台，用户看到的就是"点了没反应/闪退"，无从排查。

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
)

var crashOnce sync.Once

// crashLogPath 崩溃日志落盘位置：优先 exe 同目录，不可写则退回临时目录。
func crashLogPath() string {
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), "崩溃日志.txt")
		if f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			f.Close()
			return p
		}
	}
	return filepath.Join(os.TempDir(), "idcardmerge_crash.log")
}

// writeCrash 把 panic 信息追加写入日志文件
func writeCrash(name string, r any) string {
	path := crashLogPath()
	msg := fmt.Sprintf("\n===== %s =====\n时间: %s\npanic: %v\n\n%s\n",
		name, time.Now().Format("2006-01-02 15:04:05"), r, debug.Stack())
	if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		f.WriteString(msg)
		f.Close()
	}
	fmt.Fprint(os.Stderr, msg)
	return path
}

// guard 包裹一段 UI 逻辑，捕获 panic：写日志 + 弹提示，程序继续存活。
// 用法：把回调体整个塞进 guard("说明", func(){ ... })。
func guard(name string, fn func()) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		path := writeCrash(name, r)
		// 崩溃后 UI 状态可能不完整，这里只做最简单的提示，不再操作业务控件
		crashOnce.Do(func() {
			w := fyne.CurrentApp().NewWindow("程序出错")
			w.Resize(fyne.NewSize(520, 220))
			w.SetContent(widget.NewLabel(
				fmt.Sprintf("执行「%s」时发生错误，已记录到：\n%s\n\n请把这个文件的最后一段发给开发者。", name, path)))
			w.Show()
		})
	}()
	fn()
}

// guardWith 带父窗口的提示（用于已经拿到窗口句柄的场景）
func guardWith(parent fyne.Window, name string, fn func()) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		path := writeCrash(name, r)
		if parent != nil {
			d := dialog.NewError(fmt.Errorf("执行「%s」失败，日志：%s", name, path), parent)
			d.Show()
		}
	}()
	fn()
}
