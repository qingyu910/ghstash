package ui

import (
	"fmt"
	"strings"

	appsvc "github.com/qingyu910/ghstash/internal/app"
	"github.com/vivaui/viva/components"
	"github.com/vivaui/viva/gfx"
	"github.com/vivaui/viva/style"
	"github.com/vivaui/viva/ui"
)

// pageApps 软件列表页：工具栏、四宫格摘要筛选条、列表/网格主体、底部上下文详情区。
func (m *Model) pageApps() {
	m.rebuildFiltered()
	m.renderAppsToolbar()
	m.renderSummaryCards()

	switch {
	case len(m.apps) == 0:
		m.renderEmptyAppsState()
	case len(m.filtered) == 0:
		m.renderNoMatchState()
	default:
		if m.viewMode == "list" {
			m.renderAppsList()
		} else {
			m.renderAppsGrid()
		}
	}
	m.renderDetailStrip()
}

func (m *Model) renderAppsToolbar() {
	ui.Row().Gap(8).Items(ui.Center).FillWidth().Height(32).Children(func() {
		sb := ui.TextField(&m.search, "搜索软件", "搜索名称或 owner/repo…（Ctrl+F）").Width(196).Shrink(0)
		if m.wantFocusSearch {
			m.wantFocusSearch = false
			sb.RequestFocus()
		}
		ui.Select(&m.statusFilter, []string{filterAll, filterUpdate, filterNew, filterIssue, filterOK}, filterLabel).Width(118).Label("状态筛选").Shrink(0)
		ui.Choice(&m.viewMode, []string{"list", "grid"}, viewModeLabel).Shrink(0)

		ui.Spacer()
		updCnt := 0
		for _, v := range m.apps {
			if v.StatusKey == appsvc.VSUpdate && v.PrimaryEnabled {
				updCnt++
			}
		}
		updBtn := ui.Button("更新全部可更新").Small().Shrink(0).Disabled(updCnt == 0)
		if updCnt == 0 {
			updBtn = updBtn.Tooltip("当前没有可更新的软件")
		} else {
			updBtn = updBtn.Tooltip("批量更新有可用新版本的软件（先统一确认列表）")
		}
		if updBtn.Clicked() {
			m.updateAllModalOpen = true
		}

		if m.chkAll.Running {
			if ui.Button(fmt.Sprintf("正在检查 %d/%d", m.chkAll.Done, m.chkAll.Total)).Small().Shrink(0).Tooltip("再次点击取消本次检查").Clicked() {
				m.svc.CancelCheckAll()
			}
		} else {
			if ui.Button("检查全部更新").Small().Shrink(0).Disabled(len(m.apps) == 0).Tooltip("检查所有条目的最新 Release（只检查不下载）").Clicked() {
				m.svc.RunCheckAllAsync(true)
			}
		}
		if actionButton("+ 添加软件", true, false).Shrink(0).Clicked() {
			m.openAppForm("", false, false)
		}
	})
	if m.viewMode != m.renderedViewMode {
		// 用户点击列表/网格分段按钮：保留选中项、搜索词与筛选状态，持久化 main_view_mode
		m.setViewMode(m.viewMode)
	}
}

func (m *Model) renderSummaryCards() {
	all, upd, nw, iss := summaryCounts(m.apps)
	items := []struct {
		key, label string
		n          int
	}{
		{filterAll, "软件总数", all},
		{filterUpdate, "可更新", upd},
		{filterNew, "未安装", nw},
		{filterIssue, "需处理 / 异常", iss},
	}
	ui.Row().Gap(12).FillWidth().Height(46).Children(func() {
		for i, it := range items {
			active := m.statusFilter == it.key
			bd := m.pal.border
			bg := m.pal.surface
			if active {
				bd = m.pal.accentText
				bg = m.pal.selectedBg
			}
			key := it.key
			card := ui.Row().Grow(1).Height(46).PadX(12).Items(ui.Center).Justify(ui.Between).
				Background(bg).Border(1, bd).Radius(4)
			card.Hit(gfx.Item(9000+i), it.label+" 筛选")
			clicked := card.Clicked()
			card.Children(func() {
				ui.Text(it.label).FontSize(13).Color(m.pal.text2).Ellipsis()
				ui.Text(fmt.Sprint(it.n)).Mono().Bold().FontSize(14).Color(m.pal.text)
			})
			if clicked {
				// 点击摘要卡切换状态筛选（点击“软件总数”回到全部）
				m.statusFilter = key
				m.rebuildFiltered()
			}
		}
	})
}

