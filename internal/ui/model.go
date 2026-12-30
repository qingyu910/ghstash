package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	appsvc "github.com/qingyu910/ghstash/internal/app"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/vivaui/viva/app"
	"github.com/vivaui/viva/gfx"
	"github.com/vivaui/viva/ui"
	"github.com/vivaui/viva/ui/markdown"
	"github.com/vivaui/viva/ui/textview"
)

// 页签键
const (
	tabApps     = "apps"
	tabTasks    = "tasks"
	tabSettings = "settings"
)

// 状态筛选键
const (
	filterAll    = "all"
	filterUpdate = "update"
	filterNew    = "new"
	filterIssue  = "issue"
	filterOK     = "ok"
)

type treeDirNode struct {
	name      string
	rel       string // 相对逻辑根 '/' 路径，总根 "."
	depth     int
	branch    bool
	expanded  bool
	loaded    bool
	loading   bool
	itemCount int
	exeCount  int
	childRels []string
}

type rootIgnoreCheck struct {
	name    string
	isDir   bool
	checked bool
}

// Model 是窗口内全部界面状态的唯一持有者；仅在窗口线程读写（Delivery 闭包也在窗口线程执行）。
type Model struct {
	svc Backend
	del *app.Delivery
	inv *app.Invalidator
	win *app.Window
	// quitApp 由 root.go 注入 a.Quit（绕过 OnCloseRequest 直接退出）
	quitApp func()

	ctx    context.Context
	cancel context.CancelFunc

	theme           gfx.Theme
	pal             palette
	dark            bool
	tab             string
	lastRenderedTab string
	toaster         ui.Toaster
	toastActions    map[ui.ToastID]func()

	// 快照缓存（只在窗口线程由 refreshSnapshots 更新）
	apps           []appsvc.AppViewItem
	filtered       []appsvc.AppViewItem
	tasks          []appsvc.TaskCardInfo
	tools          []appsvc.ToolStatusView
	history        []domain.HistoryEntry
	chkAll         appsvc.CheckAllSnapshot
	rateLimitArmed bool

	// 初始化与全局横幅
	initDone             bool
	initSummary          appsvc.InitSummary
	initFatalErr         string // NewService 阶段 data 写权限失败（启动即阻断提示）
	bannerDismiss        map[string]bool
	extReloadDirtyNotice bool
	startupWatchNote     string

	// 软件列表页
	search           string
	statusFilter     string // filter* 键
	viewMode         string // "list" | "grid"
	renderedViewMode string
	detailExpanded   bool
	selectedID       string
	appList          ui.ListState
	gridList         ui.ListState
	cardHitKeys      map[string]int
	keyByApp         map[string]int
	nextKey          int
	menuPtrs         map[string]*bool
	detailMenuOpen   bool
	wantFocusSearch  bool
	lastAction       string // 测试可观测：最近一次触发的动作摘要

	// 高频进度快照槽位（每个 taskID 一个 Latest；终态先 Post 再 Release）
	slotMu sync.Mutex
	slots  map[string]*app.Latest

	// 任务与日志页
	historyFilter     string // all | fail | change
	selectedHistoryID string
	lastHistFilter    string
	historyStale      bool
	selectedTaskID    string
	histList          ui.ListState
	logView           *textview.View
	logLines          textview.Strings
	logSourceText     string
	logRevision       uint64

	// 设置页
	settingsLoaded           bool
	settingsForm             appsvc.SettingsForm
	logDaysStr               string
	settingsDirty            bool
	renderedSettingsSnapshot string
	tokenHasSaved            bool
	proxyPwHasSaved          bool
	probeRunning             bool
	probeReport              *appsvc.ProbeReport
	toolsRefreshing          bool
	lastToolsRefreshAt       time.Time
	pendingScrollToNet       bool
	pendingSettingsScrollTo  float32
	showAllBanners           bool
	dataDirDisplay           string
	settingsScroll           *ui.ScrollState
	highlightNetworkUntil    time.Time
	pendingTab               string

	// 添加 / 编辑软件表单弹窗
	formModalOpen   bool
	formEditID      string
	formDraft       appsvc.AppFormInput
	formBaseHash    string
	formAdvOpen     bool
	formErr         string
	formConflict    bool
	prevFormRepo    string
	prevFormName    string
	prevFPkgSel     string
	prevFExtSel     string
	formInstallMode string // default | override
	formCustomRoot  string
	fPreSel         string // inherit | on | off
	fCarrySel       string // inherit | on | off
	fPkgSel         string // inherit | archive_first | exe_first | archive_only | exe_only
	fArchSel        string // auto | x64 | arm64 | x86
	fExtSel         string // auto | 7z | innounp | dark | none
	matchLoading    bool
	matchDone       bool
	matchRes        appsvc.MatchPreviewResult
	matchErrText    string
	matchGen        int
	lastMatchKey    string
	selectedCandKw  string

	// 改名三选一弹窗（挂起中的表单保存）
	renameModalOpen     bool
	renameChoice        string // move | keep | cancel
	renameOldDir        string
	renameNewDir        string
	pendingFormSave     *pendingFormSaveData
	renameSavedCount    int
	lastSavedName       string
	lastSavedNameLocked bool

	// 根目录确认树弹窗
	rootModalOpen        bool
	rootModalAppID       string
	rootSession          appsvc.SessionInfoView
	rootTree             ui.TreeState
	rootNodes            map[string]*treeDirNode
	rootVisible          []*treeDirNode
	rootSelectedRel      string // "." 表示总根
	rootIgnores          map[string]bool
	rootIgnoreList       []rootIgnoreCheck
	rootLaunchOverride   string
	rootFileList         ui.ListState
	rootChosenExe        string
	rootPrevKey          string
	rootPreview          appsvc.RootPreview
	rootDismissCount     int
	rootConfirmSentCount int
	rootCancelSentCount  int
	wantTreeSelectRoot   bool

	// 运行占用 / 非空目录 / 内层组件 / arm64 弹窗
	procModalOpen   bool
	procAppID       string
	procConfirmKill bool
	procKillAck     bool

	dirConfModalOpen bool
	dirConfAppID     string
	dirConfChoice    string

	payloadModalOpen bool
	payloadAppID     string
	payloadRel       string

	arm64ModalOpen bool
	arm64AppID     string

	// 卸载 / 回滚 / Release 说明 / 批量更新 / 其他确认弹窗
	uninstallModalOpen   bool
	uninstallAppID       string
	uninstallPreview     appsvc.UninstallPreview
	uninstallConfirmOnly bool
	uninstallPrevErr     string

	rollbackModalOpen bool
	rollbackAppID     string
	rollbackPreview   appsvc.RollbackPreview
	rollbackPrevErr   string

	releaseModalOpen bool
	releaseAppID     string
	releaseInfo      appsvc.ReleaseInfoView
	relMD            markdown.State

	updateAllModalOpen bool

	unsavedModalOpen bool

	extConflictModalOpen   bool
	extConflictForSettings bool
	extConflictMsg         string

	closeConfirmModalOpen bool
	allowCloseNow         bool
	exitWaiting           bool

	simpleModalOpen bool
	simpleTitle     string
	simpleBody      string
	simpleLabel     string
	simpleDanger    bool
	simpleAction    func()
	infoLinesCache  string
	infoLines       []string
	infoLogView     *textview.View
	lastTrayTip     string

	infoModalOpen bool
	infoTitle     string
	infoBody      string

	// 托盘与窗口状态
	trayItem                *app.StatusItem
	hiddenToTray            bool
	paintCount              int
	lastActionCallbackCount int // 测试观测：内部动作回调触发次数
}

