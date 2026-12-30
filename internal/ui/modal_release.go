package ui

import (
	"github.com/vivaui/viva/gfx"
	"github.com/vivaui/viva/ui"
	"github.com/vivaui/viva/ui/markdown"
	"github.com/vivaui/viva/ui/textview"
)

func textviewSpecForInfo(lines []string, pal palette, sel gfx.Color) textview.Spec {
	return textview.Spec{
		Label:      "详情正文（只读，可选择复制）",
		Source:     textview.Strings(lines),
		Font:       gfx.TextStyle{Size: 12, Color: pal.logText, Mono: false},
		LineHeight: 19,
		PadX:       6,
		PadY:       4,
		Selection:  sel,
		Scroll:     true,
		Wrap:       true,
	}
}

func (m *Model) renderReleaseModal() {
	info := m.releaseInfo
	title := info.AppName + " · Release 说明"
	if info.AppName == "" {
		title = "Release 说明"
	}
	closedByDismiss := ui.Modal(&m.releaseModalOpen, title, ui.ModalSpec{
		Width: 680, Height: 560, Description: "来源：GitHub Releases（官方源，本地缓存）",
	}, func() {
		ui.Column().FillWidth().Gap(10).Children(func() {
			ui.Row().Gap(8).Items(ui.Center).FillWidth().Children(func() {
				m.renderStatusBadge(info.Tag, "accent")
				if info.Prerelease {
					m.renderStatusBadge("预览版", "warning")
				} else {
					m.renderStatusBadge("正式版", "muted")
				}
				pub := formatPublishedAt(info.PublishedAt)
				if info.PublishedAt == "" {
					pub = "发布时间未知"
				}
				ui.Text(pub + " · " + info.RepoLabel).Muted().FontSize(12).Grow(1).Ellipsis()
			})
			// Markdown 文档按内容高度自适应，由外层 ui.Scroll 提供原生滚动；滚轮未处理事件冒泡给 Scroll
			m.relMD.Source = info.Body
			m.relMD.Style.Size = 13
			m.relMD.Style.LineHeight = 21
			ui.Scroll().FillWidth().Height(350).Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Children(func() {
				h := m.relMD.Height()
				if h < 120 {
					h = 120
				}
				markdown.View("Release 说明正文", &m.relMD).FillWidth().Height(h).PadX(8)
			})
		})
	}, func() {
		ui.Row().Gap(8).Items(ui.Center).Justify(ui.End).FillWidth().Children(func() {
			if ui.Button("打开 GitHub Release").Small().Clicked() {
				_ = m.svc.OpenReleasePage(info.AppID)
			}
			if ui.Button("复制正文").Small().Clicked() {
				_ = m.svc.CopyText(info.Body)
			}
			ui.Spacer()
			if ui.Button("关闭").Small().Clicked() {
				m.releaseModalOpen = false
			}
			if info.HasUpdate {
				if actionButton("立即更新到 "+info.Tag, true, false).Clicked() {
					appID := info.AppID
					m.releaseModalOpen = false
					if v, ok := m.svc.AppViewByID(appID); ok {
						m.startInstallFlow(v, "update")
					}
				}
			}
		})
	})
	if closedByDismiss {
	}
}

func (m *Model) initMarkdownPointer() {
	m.relMD.Pointer = func(ev gfx.PointerEvent) gfx.EventResult {
		if ev.Kind == gfx.PointerUp && ev.Button == gfx.PointerButtonPrimary {
			if idx, ok := m.relMD.LinkIndex(ev.Target); ok {
				link := m.relMD.Link(idx)
				if link != "" && m.svc != nil {
					_ = m.svc.OpenExternalURL(link)
					return gfx.EventResult{Handled: true}
				}
			}
		}
		return gfx.EventResult{}
	}
}