func (m *Model) renderEmptyAppsState() {
	ui.Column().FillWidth().Grow(1).Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Items(ui.Center).Justify(ui.Center).Gap(10).Children(func() {
		ui.Icon(iconBox).Width(36).Height(36).Color(m.pal.accentText)
		ui.Text("还没有软件条目").Bold().FontSize(15).Color(m.pal.text)
		ui.Text("粘贴一个公开 GitHub 仓库地址即可添加。").Muted().FontSize(12)
		ui.Row().Gap(10).Justify(ui.Center).Height(32).Children(func() {
			if actionButton("+ 添加软件", true, false).Clicked() {
				m.openAppForm("", false, false)
			}
			if ui.Button("打开 apps.json 目录").Small().Clicked() {
				_ = m.svc.OpenDataDir()
			}
		})
	})
}

func (m *Model) renderNoMatchState() {
	ui.Column().FillWidth().Height(130).Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Items(ui.Center).Justify(ui.Center).Gap(10).Children(func() {
		ui.Text("没有符合当前筛选条件的软件").FontSize(14).Bold()
		if ui.Button("清除筛选").Small().Clicked() {
			m.search = ""
			m.statusFilter = filterAll
			m.rebuildFiltered()
		}
	})
}

// renderStatusBadge 细边框 + 文字颜色双编码状态徽标（无圆点、不铺大色块）。
func (m *Model) renderStatusBadge(label, tone string) {
	c := m.pal.toneColor(tone)
	ui.Row().PadX(7).PadY(2).Radius(3).Border(1, c).Items(ui.Center).Shrink(0).Children(func() {
		ui.Text(label).FontSize(12).Color(c).Ellipsis()
	})
}

func (m *Model) renderProgressBar(v appsvc.AppViewItem, width float32) {
	// 有明确百分比显示真实进度条；不定进度阶段显示静态滑块轨道，不伪造百分比
	if v.ProgressPct >= 0 && v.ShowProgress {
		frac := float32(v.ProgressPct) / 100.0
		if frac < 0 {
			frac = 0
		}
		if frac > 1 {
			frac = 1
		}
		ui.Progress(frac).Width(width).Height(4)
		return
	}
	ui.Row().Width(width).Height(4).Background(m.pal.track).Radius(2).Children(func() {
		ui.Column().Width(36).Height(4).Background(m.pal.accentSolid).Radius(2)
	})
}

func (m *Model) renderAppsList() {
	availW := ui.PageBounds().Width - 28
	cw := computeColumns(availW - 20) // 扣除 PadX(10)*2 后表头与行严格同宽

	ui.Column().Grow(1).FillWidth().Border(1, m.pal.border).Radius(4).Background(m.pal.surface).Children(func() {
		// 表头 34px
		ui.Row().Height(34).Gap(8).PadX(10).Items(ui.Center).FillWidth().Background(m.pal.surf2).Shrink(0).Children(func() {
			headers := []string{"软件", "当前 → 最新", "状态", "安装目录", "操作"}
			for i, h := range headers {
				ui.Text(h).Width(cw[i]).FontSize(12).Muted().Ellipsis()
			}
		})
		ui.Divider()

		ui.List(&m.appList, len(m.filtered), func(row ui.ListRow) {
			v := m.filtered[row.Index]
			selected := v.ID == m.selectedID
			bg := m.pal.surface
			if selected {
				bg = m.pal.selectedBg
			}
			rowBox := row.Element.Height(54).Gap(8).PadX(10).Items(ui.Center).Background(bg)
			rowBox.Children(func() {
				// ① 软件（左侧 2px 指示条占列宽内部空间，保证表头列对齐）
				ui.Row().Width(cw[0]).Gap(8).Items(ui.Center).Children(func() {
					barCol := gfx.Color{}
					if selected {
						barCol = m.pal.accentText
					}
					ui.Column().Width(2).Height(34).Background(barCol).Shrink(0)
					ui.Column().Grow(1).Gap(2).Children(func() {
						ui.Row().Gap(4).Items(ui.Center).FillWidth().Children(func() {
							ui.Text(v.Name).Bold().FontSize(13).Ellipsis()
							if v.NameLocked {
								ui.Icon(iconLock).Width(12).Height(12).Color(m.pal.muted).OverflowTooltip("名称已手动锁定").Shrink(0)
							}
						})
						ui.Text(v.RepoOwnerName).Muted().FontSize(12).Ellipsis().FillWidth()
					})
				})
				// ② 当前 → 最新
				ui.Text(v.VersionDisplay).Mono().FontSize(12).Width(cw[1]).Ellipsis()
				// ③ 状态
				ui.Column().Width(cw[2]).Gap(4).Children(func() {
					ui.Row().FillWidth().Children(func() { m.renderStatusBadge(v.StatusLabel, v.StatusTone) })
					if v.StatusKey == appsvc.VSRunning {
						m.renderProgressBar(v, cw[2]-4)
					}
				})
				// ④ 安装目录
				dirLabel := v.InstallDir
				tip := v.InstallDir
				if v.DirIsPlanned {
					dirLabel += "（计划）"
					tip = "计划安装路径（尚未安装）：" + v.InstallDir
				}
				ui.Text(dirLabel).Mono().FontSize(12).Color(m.pal.muted).Width(cw[3]).Ellipsis().OverflowTooltip(tip)
				// ⑤ 操作：常用 6 个图标平铺（悬浮显示说明）+ `…` 完整菜单
				ui.Row().Width(cw[4]).Gap(5).Items(ui.Center).Children(func() {
					m.renderListActionIcons(v)
				})
			})
			ui.ContextMenu(rowBox, func(menu *ui.MenuItems) {
				m.renderMenuItems(menu, appsvc.BuildAppMenuItems(v), v)
			})
		}).Grow(1).FillWidth()

		// 同步 ListState 选中项与 model.selectedID（必须在 ui.List 声明之后读写）
		if m.appList.Changed() {
			idx := m.appList.Selected()
			if idx >= 0 && idx < len(m.filtered) {
				m.selectedID = m.filtered[idx].ID
			}
		}
		if idx, ok := m.appList.Submitted(); ok && idx >= 0 && idx < len(m.filtered) {
			// Enter 打开/展开详情，绝不直接装软件
			m.selectedID = m.filtered[idx].ID
			m.detailExpanded = true
		}
		for i, v := range m.filtered {
			if v.ID == m.selectedID && m.appList.Selected() != i {
				m.appList.Select(i)
				break
			}
		}
	})
}