type pendingFormSaveData struct {
	in          appsvc.AppFormInput
	opts        appsvc.SaveAppFormOptions
	alsoInstall bool
}

// NewModel 构造窗口模型（只在窗口线程调用）。svc 的事件回调会桥接到窗口 del.Post / PostLatest。
func NewModel(svc Backend, del *app.Delivery) *Model {
	ctx, cancel := context.WithCancel(context.Background())
	m := &Model{
		svc: svc, del: del, ctx: ctx, cancel: cancel,
		dark: true, theme: BuildTheme(true), pal: makePalette(true),
		tab: tabApps, lastRenderedTab: tabApps,
		statusFilter: filterAll, viewMode: "list", renderedViewMode: "list", detailExpanded: true,
		historyFilter: "all",
		keyByApp:      make(map[string]int), cardHitKeys: make(map[string]int), nextKey: 1,
		menuPtrs: make(map[string]*bool), toastActions: make(map[ui.ToastID]func()),
		bannerDismiss: make(map[string]bool),
		slots:         make(map[string]*app.Latest),
		logView:       &textview.View{},
		infoLogView:   &textview.View{},
		logLines:      textview.Strings{},
		rootNodes:     make(map[string]*treeDirNode), rootIgnores: make(map[string]bool),
	}
	m.appList.Key = func(i int) int {
		if i >= 0 && i < len(m.filtered) {
			return m.uiKeyForApp(m.filtered[i].ID)
		}
		return i + 1
	}
	m.appList.Label = func(i int) string {
		if i >= 0 && i < len(m.filtered) {
			return m.filtered[i].Name + " " + m.filtered[i].StatusLabel
		}
		return ""
	}
	m.appList.NoTypeahead = true
	m.gridList.NoTypeahead = true
	m.gridList.Label = func(i int) string { return fmt.Sprintf("软件网格行 %d", i+1) }
	m.histList.NoTypeahead = true
	m.histList.Label = func(i int) string {
		if i >= 0 && i < len(m.history) {
			h := m.history[i]
			return h.AppName + " " + appsvc.HistoryActionLabel(h.Action) + " " + h.Result
		}
		return ""
	}
	m.rootFileList.NoTypeahead = true
	m.rootFileList.Label = func(i int) string {
		if i >= 0 && i < len(m.rootPreview.Files) {
			return m.rootPreview.Files[i].Name
		}
		return ""
	}

	m.rootTree.Node = func(i int) ui.TreeNode {
		if i < 0 || i >= len(m.rootVisible) {
			return ui.TreeNode{}
		}
		n := m.rootVisible[i]
		return ui.TreeNode{
			Depth: n.depth, Branch: n.branch, Expanded: n.expanded,
			Selected: n.rel == m.rootSelectedRel, Loading: n.loading,
		}
	}
	m.rootTree.RowHeight = 28
	m.rootTree.Indent = 16

	m.initMarkdownPointer()
	svc.SetCallbacks(appsvc.ServiceCallbacks{
		OnDiscrete: m.PostServiceEvent,
		OnProgress: m.PostProgress,
	})
	// 先同步读一次当前缓存快照（Initialize 之前可能是空，Initialize 完成后 EvInitReady 会再刷新）
	m.refreshSnapshots()
	return m
}

