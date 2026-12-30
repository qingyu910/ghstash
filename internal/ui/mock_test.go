package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	appsvc "github.com/qingyu910/ghstash/internal/app"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/install"
	"github.com/qingyu910/ghstash/internal/netx"
)

// mockBackend 是 Backend 的纯内存实现：不碰真实磁盘配置、不发网络请求、不启外部进程，
// 完整记录 UI 发起的写/取消/决策调用供断言。
type mockBackend struct {
	mu sync.Mutex

	cb appsvc.ServiceCallbacks

	views      []appsvc.AppViewItem
	entries    map[string]domain.AppEntry
	instDir    map[string]string // appID → installed_dir（用于 NeedsRenameDecision）
	settings   domain.Settings
	form       appsvc.SettingsForm
	tasks      []appsvc.TaskCardInfo
	sessions   map[string]appsvc.SessionInfoView
	tools      []appsvc.ToolStatusView
	uiSt       domain.UIState
	history    []domain.HistoryEntry
	cfgBanner  string
	appsBanner string

	// 调用记录
	startInstallCalls []string
	rollbackCalls     []string
	uninstallCalls    []string // "true:id" / "false:id"
	launchCalls       []string
	cancelTaskIDs     []string
	cancelForAppIDs   []string
	saveAppCalls      int
	lastSavedIn       appsvc.AppFormInput
	lastSavedOpts     appsvc.SaveAppFormOptions
	saveAppErr        error
	saveSettingsCalls int
	saveSettingsOpts  []appsvc.SettingsSaveOptions
	settingsErr       error
	clearTokenCalls   int
	cleanupCalls      int
	removeCalls       []string
	copiedTexts       []string

	decisions map[string][]appsvc.WaitDecision

	childrenByRel map[string][]appsvc.TreeChildInfo
	rootPreviewFn func(rootC, rel string, ignores []string, launch string) appsvc.RootPreview

	matchRes  appsvc.MatchPreviewResult
	matchErr  error
	matchHook chan struct{}
}

func newMockBackend() *mockBackend {
	return &mockBackend{
		entries:       make(map[string]domain.AppEntry),
		instDir:       make(map[string]string),
		sessions:      make(map[string]appsvc.SessionInfoView),
		decisions:     make(map[string][]appsvc.WaitDecision),
		childrenByRel: make(map[string][]appsvc.TreeChildInfo),
		settings:      domain.DefaultSettings(),
		uiSt:          domain.UIState{MainViewMode: "list", Theme: "dark"},
		form: appsvc.SettingsForm{
			DefaultInstallRoot: `D:\Apps`, MaxParallelInstalls: 2, PackagePreference: "archive_first",
			AutoCarryUserChanges: true, KeepBackup: true, ProxyMode: "system", LogRetentionDays: 30,
		},
		tools: []appsvc.ToolStatusView{
			{ID: "7z", Name: "7z（7-Zip）", RequiredLabel: "核心必需", Role: "zip / 7z / NSIS / MSI", Ready: true, Found: true, ExePath: `D:\Tools\7z\7z.exe`, Version: "26.03", CapSummary: "Nsis / zip / 7z", SourceLabel: "PATH", CheckedAtText: "21:05:00"},
			{ID: "innounp", Name: "innounp", RequiredLabel: "Inno 包需要", Role: "Inno 解包", Ready: true, Found: true, ExePath: `D:\Tools\innounp\innounp.exe`, Version: "2.72", SourceLabel: "Scoop", CheckedAtText: "21:05:00"},
			{ID: "dark", Name: "dark（WiX）", RequiredLabel: "WiX 包需要", Role: "WiX Burn 解包", Ready: true, Found: true, ExePath: `D:\Tools\dark\dark.exe`, Version: "3.14", SourceLabel: "Scoop", CheckedAtText: "21:05:00"},
		},
		rootPreviewFn: defaultMockRootPreview,
	}
}

