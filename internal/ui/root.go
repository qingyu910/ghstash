package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/vivaui/viva/app"
	"github.com/vivaui/viva/gfx"
	"github.com/vivaui/viva/ui"
	"github.com/vivaui/viva/ui/desktop"
)

// OpenMainWindow 在 app.RunApplication 回调内打开主窗口、挂接托盘与后台初始化。
func OpenMainWindow(a *app.Application, m *Model) (*app.Window, error) {
	inv := &app.Invalidator{}
	m.inv = inv
	m.quitApp = a.Quit

	cfg := app.Config{
		Title:          "GhStash",
		Class:          "app.ghstash",
		Icon:           brandWindowIcon(),
		Width:          1120,
		Height:         720,
		MinWidth:       920,
		MinHeight:      650,
		Delivery:       m.del,
		Invalidator:    inv,
		OnCloseRequest: m.handleCloseRequest,
		OnClosed:       m.handleWindowClosed,
		OnShortcut:     m.handleShortcut,
		OnKey:          m.handleKey,
	}
	w, err := desktop.OpenWindow(a, cfg, ui.PageConfig{View: m.page, Theme: &m.theme})
	if err != nil {
		return nil, err
	}
	m.win = w
	m.registerTray(a)
	// 必须在 OpenWindow 之后启动后台初始化：此时窗口 Delivery 已完成 attachDelivery 绑定，Post 才能被接收
	m.StartBackgroundInit()
	return w, nil
}

func (m *Model) page() {
	m.paintCount++
	pal := m.pal

	ui.Column().Fill().Background(pal.windowBg).Pad(14).Gap(10).Children(func() {
		m.renderTopBar()
		m.renderGlobalBanners()

		switch m.tab {
		case tabTasks:
			m.pageTasks()
		case tabSettings:
			m.pageSettings()
		default:
			m.pageApps()
		}
	})

	// Toast 栈：声明一次，放在弹窗之前
	ui.Toasts(&m.toaster)
	if id, ok := m.toaster.Acted(); ok {
		if fn := m.toastActions[id]; fn != nil {
			delete(m.toastActions, id)
			fn()
		}
	}

	// 所有对话框始终声明（各自独立 *bool 地址与不同非空 title）
	m.renderFormModal()
	m.renderRootModal()
	m.renderReleaseModal()
	m.renderConfirmModals()
}

func (m *Model) renderTopBar() {
	ui.Row().Height(38).Gap(10).Items(ui.Center).FillWidth().Shrink(0).Children(func() {
		ui.Icon(iconBox).Width(18).Height(18).Color(m.pal.accentText).Shrink(0)
		ui.Text("GhStash").Bold().FontSize(15).Color(m.pal.text).Shrink(0)

		tabs := []string{tabApps, tabTasks, tabSettings}
		tabLabel := func(t string) string {
			switch t {
			case tabTasks:
				if len(m.tasks) > 0 {
					return fmt.Sprintf("任务与日志 (%d)", len(m.tasks))
				}
				return "任务与日志"
			case tabSettings:
				return "设置"
			default:
				return "软件列表"
			}
		}
		ui.Tabs(&m.tab, tabs, tabLabel).Shrink(0)

		ui.Spacer()
		netText, _ := m.svc.NetworkStatusLabel()
		netBtn := ui.Button(netText).Small().Radius(999).Shrink(0).Tooltip("查看网络与代理状态，点击前往「设置 → 网络与 GitHub」")
		if netBtn.Clicked() {
			m.openNetworkSettings()
		}
		themeLbl := "浅色"
		if !m.dark {
			themeLbl = "深色"
		}
		tb := ui.Button(themeLbl).Small().Ghost().Shrink(0).Tooltip("切换深色/浅色主题")
		if tb.Clicked() {
			m.setDark(!m.dark)
		}
	})

	// 处理用户点击页签（若离开设置页且有未保存修改则弹确认框，先回滚显示态）
	if m.tab != m.lastRenderedTab {
		target := m.tab
		m.tab = m.lastRenderedTab
		m.requestSwitchTab(target)
	}
	ui.Divider()
}

type bannerAction struct {
	label   string
	primary bool
	ghost   bool
	onClick func()
}

type bannerItem struct {
	key   string
	level string // danger | warning | info
	title string
	body  string
	acts  []bannerAction
}