// ---- Delivery 投递桥接（worker 安全调用） ----

// PostServiceEvent 在任意 goroutine 被服务层调用：通过窗口 Delivery.Post 投递到窗口线程。
func (m *Model) PostServiceEvent(ev appsvc.ServiceEvent) {
	if m.del == nil {
		// 纯无头逻辑测试（未挂窗口 Delivery）直接执行；调用方需自行保证线程
		m.handleServiceEvent(ev)
		return
	}
	if !m.del.Post(func() { m.handleServiceEvent(ev) }) {
		// 窗口已关闭或队列已满：忽略，不做任何 UI 操作
	}
}

// PostProgress 在 worker goroutine 被高频进度回调调用：通过 PostLatest 合并刷新快照。
func (m *Model) PostProgress(taskID, appID string) {
	if m.del == nil {
		m.refreshSnapshots()
		return
	}
	slot := m.getOrCreateSlot(taskID)
	m.del.PostLatest(slot, func() {
		m.refreshSnapshots()
	})
}

func (m *Model) getOrCreateSlot(taskID string) *app.Latest {
	if m.del == nil || taskID == "" {
		return nil
	}
	m.slotMu.Lock()
	defer m.slotMu.Unlock()
	if s, ok := m.slots[taskID]; ok && s != nil {
		return s
	}
	s := m.del.NewLatest()
	m.slots[taskID] = s
	return s
}

func (m *Model) releaseSlot(taskID string) {
	m.slotMu.Lock()
	defer m.slotMu.Unlock()
	if s, ok := m.slots[taskID]; ok {
		if s != nil {
			s.Release()
		}
		delete(m.slots, taskID)
	}
}

func (m *Model) releaseAllSlots() {
	m.slotMu.Lock()
	defer m.slotMu.Unlock()
	for id, s := range m.slots {
		if s != nil {
			s.Release()
		}
		delete(m.slots, id)
	}
}

// postUI 把回调投递到窗口线程执行（del 为 nil 时同步执行，供纯逻辑测试）。
func (m *Model) postUI(fn func()) {
	if m.del == nil {
		fn()
		return
	}
	if !m.del.Post(fn) {
		// 窗口已关闭
	}
}

// ---- 后台启动初始化 ----

// StartBackgroundInit 在后台 goroutine 执行 Initialize，完成后投递回窗口线程应用 InitSummary。
func (m *Model) StartBackgroundInit() {
	go func() {
		sum, err := m.svc.Initialize(m.ctx)
		m.postUI(func() {
			m.initDone = true
			m.initSummary = sum
			if err != nil && sum.BlockingError == "" {
				sum.BlockingError = err.Error()
				m.initSummary.BlockingError = err.Error()
			}
			if sum.BlockingError != "" {
				m.initFatalErr = sum.BlockingError
			}
			// 初始化完成后载入 UI 偏好（列表/网格、深浅主题）
			uiSt := m.svc.UIState()
			if uiSt.MainViewMode == "grid" || uiSt.MainViewMode == "list" {
				m.viewMode = uiSt.MainViewMode
				m.renderedViewMode = uiSt.MainViewMode
				m.detailExpanded = uiSt.MainViewMode == "list"
			}
			if uiSt.Theme == "light" {
				m.dark = false
				m.theme = BuildTheme(false)
				m.pal = makePalette(false)
			} else if uiSt.Theme == "dark" {
				m.dark = true
				m.theme = BuildTheme(true)
				m.pal = makePalette(true)
			}
			m.loadSettingsDraft()
			m.refreshSnapshots()
		})
	}()
	if err := m.svc.StartConfigWatch(); err != nil {
		m.startupWatchNote = m.svc.WatchNote()
	}
}

// ---- 快照刷新（仅窗口线程） ----

