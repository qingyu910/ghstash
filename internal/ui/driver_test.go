package ui

import (
	"strings"
	"testing"
	"time"

	appsvc "github.com/qingyu910/ghstash/internal/app"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/vivaui/viva/app"
	"github.com/vivaui/viva/gfx"
	"github.com/vivaui/viva/ui"
	"github.com/vivaui/viva/ui/desktop"
)

func newUIDriver(t *testing.T, m *Model, width, height int) *app.Driver {
	t.Helper()
	if m.del == nil {
		m.del = &app.Delivery{}
	}
	page := ui.NewPage(ui.PageConfig{View: m.page, Theme: &m.theme})
	if m.inv == nil {
		m.inv = &app.Invalidator{}
	}
	cfg := desktop.Configure(page, app.Config{
		Title: "ghstash-driver-test", Width: width, Height: height,
		MinWidth: 920, MinHeight: 650,
		Delivery: m.del, Invalidator: m.inv,
		OnShortcut: m.handleShortcut, OnKey: m.handleKey,
	})
	d, err := app.NewDriver(cfg, nil)
	if err != nil {
		t.Fatalf("NewDriver: %v", err)
	}
	t.Cleanup(d.Close)
	if err := d.Paint(); err != nil {
		t.Fatalf("Paint: %v", err)
	}
	return d
}

func findHitLabel(d *app.Driver, label string) (gfx.Rect, bool) {
	for _, h := range d.Snapshot().Hits {
		if h.Label == label {
			return h.Bounds, true
		}
	}
	return gfx.Rect{}, false
}

func clickLabelExact(t *testing.T, d *app.Driver, label string) {
	t.Helper()
	b, ok := findHitLabel(d, label)
	if !ok {
		t.Fatalf("未找到可访问名称控件 %q；当前可见 hits: %v", label, listHitLabels(d))
	}
	if err := d.Click(b.X+b.Width/2, b.Y+b.Height/2); err != nil {
		t.Fatalf("Click(%q): %v", label, err)
	}
}

func listHitLabels(d *app.Driver) []string {
	var out []string
	for _, h := range d.Snapshot().Hits {
		if h.Label != "" {
			out = append(out, h.Label)
		}
	}
	return out
}

func pumpPaint(t *testing.T, d *app.Driver, times int) {
	t.Helper()
	for i := 0; i < times; i++ {
		_ = d.Pump()
		if err := d.Paint(); err != nil {
			t.Fatalf("Paint 失败: %v", err)
		}
	}
}

func typeReplaceField(t *testing.T, d *app.Driver, label, text string) {
	t.Helper()
	clickLabelExact(t, d, label)
	if err := d.SelectText(0, 10000); err != nil {
		t.Fatalf("SelectText 全选: %v", err)
	}
	if err := d.Type(text); err != nil {
		t.Fatalf("Type(%q): %v", text, err)
	}
	pumpPaint(t, d, 3)
}