func (m *Model) renderGlobalBanners() {
	var list []bannerItem

	// 1. data\ 写权限异常（阻断级红色横幅）
	if m.initFatalErr != "" {
		list = append(list, bannerItem{
			key: "fatal-write:" + m.initFatalErr, level: "danger",
			title: "数据目录无写入权限",
			body:  m.initFatalErr + "。配置与运行状态无法保存。请将本工具移动到当前账户可写的目录（例如 D:\\Tools\\ghstash）后重新运行，不会静默退回 %APPDATA%。",
			acts:  []bannerAction{{label: "退出程序", onClick: func() { m.beginExitImmediately() }}},
		})
	}

	// 2. config.toml / apps.json 外部修改解析失败
	cfgErr, appsErr := m.svc.ExternalConfigBanners()
	for _, pair := range []struct {
		which, txt string
	}{{"config", cfgErr}, {"apps", appsErr}} {
		if strings.TrimSpace(pair.txt) == "" {
			continue
		}
		key := "parse:" + pair.which + ":" + pair.txt
		if m.bannerDismiss[key] {
			continue
		}
		which := pair.which
		title := "配置文件格式错误"
		if which == "config" {
			title = "config.toml 格式错误"
		} else {
			title = "apps.json 格式错误"
		}
		list = append(list, bannerItem{
			key: key, level: "danger", title: title,
			body: pair.txt + " 当前继续使用内存中最后一次有效配置运行。修正并保存后会自动重新加载。",
			acts: []bannerAction{
				{label: "打开所在目录", onClick: func() { _ = m.svc.OpenDataDir() }},
				{label: "用记事本打开文件", onClick: func() { _ = m.svc.OpenConfigInNotepad(which) }},
				{label: "暂不提示", ghost: true, onClick: func() { m.bannerDismiss[key] = true }},
			},
		})
	}

	// 3. 核心解包工具 7z 缺失或不支持 Nsis（初次检测完成后才提示，避免启动闪黄条）
	sevenChecked := false
	for _, t := range m.tools {
		if t.ID == "7z" && t.CheckedAtText != "" {
			sevenChecked = true
		}
	}
	if sevenChecked && !m.svc.SevenZipReady() {
		list = append(list, bannerItem{
			key: "no7z", level: "warning",
			title: "未找到完整 7-Zip（7z.exe + 7z.dll）",
			body:  "压缩包解包与 NSIS 自动模式暂不可用，浏览列表、检查更新与「单体 EXE 直通」模式不受影响（纯 Inno 可单独锁定 innounp）。可在「设置 → 解包工具」中指定 7z.exe 后点「重新检测」。",
			acts: []bannerAction{
				{label: "前往设置指定 7z", primary: true, onClick: func() {
					m.pendingSettingsScrollTo = 640
					m.requestSwitchTab(tabSettings)
				}},
			},
		})
	}

	// 4. 启动崩溃恢复 / 事务恢复提示
	if len(m.initSummary.RecoveryNotes) > 0 || len(m.initSummary.RecoveryBanners) > 0 {
		notes := append([]string{}, m.initSummary.RecoveryNotes...)
		notes = append(notes, m.initSummary.RecoveryBanners...)
		joined := strings.Join(notes, "；")
		key := "recovery:" + joined
		if !m.bannerDismiss[key] {
			title := "启动事务检查提示"
			if strings.Contains(joined, "恢复") {
				title = "上次更新中断，已自动恢复原有版本"
			}
			list = append(list, bannerItem{
				key: key, level: "info", title: title, body: joined,
				acts: []bannerAction{
					{label: "查看日志", onClick: func() { m.requestSwitchTab(tabTasks) }},
					{label: "知道了", ghost: true, onClick: func() { m.bannerDismiss[key] = true }},
				},
			})
		}
	}

	// 5. GitHub API 限额耗尽（仅在有检查遇到限额时出现，不常驻骚扰）
	if m.rateLimitArmed {
		netTxt, _ := m.svc.NetworkStatusLabel()
		title := "GitHub API 请求额度已用尽"
		if strings.Contains(netTxt, "限额已满") {
			title = netTxt
		}
		key := "ratelimit:" + title
		if !m.bannerDismiss[key] {
			list = append(list, bannerItem{
				key: key, level: "warning", title: title,
				body: "重置前不自动重试请求；本地安装状态和已有缓存照常显示。配置 Token 可将额度提升至 5000 次/小时（仅用于公开仓库）。",
				acts: []bannerAction{
					{label: "去配置 Token", primary: true, onClick: m.openNetworkSettings},
					{label: "暂不提示", ghost: true, onClick: func() { m.bannerDismiss[key] = true }},
				},
			})
		}
	}

	// 外部监听不可用降级提示
	if m.startupWatchNote != "" {
		key := "watch-note:" + m.startupWatchNote
		if !m.bannerDismiss[key] {
			list = append(list, bannerItem{
				key: key, level: "info", title: "配置文件自动监听未启用", body: m.startupWatchNote,
				acts: []bannerAction{
					{label: "手动重载配置", onClick: func() {
						m.svc.ReloadExternalConfig()
						m.showToast("info", "已重载", "已尝试重新读取磁盘配置")
					}},
					{label: "知道了", ghost: true, onClick: func() { m.bannerDismiss[key] = true }},
				},
			})
		}
	}

	if len(list) == 0 {
		return
	}
	shown := list
	hiddenCount := 0
	if !m.showAllBanners && len(list) > 2 {
		shown = list[:2]
		hiddenCount = len(list) - 2
	}
	ui.Column().FillWidth().Gap(6).Shrink(0).Children(func() {
		for _, b := range shown {
			m.renderOneBanner(b)
		}
		if hiddenCount > 0 {
			lbl := fmt.Sprintf("还有 %d 条提示已折叠 · 点击展开", hiddenCount)
			if ui.Button(lbl).Small().Ghost().Clicked() {
				m.showAllBanners = true
			}
		}
	})
}