// actionIconSpec 描述一个操作图标的图形、可访问名称、悬浮说明、样式与可用性。
type actionIconSpec struct {
	icon     gfx.Icon
	label    string
	tip      string
	primary  bool
	danger  bool
	ghost    bool
	disabled bool
	onClick  func()
}

// renderIconButton 渲染正方形纯图标按钮（无障碍名称 = label，悬浮提示 = tip）。
// primary 为实心主色，danger 为实心危险红，ghost 为透明底常规色；禁用态统一回退中性灰，仍保留悬浮原因说明。
func renderIconButton(s actionIconSpec, size float32) bool {
	if s.tip == "" {
		s.tip = s.label
	}
	b := ui.Button(s.label).Icon(s.icon).IconOnly().Size(size, size)
	b = b.ButtonRecipe(func(t gfx.Theme, _ style.Variant, st gfx.State) style.ButtonLook {
		look := components.ButtonRecipe(t, style.VariantGhost, st)
		look.Radius = t.Metrics.RadiusControl
		look.Bordered = false
		if s.ghost {
			look.Filled = false
			look.Bordered = false
			if st.Hovered || st.Pressed {
				look.Background = t.Muted
			}
			look.Foreground = t.Foreground
		}
		if s.primary {
			look = components.ButtonRecipe(t, style.VariantPrimary, st)
		} else if s.danger && !s.ghost {
			look = components.ButtonRecipe(t, style.VariantPrimary, st)
			look.Background = gfx.RGB24(0xc42b1c)
			look.Foreground = gfx.RGB24(0xffffff)
			if st.Hovered || st.Pressed {
				look.Background = gfx.RGB24(0xa82418)
			}
		} else if s.danger {
			look.Foreground = t.Danger
		}
		if st.Disabled {
			look.Filled = false
			look.Bordered = false
			look.Background = gfx.Color{}
			look.Foreground = t.MutedForeground
		}
		return look
	}).Tooltip(s.tip)
	if s.disabled {
		b = b.Disabled(true)
	}
	return b.Clicked()
}

type quickAction struct {
	key      string
	icon     gfx.Icon
	label    string
	action   string
	enabled  bool
	disabled bool
	tip      string
	danger   bool
}