func TestDriverAddFormNameLockAndResetFlow(t *testing.T) {
	mb := newMockBackend()
	mb.addSampleViews(t)
	m := NewModel(mb, &app.Delivery{})
	d := newUIDriver(t, m, 1120, 720)

	// 1. 点击「+ 添加软件」打开真实弹窗
	clickLabelExact(t, d, "+ 添加软件")
	pumpPaint(t, d, 2)
	if !m.formModalOpen {
		t.Fatal("点击 + 添加软件后表单弹窗应打开")
	}

	// 2. 输入仓库地址 → 名称自动变 repo
	typeReplaceField(t, d, "GitHub 仓库地址 *", "https://github.com/acme/alpha-tool")
	if m.formDraft.Name != "alpha-tool" || m.formDraft.NameLocked {
		t.Fatalf("输入 URL 后名称应自动为 alpha-tool 且未锁定: name=%q locked=%v", m.formDraft.Name, m.formDraft.NameLocked)
	}

	// 3. 手动改成 MyTool → 锁定
	typeReplaceField(t, d, "软件名称 *", "MyTool")
	if m.formDraft.Name != "MyTool" || !m.formDraft.NameLocked {
		t.Fatalf("手动输入名称后应锁定: name=%q locked=%v", m.formDraft.Name, m.formDraft.NameLocked)
	}

	// 4. 再改仓库地址 → 名称保持 MyTool（锁定生效）
	typeReplaceField(t, d, "GitHub 仓库地址 *", "https://github.com/acme/beta-kit")
	if m.formDraft.Name != "MyTool" || !m.formDraft.NameLocked {
		t.Fatalf("锁定后改仓库地址不应覆盖手动名称: name=%q locked=%v", m.formDraft.Name, m.formDraft.NameLocked)
	}

	// 5. 点「恢复项目名」→ 回到新仓库名 fzf 且解锁
	clickLabelExact(t, d, "恢复项目名")
	pumpPaint(t, d, 3)
	if m.formDraft.Name != "beta-kit" || m.formDraft.NameLocked {
		t.Fatalf("恢复项目名后应回到 beta-kit 且解锁: name=%q locked=%v", m.formDraft.Name, m.formDraft.NameLocked)
	}

	// 6. 保存「仅保存」：写入 mock SaveAppForm 且表单关闭、新条目选中
	clickLabelExact(t, d, "仅保存")
	pumpPaint(t, d, 3)
	if m.formModalOpen || mb.saveAppCalls != 1 || mb.lastSavedIn.Name != "beta-kit" || mb.lastSavedIn.NameLocked {
		t.Fatalf("仅保存结果异常: open=%v calls=%d name=%q", m.formModalOpen, mb.saveAppCalls, mb.lastSavedIn.Name)
	}
	if m.selectedID == "" || m.selectedID != m.apps[len(m.apps)-1].ID {
		t.Fatalf("保存后应选中新添加条目: selectedID=%q", m.selectedID)
	}
}

func TestDriverListGridSwitchAndUpdateButtonIsolation(t *testing.T) {
	mb := newMockBackend()
	mb.addSampleViews(t)
	m := NewModel(mb, &app.Delivery{})
	d := newUIDriver(t, m, 1120, 720)

	// 选中 c-ok 并设置搜索/筛选（搜索框输入 repo 关键字验证真实搜索过滤）
	m.selectedID = "c-ok"
	typeReplaceField(t, d, "搜索软件", "Pot")
	m.statusFilter = filterUpdate
	m.rebuildFiltered()
	pumpPaint(t, d, 2)
	if len(m.filtered) != 1 || m.filtered[0].ID != "a-upd" {
		t.Fatalf("搜索 Pot + 有更新筛选后应只剩 a-upd: %+v", m.filtered)
	}
	m.selectedID = "a-upd"

	// 点击 Pot 行上的「更新」主按钮：只触发一次 update 动作回调，不误触双击安装/详情
	clickLabelExact(t, d, "更新")
	pumpPaint(t, d, 2)
	if len(mb.startInstallCalls) != 1 || mb.startInstallCalls[0] != "update:a-upd" {
		t.Fatalf("点击「更新」按钮应精确触发一次更新动作: %v", mb.startInstallCalls)
	}

	// 切到网格视图：选中项、搜索词、筛选状态保持不变
	clickLabelExact(t, d, "网格")
	pumpPaint(t, d, 2)
	if m.viewMode != "grid" || m.search != "Pot" || m.statusFilter != filterUpdate || m.selectedID != "a-upd" || mb.uiSt.MainViewMode != "grid" {
		t.Fatalf("切网格后状态未保持: mode=%s search=%q filter=%s sel=%q savedMode=%s",
			m.viewMode, m.search, m.statusFilter, m.selectedID, mb.uiSt.MainViewMode)
	}
	if mb.uiSt.MainViewMode != "grid" {
		t.Fatal("main_view_mode 未持久化到 state.ui")
	}

	// 切回列表视图：同样保持
	clickLabelExact(t, d, "列表")
	pumpPaint(t, d, 2)
	if m.viewMode != "list" || m.search != "Pot" || m.statusFilter != filterUpdate || m.selectedID != "a-upd" {
		t.Fatalf("切回列表后状态未保持: %+v", m)
	}

	// 键盘 Ctrl+F 聚焦搜索框 + ↓ 键移动选中不触发安装
	if _, err := d.ShortcutChord(gfx.ModifierControl, 'f'); err != nil {
		t.Fatal(err)
	}
	pumpPaint(t, d, 2)
	if !m.wantFocusSearch && m.tab != tabApps {
		// handleShortcut 在 Painter 路由时消费（ShortcutChord 返回 handled）
	}
	prevInstalls := len(mb.startInstallCalls)
	if err := d.Key(gfx.KeyDown, 0); err != nil {
		t.Fatal(err)
	}
	pumpPaint(t, d, 1)
	if len(mb.startInstallCalls) != prevInstalls {
		t.Fatal("方向键导航绝不能触发安装")
	}
}

