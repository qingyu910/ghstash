package ui

import (
	"github.com/vivaui/viva/components"
	"github.com/vivaui/viva/gfx"
	"github.com/vivaui/viva/style"
	"github.com/vivaui/viva/ui"
)

// BuildTheme 按 DEVELOPMENT.md §11.1 视觉基线构建深/浅主题：
// 中性石墨（深色）/ 暖纸灰（浅色）表面 + 单一克制青绿主色 + Windows 系统红危险色，4px 圆角。
func BuildTheme(dark bool) gfx.Theme {
	if dark {
		t := gfx.DarkTheme()
		t.Background = gfx.RGB24(0x1a1b1e)
		t.Card = gfx.RGB24(0x202125)
		t.CardElevated = gfx.RGB24(0x28292e)
		t.Popover = gfx.RGB24(0x202125)
		t.Muted = gfx.RGB24(0x28292e)
		t.MutedForeground = gfx.RGB24(0x9699a1)
		t.Foreground = gfx.RGB24(0xe8e8ea)
		t.CardForeground = gfx.RGB24(0xe8e8ea)
		t.PopoverForeground = gfx.RGB24(0xe8e8ea)
		t.Border = gfx.RGB24(0x35373d)
		t.Hover = gfx.RGB24(0x28292e)
		t.Input = gfx.RGB24(0x17181b)
		t.Primary = gfx.RGB24(0x2a766f)
		t.PrimaryForeground = gfx.RGB24(0xffffff)
		t.Accent = gfx.RGB24(0x253336)
		t.AccentForeground = gfx.RGB24(0x62b6ab)
		t.Selection = gfx.RGB24(0x2a766f)
		t.SelectionForeground = gfx.RGB24(0xffffff)
		t.Ring = gfx.RGB24(0x62b6ab)
		t.Success = gfx.RGB24(0x72c493)
		t.Warning = gfx.RGB24(0xe2b35e)
		t.Danger = gfx.RGB24(0xc42b1c)
		t.DangerForeground = gfx.RGB24(0xffffff)
		t.Info = gfx.RGB24(0x62b6ab)
		t.Metrics.RadiusControl = 4
		t.Metrics.RadiusSurface = 4
		return t
	}
	t := gfx.LightTheme()
	t.Background = gfx.RGB24(0xf5f5f2)
	t.Card = gfx.RGB24(0xffffff)
	t.CardElevated = gfx.RGB24(0xffffff)
	t.Popover = gfx.RGB24(0xffffff)
	t.Muted = gfx.RGB24(0xf3f3f0)
	t.MutedForeground = gfx.RGB24(0x666971)
	t.Foreground = gfx.RGB24(0x1d1e20)
	t.CardForeground = gfx.RGB24(0x1d1e20)
	t.PopoverForeground = gfx.RGB24(0x1d1e20)
	t.Border = gfx.RGB24(0xdcdcd5)
	t.Hover = gfx.RGB24(0xf3f3f0)
	t.Input = gfx.RGB24(0xffffff)
	t.Primary = gfx.RGB24(0x246f67)
	t.PrimaryForeground = gfx.RGB24(0xffffff)
	t.Accent = gfx.RGB24(0xe4efed)
	t.AccentForeground = gfx.RGB24(0x1d6d64)
	t.Selection = gfx.RGB24(0x246f67)
	t.SelectionForeground = gfx.RGB24(0xffffff)
	t.Ring = gfx.RGB24(0x1d6d64)
	t.Success = gfx.RGB24(0x1d7541)
	t.Warning = gfx.RGB24(0x8a5708)
	t.Danger = gfx.RGB24(0xc42b1c)
	t.DangerForeground = gfx.RGB24(0xffffff)
	t.Info = gfx.RGB24(0x1d6d64)
	t.Metrics.RadiusControl = 4
	t.Metrics.RadiusSurface = 4
	return t
}

// palette 提供 §11.1 语义色板 token。
type palette struct {
	dark                    bool
	windowBg, surface       gfx.Color
	surf2, inputBg          gfx.Color
	border, borderStrong    gfx.Color
	text, text2, muted      gfx.Color
	accentText, accentSolid gfx.Color
	selectedBg              gfx.Color
	success, warning        gfx.Color
	dangerText, dangerSolid gfx.Color
	logBg, logText          gfx.Color
	track                   gfx.Color
}