func (m *Model) uiKeyForApp(id string) int {
	if k, ok := m.keyByApp[id]; ok {
		return k
	}
	m.nextKey++
	m.keyByApp[id] = m.nextKey
	return m.nextKey
}

func (m *Model) menuPtrForApp(id string) *bool {
	if p, ok := m.menuPtrs[id]; ok {
		return p
	}
	b := false
	m.menuPtrs[id] = &b
	return &b
}

func (m *Model) refreshSnapshots() {
	m.apps = m.svc.SnapshotApps()
	m.tasks = m.svc.ActiveTaskCards()
	m.tools = m.svc.ToolStatusViews()
	m.chkAll = m.svc.CheckAllStatus()
	m.history = m.svc.HistoryFiltered(m.historyFilter)
	for _, v := range m.apps {
		m.uiKeyForApp(v.ID)
		m.menuPtrForApp(v.ID)
	}
	m.rebuildFiltered()
	m.updateTrayTooltip()
}

func (m *Model) rebuildFiltered() {
	m.filtered = filterAppViews(m.apps, m.search, m.statusFilter)
	found := false
	for _, v := range m.filtered {
		if v.ID == m.selectedID {
			found = true
			break
		}
	}
	if !found {
		if len(m.filtered) > 0 {
			m.selectedID = m.filtered[0].ID
		} else {
			m.selectedID = ""
		}
	}
}

func filterAppViews(apps []appsvc.AppViewItem, search, filterKey string) []appsvc.AppViewItem {
	q := strings.ToLower(strings.TrimSpace(search))
	out := make([]appsvc.AppViewItem, 0, len(apps))
	for _, v := range apps {
		if !matchStatusFilter(v, filterKey) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(v.Name+" "+v.RepoOwnerName), q) {
			continue
		}
		out = append(out, v)
	}
	return out
}

func matchStatusFilter(v appsvc.AppViewItem, filterKey string) bool {
	switch filterKey {
	case filterUpdate:
		return v.StatusKey == appsvc.VSUpdate
	case filterNew:
		return v.StatusKey == appsvc.VSNotInstalled
	case filterIssue:
		// §11.1：需处理/异常 = 需选资源规则 + 检查失败 + 等待确认根目录 + 需处理运行占用
		switch v.StatusKey {
		case appsvc.VSNeedRule, appsvc.VSCheckFailed, appsvc.VSWaitingRoot, appsvc.VSWaitingProcess:
			return true
		}
		return false
	case filterOK:
		return v.StatusKey == appsvc.VSUpToDate
	default:
		return true
	}
}

func summaryCounts(apps []appsvc.AppViewItem) (all, update, notInstalled, issue int) {
	all = len(apps)
	for _, v := range apps {
		switch {
		case v.StatusKey == appsvc.VSUpdate:
			update++
		case v.StatusKey == appsvc.VSNotInstalled:
			notInstalled++
		}
		if matchStatusFilter(v, filterIssue) {
			issue++
		}
	}
	return
}

func filterLabel(key string) string {
	switch key {
	case filterUpdate:
		return "有更新"
	case filterNew:
		return "未安装"
	case filterIssue:
		return "需处理与异常"
	case filterOK:
		return "已是最新"
	default:
		return "全部"
	}
}

func viewModeLabel(mode string) string {
	if mode == "grid" {
		return "网格"
	}
	return "列表"
}

// listActionButtonSize 列表操作区单个图标按钮的边长（px）。
const listActionButtonSize = 26

// listActionRowWidth 列表行内操作区固定宽度：6 个常用图标 + 1 个「…」按钮（7 × 26 + 6 × 5 间距 + 余量）。
const listActionRowWidth = 218.0

// computeColumns 表头与列表行共用的列宽纯函数（§11.3）：软件弹性、版本/状态/操作定宽、路径弹性兜底。
func computeColumns(w float32) [5]float32 {
	const gap = 8.0
	const actionW = listActionRowWidth
	const verW = 116.0
	const statusW = 120.0
	avail := w - 4*gap
	sw := float32(avail) * 0.23
	if sw < 132 {
		sw = 132
	}
	pw := float32(avail) - sw - verW - statusW - actionW
	if pw < 96 {
		// 极窄时压缩软件列保住路径最小宽度
		short := float32(96) - pw
		sw -= short
		if sw < 116 {
			sw = 116
		}
		pw = float32(avail) - sw - verW - statusW - actionW
		if pw < 60 {
			pw = 60
		}
	}
	return [5]float32{sw, verW, statusW, pw, actionW}
}

// ---- 主题、页签与持久化偏好 ----

func (m *Model) setDark(on bool) {
	m.dark = on
	m.theme = BuildTheme(on)
	m.pal = makePalette(on)
	st := m.svc.UIState()
	st.Theme = "dark"
	if !on {
		st.Theme = "light"
	}
	_ = m.svc.SaveUIState(st)
}