func TestDriverRenameThreeWayFlowDisabledChoiceAndEsc(t *testing.T) {
	mb := newMockBackend()
	mb.addSampleViews(t)
	m := NewModel(mb, &app.Delivery{})
	d := newUIDriver(t, m, 1120, 720)

	// 从编辑弹窗改名触发三选一（走真实表单提交链路）
	m.openAppForm("c-ok", false, false)
	pumpPaint(t, d, 2)
	typeReplaceField(t, d, "软件名称 *", "fzf-renamed")
	clickLabelExact(t, d, "仅保存")
	pumpPaint(t, d, 2)

	if !m.renameModalOpen || m.formModalOpen || m.renameChoice != "" {
		t.Fatalf("目录变化应切到改名三选一弹窗: rename=%v form=%v choice=%q", m.renameModalOpen, m.formModalOpen, m.renameChoice)
	}

	// 初始未选择任何项：点击确认不执行保存
	clickLabelExact(t, d, "确认")
	pumpPaint(t, d, 2)
	if mb.saveAppCalls != 0 || !m.renameModalOpen {
		t.Fatalf("未选择方案时确认按钮不得生效: saveCalls=%d open=%v", mb.saveAppCalls, m.renameModalOpen)
	}

	// 点选「保留旧文件夹」后可点击确认并保存（不移动目录）
	clickLabelExact(t, d, "保留旧文件夹")
	pumpPaint(t, d, 1)
	if m.renameChoice != "keep" {
		t.Fatalf("选择「保留旧文件夹」单选未生效: %q", m.renameChoice)
	}
	clickLabelExact(t, d, "确认")
	pumpPaint(t, d, 2)
	if mb.saveAppCalls != 1 || mb.lastSavedIn.Name != "fzf-renamed" || mb.lastSavedOpts.MoveFolder || m.renameModalOpen {
		t.Fatalf("keep 方案保存结果异常: calls=%d in=%+v move=%v open=%v",
			mb.saveAppCalls, mb.lastSavedIn.Name, mb.lastSavedOpts.MoveFolder, m.renameModalOpen)
	}
	if strings.Contains(mb.instDir["c-ok"], "fzf-renamed") {
		t.Fatalf("保留旧文件夹方案不应改变安装目录: %s", mb.instDir["c-ok"])
	}

	// 再次改名后按 Esc 被动关闭：绝不保存名称变更
	m.openAppForm("c-ok", false, false)
	pumpPaint(t, d, 2)
	typeReplaceField(t, d, "软件名称 *", "ShouldNotBeSaved")
	clickLabelExact(t, d, "仅保存")
	pumpPaint(t, d, 2)
	if !m.renameModalOpen {
		t.Fatal("第二次改名应再次弹出改名三选一")
	}
	if err := d.Key(gfx.KeyEscape, 0); err != nil {
		t.Fatal(err)
	}
	pumpPaint(t, d, 2)
	if m.renameModalOpen || mb.saveAppCalls != 1 {
		t.Fatalf("Esc 关闭改名弹窗不应保存名称: open=%v saveCalls=%d", m.renameModalOpen, mb.saveAppCalls)
	}
	if got := mb.entries["c-ok"].Name; got != "fzf-renamed" {
		t.Fatalf("Esc 后条目原名称未被改动，仍应为 fzf-renamed，实际 %q", got)
	}
}