func (m *Model) renderOneBanner(b bannerItem) {
	barCol := m.pal.accentSolid
	bdCol := m.pal.border
	switch b.level {
	case "danger":
		barCol = m.pal.dangerSolid
		bdCol = m.pal.dangerSolid
	case "warning":
		barCol = m.pal.warning
	}
	ui.Row().FillWidth().Background(m.pal.surface).Border(1, bdCol).Radius(4).Pad(8).Gap(10).Items(ui.Center).Children(func() {
		ui.Column().Width(3).Height(34).Background(barCol).Shrink(0)
		ui.Column().Grow(1).Gap(2).Children(func() {
			ui.Text(b.title).FontSize(12).Bold().Color(m.pal.text).Ellipsis().FillWidth()
			ui.Text(b.body).FontSize(12).Color(m.pal.text2).Ellipsis().FillWidth().OverflowTooltip(b.body)
		})
		for _, act := range b.acts {
			act := act
			btn := actionButton(act.label, act.primary, false).Shrink(0)
			if act.ghost {
				btn = ui.Button(act.label).Small().Ghost().Shrink(0)
			}
			if btn.Clicked() {
				if act.onClick != nil {
					act.onClick()
				}
			}
		}
	})
}

func (m *Model) beginExitImmediately() {
	m.allowCloseNow = true
	m.svc.Shutdown(2 * time.Second)
	if m.win != nil {
		m.win.Close()
	}
}

func (m *Model) handleCloseRequest(allow func()) {
	if m.allowCloseNow {
		allow()
		return
	}
	// 读取实时任务快照：无活动任务直接放行，关窗即正常退出、不驻留托盘
	if len(m.svc.ActiveTaskCards()) == 0 {
		allow()
		return
	}
	// 有正在运行或等待的任务：不调用 allow（保持窗口可见，绝不先 Hide），设置标记并手动重绘
	m.tasks = m.svc.ActiveTaskCards()
	m.closeConfirmModalOpen = true
	if m.inv != nil {
		m.inv.Invalidate()
	}
}

func (m *Model) handleWindowClosed() {
	m.allowCloseNow = true
	m.cancel()
	m.releaseAllSlots()
	if m.trayItem != nil {
		m.trayItem.Remove()
		m.trayItem = nil
	}
	m.svc.Shutdown(3 * time.Second)
}

func (m *Model) handleShortcut(ev gfx.KeyEvent) gfx.EventResult {
	// Ctrl+F 聚焦搜索框（§11.1）
	if ev.Modifiers&gfx.ModifierControl != 0 && (strings.EqualFold(ev.Text, "f") || strings.EqualFold(ev.Typed, "f")) {
		m.wantFocusSearch = true
		if m.tab != tabApps {
			m.requestSwitchTab(tabApps)
		}
		return gfx.EventResult{Handled: true}
	}
	return gfx.EventResult{}
}

func (m *Model) handleKey(ev gfx.KeyEvent) gfx.EventResult {
	// Esc 关闭仍开着的下拉菜单（Modal 自身的 Esc 已由 Modal 消费并走 Dismissed 分支，不会到这里）
	if ev.Key == gfx.KeyEscape {
		anyOpen := m.detailMenuOpen
		for _, p := range m.menuPtrs {
			if p != nil && *p {
				anyOpen = true
				break
			}
		}
		if anyOpen {
			m.closeAllMenus()
			return gfx.EventResult{Handled: true}
		}
	}
	return gfx.EventResult{}
}

// ---- 托盘状态图标与菜单（§11.7） ----