// appQuickActions 返回当前状态下按常用程度排列的操作项（含主操作、上下文特定动作及通用操作）。
// 这里只生成候选项，平铺挑选由 quickActionsFor 去重并固定为最多 6 项。
func appQuickActions(v appsvc.AppViewItem) []quickAction {
	launch := quickAction{
		key: "launch", icon: iconPlay, label: "启动", action: "launch",
		enabled: v.CanLaunch, disabled: !v.CanLaunch, tip: v.LaunchTip,
	}
	if launch.tip == "" {
		launch.tip = "启动软件"
	}
	folder := quickAction{
		key: "folder", icon: iconFolderOpen, label: "打开目录", action: "folder",
		enabled: v.CanOpenDir, disabled: !v.CanOpenDir, tip: "打开安装目录",
	}
	if !v.CanOpenDir {
		folder.tip = "尚未安装，无本地目录可打开"
	}
	recheck := quickAction{key: "recheck", icon: iconRefresh, label: "检查更新", action: "recheck", enabled: true, tip: "检查最新 Release（只检查不下载）"}
	edit := quickAction{key: "edit", icon: iconEdit, label: "编辑", action: "edit", enabled: true, tip: "编辑软件设置"}
	release := quickAction{key: "release", icon: iconDoc, label: "Release 说明", action: "release", enabled: true, tip: "查看 Release 更新说明"}
	github := quickAction{key: "github", icon: iconGlobe, label: "GitHub 仓库", action: "github", enabled: true, tip: "在浏览器打开 GitHub 仓库"}

	switch v.StatusKey {
	case appsvc.VSRunning, appsvc.VSQueued:
		cancelLabel := "取消任务"
		if v.StatusKey == appsvc.VSQueued {
			cancelLabel = "取消排队"
		}
		cancelTip := cancelLabel
		if v.PrimaryTip != "" {
			cancelTip = v.PrimaryTip
		}
		cancel := quickAction{key: "cancel", icon: iconCancel, label: cancelLabel, action: "cancel", enabled: v.PrimaryEnabled, disabled: !v.PrimaryEnabled, tip: cancelTip}
		edit.enabled, edit.disabled, edit.tip = false, true, "任务结束后再编辑软件设置"
		return []quickAction{
			cancel,
			{key: "tasks", icon: iconDoc, label: "任务日志", action: "tasks", enabled: true, tip: "查看任务日志"},
			github,
		}
	case appsvc.VSWaitingRoot:
		return []quickAction{
			{key: v.PrimaryAction, icon: iconCheck, label: v.PrimaryLabel, action: v.PrimaryAction, enabled: v.PrimaryEnabled, tip: primaryActionTip(v, "确认程序根目录并继续安装")},
			folder, github,
			{key: "cancel", icon: iconCancel, label: "取消任务", action: "cancel", enabled: true, tip: "取消当前安装任务", danger: true},
		}
	case appsvc.VSWaitingProcess:
		return []quickAction{
			{key: v.PrimaryAction, icon: iconAlert, label: v.PrimaryLabel, action: v.PrimaryAction, enabled: v.PrimaryEnabled, tip: primaryActionTip(v, v.StatusLabel)},
			github,
			{key: "cancel", icon: iconCancel, label: "取消任务", action: "cancel", enabled: true, tip: "取消当前任务"},
		}
	case appsvc.VSNotInstalled:
		return []quickAction{
			{key: "install", icon: iconDownload, label: "安装", action: "install", enabled: v.PrimaryEnabled, tip: primaryActionTip(v, "下载并安装最新版本")},
			recheck, edit, github, folder,
		}
	case appsvc.VSUpdate:
		return []quickAction{
			{key: "update", icon: iconDownload, label: "更新", action: "install", enabled: v.PrimaryEnabled, tip: primaryActionTip(v, "下载并更新到最新版本")},
			launch, folder, recheck, edit, release, github,
		}
	case appsvc.VSUpToDate:
		return []quickAction{
			launch, folder, recheck, edit, release, github,
		}
	case appsvc.VSNeedRule:
		out := []quickAction{}
		switch v.PrimaryAction {
		case "test_match":
			out = append(out, quickAction{key: "test_match", icon: iconSearch, label: "测试匹配", action: "test_match", enabled: true, tip: "打开高级设置并测试资源匹配"})
		default:
			out = append(out, quickAction{key: "edit_adv", icon: iconSliders, label: "去设置", action: "edit_adv", enabled: true, tip: primaryActionTip(v, "设置资源匹配规则")})
		}
		return append(out, recheck, edit, release, github, folder)
	default: // VSCheckFailed 等
		out := []quickAction{}
		if v.PrimaryAction == "view_detail" {
			out = append(out,
				quickAction{key: "view_detail", icon: iconAlert, label: "查看原因", action: "view_detail", enabled: true, tip: primaryActionTip(v, "在下方详情区查看失败原因与处理建议")},
				recheck,
			)
		} else {
			retryTip := v.PrimaryTip
			if retryTip == "" {
				retryTip = "重新检查最新 Release"
			}
			retryLabel := v.PrimaryLabel
			if retryLabel == "" {
				retryLabel = "重试检查"
			}
			out = append(out, quickAction{key: "recheck", icon: iconRefresh, label: retryLabel, action: "recheck", enabled: true, tip: retryTip})
		}
		return append(out,
			edit, release, github,
			quickAction{key: "open_network", icon: iconSliders, label: "网络设置", action: "open_network", enabled: true, tip: "前往网络设置检查代理配置"},
		)
	}
}

func primaryActionTip(v appsvc.AppViewItem, fallback string) string {
	if v.PrimaryTip != "" {
		return v.PrimaryTip
	}
	return fallback
}

// quickActionsFor 从候选操作里按顺序挑出最多 6 个常用操作平铺，按 action 去重（appQuickActions 已将主操作排在首位）。
func quickActionsFor(v appsvc.AppViewItem) []quickAction {
	cands := appQuickActions(v)
	picked := make([]quickAction, 0, 6)
	seen := map[string]bool{}
	for _, q := range cands {
		if len(picked) >= 6 {
			break
		}
		if seen[q.action] {
			continue
		}
		seen[q.action] = true
		picked = append(picked, q)
	}
	return picked
}

