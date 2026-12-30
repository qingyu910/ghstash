//go:build vivahead

package ui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	appsvc "github.com/qingyu910/ghstash/internal/app"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/vivaui/viva/app"
	"github.com/vivaui/viva/headless"
	"github.com/vivaui/viva/ui"
	"github.com/vivaui/viva/ui/desktop"
)

func pumpFrames(s *headless.Session, n int) {
	// 每帧推进动画时钟（共 n*100ms），让 Modal / Menu 入场滑移与淡入过渡逐帧推进到完全不透明落定
	if n < 8 {
		n = 8
	}
	for i := 0; i < n; i++ {
		_ = s.Driver().Advance(100 * time.Millisecond)
		_ = s.Driver().Pump()
		_ = s.Driver().Paint()
	}
}

func waitDelivery(s *headless.Session, timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_ = s.Driver().Pump()
		_ = s.Driver().Paint()
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

type hlScenario struct {
	name     string
	shotSlug string
	setup    func(s *headless.Session, m *Model, mb *mockBackend)
}

func buildHeadlessScenarios() []hlScenario {
	return []hlScenario{
		{name: "列表视图_展开详情", shotSlug: "01-list-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.viewMode = "list"
			m.renderedViewMode = "list"
			m.detailExpanded = true
			m.selectedID = "a-upd"
			m.refreshSnapshots()
		}},
		{name: "网格视图_默认收起详情", shotSlug: "02-grid-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.viewMode = "grid"
			m.renderedViewMode = "grid"
			m.detailExpanded = false
			m.selectedID = "a-upd"
			m.refreshSnapshots()
		}},
		{name: "网格视图_展开详情", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.viewMode = "grid"
			m.renderedViewMode = "grid"
			m.detailExpanded = true
			m.selectedID = "a-upd"
			m.refreshSnapshots()
		}},
		{name: "列表视图_选中检查失败带错误建议", shotSlug: "03-list-detail-error-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.viewMode = "list"
			m.renderedViewMode = "list"
			m.detailExpanded = true
			m.selectedID = "f-fail"
			m.refreshSnapshots()
		}},
		{name: "全局多条横幅优先级折叠", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			mb.tools[0].Ready = false
			mb.tools[0].ExePath = ""
			mb.tools[0].CheckedAtText = "21:06:00"
			mb.cfgBanner = `config.toml: 第 18 行：expected '=' after key`
			m.rateLimitArmed = true
			m.initSummary.RecoveryNotes = []string{"检测到上次更新中断，已自动恢复原有目录：D:\\Apps\\Pot"}
			m.refreshSnapshots()
		}},
		{name: "7z缺失与解析错误横幅展开", shotSlug: "04-banners-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			mb.tools[0].Ready = false
			mb.tools[0].CheckedAtText = "21:06:00"
			mb.cfgBanner = `config.toml: 第 18 行：expected '=' after key`
			m.rateLimitArmed = true
			m.refreshSnapshots()
		}},
		{name: "空软件条目引导态", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			mb.views = nil
			m.refreshSnapshots()
		}},
		{name: "搜索筛选无匹配空态", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.search = "不存在的软件xyz"
			m.rebuildFiltered()
		}},
		{name: "行更多菜单打开态", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			p := m.menuPtrForApp("a-upd")
			*p = true
		}},
		{name: "任务与日志页_有活动任务与错误详情", shotSlug: "07-tasks-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.doSwitchTab(tabTasks)
			m.selectedHistoryID = "h1"
			m.refreshHistoryOnly()
		}},
		{name: "任务与日志页_仅安装更新筛选", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.doSwitchTab(tabTasks)
			m.historyFilter = "change"
			m.refreshHistoryOnly()
		}},
		{name: "设置页_默认系统代理", shotSlug: "08-settings-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.doSwitchTab(tabSettings)
		}},
		{name: "设置页_自定义代理展开_连接探测结果与工具警告", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.doSwitchTab(tabSettings)
			m.settingsForm.ProxyMode = domain.ProxyCustom
			m.settingsForm.ProxyURL = "http://127.0.0.1:7890"
			m.probeRunning = m.svc.TestConnectionFormAsync(m.settingsForm)
			_ = waitDelivery(s, 2*time.Second, func() bool { return m.probeReport != nil && !m.probeRunning })
			mb.tools[0].Ready = false
			mb.tools[0].Problem = "缺少同目录 7z.dll"
			m.refreshSnapshots()
			pumpFrames(s, 4)
			if m.settingsScroll != nil {
				m.settingsScroll.ScrollTo(180)
			}
		}},
		{name: "设置页_滚到底部存储卡片", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.doSwitchTab(tabSettings)
			pumpFrames(s, 2)
			if m.settingsScroll != nil {
				m.settingsScroll.ScrollTo(2000)
			}
		}},
		{name: "添加软件弹窗_基础", shotSlug: "modal-add-basic-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.openAppForm("", false, false)
		}},
		{name: "添加软件弹窗_高级选项展开_唯一匹配", shotSlug: "modal-add-adv-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.openAppForm("", true, false)
			m.formDraft.Repo = "https://github.com/BurntSushi/ripgrep"
			m.formDraft.Name = "ripgrep"
			m.formDraft.IncludeKeywordsText = "portable, x64|amd64"
			m.matchDone = true
			m.matchRes = appsvc.MatchPreviewResult{
				OK: true, Tag: "16.0.0", SelectedName: "ripgrep-16.0.0-x86_64-pc-windows-msvc.zip", SelectedSize: 1780000, HasDigest: true,
				Message: "唯一命中该资源", ExcludedSummary: "其他平台/包管理格式 12 个、更新元数据 2 个",
			}
		}},
		{name: "添加软件弹窗_多候选同分与外部冲突错误", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.openAppForm("", true, false)
			m.formDraft.Repo = "https://github.com/acme/tool"
			m.formDraft.Name = "中文名称测试ToolPro"
			m.formDraft.NameLocked = true
			m.matchDone = true
			m.matchRes = appsvc.MatchPreviewResult{
				Status: "ambiguous",
				Candidates: []appsvc.PreviewCandidate{
					{Name: "tool_2.4.0_windows_x64_portable_full_runtime_edition.zip", Size: 48200000},
					{Name: "tool_2.4.0_windows_x64_standard_full_runtime_edition.zip", Size: 96500000},
				},
			}
			m.formErr = "外部冲突提示：config.toml 在编辑期间被外部修改（baseHash mismatch after external write）"
			m.formConflict = true
		}},
		{name: "编辑软件弹窗_已锁定名称", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.openAppForm("c-ok", false, false)
			m.formDraft.NameLocked = true
		}},
		{name: "添加软件弹窗_高级选项_单体EXE直通", shotSlug: "modal-add-direct-exe-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.openAppForm("", true, false)
			m.formDraft.Repo = "https://github.com/acme/green-tool"
			m.formDraft.Name = "green-tool"
			m.fPkgSel = domain.PkgExeOnly
			m.fExtSel = domain.ExtractorNone
			m.prevFPkgSel = domain.PkgExeOnly
			m.prevFExtSel = domain.ExtractorNone
			m.matchDone = true
			m.matchRes = appsvc.MatchPreviewResult{
				OK: true, Tag: "v2.1.0", SelectedName: "green-tool-2.1.0-windows-amd64.exe", SelectedSize: 13800000, HasDigest: true,
				Message:         "唯一命中该 EXE（单体直通：下载校验后不解包、不运行，直接复制为程序文件）",
				ExcludedSummary: "其他平台/包管理格式 4 个、包优先级不符 2 个",
			}
		}},
		{name: "改名三选一_初始确认禁用", shotSlug: "modal-rename-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.openAppForm("c-ok", false, false)
			m.formDraft.Name = "fzf-new-name"
			m.renameOldDir = mb.instDir["c-ok"]
			m.renameNewDir = `D:\Apps\fzf-new-name` + strings.Repeat("-long-sub-path", 4)
			m.renameModalOpen = true
			m.formModalOpen = false
		}},
		{name: "根目录确认树_总根带顶层忽略与文件标签", shotSlug: "modal-root-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			mb.rootPreviewFn = func(rootC, rel string, ignores []string, launch string) appsvc.RootPreview {
				items := []string{"Pot.exe", "pot.dll", "resources\\", "locales\\"}
				return appsvc.RootPreview{
					SelectedRel: ".", OK: true, MainExe: "Pot.exe", ValidExeCount: 1,
					TopLevelItems: items, Files: []appsvc.RootFileInfo{
						{Name: "Pot.exe", Size: 29800000, SizeText: "28.4 MB", Kind: "main", KindText: "主程序候选"},
						{Name: "pot.dll", Size: 4200000, SizeText: "4.2 MB", Kind: "dll", KindText: "动态库"},
						{Name: "install.log", Size: 6144, SizeText: "6.0 KB", Kind: "data", KindText: "文件"},
						{Name: "uninstall.exe", Size: 96000, SizeText: "93.8 KB", Kind: "uninstall", KindText: "卸载程序"},
						{Name: "MicrosoftEdgeWebView2Setup.exe", Size: 1800000, SizeText: "1.7 MB", Kind: "webview2", KindText: "运行库安装器"},
					}, TotalMB: 36.2, RootPattern: ".", ActiveIgnores: len(ignores), TargetDir: `D:\Apps\Pot`,
				}
			}
			m.openWaitModalForApp("d-wait", "root")
			m.rootSelectedRel = "."
			pumpFrames(s, 4)
			m.toggleRootNode("sub-a")
			_ = waitDelivery(s, 2*time.Second, func() bool {
				n := m.rootNodes["sub-a"]
				return n != nil && n.loaded
			})
		}},
		{name: "根目录确认树_选中子目录隐藏忽略清单", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.openWaitModalForApp("d-wait", "root")
			m.rootSelectedRel = "sub-a"
			m.rootPrevKey = ""
		}},
		{name: "运行占用弹窗_默认态", shotSlug: "modal-process-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			mb.sessions["a-upd"] = appsvc.SessionInfoView{
				AppID: "a-upd", AppName: "Pot", TaskID: "tp", Kind: appsvc.SessionKindProcess,
				Message: "检测到软件正在运行", TargetDir: `D:\Apps\Pot`,
				Processes: []appsvc.ProcessItemView{
					{Name: "Pot.exe", PID: 12480, Path: `D:\Apps\Pot\Pot.exe`},
					{Name: "Pot.exe", PID: 12512, Path: `D:\Apps\Pot\Pot.exe`},
					{Name: "crash-helper.exe", PID: 12804, Path: `D:\Apps\Pot\crash-helper.exe`},
				},
			}
			m.procAppID = "a-upd"
			m.procModalOpen = true
		}},
		{name: "运行占用_强制结束二次确认未勾选禁用", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			mb.sessions["a-upd"] = appsvc.SessionInfoView{
				AppID: "a-upd", AppName: "Pot", Kind: appsvc.SessionKindProcess,
				Processes: []appsvc.ProcessItemView{{Name: "Pot.exe", PID: 12480, Path: `D:\Apps\Pot\Pot.exe`}},
			}
			m.procAppID = "a-upd"
			m.procModalOpen = true
			m.procConfirmKill = true
			m.procKillAck = false
		}},
		{name: "非空目录冲突三选一", shotSlug: "modal-unmanaged-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			mb.sessions["b-new"] = appsvc.SessionInfoView{
				AppID: "b-new", AppName: "ripgrep", Kind: appsvc.SessionKindDirConf,
				NonEmptyDir: `D:\Apps\Notepad3`, NonEmptySummary: "共 128 个子项（118 个文件、10 个文件夹）",
				NonEmptyChildren: []string{"Notepad3.exe", "SciLexer.dll", "notepad3.ini", "plugins", "lang", "themes", "doc", "minipath", "Readme.txt", "LICENSE.txt"},
			}
			m.dirConfAppID = "b-new"
			m.dirConfModalOpen = true
		}},
		{name: "内层组件选择", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			mb.sessions["b-new"] = appsvc.SessionInfoView{
				AppID: "b-new", AppName: "ripgrep", Kind: appsvc.SessionKindPayload,
				PayloadReason: "安装包内包含多个可执行载荷，请选择软件本体组件：",
				Candidates: []appsvc.PayloadOptionView{
					{RelPath: "$PLUGINSDIR/app-64.7z", Name: "app-64.7z", SizeText: "62.1 MB"},
					{RelPath: "$TEMP/vc_redist.x64.exe", Name: "vc_redist.x64.exe", SizeText: "24.3 MB", IsRuntimeSetup: true},
				},
			}
			m.payloadAppID = "b-new"
			m.payloadRel = "$PLUGINSDIR/app-64.7z"
			m.payloadModalOpen = true
		}},
		{name: "卸载确认弹窗", shotSlug: "modal-uninstall-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.openUninstallModal("a-upd")
		}},
		{name: "卸载_仅移除条目确认态", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.openUninstallModal("a-upd")
			m.uninstallConfirmOnly = true
		}},
		{name: "回滚确认弹窗", shotSlug: "modal-rollback-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.openRollbackModal("a-upd")
		}},
		{name: "Release说明Markdown弹窗", shotSlug: "modal-release-dark", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.openReleaseModal("a-upd")
			m.relMD.Source = "# What's Changed\n\n- 改进 **Windows** 下的启动速度与资源加载稳定性\n- 修复多显示器 DPI 缩放时的窗口位置记忆问题\n\n### 安装说明\n\n`ghstash` 只提取应用文件，不运行安装程序。详见 [GitHub Release](https://github.com/pot-app/pot-desktop/releases)。\n\n```text\nPot.exe --version\n```"
		}},
		{name: "批量更新确认弹窗", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.updateAllModalOpen = true
		}},
		{name: "设置尚未保存确认弹窗", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.doSwitchTab(tabSettings)
			m.settingsDirty = true
			m.pendingTab = tabApps
			m.unsavedModalOpen = true
		}},
		{name: "关窗仍有任务三按钮确认弹窗", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.closeConfirmModalOpen = true
		}},
		{name: "浅色主题网格卡片", shotSlug: "09-grid-light", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.dark = false
			m.theme = BuildTheme(false)
			m.pal = makePalette(false)
			m.viewMode = "grid"
			m.renderedViewMode = "grid"
			m.detailExpanded = false
			m.selectedID = "a-upd"
			m.refreshSnapshots()
		}},
		{name: "浅色主题根目录确认树", shotSlug: "10-root-light", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.dark = false
			m.theme = BuildTheme(false)
			m.pal = makePalette(false)
			m.openWaitModalForApp("d-wait", "root")
		}},
		{name: "浅色主题设置页", setup: func(s *headless.Session, m *Model, mb *mockBackend) {
			m.dark = false
			m.theme = BuildTheme(false)
			m.pal = makePalette(false)
			m.doSwitchTab(tabSettings)
		}},
	}
}