func (m *Model) setViewMode(mode string) {
	if mode != "list" && mode != "grid" {
		mode = "list"
	}
	m.viewMode = mode
	m.renderedViewMode = mode
	// 列表默认展开详情，网格默认收起一行摘要（用户仍可手动展开/收起）
	m.detailExpanded = mode == "list"
	st := m.svc.UIState()
	st.MainViewMode = mode
	_ = m.svc.SaveUIState(st)
}

func (m *Model) requestSwitchTab(target string) {
	if target == m.tab {
		return
	}
	if m.tab == tabSettings && m.settingsDirty {
		m.pendingTab = target
		m.unsavedModalOpen = true
		return
	}
	m.doSwitchTab(target)
}

func (m *Model) doSwitchTab(target string) {
	if m.tab == tabSettings && target != tabSettings {
		// 离开设置页（已选择放弃或保存成功后）：重置草稿基线
		m.settingsDirty = false
		m.settingsLoaded = false
	}
	m.tab = target
	m.lastRenderedTab = target
	if target == tabSettings {
		if !m.settingsLoaded || !m.settingsDirty {
			m.loadSettingsDraft()
		}
	}
	if target == tabTasks {
		m.refreshHistoryOnly()
	}
	m.closeAllMenus()
}

func (m *Model) refreshHistoryOnly() {
	m.history = m.svc.HistoryFiltered(m.historyFilter)
	m.lastHistFilter = m.historyFilter
	m.historyStale = false
	if len(m.history) > 0 {
		found := false
		for _, h := range m.history {
			if h.ID == m.selectedHistoryID {
				found = true
				break
			}
		}
		if !found {
			m.selectedHistoryID = m.history[0].ID
		}
	} else {
		m.selectedHistoryID = ""
	}
}

func (m *Model) closeAllMenus() {
	m.detailMenuOpen = false
	for _, p := range m.menuPtrs {
		if p != nil {
			*p = false
		}
	}
}

// ---- Toast 与通知 ----

func (m *Model) toastKind(level string) ui.ToastKind {
	switch level {
	case "success":
		return ui.ToastSuccess
	case "warning":
		return ui.ToastWarning
	case "error", "danger":
		return ui.ToastError
	default:
		return ui.ToastInfo
	}
}

func (m *Model) showToast(level, title, msg string) {
	m.toaster.Show(title, msg, m.toastKind(level))
}

func (m *Model) showToastAction(level, title, msg, actionLabel string, onAction func()) {
	id := m.toaster.ShowAction(title, msg, m.toastKind(level), actionLabel)
	m.toastActions[id] = onAction
}

func (m *Model) notifySystem(title, body string) {
	// 窗口最小化到托盘时才发系统通知，避免窗口可见时弹窗打扰
	if m.hiddenToTray {
		_ = app.SendNotification(app.Notification{Title: title, Body: body})
	}
}

// ---- 服务事件处理（统一在窗口线程执行） ----