func defaultMockRootPreview(rootC, rel string, ignores []string, launch string) appsvc.RootPreview {
	sel := rel
	if sel == "" {
		sel = "."
	}
	items := []string{"Pot.exe", "resources\\", "pot.dll"}
	if sel != "." {
		items = []string{"Tool.exe", "app.asar"}
	} else {
		skip := map[string]bool{}
		for _, ig := range ignores {
			skip[ig] = true
		}
		var kept []string
		for _, k := range []string{"Pot.exe", "pot.dll"} {
			if !skip[k] {
				kept = append(kept, k)
			}
		}
		if !skip["resources"] {
			kept = append(kept, "resources\\")
		}
		items = kept
	}
	ok := len(items) > 0
	return appsvc.RootPreview{
		SelectedRel: sel, OK: ok, MainExe: map[bool]string{true: "Pot.exe", false: "Tool.exe"}[sel == "."],
		ValidExeCount: map[bool]int{true: 1, false: 1}[ok],
		TopLevelItems: items,
		Files: []appsvc.RootFileInfo{
			{Name: "Pot.exe", Size: 1024, SizeText: "28.4 MB", Kind: "main", KindText: "主程序候选"},
			{Name: "pot.dll", Size: 512, SizeText: "4.2 MB", Kind: "dll", KindText: "动态库"},
			{Name: "uninstall.exe", Size: 99, SizeText: "94 KB", Kind: "uninstall", KindText: "卸载程序"},
		},
		TotalMB: 32.6, RootPattern: map[bool]string{true: ".", false: "Tool-*"}[sel == "."],
		ActiveIgnores: len(ignores), PayloadRule: "", TargetDir: `D:\Apps\Pot`,
	}
}

