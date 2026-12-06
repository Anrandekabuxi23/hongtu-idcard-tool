//go:build windows

// 「打印画质」面板：一键自动 / 色彩模式 / 颜色增强 / 亮度 / 对比度。
//
// 这些参数只影响预览与导出打印的画面，不动原始卡片数据，
// 因此随时拖动滑块都能立刻看到效果，且可以一键恢复默认。

package main

import (
	"fmt"
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"idcardmerge/imgproc"
)

// toneCtl 记录一行控件，供数值回显与「恢复默认」回写
type toneCtl struct {
	row      fyne.CanvasObject
	sl       *widget.Slider
	val      *widget.Label
	chk      *widget.Check
	format   string
	get      func() float64
	autoGet  func() bool
	autoText func() string
}

// buildEnhancePanel 生成画质面板（不含外层卡片边框，由调用方包一层 sheetCard）。
//
// onChange   任何参数变动后回调，由预览窗口重建 A4 并刷新画面
// onReset    「恢复默认」时顺带复位的东西（间距等），可为 nil
// autoStats  取当前各卡片自动档的实际取值，用于勾选自动后把数值显示出来
func (g *guiApp) buildEnhancePanel(
	onChange func(),
	onReset func(),
	autoStats func() imgproc.AutoInfo,
) fyne.CanvasObject {
	p := &g.pp
	var ctls []*toneCtl
	var autoAll *widget.Check
	var sync func()

	// ---------- 色彩模式 ----------
	// 先 SetSelected 再挂 OnChanged，避免初始化时就触发一次回调
	mode := widget.NewRadioGroup([]string{"彩色", "黑白"}, nil)
	mode.Horizontal = true
	if p.Mode == imgproc.ModeGray {
		mode.SetSelected("黑白")
	} else {
		mode.SetSelected("彩色")
	}
	mode.OnChanged = func(s string) {
		if s == "黑白" {
			p.Mode = imgproc.ModeGray
		} else {
			p.Mode = imgproc.ModeColor
		}
		g.saveEnhance()
		onChange()
	}

	// ---------- 通用行：名称 + 滑条 + 「自动」勾选 + 数值回显 ----------
	mkRow := func(name string, minV, maxV float64,
		format string, autoText func() string,
		get func() float64, set func(float64),
		autoGet func() bool, autoSet func(bool)) *toneCtl {

		val := widget.NewLabel(fmt.Sprintf(format, get()))
		val.Alignment = fyne.TextAlignTrailing

		sl := widget.NewSlider(minV, maxV)
		sl.Value = get()
		sl.Step = 1

		// 数值回显：手动档显示滑条值，自动档显示算法实际取到的量
		showVal := func() {
			if autoGet() {
				val.SetText(autoText())
			} else {
				val.SetText(fmt.Sprintf(format, sl.Value))
			}
		}

		sl.OnChanged = func(v float64) {
			set(v)
			showVal()
		}
		// 拖动过程中只更新数字，松手才真正重建
		sl.OnChangeEnded = func(v float64) {
			set(v)
			showVal()
			g.saveEnhance()
			onChange()
		}

		chk := widget.NewCheck("自动", func(v bool) {
			autoSet(v)
			if v {
				sl.Disable()
			} else {
				sl.Enable()
			}
			showVal()
			if autoAll != nil {
				autoAll.SetChecked(g.pp.AutoBright && g.pp.AutoContrast && g.pp.AutoEnhance)
			}
			g.saveEnhance()
			onChange()
		})
		chk.Checked = autoGet()
		if autoGet() {
			sl.Disable()
		}

		c := &toneCtl{
			sl: sl, val: val, chk: chk, format: format,
			get: get, autoGet: autoGet, autoText: autoText,
		}
		ctls = append(ctls, c)
		c.row = namedRow(name, sl,
			container.NewGridWrap(fyne.NewSize(184, 36),
				container.NewHBox(chk, val)))
		// 关键：初始就要按「自动/手动」回显一次数值。
		// 只设 chk.Checked 不会触发回调，否则勾着自动却显示手动档的 0，
		// 用户会以为自动档没算（这正是上一版被指出的毛病）。
		showVal()
		return c
	}

	brCtl := mkRow("亮度", -100, 100, "%+.0f",
		func() string { return fmt.Sprintf("黑场%.0f", autoStats().Black) },
		func() float64 { return g.pp.Bright },
		func(v float64) { g.pp.Bright = v },
		func() bool { return g.pp.AutoBright },
		func(v bool) { g.pp.AutoBright = v })

	ctCtl := mkRow("对比度", -100, 100, "%+.0f",
		func() string { return fmt.Sprintf("白场%.0f", autoStats().White) },
		func() float64 { return g.pp.Contrast },
		func(v float64) { g.pp.Contrast = v },
		func() bool { return g.pp.AutoContrast },
		func(v bool) { g.pp.AutoContrast = v })

	enCtl := mkRow("颜色增强", 0, 100, "%.0f%%",
		func() string { return fmt.Sprintf("%.0f%%", autoStats().Enhance) },
		func() float64 { return g.pp.Enhance },
		func(v float64) { g.pp.Enhance = v },
		func() bool { return g.pp.AutoEnhance },
		func(v bool) { g.pp.AutoEnhance = v })

	// ---------- 一键自动 ----------
	// 默认**不勾选**：程序只在用户明确要求时才接管这三项，
	// 否则一打开预览画面就被自动改过，用户会以为原图本来就这样。
	// 文案刻意写短：长说明会折成两行，整张卡片就长高 35px，
	// 屏幕一矮右侧就得滚动，而滚动区正是用户最不想看到的东西
	autoAll = widget.NewCheck("一键自动（亮度/对比度/增强）",
		func(v bool) {
			g.pp.AutoBright = v
			g.pp.AutoContrast = v
			g.pp.AutoEnhance = v
			g.saveEnhance()
			sync()
			onChange()
		})
	autoAll.Checked = g.pp.AutoBright && g.pp.AutoContrast && g.pp.AutoEnhance

	sync = func() {
		if g.pp.Mode == imgproc.ModeGray {
			mode.SetSelected("黑白")
		} else {
			mode.SetSelected("彩色")
		}
		for _, c := range ctls {
			auto := c.autoGet()
			c.sl.Value = c.get()
			c.sl.Refresh()
			c.chk.Checked = auto
			c.chk.Refresh()
			if auto {
				c.sl.Disable()
				c.val.SetText(c.autoText())
			} else {
				c.sl.Enable()
				c.val.SetText(fmt.Sprintf(c.format, c.get()))
			}
		}
		autoAll.SetChecked(g.pp.AutoBright && g.pp.AutoContrast && g.pp.AutoEnhance)
	}

	btnReset := widget.NewButton("恢复默认", func() {
		g.pp = imgproc.Default()
		g.saveEnhance()
		if onReset != nil {
			onReset() // 顺带把间距之类的一起复位
		}
		sync()
		onChange()
	})

	// 卡片本身已经有内边距，中间这几行就不各包一层 Padded 了：
	// 每层 Padded 上下各 4px，四层就是 32px，够纸张多显示一截
	hint := widget.NewLabel("勾选『自动』后右侧显示程序实测的黑场 / 白场 / 增强值")
	hint.Wrapping = fyne.TextWrapWord

	return container.NewVBox(
		container.NewPadded(autoAll),
		widget.NewSeparator(),
		namedRow("色彩模式", mode, nil),
		enCtl.row,
		brCtl.row,
		ctCtl.row,
		container.NewPadded(hint),
		container.NewPadded(container.NewBorder(nil, nil, nil, btnReset,
			widget.NewLabel(""))),
	)
}