func (m *Model) handleServiceEvent(ev appsvc.ServiceEvent) {
	switch ev.Kind {
	case appsvc.EvInitReady:
		m.initDone = true
		m.refreshSnapshots()
	case appsvc.EvToolsReady:
		m.refreshSnapshots()
		if m.toolsRefreshing {
			m.toolsRefreshing = false
			readyCnt := 0
			for _, t := range m.tools {
				if t.Ready {
					readyCnt++
				}
			}
			m.lastToolsRefreshAt = time.Now()
			if m.svc.SevenZipReady() {
				m.showToast("success", "解包工具检测完成", fmt.Sprintf("7z、innounp、dark 检测完成（当前可用 %d/3 项）", readyCnt))
			} else {
				m.showToast("warning", "解包工具检测完成", "未找到完整 7-Zip（需 7z.exe + 7z.dll 且支持 Nsis），请在下方手动指定。")
			}
		}
	case appsvc.EvCheckOneDone:
		m.refreshSnapshots()
		if v, ok := m.svc.AppViewByID(ev.AppID); ok && v.CheckErrorCode == domain.ErrRateLimit {
			m.rateLimitArmed = true
		}
	case appsvc.EvCheckAllStart, appsvc.EvCheckAllProg, appsvc.EvCheckAllDone:
		m.refreshSnapshots()
	case "task_event":
		m.refreshSnapshots()
		m.updateTrayTooltip()
	case appsvc.EvWaitUser:
		m.refreshSnapshots()
		m.getOrCreateSlot(ev.TaskID)
		sess, ok := m.svc.SessionInfoForApp(ev.AppID)
		if !ok {
			break
		}
		btnLabel := "去处理"
		switch sess.Kind {
		case appsvc.SessionKindRoot:
			btnLabel = "去确认"
		case appsvc.SessionKindProcess:
			btnLabel = "去处理"
		case appsvc.SessionKindDirConf:
			btnLabel = "处理冲突"
		case appsvc.SessionKindPayload:
			btnLabel = "去选择"
		case appsvc.SessionKindArm64X64:
			btnLabel = "去确认"
		}
		appID := ev.AppID
		m.showToastAction("warning", sess.AppName, sess.Message, btnLabel, func() {
			m.openWaitModalForApp(appID, sess.Kind)
		})
		m.notifySystem("GhStash · 等待确认", sess.AppName+"："+btnLabel)
	case appsvc.EvTaskFinished:
		m.refreshSnapshots()
		// 终态已随本次 del.Post 到达；再释放 Latest 快照槽位（丢弃队列中残余旧快照）
		m.releaseSlot(ev.TaskID)
		m.historyStale = true
		m.refreshHistoryOnly()
		// 若该软件的等待弹窗还开着但会话已结束，收起对应弹窗
		if _, stillWaiting := m.svc.SessionInfoForApp(ev.AppID); !stillWaiting {
			m.closeSessionModalsForApp(ev.AppID)
		}
		lvl := ev.Level
		if lvl == "" {
			lvl = "info"
		}
		title := ev.Title
		if title == "" {
			title = map[string]string{"success": "任务完成", "error": "任务失败", "warning": "任务提示", "info": "任务已结束"}[lvl]
		}
		if lvl == "error" {
			m.showToast("error", title, ev.Message)
		} else {
			m.showToast(lvl, title, ev.Message)
		}
	case appsvc.EvToast:
		m.showToast(ev.Level, ev.Title, ev.Message)
		if s, ok := ev.Extra.(string); ok && strings.HasPrefix(s, "edit_install_root:") {
			appID := strings.TrimPrefix(s, "edit_install_root:")
			m.openAppForm(appID, false, true)
		}
	case appsvc.EvExternalReload:
		m.refreshSnapshots()
		rep, _ := ev.Extra.(appsvc.ReloadReport)
		if m.tab == tabSettings && m.settingsDirty && (rep.SettingsChanged || rep.SettingsReloaded) {
			m.extReloadDirtyNotice = true
		} else if m.settingsLoaded && rep.SettingsReloaded {
			m.loadSettingsDraft()
		}
		if rep.AppsReloaded {
			if m.formModalOpen {
				m.showToast("info", "apps.json 已在外部更新", "当前编辑弹窗尚未关闭，保存时若冲突可选择合并。")
			}
		}
	case appsvc.EvProbeDone:
		m.probeRunning = false
		if r, ok := ev.Extra.(appsvc.ProbeReport); ok {
			rCopy := r
			m.probeReport = &rCopy
		}
	case appsvc.EvSettingsSaved:
		m.settingsDirty = false
		m.loadSettingsDraft()
	}
}

// AppNameFallback 是 SessionInfoView 上的便捷显示名（放在 ui 侧避免循环引用辅助）。
func (m *Model) closeSessionModalsForApp(appID string) {
	if m.rootModalAppID == appID {
		m.rootModalOpen = false
	}
	if m.procAppID == appID {
		m.procModalOpen = false
	}
	if m.dirConfAppID == appID {
		m.dirConfModalOpen = false
	}
	if m.payloadAppID == appID {
		m.payloadModalOpen = false
	}
	if m.arm64AppID == appID {
		m.arm64ModalOpen = false
	}
}

// ---- 动作分发 ----

func (m *Model) selectedAppView() (appsvc.AppViewItem, bool) {
	if m.selectedID != "" {
		if v, ok := m.svc.AppViewByID(m.selectedID); ok {
			return v, true
		}
	}
	if len(m.filtered) > 0 {
		return m.filtered[0], true
	}
	return appsvc.AppViewItem{}, false
}

func (m *Model) startInstallFlow(v appsvc.AppViewItem, kind string) {
	if kind == "" {
		if v.StatusKey == appsvc.VSUpdate {
			kind = "update"
		} else {
			kind = "install"
		}
	}
	taskID, err := m.svc.StartInstallTask(v.ID, kind)
	m.lastAction = "start_install:" + kind + ":" + v.ID
	m.lastActionCallbackCount++
	if err != nil {
		m.showToast("error", "无法启动任务", domain.AsAppError(err, domain.ErrTaskConflict, "task").Message)
		return
	}
	m.getOrCreateSlot(taskID)
	m.refreshSnapshots()
	m.refreshHistoryOnly()
}

func (m *Model) doLaunch(appID string) {
	if err := m.svc.LaunchApp(appID); err != nil {
		m.showToast("error", "启动失败", domain.AsAppError(err, "", "launch").Message)
	}
}

func (m *Model) doOpenDir(appID string) {
	if err := m.svc.OpenInstallDir(appID); err != nil {
		m.showToast("warning", "无法打开目录", domain.AsAppError(err, "", "open_dir").Message)
	}
}