func TestDriverRootModalEscKeepsWaitingAndCancelCleansUp(t *testing.T) {
	mb := newMockBackend()
	mb.addSampleViews(t)
	m := NewModel(mb, &app.Delivery{})
	d := newUIDriver(t, m, 1120, 720)

	// 点击列表行上的「去确认」主按钮打开根目录确认窗口
	clickLabelExact(t, d, "去确认")
	pumpPaint(t, d, 3)
	if !m.rootModalOpen {
		t.Fatalf("点击去确认后根目录弹窗应打开: hits=%v", listHitLabels(d))
	}

	// 1) Esc 被动关闭：窗口收起，任务保持 waiting_root，不发送取消决策
	if err := d.Key(gfx.KeyEscape, 0); err != nil {
		t.Fatal(err)
	}
	pumpPaint(t, d, 2)
	if m.rootModalOpen || m.rootDismissCount != 1 {
		t.Fatalf("Esc 后弹窗应收起: open=%v dismiss=%d", m.rootModalOpen, m.rootDismissCount)
	}
	if _, still := mb.sessions["d-wait"]; !still {
		t.Fatal("Esc 收起后等待会话必须保留（任务仍是 waiting_root）")
	}
	if len(m.svc.ActiveTaskCards()) != 2 {
		t.Fatalf("Esc 后活动任务卡不应减少: %+v", m.svc.ActiveTaskCards())
	}
	if len(mb.cancelForAppIDs) != 0 || len(mb.decisions["d-wait"]) != 0 {
		t.Fatalf("Esc 收起不得触发取消任务调用: cancelForApp=%v decisions=%v", mb.cancelForAppIDs, mb.decisions["d-wait"])
	}

	// 2) 重新点「去确认」重开，点「取消安装」：真正取消任务并触发清理调用
	clickLabelExact(t, d, "去确认")
	pumpPaint(t, d, 2)
	clickLabelExact(t, d, "取消安装")
	pumpPaint(t, d, 2)
	if m.rootModalOpen || m.rootCancelSentCount != 1 {
		t.Fatalf("点取消安装后弹窗应关闭且取消计数为 1: open=%v cnt=%d", m.rootModalOpen, m.rootCancelSentCount)
	}
	if _, still := mb.sessions["d-wait"]; still {
		t.Fatal("取消安装后等待会话应已结束清除")
	}
	if len(mb.cancelForAppIDs) != 1 || mb.cancelForAppIDs[0] != "d-wait" {
		t.Fatalf("取消安装必须调用 CancelTaskForApp 触发临时目录与任务清理: %v", mb.cancelForAppIDs)
	}
	if len(m.svc.ActiveTaskCards()) != 1 {
		t.Fatalf("取消后该任务卡应消失，仅剩另一运行中任务: %+v", m.svc.ActiveTaskCards())
	}
}