// renderListActionIcons 列表行操作区：平铺最多 6 个常用操作图标，末尾跟 `…` 完整菜单。
// 主操作图标可访问名称保持原名（如「更新」「启动」「去确认」），次要图标加软件名后缀避免与菜单项同名。
func (m *Model) renderListActionIcons(v appsvc.AppViewItem) {
	const sz = listActionButtonSize
	for _, q := range quickActionsFor(v) {
		primary := isListPrimaryIcon(q, v)
		spec := actionIconSpec{
			icon: q.icon, tip: q.tip, danger: q.danger, disabled: q.disabled,
			primary: primary && !q.danger,
			ghost:   !primary || q.danger,
		}
		if primary {
			spec.label = q.label
		} else {
			spec.label = q.label + " " + v.Name
		}
		action := q.action
		if renderIconButton(spec, sz) && !q.disabled {
			m.dispatchAppAction(action, v)
		}
	}
	moreLabel := "更多操作 " + v.Name
	moreTip := "更多操作（重装、回滚、卸载等，也可右键行空白处）"
	b := ui.Button(moreLabel).Icon(iconMore).IconOnly().Size(sz, sz).Tooltip(moreTip).
		ButtonRecipe(func(t gfx.Theme, _ style.Variant, st gfx.State) style.ButtonLook {
			look := components.ButtonRecipe(t, style.VariantGhost, st)
			look.Radius = t.Metrics.RadiusControl
			look.Bordered = false
			look.Foreground = t.MutedForeground
			if st.Hovered || st.Pressed {
				look.Filled = true
				look.Background = t.Muted
				look.Foreground = t.Foreground
			}
			return look
		})
	p := m.menuPtrForApp(v.ID)
	if b.Clicked() {
		m.closeOtherMenusExcept(p)
		*p = !*p
	}
	ui.Menu(b, p, func(menu *ui.MenuItems) {
		m.renderMenuItems(menu, appsvc.BuildAppMenuItems(v), v)
	})
}

func isListPrimaryIcon(q quickAction, v appsvc.AppViewItem) bool {
	if q.danger {
		return false
	}
	if q.action == v.PrimaryAction {
		return true
	}
	switch q.key {
	case "install":
		return v.StatusKey == appsvc.VSNotInstalled
	case "update":
		return v.StatusKey == appsvc.VSUpdate
	}
	return false
}

// renderCompactActionIcons 紧凑网格卡片底部操作行：
// 左侧为主操作 + 去重后的启动/目录快捷图标（最多 3 个），右侧为 `…` 完整菜单按钮。
func (m *Model) renderCompactActionIcons(v appsvc.AppViewItem) {
	qs := quickActionsFor(v)
	var icons [3]quickAction
	n := 0
	hasAction := func(action string) bool {
		for i := 0; i < n; i++ {
			if icons[i].action == action {
				return true
			}
		}
		return false
	}
	addQ := func(q quickAction) {
		if n < len(icons) && !hasAction(q.action) {
			icons[n] = q
			n++
		}
	}
	if len(qs) > 0 {
		addQ(qs[0])
	}
	for _, q := range qs {
		if q.key == "launch" && q.enabled {
			addQ(q)
		}
	}
	for _, q := range qs {
		if q.key == "folder" && q.enabled {
			addQ(q)
		}
	}
	for i := 0; i < n; i++ {
		q := icons[i]
		isLead := i == 0
		spec := actionIconSpec{
			icon: q.icon, label: q.label + " " + v.Name, tip: q.tip, disabled: q.disabled,
			primary: isLead && q.enabled && q.action != "launch",
			ghost:   !(isLead && q.enabled && q.action != "launch"),
			danger:  q.danger,
		}
		action := q.action
		if renderIconButton(spec, 22) && !q.disabled {
			m.dispatchAppAction(action, v)
		}
	}
	m.renderGridMoreMenu(v)
}

func (m *Model) closeOtherMenusExcept(keep *bool) {
	for _, p := range m.menuPtrs {
		if p != nil && p != keep {
			*p = false
		}
	}
	m.detailMenuOpen = false
}

func (m *Model) renderMenuItems(menu *ui.MenuItems, entries []appsvc.MenuEntry, v appsvc.AppViewItem) {
	menu.WidthRange(196, 340)
	for _, e := range entries {
		if e.Sep {
			menu.Separator()
			continue
		}
		it := menu.Item(e.Label).Disabled(e.Disabled)
		if e.Danger {
			it = it.Destructive()
		}
		if it.Clicked() && !e.Disabled {
			m.dispatchAppAction(e.Action, v)
		}
	}
}