func (m *mockBackend) addSampleViews(t *testing.T) {
	settings := m.settings
	mk := func(id, name, repo, st string) (domain.AppEntry, domain.InstallState, domain.CheckState) {
		a := domain.AppEntry{ID: id, Name: name, Repo: repo, Arch: "auto", Extractor: "auto"}
		ins := domain.InstallState{}
		chk := domain.CheckState{CheckState: st, LatestTag: "1.2.3"}
		m.entries[id] = a
		return a, ins, chk
	}
	push := func(v appsvc.AppViewItem) { m.views = append(m.views, v) }

	a, _, chk := mk("a-upd", "Pot", "pot-app/pot-desktop", domain.StUpdateAvailable)
	potDir := filepath.Join(t.TempDir(), "Pot")
	_ = os.MkdirAll(potDir, 0o755)
	_ = os.WriteFile(filepath.Join(potDir, "Pot.exe"), []byte("exe"), 0o644)
	ins := domain.InstallState{InstalledDir: potDir, InstalledTag: "1.2.0", InstalledMainExe: "Pot.exe", LastBackupDir: `D:\Apps\.ghstash-backup-a-upd`, BackupTag: "1.1.0", InstalledDigest: "sha256:abc"}
	m.instDir["a-upd"] = ins.InstalledDir
	push(appsvc.ComputeAppView(a, ins, domain.CheckState{CheckState: domain.StUpdateAvailable, LatestTag: "1.2.3", SelectedAsset: &domain.AssetSummary{Name: "pot_1.2.3_x64-setup.exe", Size: 32 << 20}}, settings, nil, nil, true))

	a2, ins2, chk2 := mk("b-new", "ripgrep", "BurntSushi/ripgrep", domain.StNotInstalled)
	push(appsvc.ComputeAppView(a2, ins2, domain.CheckState{CheckState: domain.StNotInstalled, LatestTag: "14.1.1"}, settings, nil, nil, true))

	a3, ins3, _ := mk("c-ok", "fzf", "junegunn/fzf", domain.StUpToDate)
	fzfDir := filepath.Join(t.TempDir(), "fzf")
	_ = os.MkdirAll(fzfDir, 0o755)
	_ = os.WriteFile(filepath.Join(fzfDir, "fzf.exe"), []byte("exe"), 0o644)
	ins3.InstalledDir = fzfDir
	ins3.InstalledTag = "0.70.0"
	ins3.InstalledMainExe = "fzf.exe"
	ins3.InstalledDigest = "sha256:abc"
	m.instDir["c-ok"] = ins3.InstalledDir
	push(appsvc.ComputeAppView(a3, ins3, domain.CheckState{CheckState: domain.StUpToDate, LatestTag: "0.70.0", SelectedAsset: &domain.AssetSummary{Name: "fzf.zip", Size: 2 << 20}}, settings, nil, nil, true))
	_ = chk
	_ = chk2

	a4 := domain.AppEntry{ID: "d-wait", Name: "draw.io", Repo: "jgraph/drawio-desktop", Arch: "auto", Extractor: "auto"}
	m.entries["d-wait"] = a4
	wt := installTaskSnap("t-wait", "d-wait", install.TaskStatusWaiting, install.WaitKindRoot)
	wt.Stage = "resolve_root"
	drawDir := filepath.Join(t.TempDir(), "draw.io")
	_ = os.MkdirAll(drawDir, 0o755)
	ins4 := domain.InstallState{InstalledDir: drawDir, InstalledTag: "33.0.8"}
	m.instDir["d-wait"] = ins4.InstalledDir
	push(appsvc.ComputeAppView(a4, ins4, domain.CheckState{LatestTag: "33.0.9"}, settings, &wt, nil, true))
	m.sessions["d-wait"] = appsvc.SessionInfoView{
		AppID: "d-wait", AppName: "draw.io", RepoLabel: "jgraph/drawio-desktop", TaskID: "t-wait", Kind: appsvc.SessionKindRoot,
		RootC: `C:\Temp\ghstash-extract-demo`, PkgTitle: "Electron NSIS 安装包（已解包）", NeedRootReason: "请确认作为程序根目录的文件夹",
		SuggestedRel: ".", SuggestedIgnores: []string{"$PLUGINSDIR"}, PayloadRule: "", TargetDir: `D:\Apps\draw.io`,
		TopEntries: []appsvc.TopEntryView{{Name: "$PLUGINSDIR", IsDir: true}, {Name: "resources", IsDir: true}, {Name: "draw.io.exe", IsDir: false}},
	}
	m.tasks = append(m.tasks, appsvc.TaskCardInfo{TaskID: "t-wait", AppID: "d-wait", AppName: "draw.io", Kind: "update", Status: "waiting_user", WaitKind: "root", StatusText: "等待确认根目录", Title: "draw.io · 更新 33.0.8 → 33.0.9", Message: "等待确认程序根目录", CanCancel: true, Percent: -1})

	a5 := domain.AppEntry{ID: "e-run", Name: "clash-verge", Repo: "clash-verge-rev/clash-verge-rev", Arch: "auto"}
	m.entries["e-run"] = a5
	rt := installTaskSnap("t-run", "e-run", "running", "")
	rt.Stage = "download"
	rt.Percent = 62
	push(appsvc.ComputeAppView(a5, domain.InstallState{}, domain.CheckState{LatestTag: "2.4.3"}, settings, &rt, &appsvc.TaskProgressInfo{Percent: 62, Stage: "download", BytesDone: 19 << 20, BytesTotal: 31 << 20, SpeedBPS: 3.1 * (1 << 20)}, true))
	m.tasks = append(m.tasks, appsvc.TaskCardInfo{TaskID: "t-run", AppID: "e-run", AppName: "clash-verge", Kind: "update", Status: "running", Stage: "download", StageIndex: 0, StatusText: "执行中", Title: "clash-verge · 更新 2.4.2 → 2.4.3", CanCancel: true, Percent: 62, BytesDone: 19 << 20, BytesTotal: 31 << 20, SpeedBPS: 3.1 * (1 << 20), Message: "正在下载"})

	a6 := domain.AppEntry{ID: "f-fail", Name: "helix", Repo: "helix-editor/helix", Arch: "auto"}
	m.entries["f-fail"] = a6
	ins6 := domain.InstallState{InstalledDir: `D:\Apps\helix`, InstalledTag: "25.01"}
	m.instDir["f-fail"] = ins6.InstalledDir
	push(appsvc.ComputeAppView(a6, ins6, domain.CheckState{CheckState: domain.StCheckFailed, CheckErrorCode: domain.ErrProxyTimeout, CheckErrorMessage: "连接系统代理 127.0.0.1:7890 超时（30 秒）"}, settings, nil, nil, true))

	// 一个超长名称与 200 字符超长路径项，压力测试省略号布局
	longPath := `D:\Apps\` + strings.Repeat("VeryLongDirectorySegmentForLayoutStressTest-", 5) + `End`
	a7 := domain.AppEntry{ID: "g-long", Name: "超长软件名称用于验证列表与卡片省略号显示效果的桌面工具合集 Professional Edition 2026", Repo: "some-very-long-organization-name/and-an-extremely-long-repository-name-for-testing", Arch: "auto"}
	m.entries["g-long"] = a7
	ins7 := domain.InstallState{InstalledDir: potDirForLong(m, t), InstalledTag: "1.0.0", InstalledMainExe: "Pot.exe"}
	lv := appsvc.ComputeAppView(a7, ins7, domain.CheckState{CheckState: domain.StUpToDate, LatestTag: "1.0.0"}, settings, nil, nil, true)
	lv.InstallDir = longPath
	push(lv)

	m.history = []domain.HistoryEntry{
		{ID: "h1", Time: time.Now().Add(-time.Minute).Format(time.RFC3339), AppID: "f-fail", AppName: "helix", Action: "check", Result: "fail", Message: "连接系统代理超时", ErrorCode: domain.ErrProxyTimeout, Stage: "check_release", DurationMS: 30012, TaskLog: "21:02:01 INFO check start\n21:02:31 ERROR E_PROXY_TIMEOUT dial tcp timeout"},
		{ID: "h2", Time: time.Now().Add(-10 * time.Minute).Format(time.RFC3339), AppID: "c-ok", AppName: "fzf", Action: "update", Result: "ok", Message: "更新完成 · 版本 0.70.0", DurationMS: 6400, TaskLog: "21:00:01 INFO download done sha256 verified\n21:00:05 INFO install ok"},
		{ID: "h3", Time: time.Now().Add(-20 * time.Minute).Format(time.RFC3339), AppID: "a-upd", AppName: "Pot", Action: "install", Result: "cancel", Message: "任务已取消", DurationMS: 1200, TaskLog: "20:59:00 INFO canceled"},
	}
}

func potDirForLong(m *mockBackend, t *testing.T) string {
	d := filepath.Join(t.TempDir(), "LongApp")
	_ = os.MkdirAll(d, 0o755)
	_ = os.WriteFile(filepath.Join(d, "Pot.exe"), []byte("exe"), 0o644)
	return d
}

func installTaskSnap(id, appID, status, waitKind string) install.TaskSnapshot {
	return install.TaskSnapshot{
		TaskID: id, AppID: appID, Kind: "update", Stage: "download", Status: status,
		WaitKind: waitKind, CanCancel: true, Message: "正在处理",
	}
}

var _ Backend = (*mockBackend)(nil)

// ---- Backend 实现 ----

func (m *mockBackend) SetCallbacks(cb appsvc.ServiceCallbacks) { m.cb = cb }
func (m *mockBackend) Initialize(ctx context.Context) (appsvc.InitSummary, error) {
	return appsvc.InitSummary{}, nil
}
func (m *mockBackend) StartConfigWatch() error        { return nil }
func (m *mockBackend) Shutdown(timeout time.Duration) {}
func (m *mockBackend) WatchNote() string              { return "" }

func (m *mockBackend) SnapshotApps() []appsvc.AppViewItem {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]appsvc.AppViewItem(nil), m.views...)
}
func (m *mockBackend) AppViewByID(appID string) (appsvc.AppViewItem, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, v := range m.views {
		if v.ID == appID {
			return v, true
		}
	}
	return appsvc.AppViewItem{}, false
}
func (m *mockBackend) AppByID(appID string) (domain.AppEntry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.entries[appID]
	return a, ok
}
func (m *mockBackend) ActiveTaskCards() []appsvc.TaskCardInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]appsvc.TaskCardInfo(nil), m.tasks...)
}
func (m *mockBackend) CurrentSettings() domain.Settings { return m.settings }
func (m *mockBackend) ToolStatusViews() []appsvc.ToolStatusView {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]appsvc.ToolStatusView(nil), m.tools...)
}
func (m *mockBackend) StorageSummary() appsvc.StorageInfo {
	return appsvc.StorageInfo{DataDir: `D:\Tools\ghstash\data`, ConfigSize: 1843, AppsSize: 12700, StateSize: 39400, BaselineCount: 4, BaselineBytes: 221000, CacheBytes: 44600000}
}
func (m *mockBackend) UIState() domain.UIState             { return m.uiSt }
func (m *mockBackend) SaveUIState(st domain.UIState) error { m.uiSt = st; return nil }
func (m *mockBackend) SevenZipReady() bool {
	for _, t := range m.tools {
		if t.ID == "7z" {
			return t.Ready
		}
	}
	return true
}
func (m *mockBackend) NetworkStatusLabel() (string, string) {
	return "跟随系统代理 · GitHub 可用 · 额度 58/60", "success"
}
func (m *mockBackend) ExternalConfigBanners() (string, string) { return m.cfgBanner, m.appsBanner }
func (m *mockBackend) CheckAllStatus() appsvc.CheckAllSnapshot { return appsvc.CheckAllSnapshot{} }
func (m *mockBackend) HistoryFiltered(kind string) []domain.HistoryEntry {
	var out []domain.HistoryEntry
	for _, h := range m.history {
		if kind == "fail" && h.Result == "ok" {
			continue
		}
		if kind == "change" && h.Action == "check" {
			continue
		}
		out = append(out, h)
	}
	return out
}
func (m *mockBackend) TaskLogTail(taskID string) string {
	for _, t := range m.tasks {
		if t.TaskID == taskID {
			return "21:10:01 INFO task running stage=" + t.Stage + "\n21:10:05 INFO progress"
		}
	}
	return "no task log"
}
func (m *mockBackend) HistoryLog(h domain.HistoryEntry) string { return h.TaskLog }
func (m *mockBackend) DiagnosticsText(h *domain.HistoryEntry, taskID string) string {
	return "ghstash 诊断信息（已脱敏）\n代理模式：system\n日志尾部：已脱敏内容"
}
func (m *mockBackend) CandidateDetailText(appID string) string {
	return "当前状态：need_rule\n候选附件列表：\n  • app-portable.zip\n  • app-full.zip"
}

func (m *mockBackend) LaunchApp(appID string) error {
	m.launchCalls = append(m.launchCalls, appID)
	return nil
}
func (m *mockBackend) OpenInstallDir(appID string) error      { return nil }
func (m *mockBackend) OpenDataDir() error                     { return nil }
func (m *mockBackend) OpenLogsDir() error                     { return nil }
func (m *mockBackend) OpenConfigInNotepad(which string) error { return nil }
func (m *mockBackend) OpenRepoURL(appID string) error         { return nil }
func (m *mockBackend) OpenReleasePage(appID string) error     { return nil }
func (m *mockBackend) OpenExternalURL(u string) error         { return nil }
func (m *mockBackend) OpenWebView2Download() error            { return nil }
func (m *mockBackend) CopyText(text string) error {
	m.copiedTexts = append(m.copiedTexts, text)
	return nil
}
func (m *mockBackend) CheckAppAsync(appID string, manual bool) {}
func (m *mockBackend) RunCheckAllAsync(manual bool)            {}
func (m *mockBackend) CancelCheckAll()                         {}

func (m *mockBackend) StartInstallTask(appID, kind string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.startInstallCalls = append(m.startInstallCalls, kind+":"+appID)
	return "task-" + appID, nil
}
func (m *mockBackend) StartRollbackTask(appID string) (string, error) {
	m.rollbackCalls = append(m.rollbackCalls, appID)
	return "rb-" + appID, nil
}
func (m *mockBackend) StartUninstallTask(appID string, onlyEntry bool) (string, error) {
	m.uninstallCalls = append(m.uninstallCalls, fmt.Sprintf("%v:%s", onlyEntry, appID))
	return "un-" + appID, nil
}
func (m *mockBackend) CancelTask(taskID string) bool {
	m.cancelTaskIDs = append(m.cancelTaskIDs, taskID)
	return true
}
func (m *mockBackend) CancelTaskForApp(appID string) {
	m.mu.Lock()
	m.cancelForAppIDs = append(m.cancelForAppIDs, appID)
	// 取消该软件的任务卡（模拟 worker 取消后清理）
	var kept []appsvc.TaskCardInfo
	for _, t := range m.tasks {
		if t.AppID != appID {
			kept = append(kept, t)
		}
	}
	m.tasks = kept
	// 同步把该条目视图从 waiting/running 恢复为普通状态
	for i := range m.views {
		if m.views[i].ID == appID && (m.views[i].StatusKey == appsvc.VSWaitingRoot || m.views[i].StatusKey == appsvc.VSWaitingProcess || m.views[i].StatusKey == appsvc.VSRunning) {
			m.views[i].StatusKey = appsvc.VSNotInstalled
			m.views[i].StatusLabel = "未安装"
			m.views[i].StatusTone = "muted"
			m.views[i].PrimaryAction = "install"
			m.views[i].PrimaryLabel = "安装"
		}
	}
	m.mu.Unlock()
}
func (m *mockBackend) ActiveTaskIDForApp(appID string) string { return "" }

func (m *mockBackend) RemoveEntry(ctx context.Context, appID string) (appsvc.RemovedBackup, error) {
	m.removeCalls = append(m.removeCalls, appID)
	var bak appsvc.RemovedBackup
	for i, v := range m.views {
		if v.ID == appID {
			bak.Entry = m.entries[appID]
			bak.Index = i
			m.views = append(m.views[:i], m.views[i+1:]...)
			break
		}
	}
	delete(m.entries, appID)
	return bak, nil
}
func (m *mockBackend) RestoreRemovedApp(ctx context.Context, bak appsvc.RemovedBackup) error {
	m.entries[bak.Entry.ID] = bak.Entry
	v := appsvc.AppViewItem{ID: bak.Entry.ID, Name: bak.Entry.Name, StatusKey: appsvc.VSNotInstalled, StatusLabel: "未安装", PrimaryAction: "install", PrimaryLabel: "安装", PrimaryEnabled: true}
	m.views = append(m.views, v)
	return nil
}
func (m *mockBackend) CleanupCaches() (int64, error) {
	m.cleanupCalls++
	return 44600000, nil
}
func (m *mockBackend) ReloadExternalConfig() appsvc.ReloadReport { return appsvc.ReloadReport{} }

func (m *mockBackend) LoadSettingsForm() appsvc.SettingsForm {
	f := m.form
	f.TokenInput = ""
	f.ProxyPasswordInput = ""
	f.BaseHash = "hash-initial"
	return f
}
func (m *mockBackend) SaveSettingsForm(ctx context.Context, form appsvc.SettingsForm, opts appsvc.SettingsSaveOptions) (appsvc.SaveSettingsOutcome, error) {
	m.saveSettingsCalls++
	m.saveSettingsOpts = append(m.saveSettingsOpts, opts)
	if m.settingsErr != nil {
		err := m.settingsErr
		if !opts.Merge {
			return appsvc.SaveSettingsOutcome{}, err
		}
	}
	m.form = form
	m.settings.DefaultInstallRoot = form.DefaultInstallRoot
	m.settings.MaxParallelInstalls = form.MaxParallelInstalls
	m.settings.LogRetentionDays = form.LogRetentionDays
	m.settings.ProxyMode = form.ProxyMode
	return appsvc.SaveSettingsOutcome{TokenUpdated: form.TokenInput != ""}, nil
}
func (m *mockBackend) ClearGitHubToken(ctx context.Context) error   { m.clearTokenCalls++; return nil }
func (m *mockBackend) ClearProxyPassword(ctx context.Context) error { return nil }
func (m *mockBackend) HasToken() bool                               { return true }
func (m *mockBackend) HasProxyPassword() bool                       { return false }
func (m *mockBackend) TestConnectionFormAsync(form appsvc.SettingsForm) bool {
	cb := m.cb
	go func() {
		time.Sleep(10 * time.Millisecond)
		if cb.OnDiscrete != nil {
			cb.OnDiscrete(appsvc.ServiceEvent{
				Kind: appsvc.EvProbeDone,
				Extra: appsvc.ProbeReport{Results: [3]netx.ProbeResult{
					{Name: "代理链路", OK: true, LatencyMS: 22, Detail: "跟随系统代理"},
					{Name: "GitHub API 与配额", OK: true, LatencyMS: 146, Detail: "剩余额度 58/60 · ETag 缓存可用"},
					{Name: "附件 CDN TLS", OK: true, LatencyMS: 189, Detail: "证书校验通过，未下载文件"},
				}},
			})
		}
	}()
	return true
}
func (m *mockBackend) RefreshToolsAsync() {
	cb := m.cb
	go func() {
		time.Sleep(5 * time.Millisecond)
		if cb.OnDiscrete != nil {
			cb.OnDiscrete(appsvc.ServiceEvent{Kind: appsvc.EvToolsReady})
		}
	}()
}
func (m *mockBackend) AppsBaseHash() string { return "apps-hash-1" }
func (m *mockBackend) SaveAppForm(ctx context.Context, in appsvc.AppFormInput, opts appsvc.SaveAppFormOptions) (domain.AppEntry, error) {
	m.saveAppCalls++
	m.lastSavedIn = in
	m.lastSavedOpts = opts
	if m.saveAppErr != nil {
		return domain.AppEntry{}, m.saveAppErr
	}
	id := in.ID
	if id == "" {
		id = fmt.Sprintf("new-%d", m.saveAppCalls)
	}
	a := domain.AppEntry{
		ID: id, Name: in.Name, NameLocked: in.NameLocked, Repo: in.Repo,
		InstallRootOverride: in.InstallRootOverride, Arch: in.Arch, PackagePreference: in.PackagePreference,
		IncludePrerelease: in.IncludePrerelease, CarryUserChanges: in.CarryUserChanges, Extractor: in.Extractor,
		IncludeKeywords: splitCSV(in.IncludeKeywordsText), ExcludeKeywords: splitCSV(in.ExcludeKeywordsText),
		LaunchFile: in.LaunchFile, InjectPortableEnv: in.InjectPortableEnv,
		ShortcutStartMenu: in.ShortcutStartMenu, ShortcutDesktop: in.ShortcutDesktop, Note: in.Note,
	}
	m.entries[id] = a
	if opts.MoveFolder {
		m.instDir[id] = opts.MoveNewDir
	}
	// 更新或插入对应视图
	found := false
	for i := range m.views {
		if m.views[i].ID == id {
			m.views[i].Name = a.Name
			m.views[i].NameLocked = a.NameLocked
			m.views[i].RepoOwnerName = strings.TrimPrefix(in.Repo, "https://github.com/")
			m.views[i].InstallDir = filepath.Join(m.settings.DefaultInstallRoot, a.Name)
			found = true
			break
		}
	}
	if !found {
		m.views = append(m.views, appsvc.AppViewItem{ID: id, Name: a.Name, NameLocked: a.NameLocked, RepoOwnerName: strings.TrimPrefix(in.Repo, "https://github.com/"), InstallDir: filepath.Join(m.settings.DefaultInstallRoot, a.Name), StatusKey: appsvc.VSNotInstalled, StatusLabel: "未安装", StatusTone: "muted", VersionDisplay: "—", PrimaryAction: "install", PrimaryLabel: "安装", PrimaryPrimary: true, PrimaryEnabled: true})
	}
	return a, nil
}
func (m *mockBackend) NeedsRenameDecision(before domain.AppEntry, afterInput appsvc.AppFormInput) (bool, string) {
	oldDir := m.instDir[before.ID]
	if oldDir == "" {
		return false, ""
	}
	root := strings.TrimSpace(afterInput.InstallRootOverride)
	if root == "" {
		root = m.settings.DefaultInstallRoot
	}
	nm, err := domain.SanitizeDirName(afterInput.Name)
	if err != nil {
		nm = afterInput.Name
	}
	expected := filepath.Clean(filepath.Join(root, nm))
	if strings.EqualFold(expected, filepath.Clean(oldDir)) {
		return false, ""
	}
	return true, expected
}
func (m *mockBackend) MatchPreview(ctx context.Context, req appsvc.MatchPreviewRequest, forceFetch bool) (appsvc.MatchPreviewResult, error) {
	return m.matchRes, m.matchErr
}
func (m *mockBackend) ReleaseInfoForApp(appID string) appsvc.ReleaseInfoView {
	v, _ := m.AppViewByID(appID)
	return appsvc.ReleaseInfoView{
		AppID: appID, AppName: v.Name, RepoLabel: v.RepoOwnerName, Tag: "1.2.3",
		Body:       "## What's Changed\n\n- 改进 **Windows** 启动速度\n- 修复 DPI 缩放问题\n\n[项目主页](https://github.com/acme/tool)",
		BodyLoaded: true, HasUpdate: v.StatusKey == appsvc.VSUpdate, LatestURL: "https://github.com/acme/tool/releases/tag/1.2.3",
	}
}

func (m *mockBackend) SessionInfoForApp(appID string) (appsvc.SessionInfoView, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[appID]
	return s, ok
}
func (m *mockBackend) ResolveWait(appID string, dec appsvc.WaitDecision) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.decisions[appID] = append(m.decisions[appID], dec)
	if dec.Action == "cancel" {
		delete(m.sessions, appID)
	}
	return true
}
func (m *mockBackend) ListTreeChildren(rootC, rel string) ([]appsvc.TreeChildInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch := m.childrenByRel[rel]
	if ch == nil {
		// 默认给每个目录两个子目录以便懒加载展开测试
		return []appsvc.TreeChildInfo{
			{Name: "sub-a", Rel: joinRel(rel, "sub-a"), HasSubdirs: true, ItemCount: 3, ExeCount: 1},
			{Name: "sub-b", Rel: joinRel(rel, "sub-b"), HasSubdirs: false, ItemCount: 1, ExeCount: 0},
		}, nil
	}
	return ch, nil
}
func (m *mockBackend) ComputeRootSelectionPreview(ctx context.Context, rootC, selectedRel string, topIgnores []string, launchFile, appName, repoName, payloadRule, targetDir string) appsvc.RootPreview {
	fn := m.rootPreviewFn
	if fn == nil {
		fn = defaultMockRootPreview
	}
	out := fn(rootC, selectedRel, topIgnores, launchFile)
	if out.TargetDir == "" {
		out.TargetDir = targetDir
	}
	if out.PayloadRule == "" {
		out.PayloadRule = payloadRule
	}
	return out
}
func (m *mockBackend) PreviewUninstall(appID string) (appsvc.UninstallPreview, error) {
	return appsvc.UninstallPreview{
		AppID: appID, AppName: "Pot", TotalBytes: 380 << 20, TotalLabel: "380 MB",
		Items: []appsvc.UninstallItemView{
			{Kind: "install_dir", Label: "安装目录", Path: `D:\Apps\Pot`, Size: "186.4 MB"},
			{Kind: "backup", Label: "同级隐藏备份", Path: `D:\Apps\.ghstash-backup-a-upd`, Size: "178.1 MB"},
		},
	}, nil
}
func (m *mockBackend) PreviewRollback(appID string) (appsvc.RollbackPreview, error) {
	return appsvc.RollbackPreview{
		AppID: appID, AppName: "Pot", CurTag: "1.2.0", BackupTag: "1.1.0",
		BackupDir: `D:\Apps\.ghstash-backup-a-upd`, BackupSize: "178.1 MB", HasBackup: true,
	}, nil
}

func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	var out []string
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func joinRel(base, child string) string {
	if base == "." || base == "" {
		return child
	}
	return base + "/" + child
}