func (m *Model) openWaitModalForApp(appID, knownKind string) {
	sess, ok := m.svc.SessionInfoForApp(appID)
	if !ok {
		m.showToast("info", "任务已不在等待状态", "该任务可能已继续执行或已结束，请查看最新状态。")
		m.refreshSnapshots()
		return
	}
	m.closeAllMenus()
	switch sess.Kind {
	case appsvc.SessionKindRoot:
		m.openRootModal(appID, sess)
	case appsvc.SessionKindProcess:
		m.procAppID = appID
		m.procConfirmKill = false
		m.procKillAck = false
		m.procModalOpen = true
	case appsvc.SessionKindDirConf:
		m.dirConfAppID = appID
		m.dirConfChoice = ""
		m.dirConfModalOpen = true
	case appsvc.SessionKindPayload:
		m.payloadAppID = appID
		m.payloadRel = ""
		if len(sess.Candidates) > 0 {
			m.payloadRel = sess.Candidates[0].RelPath
		}
		m.payloadModalOpen = true
	case appsvc.SessionKindArm64X64:
		m.arm64AppID = appID
		m.arm64ModalOpen = true
	}
}

func (m *Model) openRootModal(appID string, sess appsvc.SessionInfoView) {
	m.rootModalAppID = appID
	m.rootSession = sess
	m.rootSelectedRel = sess.SuggestedRel
	if m.rootSelectedRel == "" {
		m.rootSelectedRel = "."
	}
	m.rootLaunchOverride = sess.LaunchFile
	m.rootChosenExe = sess.LaunchFile
	igSet := make(map[string]bool, len(sess.SuggestedIgnores))
	for _, ig := range sess.SuggestedIgnores {
		igSet[ig] = true
	}
	m.rootIgnoreList = make([]rootIgnoreCheck, 0, len(sess.TopEntries))
	for _, te := range sess.TopEntries {
		m.rootIgnoreList = append(m.rootIgnoreList, rootIgnoreCheck{name: te.Name, isDir: te.IsDir, checked: igSet[te.Name]})
	}
	m.rootPrevKey = ""
	m.rootIgnores = make(map[string]bool, len(sess.SuggestedIgnores))
	for _, ig := range sess.SuggestedIgnores {
		m.rootIgnores[ig] = true
	}
	m.initRootTreeData(sess.RootC)
	m.rootModalOpen = true
}

// dispatchAppAction 统一分发列表行/卡片主按钮、`…` 菜单、行右键菜单与详情更多操作菜单的动作。
func (m *Model) dispatchAppAction(action string, v appsvc.AppViewItem) {
	m.closeAllMenus()
	m.lastAction = action + ":" + v.ID
	m.lastActionCallbackCount++
	switch action {
	case "install":
		m.startInstallFlow(v, "") // 按当前状态自动选 install 或 update
	case "update":
		m.startInstallFlow(v, "update")
	case "reinstall":
		m.startInstallFlow(v, "reinstall")
	case "launch":
		m.doLaunch(v.ID)
	case "folder":
		m.doOpenDir(v.ID)
	case "cancel":
		if v.TaskID != "" {
			m.svc.CancelTask(v.TaskID)
		} else {
			m.svc.CancelTaskForApp(v.ID)
		}
		m.showToast("info", "正在取消任务", "已请求取消「"+v.Name+"」的任务，临时文件清理完成后恢复原状态")
		m.refreshSnapshots()
	case "root":
		if sess, ok := m.svc.SessionInfoForApp(v.ID); ok {
			m.openRootModal(v.ID, sess)
		} else {
			m.openWaitModalForApp(v.ID, "")
		}
	case "go_process", "dir_conflict", "payload_choice", "go_wait":
		m.openWaitModalForApp(v.ID, "")
	case "edit":
		m.openAppForm(v.ID, false, false)
	case "edit_adv":
		m.openAppForm(v.ID, true, false)
	case "test_match":
		m.openAppForm(v.ID, true, false)
		m.startMatchPreview(false)
	case "asset_detail":
		m.infoTitle = "候选资源详情 · " + v.Name
		m.infoBody = m.svc.CandidateDetailText(v.ID)
		m.infoModalOpen = true
	case "recheck":
		m.svc.CheckAppAsync(v.ID, true)
		m.showToast("info", "正在检查更新", "正在检查「"+v.Name+"」的最新 Release…")
	case "release":
		m.openReleaseModal(v.ID)
	case "github":
		if err := m.svc.OpenRepoURL(v.ID); err != nil {
			m.showToast("warning", "打开链接失败", err.Error())
		}
	case "copyPath", "copy_path":
		if err := m.svc.CopyText(v.InstallDir); err != nil {
			m.showToast("warning", "复制失败", err.Error())
		} else {
			m.showToast("info", "已复制路径", v.InstallDir)
		}
	case "rollback":
		m.openRollbackModal(v.ID)
	case "uninstall":
		m.openUninstallModal(v.ID)
	case "remove_entry":
		appID := v.ID
		name := v.Name
		go func() {
			bak, err := m.svc.RemoveEntry(m.ctx, appID)
			m.postUI(func() {
				if err != nil {
					m.showToast("error", "移除条目失败", err.Error())
					return
				}
				m.selectedID = ""
				m.refreshSnapshots()
				m.showToastAction("info", "已移除条目", "已移除条目「"+name+"」（未删除本地文件）", "撤销", func() {
					if rerr := m.svc.RestoreRemovedApp(m.ctx, bak); rerr != nil {
						m.showToast("error", "撤销失败", rerr.Error())
					}
					m.refreshSnapshots()
				})
			})
		}()
	case "view_detail":
		m.selectedID = v.ID
		m.detailExpanded = true
		msg := v.ErrorDetail
		if msg == "" {
			msg = v.CandidateInfo
		}
		if msg != "" {
			m.showToast("warning", "状态详情 · "+v.Name, msg)
		}
	case "tasks":
		m.selectedTaskID = v.TaskID
		m.requestSwitchTab(tabTasks)
	case "open_network":
		m.openNetworkSettings()
	case "uninstall_entry_only":
		m.uninstallConfirmOnly = true
	}
}