// 紧凑网格卡片尺寸：卡片面积约 1.25 万 px²（约 122×102），约为原卡片（260×206≈5.36 万 px²）的 1/4。
const (
	compactCardTargetW = 122.0
	compactCardGap     = 8.0
	compactCardHeight  = 102.0
	compactCardRowH    = 110.0
)

func computeCompactGridCols(availW float32) (cols int, cardW float32) {
	cols = int((availW + compactCardGap) / (compactCardTargetW + compactCardGap))
	if cols < 1 {
		cols = 1
	}
	cardW = (availW - float32(cols-1)*compactCardGap) / float32(cols)
	if cardW > 140 {
		cols++
		cardW = (availW - float32(cols-1)*compactCardGap) / float32(cols)
	}
	if cardW < 1 {
		cardW = 1
	}
	return cols, cardW
}

func compactStatusLabel(v appsvc.AppViewItem) string {
	if v.StatusKey == appsvc.VSRunning || v.StatusKey == appsvc.VSQueued {
		return v.StatusLabel
	}
	switch v.StatusKey {
	case appsvc.VSUpdate:
		return "有更新"
	case appsvc.VSNotInstalled:
		return "未安装"
	case appsvc.VSUpToDate:
		return "已是最新"
	case appsvc.VSWaitingRoot:
		return "待确认目录"
	case appsvc.VSWaitingProcess:
		return "待处理占用"
	case appsvc.VSNeedRule:
		return "需设规则"
	case appsvc.VSCheckFailed:
		return "检查失败"
	default:
		return v.StatusLabel
	}
}

func compactVersionLabel(v appsvc.AppViewItem) string {
	s := strings.ReplaceAll(v.VersionDisplay, " ", "")
	s = strings.ReplaceAll(s, "→", "→")
	return s
}

func compactCardTooltip(v appsvc.AppViewItem) string {
	dir := v.InstallDir
	if v.DirIsPlanned {
		dir += "（计划，尚未安装）"
	}
	tip := v.Name + " · " + v.RepoOwnerName + "\n版本：" + v.VersionDisplay + "\n状态：" + v.StatusLabel
	if v.Note != "" {
		tip += "（" + v.Note + "）"
	}
	tip += "\n目录：" + dir + "\n（右键查看更多操作，点卡片上半部选中）"
	return tip
}

func (m *Model) renderAppsGrid() {
	availW := ui.PageBounds().Width - 28 - 16 // 预留垂直滚动条宽度
	cols, cardW := computeCompactGridCols(availW)
	rows := (len(m.filtered) + cols - 1) / cols
	var clickedID string

	ui.Column().Grow(1).FillWidth().Background(m.pal.windowBg).Children(func() {
		ui.List(&m.gridList, rows, func(row ui.ListRow) {
			row.Element.Height(compactCardRowH).Gap(compactCardGap).FillWidth().Children(func() {
				for j := 0; j < cols; j++ {
					idx := row.Index*cols + j
					if idx >= len(m.filtered) {
						ui.Column().Width(cardW).Shrink(0)
						continue
					}
					v := m.filtered[idx]
					ui.Key(v.ID)
					selected := v.ID == m.selectedID
					bd := m.pal.border
					bg := m.pal.surface
					if selected {
						bd = m.pal.accentText // 选中只改边框颜色与底色，不改宽度，零位移
						bg = m.pal.selectedBg
					}
					card := ui.Column().Width(cardW).Shrink(0).Height(compactCardHeight).Pad(7).Gap(3).Background(bg).Border(1, bd).Radius(4)
					card.Children(func() {
						// 上半部信息区：整体点击选中、右键弹出完整菜单、悬浮显示完整仓库/版本/路径
						infoBox := ui.Column().Gap(3).FillWidth().Height(55)
						infoBox.Hit(gfx.Item(30000+m.cardHitKey(v.ID)), "选择软件 "+v.Name).
							Tooltip(compactCardTooltip(v))
						ui.ContextMenu(infoBox, func(menu *ui.MenuItems) {
							m.renderMenuItems(menu, appsvc.BuildAppMenuItems(v), v)
						})
						infoBox.Children(func() {
							ui.Row().Height(17).Gap(5).Items(ui.Center).FillWidth().Children(func() {
								ui.Column().Width(6).Height(6).Radius(3).Background(m.pal.toneColor(v.StatusTone)).Shrink(0)
								ui.Text(v.Name).Bold().FontSize(12).LineHeight(16).Ellipsis().Grow(1)
								if v.NameLocked {
									ui.Icon(iconLock).Width(11).Height(11).Color(m.pal.muted).Shrink(0)
								}
							})
							ui.Text(compactVersionLabel(v)).Mono().FontSize(11).LineHeight(15).Color(m.pal.muted).Ellipsis().FillWidth().Height(15)
							ui.Row().Height(15).Items(ui.Center).FillWidth().Children(func() {
								ui.Text(compactStatusLabel(v)).FontSize(11).LineHeight(14).Color(m.pal.toneColor(v.StatusTone)).Ellipsis().FillWidth()
							}).Height(15)
						})

						// 底部操作行：左侧主操作 + 快捷启动/目录图标（自动去重），右侧 `…` 完整菜单
						ui.Row().Height(22).Gap(3).Items(ui.Center).FillWidth().Children(func() {
							m.renderCompactActionIcons(v)
						})
					})
					// infoBox 覆盖卡片上半部整块区域，支持点击选中、右键菜单与完整信息悬浮提示
				}
			})
		}).Grow(1).FillWidth()

		// 同步网格行选中与 model.selectedID，支持键盘上下移动跨行选择
		if m.gridList.Changed() {
			r := m.gridList.Selected()
			if r >= 0 {
				start := r * cols
				if start >= 0 && start < len(m.filtered) {
					// 当前选中项若已在这一行内则保持，否则选该行第一个条目
					inRow := false
					for j := 0; j < cols && start+j < len(m.filtered); j++ {
						if m.filtered[start+j].ID == m.selectedID {
							inRow = true
							break
						}
					}
					if !inRow {
						m.selectedID = m.filtered[start].ID
					}
				}
			}
		}
		if m.selectedID != "" {
			for i, v := range m.filtered {
				if v.ID == m.selectedID {
					wantRow := i / cols
					if m.gridList.Selected() != wantRow {
						m.gridList.Select(wantRow)
					}
					break
				}
			}
		}
	})
	if clickedID != "" {
		m.selectedID = clickedID
	}
}