func makePalette(dark bool) palette {
	if dark {
		return palette{
			dark:     true,
			windowBg: gfx.RGB24(0x1a1b1e), surface: gfx.RGB24(0x202125), surf2: gfx.RGB24(0x28292e),
			inputBg: gfx.RGB24(0x17181b), border: gfx.RGB24(0x35373d), borderStrong: gfx.RGB24(0x4c4f57),
			text: gfx.RGB24(0xe8e8ea), text2: gfx.RGB24(0xc4c6cb), muted: gfx.RGB24(0x9699a1),
			accentText: gfx.RGB24(0x62b6ab), accentSolid: gfx.RGB24(0x2a766f),
			selectedBg: gfx.RGBA(98, 182, 171, 0.10),
			success:    gfx.RGB24(0x72c493), warning: gfx.RGB24(0xe2b35e),
			dangerText: gfx.RGB24(0xf08580), dangerSolid: gfx.RGB24(0xc42b1c),
			logBg: gfx.RGB24(0x141518), logText: gfx.RGB24(0xd0d3d8),
			track: gfx.RGB24(0x2c2e34),
		}
	}
	return palette{
		dark:     false,
		windowBg: gfx.RGB24(0xf5f5f2), surface: gfx.RGB24(0xffffff), surf2: gfx.RGB24(0xf3f3f0),
		inputBg: gfx.RGB24(0xffffff), border: gfx.RGB24(0xdcdcd5), borderStrong: gfx.RGB24(0xb9bcb4),
		text: gfx.RGB24(0x1d1e20), text2: gfx.RGB24(0x3e4046), muted: gfx.RGB24(0x666971),
		accentText: gfx.RGB24(0x1d6d64), accentSolid: gfx.RGB24(0x246f67),
		selectedBg: gfx.RGBA(29, 109, 100, 0.08),
		success:    gfx.RGB24(0x1d7541), warning: gfx.RGB24(0x8a5708),
		dangerText: gfx.RGB24(0xc42b1c), dangerSolid: gfx.RGB24(0xc42b1c),
		logBg: gfx.RGB24(0xf4f4f1), logText: gfx.RGB24(0x26282c),
		track: gfx.RGB24(0xe4e4de),
	}
}

// toneColor 将 StatusTone（accent/success/warning/danger/muted）映射到语义文字颜色。
func (p palette) toneColor(tone string) gfx.Color {
	switch tone {
	case "accent", "info":
		return p.accentText
	case "success":
		return p.success
	case "warning":
		return p.warning
	case "danger", "error":
		return p.dangerText
	default:
		return p.muted
	}
}

// 1.5px 线宽几何线性图标（§11.1 禁止用字符冒充图标）。
func iconGlyph(cmds ...gfx.PathCommand) gfx.Icon {
	return gfx.Icon{ViewBox: 24, Stroke: 1.5, Cap: gfx.CapRound, Join: gfx.JoinRound, Commands: cmds}
}