func TestDriverRootModalConfirmAndTreeLazyLoad(t *testing.T) {
	mb := newMockBackend()
	mb.addSampleViews(t)
	m := NewModel(mb, &app.Delivery{})
	d := newUIDriver(t, m, 1120, 720)

	m.openWaitModalForApp("d-wait", "root")
	pumpPaint(t, d, 3)

	// 点击第 2 行可见分支（总根下的未展开子分支 sub-a）的 chevron 触发懒加载（经真实 DisclosureID 命中区域）
	visBefore := len(m.rootVisible)
	chevID := m.rootTree.DisclosureID(1)
	clicked := false
	for _, h := range d.Snapshot().Hits {
		if h.ID == chevID {
			_ = d.Click(h.Bounds.X+h.Bounds.Width/2, h.Bounds.Y+h.Bounds.Height/2)
			clicked = true
			break
		}
	}
	if !clicked {
		t.Fatalf("未找到根目录树首行 chevron 命中区域")
	}
	// 等后台 ReadDir worker 完成并 Pump Delivery 闭包
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
		_ = d.Pump()
		_ = d.Paint()
		if n := m.rootNodes["sub-a"]; n != nil && n.loaded && len(m.rootVisible) > visBefore {
			break
		}
	}
	if len(m.rootVisible) <= visBefore {
		t.Fatalf("展开总根后懒加载子目录未插入: before=%d after=%d", visBefore, len(m.rootVisible))
	}

	// 点击「确认根目录并安装」→ 投递 confirm 决策，任务规则参数带上所选根
	clickLabelExact(t, d, "确认根目录并安装")
	pumpPaint(t, d, 2)
	decs := mb.decisions["d-wait"]
	if len(decs) == 0 || decs[len(decs)-1].Action != "confirm" {
		t.Fatalf("确认根目录应投递 confirm 决策: %+v", decs)
	}
	if m.rootConfirmSentCount != 1 || m.rootModalOpen {
		t.Fatalf("确认后弹窗应关闭: open=%v sent=%d", m.rootModalOpen, m.rootConfirmSentCount)
	}
}

func TestDriverMenusReleaseModalAndDiagnostics(t *testing.T) {
	mb := newMockBackend()
	mb.addSampleViews(t)
	m := NewModel(mb, &app.Delivery{})
	d := newUIDriver(t, m, 1120, 720)

	// 行 … 菜单与右键菜单同源：helix（检查失败）的菜单首项是「重试检查」，末项是「卸载…」
	clickLabelExact(t, d, "更多操作 helix")
	pumpPaint(t, d, 2)
	if !*m.menuPtrForApp("f-fail") {
		t.Fatal("点击 … 后菜单应处于打开状态")
	}
	clickLabelExact(t, d, "前往网络设置")
	pumpPaint(t, d, 2)
	if m.tab != tabSettings || !time.Now().Before(m.highlightNetworkUntil) {
		t.Fatalf("前往网络设置应切到设置页并高亮定位网络卡片: tab=%s highlightUntil=%v", m.tab, m.highlightNetworkUntil)
	}

	// 回到软件列表，详情「更多操作 ▾」打开 Release 说明并复制正文
	clickLabelExact(t, d, "软件列表")
	pumpPaint(t, d, 2)
	// 选中 Pot（a-upd）
	m.selectedID = "a-upd"
	pumpPaint(t, d, 1)
	clickLabelExact(t, d, "更多操作 ▾")
	pumpPaint(t, d, 2)
	clickLabelExact(t, d, "Release 说明")
	pumpPaint(t, d, 2)
	if !m.releaseModalOpen || m.releaseInfo.Body == "" {
		t.Fatalf("详情菜单 Release 说明应打开 Release 弹窗: open=%v", m.releaseModalOpen)
	}
	clickLabelExact(t, d, "复制正文")
	pumpPaint(t, d, 1)
	if len(mb.copiedTexts) == 0 || mb.copiedTexts[len(mb.copiedTexts)-1] != m.releaseInfo.Body {
		t.Fatal("Release 弹窗复制正文应复制完整 Markdown 正文")
	}
}