// runOneHeadlessScenario 在当前进程内打开唯一一个离屏会话，跑一个场景的 layout/named 断言与可选截图。
func runOneHeadlessScenario(t *testing.T, dark bool, w, h int, sc hlScenario, shotPath string) {
	t.Helper()
	del := &app.Delivery{}
	inv := &app.Invalidator{}
	mb := newMockBackend()
	mb.addSampleViews(t)
	fm := NewModel(mb, del)
	fm.initDone = true
	fm.dark = dark
	fm.theme = BuildTheme(dark)
	fm.pal = makePalette(dark)
	fm.refreshSnapshots()

	sharedTheme := fm.theme
	viewFn := func() { fm.page() }
	cfg := desktop.Configure(ui.NewPage(ui.PageConfig{View: viewFn, Theme: &sharedTheme}), app.Config{
		Title: "GhStash", Width: w, Height: h,
		MinWidth: 920, MinHeight: 650,
		Delivery: del, Invalidator: inv,
		OnShortcut: fm.handleShortcut,
		OnKey:      fm.handleKey,
	})
	s, err := headless.Open(cfg, nil, headless.Options{Scale: 1})
	if err != nil {
		t.Fatalf("headless.Open: %v", err)
	}
	defer s.Close()

	sc.setup(s, fm, mb)
	sharedTheme = fm.theme
	pumpFrames(s, 8)

	if wantTxt, isModal := modalWantTextByScenario[sc.name]; isModal {
		if !snapshotHasText(s.Snapshot(), wantTxt) {
			t.Fatalf("弹窗场景 %s 未在绘制快照中找到目标弹窗内容文本 %q（疑似弹窗未真实渲染而只测了背景页）", sc.name, wantTxt)
		}
	}

	if sc.name == "行更多菜单打开态" {
		// Viva v0.7.1 菜单内部滚动（scroll.Offset>0，菜单高度略超窗口剩余空间自动聚焦滚动）时，
		// paintItem 文字绘制比 Hit 矩形多减一次 scroll.Offset（实测 Text.Y=248 / Hit.Y=256），
		// 属框架内部菜单滚动坐标偏移 quirk（Viva 自身亦不对展开菜单跑 CheckLayout）。
		// 此处精确豁免菜单项文本的 LayoutSpill，其余 overlap/offscreen/clipped/collide 及非菜单 spill 仍要求 0 问题。
		allowedMenuLabels := map[string]bool{}
		for _, e := range appsvc.BuildAppMenuItems(menusItemForScenario(fm)) {
			if !e.Sep {
				allowedMenuLabels[e.Label] = true
			}
		}
		var realProbs []headless.LayoutProblem
		for _, prob := range headless.CheckLayout(s.Snapshot()) {
			if prob.Kind == headless.LayoutSpill && allowedMenuLabels[prob.Text] {
				continue
			}
			realProbs = append(realProbs, prob)
		}
		if len(realProbs) > 0 {
			t.Fatalf("菜单展开态存在非豁免布局问题 (%d): %+v", len(realProbs), realProbs)
		}
	} else if err := s.Expect("layout", "clean"); err != nil {
		t.Fatalf("layout clean 未通过 [%s %dx%d]: %v", sc.name, w, h, err)
	}
	if err := s.Expect("named"); err != nil {
		t.Fatalf("expect named 未通过 [%s %dx%d]: %v", sc.name, w, h, err)
	}
	if shotPath != "" {
		_ = s.Driver().Paint()
		if err := s.Screenshot(filepath.ToSlash(shotPath)); err != nil {
			t.Fatalf("截图失败 %s: %v", shotPath, err)
		}
	}
}