var (
	iconBox = iconGlyph(
		gfx.MoveTo(2.5, 3.5), gfx.LineTo(21.5, 3.5), gfx.LineTo(21.5, 8.5), gfx.LineTo(2.5, 8.5), gfx.ClosePath(),
		gfx.MoveTo(4.5, 8.5), gfx.LineTo(4.5, 18.5), gfx.LineTo(19.5, 18.5), gfx.LineTo(19.5, 8.5),
		gfx.MoveTo(10, 12.5), gfx.LineTo(14, 12.5),
	)
	iconFolder = iconGlyph(
		gfx.MoveTo(3, 6.5), gfx.LineTo(9, 6.5), gfx.LineTo(11, 8.5), gfx.LineTo(21, 8.5),
		gfx.LineTo(21, 19), gfx.LineTo(3, 19), gfx.ClosePath(),
	)
	iconChevronRight = iconGlyph(gfx.MoveTo(9, 5.5), gfx.LineTo(15.5, 12), gfx.LineTo(9, 18.5))
	iconChevronDown  = iconGlyph(gfx.MoveTo(5.5, 9), gfx.LineTo(12, 15.5), gfx.LineTo(18.5, 9))
	iconLock         = iconGlyph(
		gfx.MoveTo(5, 11), gfx.LineTo(19, 11), gfx.LineTo(19, 21), gfx.LineTo(5, 21), gfx.ClosePath(),
		gfx.MoveTo(8, 11), gfx.LineTo(8, 7.5), gfx.CubicTo(8, 3.5, 16, 3.5, 16, 7.5), gfx.LineTo(16, 11),
	)
	iconSun = iconGlyph(
		gfx.MoveTo(16, 12), gfx.CubicTo(16, 14.2, 14.2, 16, 12, 16),
		gfx.CubicTo(9.8, 16, 8, 14.2, 8, 12), gfx.CubicTo(8, 9.8, 9.8, 8, 12, 8),
		gfx.CubicTo(14.2, 8, 16, 9.8, 16, 12), gfx.ClosePath(),
		gfx.MoveTo(12, 2), gfx.LineTo(12, 4.5),
		gfx.MoveTo(12, 19.5), gfx.LineTo(12, 22),
		gfx.MoveTo(2, 12), gfx.LineTo(4.5, 12),
		gfx.MoveTo(19.5, 12), gfx.LineTo(22, 12),
		gfx.MoveTo(4.9, 4.9), gfx.LineTo(6.7, 6.7),
		gfx.MoveTo(17.3, 17.3), gfx.LineTo(19.1, 19.1),
		gfx.MoveTo(4.9, 19.1), gfx.LineTo(6.7, 17.3),
		gfx.MoveTo(17.3, 6.7), gfx.LineTo(19.1, 4.9),
	)
	iconMoon = iconGlyph(
		gfx.MoveTo(20, 14.5),
		gfx.CubicTo(12, 20, 4, 12, 9.5, 4),
		gfx.CubicTo(7, 9, 15, 17, 20, 14.5), gfx.ClosePath(),
	)
	iconPlay = iconGlyph(
		gfx.MoveTo(7.5, 4.5), gfx.LineTo(19.5, 12), gfx.LineTo(7.5, 19.5), gfx.ClosePath(),
	)
	iconDownload = iconGlyph(
		gfx.MoveTo(12, 3.5), gfx.LineTo(12, 15),
		gfx.MoveTo(7, 10.5), gfx.LineTo(12, 15.5), gfx.LineTo(17, 10.5),
		gfx.MoveTo(4, 20), gfx.LineTo(20, 20),
	)
	iconRefresh = iconGlyph(
		gfx.MoveTo(20, 12), gfx.CubicTo(20, 16.4, 16.4, 20, 12, 20), gfx.CubicTo(8.2, 20, 5, 17.5, 4.2, 14),
		gfx.MoveTo(4, 12), gfx.CubicTo(4, 7.6, 7.6, 4, 12, 4), gfx.CubicTo(15.8, 4, 19, 6.5, 19.8, 10),
		gfx.MoveTo(16.5, 10), gfx.LineTo(19.8, 10), gfx.LineTo(19.8, 6.7),
		gfx.MoveTo(7.5, 14), gfx.LineTo(4.2, 14), gfx.LineTo(4.2, 17.3),
	)
	iconEdit = iconGlyph(
		gfx.MoveTo(16.5, 3.5), gfx.LineTo(20.5, 7.5), gfx.LineTo(8.5, 19.5), gfx.LineTo(4, 20), gfx.LineTo(4.5, 15.5), gfx.ClosePath(),
		gfx.MoveTo(14, 6), gfx.LineTo(18, 10),
	)
	iconDoc = iconGlyph(
		gfx.MoveTo(6, 3), gfx.LineTo(14.5, 3), gfx.LineTo(19, 7.5), gfx.LineTo(19, 21), gfx.LineTo(6, 21), gfx.ClosePath(),
		gfx.MoveTo(14, 3.5), gfx.LineTo(14, 8), gfx.LineTo(18.5, 8),
		gfx.MoveTo(9, 12), gfx.LineTo(15.5, 12),
		gfx.MoveTo(9, 16), gfx.LineTo(14, 16),
	)
	iconGlobe = iconGlyph(
		gfx.MoveTo(21, 12), gfx.CubicTo(21, 17, 17, 21, 12, 21), gfx.CubicTo(7, 21, 3, 17, 3, 12), gfx.CubicTo(3, 7, 7, 3, 12, 3), gfx.CubicTo(17, 3, 21, 7, 21, 12), gfx.ClosePath(),
		gfx.MoveTo(3, 12), gfx.LineTo(21, 12),
		gfx.MoveTo(12, 3), gfx.CubicTo(14.5, 5.8, 15.5, 8.8, 15.5, 12), gfx.CubicTo(15.5, 15.2, 14.5, 18.2, 12, 21),
		gfx.CubicTo(9.5, 18.2, 8.5, 15.2, 8.5, 12), gfx.CubicTo(8.5, 8.8, 9.5, 5.8, 12, 3),
	)
	iconSearch = iconGlyph(
		gfx.MoveTo(17.5, 10.5), gfx.CubicTo(17.5, 14.4, 14.4, 17.5, 10.5, 17.5), gfx.CubicTo(6.6, 17.5, 3.5, 14.4, 3.5, 10.5), gfx.CubicTo(3.5, 6.6, 6.6, 3.5, 10.5, 3.5), gfx.CubicTo(14.4, 3.5, 17.5, 6.6, 17.5, 10.5), gfx.ClosePath(),
		gfx.MoveTo(15.5, 15.5), gfx.LineTo(21, 21),
	)
	iconSliders = iconGlyph(
		gfx.MoveTo(4, 7), gfx.LineTo(20, 7), gfx.MoveTo(4, 17), gfx.LineTo(20, 17),
		gfx.MoveTo(9, 4.5), gfx.LineTo(9, 9.5), gfx.MoveTo(15, 14.5), gfx.LineTo(15, 19.5),
	)
	iconLink = iconGlyph(
		gfx.MoveTo(10, 14), gfx.CubicTo(11.5, 15.5, 14, 15.5, 15.5, 14), gfx.LineTo(19, 10.5), gfx.CubicTo(20.5, 9, 20.5, 6.5, 19, 5), gfx.CubicTo(17.5, 3.5, 15, 3.5, 13.5, 5), gfx.LineTo(12.5, 6),
		gfx.MoveTo(14, 10), gfx.CubicTo(12.5, 8.5, 10, 8.5, 8.5, 10), gfx.LineTo(5, 13.5), gfx.CubicTo(3.5, 15, 3.5, 17.5, 5, 19), gfx.CubicTo(6.5, 20.5, 9, 20.5, 10.5, 19), gfx.LineTo(11.5, 18),
	)
	iconRotate = iconGlyph(
		gfx.MoveTo(4.5, 9), gfx.CubicTo(6, 5.5, 9.5, 3.5, 13.2, 4.3), gfx.CubicTo(17.5, 5.2, 20.3, 9.3, 19.5, 13.6), gfx.CubicTo(18.6, 18, 14.4, 20.8, 10, 19.8), gfx.CubicTo(7, 19.1, 4.8, 17, 4, 14.5),
		gfx.MoveTo(4, 4.5), gfx.LineTo(4.5, 9), gfx.LineTo(9, 8.5),
	)
	iconAlert = iconGlyph(
		gfx.MoveTo(12, 3.5), gfx.LineTo(21, 19.5), gfx.LineTo(3, 19.5), gfx.ClosePath(),
		gfx.MoveTo(12, 9.5), gfx.LineTo(12, 13.5),
		gfx.MoveTo(12, 16.2), gfx.LineTo(12, 16.8),
	)
	iconTrash = iconGlyph(
		gfx.MoveTo(4, 6.5), gfx.LineTo(20, 6.5),
		gfx.MoveTo(9, 6.5), gfx.LineTo(9, 4), gfx.LineTo(15, 4), gfx.LineTo(15, 6.5),
		gfx.MoveTo(6, 6.5), gfx.LineTo(6.8, 20), gfx.LineTo(17.2, 20), gfx.LineTo(18, 6.5),
		gfx.MoveTo(10, 10), gfx.LineTo(10, 16.5), gfx.MoveTo(14, 10), gfx.LineTo(14, 16.5),
	)
	iconFolderOpen = iconGlyph(
		gfx.MoveTo(3, 18.5), gfx.LineTo(3, 6.5), gfx.LineTo(9, 6.5), gfx.LineTo(11, 8.5), gfx.LineTo(19.5, 8.5), gfx.LineTo(19.5, 11),
		gfx.MoveTo(3, 18.5), gfx.LineTo(5.8, 11.5), gfx.LineTo(21.5, 11.5), gfx.LineTo(18.8, 18.5), gfx.ClosePath(),
	)
	iconCancel = iconGlyph(
		gfx.MoveTo(20.5, 12), gfx.CubicTo(20.5, 16.7, 16.7, 20.5, 12, 20.5), gfx.CubicTo(7.3, 20.5, 3.5, 16.7, 3.5, 12), gfx.CubicTo(3.5, 7.3, 7.3, 3.5, 12, 3.5), gfx.CubicTo(16.7, 3.5, 20.5, 7.3, 20.5, 12), gfx.ClosePath(),
		gfx.MoveTo(9, 9), gfx.LineTo(15, 15), gfx.MoveTo(15, 9), gfx.LineTo(9, 15),
	)
	iconCopy = iconGlyph(
		gfx.MoveTo(9, 9), gfx.LineTo(19, 9), gfx.LineTo(19, 20), gfx.LineTo(9, 20), gfx.ClosePath(),
		gfx.MoveTo(15, 9), gfx.LineTo(15, 4), gfx.LineTo(5, 4), gfx.LineTo(5, 15), gfx.LineTo(9, 15),
	)
	iconCheck = iconGlyph(
		gfx.MoveTo(5, 12.5), gfx.LineTo(9.8, 17.5), gfx.LineTo(19, 6.5),
	)
	iconMore = iconGlyph(
		gfx.MoveTo(5.35, 12), gfx.CubicTo(5.35, 11.53, 4.97, 11.15, 4.5, 11.15), gfx.CubicTo(4.03, 11.15, 3.65, 11.53, 3.65, 12), gfx.CubicTo(3.65, 12.47, 4.03, 12.85, 4.5, 12.85), gfx.CubicTo(4.97, 12.85, 5.35, 12.47, 5.35, 12), gfx.ClosePath(),
		gfx.MoveTo(12.85, 12), gfx.CubicTo(12.85, 11.53, 12.47, 11.15, 12, 11.15), gfx.CubicTo(11.53, 11.15, 11.15, 11.53, 11.15, 12), gfx.CubicTo(11.15, 12.47, 11.53, 12.85, 12, 12.85), gfx.CubicTo(12.47, 12.85, 12.85, 12.47, 12.85, 12), gfx.ClosePath(),
		gfx.MoveTo(20.35, 12), gfx.CubicTo(20.35, 11.53, 19.97, 11.15, 19.5, 11.15), gfx.CubicTo(19.03, 11.15, 18.65, 11.53, 18.65, 12), gfx.CubicTo(18.65, 12.47, 19.03, 12.85, 19.5, 12.85), gfx.CubicTo(19.97, 12.85, 20.35, 12.47, 20.35, 12), gfx.ClosePath(),
	)
)