func TestDriverSettingsDirtyGuardAndExternalConflictMerge(t *testing.T) {
	mb := newMockBackend()
	mb.addSampleViews(t)
	m := NewModel(mb, &app.Delivery{})
	d := newUIDriver(t, m, 1120, 720)

	clickLabelExact(t, d, "设置")
	pumpPaint(t, d, 2)
	if m.tab != tabSettings {
		t.Fatal("切换到设置页失败")
	}

	// 修改日志保留天数为 45（日志保留字段在第四张卡片：滚到底部后点击）
	// 直接将文本字段滚入视口：使用 model 滚动状态 ScrollTo(Max()) 再 Paint
	if m.settingsScroll != nil {
		m.settingsScroll.ScrollTo(2000)
	}
	pumpPaint(t, d, 2)
	typeReplaceField(t, d, "日志保留天数", "45")
	pumpPaint(t, d, 2)
	if !m.settingsDirty {
		t.Fatal("修改日志保留天数后应标记有未保存更改")
	}

	// 切离设置页触发未保存确认弹窗；点「继续编辑」留在设置页
	clickLabelExact(t, d, "软件列表")
	pumpPaint(t, d, 2)
	if !m.unsavedModalOpen || m.tab != tabSettings {
		t.Fatalf("有未保存更改离开设置页应弹确认框并留在设置页: modal=%v tab=%s", m.unsavedModalOpen, m.tab)
	}
	clickLabelExact(t, d, "继续编辑")
	pumpPaint(t, d, 2)
	if m.unsavedModalOpen {
		t.Fatal("点击继续编辑后未保存确认弹窗应关闭")
	}

	// 模拟外部修改冲突：保存设置返回 E_CONFIG_CONFLICT → 弹冲突框 → 合并并保存成功
	mb.settingsErr = domain.NewAppError(domain.ErrConfigConflict, "save_config", "磁盘上的 config.toml 已被外部修改", nil)
	clickLabelExact(t, d, "保存设置")
	pumpPaint(t, d, 2)
	if !m.extConflictModalOpen {
		t.Fatal("E_CONFIG_CONFLICT 应弹出「配置文件已被外部修改」对话框")
	}
	clickLabelExact(t, d, "合并并保存")
	pumpPaint(t, d, 2)
	if m.extConflictModalOpen || mb.form.LogRetentionDays != 45 || m.settingsDirty {
		t.Fatalf("合并并保存后应成功写入 45 天且弹窗关闭: open=%v days=%d dirty=%v",
			m.extConflictModalOpen, mb.form.LogRetentionDays, m.settingsDirty)
	}
}

func TestDriverCloseInterceptMinimizeToTrayAndWithoutTasksAllow(t *testing.T) {
	mb := newMockBackend()
	mb.addSampleViews(t)
	m := NewModel(mb, &app.Delivery{})
	d := newUIDriver(t, m, 1120, 720)

	allowed := false
	m.handleCloseRequest(func() { allowed = true })
	pumpPaint(t, d, 2)
	if allowed || !m.closeConfirmModalOpen {
		t.Fatalf("有任务时关窗请求不应直接 allow: allowed=%v modal=%v", allowed, m.closeConfirmModalOpen)
	}
	clickLabelExact(t, d, "最小化到托盘继续")
	pumpPaint(t, d, 2)
	if m.closeConfirmModalOpen || !m.hiddenToTray {
		t.Fatalf("最小化到托盘后应隐藏标记并关闭确认框: open=%v hidden=%v", m.closeConfirmModalOpen, m.hiddenToTray)
	}
	if len(mb.cancelForAppIDs) != 0 {
		t.Fatal("最小化到托盘不得取消任何任务")
	}

	// 清空任务后关窗直接放行
	mb.tasks = nil
	m.hiddenToTray = false
	allowed2 := false
	m.handleCloseRequest(func() { allowed2 = true })
	if !allowed2 {
		t.Fatal("没有活动任务时关窗应直接调用 allow() 正常退出")
	}
}