func headlessAllCases() []struct {
	dark bool
	w, h int
	sc   hlScenario
} {
	sizes := []struct{ w, h int }{{920, 650}, {1120, 720}, {1600, 900}}
	scenarios := buildHeadlessScenarios()
	var out []struct {
		dark bool
		w, h int
		sc   hlScenario
	}
	for _, dark := range []bool{true, false} {
		for _, sz := range sizes {
			for _, sc := range scenarios {
				out = append(out, struct {
					dark bool
					w, h int
					sc   hlScenario
				}{dark: dark, w: sz.w, h: sz.h, sc: sc})
			}
		}
	}
	return out
}

// TestHeadlessSingleCase 子进程入口（由 TestHeadlessLayoutMatrix 经环境变量指定用例编号拉起）。
func TestHeadlessSingleCase(t *testing.T) {
	idxStr := os.Getenv("GHSTASH_HC_CASE")
	if idxStr == "" {
		t.Skip("由 TestHeadlessLayoutMatrix 子进程调度")
	}
	idx, err := strconv.Atoi(idxStr)
	if err != nil {
		t.Fatal(err)
	}
	cases := headlessAllCases()
	if idx < 0 || idx >= len(cases) {
		t.Fatalf("用例编号越界: %d / %d", idx, len(cases))
	}
	c := cases[idx]
	shotPath := ""
	if sp := os.Getenv("GHSTASH_HC_SHOT"); sp != "" {
		shotPath = sp
	}
	runOneHeadlessScenario(t, c.dark, c.w, c.h, c.sc, shotPath)
}