func makeTrayStatusIcon() app.StatusIcon {
	// 与品牌图标同配色的兜底托盘图标：深岩蓝方底 + 冷白箱体 + 青绿胶带
	const size = 32
	rgba := make([]byte, size*size*4)
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			i := (y*size + x) * 4
			border := x < 1 || x >= size-1 || y < 1 || y >= size-1
			if border {
				continue
			}
			if (y >= 12 && y <= 24 && x >= 8 && x <= 23) || (y >= 9 && y < 12 && x >= 9 && x <= 22) {
				if x == 15 || x == 16 {
					rgba[i], rgba[i+1], rgba[i+2], rgba[i+3] = 0x4f, 0xae, 0x9b, 0xff
					continue
				}
				rgba[i], rgba[i+1], rgba[i+2], rgba[i+3] = 0xee, 0xf3, 0xf5, 0xff
				continue
			}
			rgba[i], rgba[i+1], rgba[i+2], rgba[i+3] = 0x24, 0x33, 0x3f, 0xff
		}
	}
	return app.StatusIcon{Size: size, RGBA: rgba}
}
func (m *Model) updateTrayTooltip() {
	if m.trayItem == nil {
		return
	}
	tip := "GhStash"
	if len(m.tasks) > 0 {
		tip = fmt.Sprintf("GhStash - %d 个任务运行中", len(m.tasks))
	}
	if tip != m.lastTrayTip {
		m.lastTrayTip = tip
		m.trayItem.SetTooltip(tip)
	}
}

func (m *Model) restoreFromTray() {
	m.hiddenToTray = false
	if m.win != nil {
		m.win.Show()
		_ = m.win.RequestAttention()
	}
}

func (m *Model) registerTray(a *app.Application) {
	cfg := app.StatusItemConfig{
		Tooltip: "GhStash",
		Icon:    brandTrayStatusIcon(),
		OnClick: func(ev app.StatusClick) {
			// 单击/双击状态图标恢复主窗口（事件循环线程执行，可用 del.Post 同步窗口 model）
			m.postUI(func() { m.restoreFromTray() })
		},
		Menu: func() []app.MenuItem {
			taskCnt := len(m.tasks)
			return []app.MenuItem{
				{Title: "显示主窗口", OnSelect: func() {
					m.postUI(func() { m.restoreFromTray() })
				}},
				{Title: "检查全部更新", OnSelect: func() {
					m.svc.RunCheckAllAsync(true)
					m.postUI(func() { m.restoreFromTray() })
				}},
				{Title: fmt.Sprintf("正在运行/等待任务（%d 项）", taskCnt), Disabled: true},
				{Separator: true},
				{Title: "退出", OnSelect: func() {
					m.postUI(func() {
						if len(m.svc.ActiveTaskCards()) > 0 {
							m.closeConfirmModalOpen = true
							m.restoreFromTray()
							if m.inv != nil {
								m.inv.Invalidate()
							}
						} else {
							m.allowCloseNow = true
							m.svc.Shutdown(3 * time.Second)
							if m.quitApp != nil {
								m.quitApp()
							}
						}
					})
				}},
			}
		},
	}
	item, err := a.AddStatusItem(cfg)
	if err != nil {
		m.showToast("warning", "系统托盘图标创建失败", err.Error())
		return
	}
	m.trayItem = item
}

// RunFatalWindow 在 NewService 启动即失败（如 data\ 无写权限）时显示阻断式提示窗口，不静默退回 %APPDATA%。
func RunFatalWindow(msg string) error {
	return app.RunApplication(func(a *app.Application) error {
		var w *app.Window
		closed := false
		w, err := desktop.OpenWindow(a, app.Config{
			Title: "GhStash · 无法写入数据目录", Width: 620, Height: 320, MinWidth: 520, MinHeight: 280,
		}, ui.PageConfig{View: func() {
			pal := makePalette(true)
			ui.Column().Fill().Background(pal.windowBg).Pad(24).Gap(14).Children(func() {
				ui.Text("数据目录无写入权限，无法启动").Bold().FontSize(16).Color(pal.dangerText)
				ui.Wrap(msg).FontSize(13).Color(pal.text2).FillWidth()
				ui.Wrap("配置文件与运行状态保存在程序 exe 同级的 data\\ 目录。请将 ghstash.exe 移动到当前账户可写的位置（例如 D:\\Tools\\ghstash\\）后重新运行；工具不会静默退回 %APPDATA% 造成配置分裂。").FontSize(12).Color(pal.muted).FillWidth()
				ui.Row().Justify(ui.End).FillWidth().Children(func() {
					if actionButton("退出", true, false).Clicked() {
						closed = true
						if w != nil {
							w.Close()
						}
						a.Quit()
					}
				})
			})
		}})
		_ = closed
		return err
	})
}

// RestoreFromTrayPublic 供 cmd/ghstash 的单实例唤起回调从窗口线程恢复主窗口。
func (m *Model) RestoreFromTrayPublic() { m.restoreFromTray() }
