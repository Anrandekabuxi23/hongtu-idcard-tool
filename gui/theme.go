//go:build windows

// Fluent / Win11 风格主题。
//
// Fyne 默认主题（无论深浅）控件偏扁、圆角为 0、面板与背景对比生硬，
// 中文还会退化到默认衬线字体。这里改成 Win11 观感：
//   · 主色 #0078D4（Win11 accent），按钮/输入 4px 圆角（Fluent 标准值）
//   · 纯白卡片 + 浅灰底 + 1px 细分隔线，取代默认的高对比色块
//   · 字体换成微软雅黑（.ttc 需先抽出 TTF，见 font.go）
//
// 实现方式：嵌入 fyne.Theme 接口做委托，只覆盖需要改的项，
// 未列出的颜色/尺寸自动沿用默认主题，避免漏项导致的渲染异常。

package main

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
)

// ---------------------------------------------------------------- 配色

var (
	// 主色系（Win11 accent 蓝）
	cPrimary  = color.NRGBA{R: 0x00, G: 0x78, B: 0xD4, A: 0xFF}
	cPriHover = color.NRGBA{R: 0x1A, G: 0x86, B: 0xD9, A: 0xFF}
	cPriPress = color.NRGBA{R: 0x00, G: 0x5A, B: 0x9E, A: 0xFF}
	cPriSoft  = color.NRGBA{R: 0x00, G: 0x78, B: 0xD4, A: 0x26} // 选中/焦点叠层
	// cPriChip 是不透明的浅蓝底。
	// 实测 Fyne 对 alpha 很低的 Rectangle 会渲染成刺眼的纯红（疑似着色器把预乘 alpha
	// 当成了直通颜色），所以做标签底色时必须用不透明色，自己提前把蓝混进白里。
	cPriChip = color.NRGBA{R: 0xE8, G: 0xF1, B: 0xFB, A: 0xFF}

	// 表面
	cBackground = color.NRGBA{R: 0xF4, G: 0xF4, B: 0xF4, A: 0xFF} // 窗口底色（Win11 烟灰）
	cSurface    = color.NRGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0xFF} // 卡片/输入框
	cHeader     = color.NRGBA{R: 0xFA, G: 0xFA, B: 0xFA, A: 0xFF}

	// 文字
	cForeground = color.NRGBA{R: 0x1B, G: 0x1B, B: 0x1B, A: 0xFF}
	cOnPrimary  = color.NRGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0xFF}
	cSecondary  = color.NRGBA{R: 0x61, G: 0x61, B: 0x61, A: 0xFF}
	cDisabled   = color.NRGBA{R: 0x9E, G: 0x9E, B: 0x9E, A: 0xFF}

	// 线条与状态
	cSeparator = color.NRGBA{R: 0xE2, G: 0xE2, B: 0xE2, A: 0xFF}
	cBorder    = color.NRGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0xFF}
	cHover     = color.NRGBA{R: 0xEC, G: 0xEC, B: 0xEC, A: 0xFF}
	cPressed   = color.NRGBA{R: 0xE0, G: 0xE0, B: 0xE0, A: 0xFF}
	cDisBg     = color.NRGBA{R: 0xEF, G: 0xEF, B: 0xEF, A: 0xFF}
	cScrollBar = color.NRGBA{R: 0xC4, G: 0xC4, B: 0xC4, A: 0xFF}
	cScrollBg  = color.NRGBA{R: 0x00, G: 0x00, B: 0x00, A: 0x00}
	cShadow    = color.NRGBA{R: 0x80, G: 0x80, B: 0x80, A: 0x33}

	cSuccess = color.NRGBA{R: 0x0F, G: 0x7B, B: 0x0F, A: 0xFF}
	cWarning = color.NRGBA{R: 0xC8, G: 0x8B, B: 0x00, A: 0xFF}
	cError   = color.NRGBA{R: 0xC5, G: 0x2B, B: 0x1F, A: 0xFF}

	// 过期警示：cErrorBg 是提前混好白底的不透明浅红。
	// Fyne 对低 alpha 的 Rectangle 渲染不可靠（见上面 cPriChip 的说明），
	// 所以底色一律用不透明色，不用 alpha 叠层。
	cErrorBg   = color.NRGBA{R: 0xFD, G: 0xEC, B: 0xEA, A: 0xFF}
	cErrorLine = color.NRGBA{R: 0xE8, G: 0xB0, B: 0xA8, A: 0xFF}
)