// TestHeadlessLayoutMatrix 用独立子进程隔离运行全部 216 个「场景 × 尺寸 × 主题」组合（4 路并发，超时可控）。
func TestHeadlessLayoutMatrix(t *testing.T) {
	if os.Getenv("GHSTASH_HC_CASE") != "" {
		t.Skip("子用例进程内不重复调度")
	}
	shotDir := os.Getenv("GHSTASH_UI_SHOT_DIR")
	if shotDir != "" {
		_ = os.MkdirAll(shotDir, 0o755)
	}
	cases := headlessAllCases()
	exePath, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}

	type result struct {
		idx int
		out string
		err error
	}
	jobs := make(chan int)
	results := make(chan result, len(cases))
	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				c := cases[idx]
				ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
				cmd := exec.CommandContext(ctx, exePath, "-test.run=^TestHeadlessSingleCase$", "-test.v", "-test.timeout=80s")
				env := append(os.Environ(), fmt.Sprintf("GHSTASH_HC_CASE=%d", idx))
				if shotDir != "" && c.sc.shotSlug != "" {
					darkTag := "-dark"
					if !c.dark {
						darkTag = "-light"
					}
					// 默认尺寸主图 + 最小宽/宽屏代表图
					baseSlug := strings.ReplaceAll(c.sc.shotSlug, "-dark", "")
					baseSlug = strings.ReplaceAll(baseSlug, "-light", "")
					saveIt := (c.dark && c.w == 1120 && strings.HasSuffix(c.sc.shotSlug, "-dark")) ||
						(!c.dark && c.w == 1120 && strings.HasSuffix(c.sc.shotSlug, "-light")) ||
						(c.dark && c.w == 920 && (c.sc.shotSlug == "01-list-dark" || c.sc.shotSlug == "modal-root-dark")) ||
						(c.dark && c.w == 1600 && c.sc.shotSlug == "02-grid-dark")
					_ = darkTag
					if saveIt {
						fn := baseSlug + ".png"
						if !c.dark {
							fn = baseSlug + "-light.png"
						}
						if c.dark && c.w == 920 {
							fn = strings.TrimSuffix(baseSlug, "") + "-min920.png"
						} else if c.dark && c.w == 1600 {
							fn = baseSlug + "-wide1600.png"
						}
						env = append(env, "GHSTASH_HC_SHOT="+filepath.ToSlash(filepath.Join(shotDir, fn)))
					}
				}
				cmd.Env = env
				b, rerr := cmd.CombinedOutput()
				cancel()
				results <- result{idx: idx, out: string(b), err: rerr}
			}
		}()
	}
	go func() {
		for i := range cases {
			jobs <- i
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()

	failCount := 0
	for r := range results {
		if r.err != nil {
			failCount++
			t.Errorf("用例 #%d 失败 (%v):\n%s", r.idx, r.err, r.out)
		}
	}
	if failCount > 0 {
		t.Fatalf("共 %d / %d 个离屏场景未通过", failCount, len(cases))
	}
	t.Logf("全部 %d 个离屏布局与无障碍命名场景全部通过", len(cases))
}

func menusItemForScenario(m *Model) appsvc.AppViewItem {
	if v, ok := m.svc.AppViewByID("a-upd"); ok {
		return v
	}
	return appsvc.AppViewItem{}
}

// 弹窗场景对应的必现弹窗内容文本（防止弹窗未真实渲染却拿背景页通过 layout 断言的假阳性）。
var modalWantTextByScenario = map[string]string{
	"添加软件弹窗_基础":           "仅保存",
	"添加软件弹窗_高级选项展开_唯一匹配":  "仅保存",
	"添加软件弹窗_多候选同分与外部冲突错误": "仅保存",
	"编辑软件弹窗_已锁定名称":        "仅保存",
	"添加软件弹窗_高级选项_单体EXE直通": "单体 EXE 直通：只匹配",
	"改名三选一_初始确认禁用":        "返回编辑",
	"根目录确认树_总根带顶层忽略与文件标签": "确认根目录并安装",
	"根目录确认树_选中子目录隐藏忽略清单":  "确认根目录并安装",
	"运行占用弹窗_默认态":          "重新检测并继续",
	"运行占用_强制结束二次确认未勾选禁用":  "确认结束进程并继续",
	"非空目录冲突三选一":           "请选择处理方式",
	"内层组件选择":              "确认选择并继续",
	"卸载确认弹窗":              "移入回收站并移除条目",
	"卸载_仅移除条目确认态":         "确定移除条目（保留文件）",
	"回滚确认弹窗":              "确认回滚到 1.1.0",
	"Release说明Markdown弹窗": "打开 GitHub Release",
	"批量更新确认弹窗":            "开始更新 1 项",
	"设置尚未保存确认弹窗":          "保存更改",
	"关窗仍有任务三按钮确认弹窗":       "最小化到托盘继续",
}

func snapshotHasText(snap app.Snapshot, want string) bool {
	for _, t := range snap.Texts {
		if strings.Contains(t.Value, want) {
			return true
		}
	}
	return false
}