// actionButton 统一普通/主行动按钮样式：可用时实心主按钮或中性按钮；禁用时使用中性灰禁用样式（清晰可辨）。
func actionButton(label string, primary bool, disabled bool) ui.Box {
	b := ui.Button(label).Small()
	if disabled {
		return b.Disabled(true)
	}
	if primary {
		return b.Primary()
	}
	return b
}

// solidDangerButton 按 §11.1 规范绘制实心危险按钮（#c42b1c 底 + 白字，悬停/按下 #a82418），禁用时中性灰禁用。
func solidDangerButton(label string, disabled bool) ui.Box {
	b := ui.Button(label).Small().ButtonRecipe(func(t gfx.Theme, v style.Variant, s gfx.State) style.ButtonLook {
		look := components.ButtonRecipe(t, style.VariantPrimary, s)
		look.Filled = true
		look.Bordered = false
		if s.Disabled {
			look.Background = t.Muted
			look.Foreground = t.MutedForeground
			return look
		}
		look.Background = gfx.RGB24(0xc42b1c)
		look.Foreground = gfx.RGB24(0xffffff)
		if s.Hovered || s.Pressed {
			look.Background = gfx.RGB24(0xa82418)
		}
		if s.FocusVisible {
			look.Ring = gfx.RGB24(0xf08580)
			look.RingWidth = 2
		}
		return look
	})
	if disabled {
		b = b.Disabled(true)
	}
	return b
}
