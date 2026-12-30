package ui

import (
	"bytes"
	_ "embed"
	"image/png"
	"sync"

	"github.com/vivaui/viva/app"
)

//go:embed app_icon.png
var brandIconPNG []byte

var (
	brandWinOnce sync.Once
	brandWin     app.WindowIcon
)

func decodeBrandWindowIcon() app.WindowIcon {
	img, err := png.Decode(bytes.NewReader(brandIconPNG))
	if err != nil {
		return app.WindowIcon{}
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w != h || w == 0 {
		return app.WindowIcon{}
	}
	rgba := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			// RGBA() 返回的是预乘 alpha 的 16 位值；转换为直出（非预乘）8 位
			r16, g16, b16, a16 := uint32(r), uint32(g), uint32(bl), uint32(a)
			if a16 > 0 {
				r16 = r16 * 65535 / a16
				g16 = g16 * 65535 / a16
				b16 = b16 * 65535 / a16
			}
			i := (y*w + x) * 4
			rgba[i] = byte(r16 >> 8)
			rgba[i+1] = byte(g16 >> 8)
			rgba[i+2] = byte(b16 >> 8)
			rgba[i+3] = byte(a16 >> 8)
		}
	}
	return app.WindowIcon{Size: w, RGBA: rgba}
}

// brandWindowIcon 返回窗口标题栏 / 任务栏 / Alt+Tab 使用的品牌图标（256×256 直出 RGBA）。
func brandWindowIcon() app.WindowIcon {
	brandWinOnce.Do(func() {
		brandWin = decodeBrandWindowIcon()
	})
	return brandWin
}

// brandTrayStatusIcon 从同一品牌图标派生 32×32 托盘状态图标；异常时回退到手绘线性图标字节。
func brandTrayStatusIcon() app.StatusIcon {
	wi := brandWindowIcon()
	if wi.Size > 0 {
		st := wi.StatusIcon(32)
		if st.Size > 0 && len(st.RGBA) == st.Size*st.Size*4 {
			return st
		}
	}
	return makeTrayStatusIcon()
}