// namedRow 统一的行布局：左侧固定宽度的名称，右侧可选控件，中间是主控件。
func namedRow(name string, center fyne.CanvasObject, right fyne.CanvasObject) fyne.CanvasObject {
	lab := widget.NewLabel(name)
	left := container.NewGridWrap(fyne.NewSize(84, 36), container.NewCenter(lab))
	return container.NewBorder(nil, nil, left, right, center)
}

// roundedPanel 带描边的面板。
//
// 注意：这里刻意用**直角**（radius=0）。实测本机 Fyne 的圆角矩形
// （CornerRadius>0）无论描边色是什么、甚至不设描边，边缘都会渲染成一条黑线
// （对照实验见 cmd/stroketest），所以放弃圆角、改用干净的直角卡片。
// 直角 + 1px 浅灰描边在本机渲染完全正确。
func roundedPanel(fill, border color.Color, body fyne.CanvasObject) fyne.CanvasObject {
	bg := canvas.NewRectangle(fill)
	bg.StrokeWidth = 1
	bg.StrokeColor = border
	return container.NewStack(bg, body)
}

// sheetCard 把一段内容包成白底卡片（带小标题）。
func sheetCard(title string, body fyne.CanvasObject) fyne.CanvasObject {
	t := canvas.NewText(title, cForeground)
	t.TextSize = 13
	t.TextStyle = fyne.TextStyle{Bold: true}
	inner := container.NewVBox(
		container.NewPadded(t),
		widget.NewSeparator(),
		container.NewPadded(body),
	)
	return roundedPanel(cSurface, cBorder, inner)
}

// ---------------------------------------------------------------- 持久化

// loadEnhance 从偏好设置里恢复画质参数
func (g *guiApp) loadEnhance() {
	pp := imgproc.Default()
	prefs := fyne.CurrentApp().Preferences()
	pp.Mode = imgproc.ColorMode(prefs.IntWithFallback("cmode", 0))
	if pp.Mode != imgproc.ModeGray {
		pp.Mode = imgproc.ModeColor
	}
	pp.AutoBright = prefs.BoolWithFallback("cAutoBright", false)
	pp.AutoContrast = prefs.BoolWithFallback("cAutoContrast", false)
	pp.AutoEnhance = prefs.BoolWithFallback("cAutoEnhance", false)
	pp.Bright = prefs.FloatWithFallback("cBright", 0)
	pp.Contrast = prefs.FloatWithFallback("cContrast", 0)
	pp.Enhance = prefs.FloatWithFallback("cEnhance", 0)
	g.pp = pp
}

// saveEnhance 把画质参数写进偏好设置
func (g *guiApp) saveEnhance() {
	prefs := fyne.CurrentApp().Preferences()
	prefs.SetInt("cmode", int(g.pp.Mode))
	prefs.SetBool("cAutoBright", g.pp.AutoBright)
	prefs.SetBool("cAutoContrast", g.pp.AutoContrast)
	prefs.SetBool("cAutoEnhance", g.pp.AutoEnhance)
	prefs.SetFloat("cBright", g.pp.Bright)
	prefs.SetFloat("cContrast", g.pp.Contrast)
	prefs.SetFloat("cEnhance", g.pp.Enhance)
}