// ---- 卸载、回滚、Release、批量更新弹窗入口 ----

func (m *Model) openUninstallModal(appID string) {
	p, err := m.svc.PreviewUninstall(appID)
	m.uninstallAppID = appID
	m.uninstallPreview = p
	m.uninstallPrevErr = ""
	if err != nil {
		m.uninstallPrevErr = err.Error()
	}
	m.uninstallConfirmOnly = false
	m.uninstallModalOpen = true
}

func (m *Model) openRollbackModal(appID string) {
	p, err := m.svc.PreviewRollback(appID)
	m.rollbackAppID = appID
	m.rollbackPreview = p
	m.rollbackPrevErr = ""
	if err != nil {
		m.rollbackPrevErr = err.Error()
	}
	m.rollbackModalOpen = true
}

func (m *Model) openReleaseModal(appID string) {
	info := m.svc.ReleaseInfoForApp(appID)
	m.releaseAppID = appID
	m.releaseInfo = info
	m.relMD.Source = info.Body
	m.relMD.Offset = 0
	m.releaseModalOpen = true
}

func (m *Model) openNetworkSettings() {
	m.pendingScrollToNet = true
	m.highlightNetworkUntil = time.Now().Add(2 * time.Second)
	m.requestSwitchTab(tabSettings)
	if m.tab != tabSettings {
		// 被未保存确认弹窗拦下：在确认后由 doSwitchTab 处理滚动标记（保留 pendingScrollToNet）
		return
	}
}

// ---- 路径、名称与表单纯逻辑辅助 ----

func computeFinalTargetPreview(defaultRoot string, installMode, customRoot, name string) string {
	root := defaultRoot
	if installMode == "override" {
		root = strings.TrimSpace(customRoot)
	}
	root = domain.ExpandEnvString(root)
	if strings.TrimSpace(root) == "" {
		root = "（未填写上级位置）"
	}
	dirName, err := domain.SanitizeDirName(strings.TrimSpace(name))
	if err != nil || strings.TrimSpace(name) == "" {
		dirName = "<软件名称>"
	}
	return filepath.Clean(filepath.Join(root, dirName))
}

func repoHintForInput(s string) (text string, tone string) {
	v := strings.TrimSpace(s)
	if v == "" {
		return "支持仓库完整链接或 owner/repo（仅公开仓库）", ""
	}
	canonical, _, err := appsvc.ParseRepoInputCanonical(v)
	if err != nil {
		return "地址格式不正确：请填写 github.com 仓库地址或 owner/repo", "danger"
	}
	return "将保存为 " + canonical, "success"
}

func nameHintForInput(name string, locked bool) (text string, tone string) {
	n := strings.TrimSpace(name)
	if n != "" {
		if _, err := domain.SanitizeDirName(n); err != nil {
			return domain.AsAppError(err, domain.ErrRepoURLInvalid, "name").Message, "danger"
		}
	}
	if locked {
		return "已手动指定名称，修改仓库地址不会覆盖它", ""
	}
	return "自动取自仓库名，手动修改后锁定", ""
}

func formatDurationMS(ms int64) string {
	if ms <= 0 {
		return "—"
	}
	d := time.Duration(ms) * time.Millisecond
	if d < time.Second {
		return fmt.Sprintf("%d ms", ms)
	}
	return fmt.Sprintf("%.1f s", d.Seconds())
}

func formatHistoryTime(iso string) string {
	if strings.TrimSpace(iso) == "" {
		return "—"
	}
	if t, err := time.Parse(time.RFC3339, iso); err == nil {
		return t.Local().Format("01-02 15:04")
	}
	return iso
}

func formatPublishedAt(iso string) string {
	if t, err := time.Parse(time.RFC3339, iso); err == nil {
		return t.Local().Format("2006-01-02")
	}
	return "—"
}