// ---------------------------------------------------------------- 主题

type fluentTheme struct {
	fyne.Theme // 嵌入接口：未覆盖的项自动委托给默认主题

	regular fyne.Resource
	bold    fyne.Resource
}

func newFluentTheme() *fluentTheme {
	t := &fluentTheme{Theme: theme.DefaultTheme()}
	if b := loadCJKFont(); b != nil {
		t.regular = fyne.NewStaticResource("msyh.ttf", b)
	}
	if b := loadCJKFontBold(); b != nil {
		t.bold = fyne.NewStaticResource("msyhbd.ttf", b)
	}
	return t
}

func (t *fluentTheme) Font(s fyne.TextStyle) fyne.Resource {
	if t.regular == nil {
		return t.Theme.Font(s) // 字体没加载成功就用默认
	}
	if s.Bold && t.bold != nil {
		return t.bold
	}
	return t.regular
}

func (t *fluentTheme) Color(n fyne.ThemeColorName, v fyne.ThemeVariant) color.Color {
	switch n {
	case theme.ColorNamePrimary, theme.ColorNameHyperlink:
		return cPrimary
	case theme.ColorNameForegroundOnPrimary, theme.ColorNameForegroundOnError,
		theme.ColorNameForegroundOnSuccess, theme.ColorNameForegroundOnWarning:
		return cOnPrimary
	case theme.ColorNameButton:
		return cSurface
	case theme.ColorNameDisabledButton:
		return cDisBg
	case theme.ColorNameDisabled:
		return cDisabled
	case theme.ColorNameBackground:
		return cBackground
	case theme.ColorNameForeground:
		return cForeground
	case theme.ColorNamePlaceHolder:
		return cSecondary
	case theme.ColorNameHover:
		return cHover
	case theme.ColorNamePressed:
		return cPressed
	case theme.ColorNameFocus:
		return cPriHover
	case theme.ColorNameSelection:
		return cPriSoft
	case theme.ColorNameSeparator:
		return cSeparator
	case theme.ColorNameInputBackground:
		return cSurface
	case theme.ColorNameInputBorder:
		return cBorder
	case theme.ColorNameHeaderBackground:
		return cHeader
	case theme.ColorNameMenuBackground:
		return cSurface
	case theme.ColorNameOverlayBackground:
		return cBackground
	case theme.ColorNameScrollBar:
		return cScrollBar
	case theme.ColorNameScrollBarBackground:
		return cScrollBg
	case theme.ColorNameShadow:
		return cShadow
	case theme.ColorNameSuccess:
		return cSuccess
	case theme.ColorNameWarning:
		return cWarning
	case theme.ColorNameError:
		return cError
	}
	return t.Theme.Color(n, v)
}

func (t *fluentTheme) Size(n fyne.ThemeSizeName) float32 {
	switch n {
	case theme.SizeNameInputRadius:
		return 4 // Fluent 控件圆角
	case theme.SizeNameSelectionRadius:
		return 4
	case theme.SizeNameScrollBarRadius:
		return 4
	case theme.SizeNameSeparatorThickness:
		return 1
	case theme.SizeNamePadding:
		return 8
	case theme.SizeNameInnerPadding:
		return 10
	case theme.SizeNameText:
		return 13
	case theme.SizeNameSubHeadingText:
		return 15
	case theme.SizeNameHeadingText:
		return 20
	}
	return t.Theme.Size(n)
}