func (m *Model) renderGridMoreMenu(v appsvc.AppViewItem) {
	b := ui.Button("更多操作 " + v.Name).Icon(iconMore).IconOnly().Size(22, 22).
		Tooltip("更多操作（编辑、检查更新、GitHub、卸载等）").
		ButtonRecipe(func(t gfx.Theme, _ style.Variant, st gfx.State) style.ButtonLook {
			look := components.ButtonRecipe(t, style.VariantGhost, st)
			look.Radius = t.Metrics.RadiusControl
			look.Bordered = false
			look.Foreground = t.MutedForeground
			if st.Hovered || st.Pressed {
				look.Filled = true
				look.Background = t.Muted
				look.Foreground = t.Foreground
			}
			return look
		})
	p := m.menuPtrForApp(v.ID)
	if b.Clicked() {
		m.closeOtherMenusExcept(p)
		*p = !*p
	}
	ui.Menu(b, p, func(menu *ui.MenuItems) {
		m.renderMenuItems(menu, appsvc.BuildAppMenuItems(v), v)
	})
}

func (m *Model) cardHitKey(appID string) int {
	if k, ok := m.cardHitKeys[appID]; ok {
		return k
	}
	m.nextKey++
	m.cardHitKeys[appID] = m.nextKey
	return m.nextKey
}