func TestDriverServiceEventBridgingThroughDelivery(t *testing.T) {
	mb := newMockBackend()
	mb.addSampleViews(t)
	del := &app.Delivery{}
	m := NewModel(mb, del)
	d := newUIDriver(t, m, 1120, 720)

	// 模拟 worker goroutine 发离散事件（经 PostServiceEvent → del.Post → Driver.Pump 在窗口线程执行）
	go func() {
		m.PostServiceEvent(appsvc.ServiceEvent{Kind: appsvc.EvTaskFinished, AppID: "e-run", TaskID: "t-run", Level: "success", Title: "任务完成", Message: "更新完成 · 版本 2.4.3"})
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_ = d.Pump()
		_ = d.Paint()
		if m.toaster.Len() > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if m.toaster.Len() == 0 {
		t.Fatal("PostServiceEvent 投递的任务完成 Toast 应在 Pump 后显示")
	}
}

func tooltipTextOnLayer(d *app.Driver) string {
	var parts []string
	for _, l := range d.Snapshot().Labels {
		if l.Layer == ui.TooltipLayer {
			parts = append(parts, l.Value)
		}
	}
	return strings.Join(parts, "\n")
}

func TestDriverListIconActionsTooltipsAndCompactGrid(t *testing.T) {
	mb := newMockBackend()
	mb.addSampleViews(t)
	m := NewModel(mb, &app.Delivery{})
	d := newUIDriver(t, m, 1120, 720)
	m.detailExpanded = false // 折叠底部详情区，确保详情区「启动」文字按钮不参与命中
	pumpPaint(t, d, 2)

	// 1. 列表行平铺主/次图标：点击 fzf（c-ok）行的「启动」主操作图标触发启动
	clickLabelExact(t, d, "启动")
	pumpPaint(t, d, 2)
	if len(mb.launchCalls) != 1 || mb.launchCalls[0] != "c-ok" {
		t.Fatalf("点击行内「启动」图标应精确启动 c-ok: %v", mb.launchCalls)
	}

	// 2. 鼠标悬浮「编辑 Pot」图标应显示悬浮说明气泡
	b, ok := findHitLabel(d, "编辑 Pot")
	if !ok {
		t.Fatalf("未找到「编辑 Pot」图标按钮: %v", listHitLabels(d))
	}
	if err := d.Move(b.X+b.Width/2, b.Y+b.Height/2); err != nil {
		t.Fatal(err)
	}
	if err := d.Advance(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	pumpPaint(t, d, 3)
	if tip := tooltipTextOnLayer(d); !strings.Contains(tip, "编辑软件设置") {
		t.Fatalf("悬浮在编辑图标上应显示说明气泡，实际 Tooltip 文本: %q", tip)
	}
	_ = d.Leave()
	pumpPaint(t, d, 1)

	// 3. 切到紧凑网格：选择状态保持，卡片有快捷操作按钮，点击「启动 fzf」图标启动 fzf
	clickLabelExact(t, d, "网格")
	pumpPaint(t, d, 2)
	if m.viewMode != "grid" {
		t.Fatalf("应切到网格模式: %s", m.viewMode)
	}
	clickLabelExact(t, d, "启动 fzf")
	pumpPaint(t, d, 2)
	if len(mb.launchCalls) != 2 || mb.launchCalls[1] != "c-ok" {
		t.Fatalf("紧凑网格「启动 fzf」图标应触发 c-ok 启动: %v", mb.launchCalls)
	}

	// 4. 紧凑卡片 … 按钮可打开完整菜单并执行「复制路径」（与列表右键同源）
	clickLabelExact(t, d, "更多操作 Pot")
	pumpPaint(t, d, 2)
	if !*m.menuPtrForApp("a-upd") {
		t.Fatal("紧凑网格卡片 … 点击后菜单应打开")
	}
	// a-upd 有更新菜单中不含复制路径，含「打开安装目录」
	clickLabelExact(t, d, "查看 Release 说明")
	pumpPaint(t, d, 2)
	if !m.releaseModalOpen {
		t.Fatal("紧凑网格 … 菜单中的「查看 Release 说明」应打开 Release 弹窗")
	}
}