func (m *Model) renderDetailStrip() {
	v, ok := m.selectedAppView()
	if !ok {
		return
	}
	ui.Column().FillWidth().Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Pad(10).Gap(6).Shrink(0).Children(func() {
		if !m.detailExpanded {
			// 网格默认收起为一行紧凑摘要
			ui.Row().Height(28).Gap(10).Items(ui.Center).FillWidth().Children(func() {
				ui.Text(v.Name).Bold().FontSize(13).Ellipsis()
				m.renderStatusBadge(v.StatusLabel, v.StatusTone)
				ui.Text("最后检查：" + v.CheckedAtText).Muted().FontSize(12).Shrink(0)
				brief := "匹配资源：" + v.SelectedAssetInfo
				if v.ErrorDetail != "" {
					brief = v.CheckErrorCode + "：" + v.ErrorDetail
				}
				ui.Text(brief).Muted().FontSize(12).Grow(1).Ellipsis()
				if ui.Button("展开完整详情").Small().Shrink(0).Clicked() {
					m.detailExpanded = true
				}
			})
			return
		}

		ui.Row().Height(24).Gap(10).Items(ui.Center).FillWidth().Children(func() {
			ui.Text(v.Name).Bold().FontSize(13).Shrink(0)
			if strings.TrimSpace(v.OverrideNote) != "" && strings.Contains(v.OverrideNote, "覆盖") {
				ui.Text("上级目录单独指定").FontSize(12).Color(m.pal.muted).Shrink(0)
			}
			if v.NameLocked {
				ui.Text("名称已手动锁定").FontSize(12).Color(m.pal.muted).Shrink(0)
			}
			ui.Text("最后检查：" + v.CheckedAtText).Muted().FontSize(12).Shrink(0)
			ui.Spacer()
			lbl := "收起"
			if m.viewMode == "grid" {
				lbl = "收起详情"
			}
			if ui.Button(lbl).Small().Ghost().Shrink(0).Clicked() {
				m.detailExpanded = false
			}
		})

		// 信息 KV 区（两行紧凑排布，长路径省略 + tooltip）
		ui.Row().Gap(20).FillWidth().Height(22).Items(ui.Center).Children(func() {
			ui.Row().Gap(6).Items(ui.Center).Grow(1).Children(func() {
				ui.Text("安装目录").FontSize(12).Color(m.pal.muted).Shrink(0)
				t := v.InstallDir
				if v.DirIsPlanned {
					t += "（计划）"
				}
				ui.Text(t).Mono().FontSize(12).Ellipsis().Grow(1).OverflowTooltip(v.InstallDir)
			})
			ui.Row().Gap(6).Items(ui.Center).Grow(1).Children(func() {
				ui.Text("校验方式").FontSize(12).Color(m.pal.muted).Shrink(0)
				ui.Text(v.VerifyLabel).FontSize(12).Ellipsis().Grow(1)
			})
			ui.Row().Gap(6).Items(ui.Center).Width(230).Children(func() {
				ui.Text("主程序").FontSize(12).Color(m.pal.muted).Shrink(0)
				me := v.MainExe
				if me == "" {
					me = "未确定"
				}
				ui.Text(me).Mono().FontSize(12).Ellipsis().Grow(1).OverflowTooltip(me)
			})
		})
		ui.Row().Gap(20).FillWidth().Height(22).Items(ui.Center).Children(func() {
			ui.Row().Gap(6).Items(ui.Center).Grow(2).Children(func() {
				ui.Text("匹配资源").FontSize(12).Color(m.pal.muted).Shrink(0)
				ui.Text(v.SelectedAssetInfo).FontSize(12).Ellipsis().Grow(1).OverflowTooltip(v.CandidateInfo)
			})
			ui.Row().Gap(6).Items(ui.Center).Grow(2).Children(func() {
				ui.Text("上级位置").FontSize(12).Color(m.pal.muted).Shrink(0)
				ui.Text(v.OverrideNote).FontSize(12).Ellipsis().Grow(1).OverflowTooltip(v.OverrideNote)
			})
			ui.Row().Gap(6).Items(ui.Center).Grow(1).Children(func() {
				ui.Text("上次带回").FontSize(12).Color(m.pal.muted).Shrink(0)
				ui.Text(v.LastCarriedSummary).FontSize(12).Ellipsis().Grow(1).OverflowTooltip(v.LastCarriedSummary)
			})
		})
		if v.DirMismatchNote != "" {
			ui.Text(v.DirMismatchNote).FontSize(12).Color(m.pal.muted).Ellipsis()
		}
		if v.Note != "" {
			ui.Text(v.Note).FontSize(12).Color(m.pal.text2).Ellipsis()
		}
		if v.ErrorDetail != "" || v.CheckErrorCode != "" {
			msg := v.ErrorDetail
			if msg == "" {
				msg = v.ErrorCode
			}
			ui.Row().Gap(8).FillWidth().Background(m.pal.surf2).Radius(3).PadY(5).PadX(8).Items(ui.Start).Children(func() {
				ui.Column().Width(3).Height(44).Background(m.pal.dangerSolid).Shrink(0)
				ui.Column().Grow(1).Gap(2).Children(func() {
					ui.Text(v.CheckErrorCode + " · " + msg).FontSize(12).Bold().Color(m.pal.dangerText).Ellipsis().FillWidth()
					ui.Text("建议：" + appsvc.AdviceForCode(v.CheckErrorCode)).FontSize(12).Color(m.pal.text2).Ellipsis().FillWidth()
				})
			})
		}

		// 操作分层：只平铺启动 / 打开目录 + 更多操作 ▾
		ui.Row().Height(28).Gap(8).Items(ui.Center).FillWidth().Children(func() {
			lb := ui.Button("启动").Small().Disabled(!v.CanLaunch)
			if v.LaunchTip != "" {
				lb = lb.Tooltip(v.LaunchTip)
			}
			if lb.Clicked() {
				m.doLaunch(v.ID)
			}
			ob := ui.Button("打开目录").Small().Disabled(!v.CanOpenDir)
			if !v.CanOpenDir {
				ob = ob.Tooltip("尚未安装，目录尚未创建")
			}
			if ob.Clicked() {
				m.doOpenDir(v.ID)
			}
			more := ui.Button("更多操作 ▾").Small()
			if more.Clicked() {
				m.detailMenuOpen = !m.detailMenuOpen
			}
			ui.Menu(more, &m.detailMenuOpen, func(menu *ui.MenuItems) {
				m.renderMenuItems(menu, appsvc.DetailMenuItems(v), v)
			})
		})
	})
}
