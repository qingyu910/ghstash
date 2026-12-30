package ui

import (
	"context"
	"time"

	appsvc "github.com/qingyu910/ghstash/internal/app"
	"github.com/qingyu910/ghstash/internal/domain"
)

// Backend 是 Viva 视图层调用的应用服务契约（由 *appsvc.Service 实现；测试可注入 mock）。
// 规则（§3.1）：internal/ui 绝不直接 exec.Command、绝不直接写 config.toml / apps.json，
// 所有平台动作、配置写入、任务编排与本地预览都经由本接口完成。
type Backend interface {
	// 生命周期与回调
	SetCallbacks(cb appsvc.ServiceCallbacks)
	Initialize(ctx context.Context) (appsvc.InitSummary, error)
	StartConfigWatch() error
	Shutdown(timeout time.Duration)
	WatchNote() string

	// 只读快照与设置
	SnapshotApps() []appsvc.AppViewItem
	AppViewByID(appID string) (appsvc.AppViewItem, bool)
	AppByID(appID string) (domain.AppEntry, bool)
	ActiveTaskCards() []appsvc.TaskCardInfo
	CurrentSettings() domain.Settings
	ToolStatusViews() []appsvc.ToolStatusView
	StorageSummary() appsvc.StorageInfo
	UIState() domain.UIState
	SaveUIState(st domain.UIState) error
	SevenZipReady() bool
	NetworkStatusLabel() (string, string)
	ExternalConfigBanners() (cfgBanner, appsBanner string)
	CheckAllStatus() appsvc.CheckAllSnapshot
	HistoryFiltered(kind string) []domain.HistoryEntry
	TaskLogTail(taskID string) string
	HistoryLog(h domain.HistoryEntry) string
	DiagnosticsText(h *domain.HistoryEntry, taskID string) string
	CandidateDetailText(appID string) string

	// 动作与任务
	LaunchApp(appID string) error
	OpenInstallDir(appID string) error
	OpenDataDir() error
	OpenLogsDir() error
	OpenConfigInNotepad(which string) error
	OpenRepoURL(appID string) error
	OpenReleasePage(appID string) error
	OpenExternalURL(u string) error
	OpenWebView2Download() error
	CopyText(text string) error
	CheckAppAsync(appID string, manual bool)
	RunCheckAllAsync(manual bool)
	CancelCheckAll()
	StartInstallTask(appID, kind string) (string, error)
	StartRollbackTask(appID string) (string, error)
	StartUninstallTask(appID string, onlyEntry bool) (string, error)
	CancelTask(taskID string) bool
	CancelTaskForApp(appID string)
	ActiveTaskIDForApp(appID string) string
	RemoveEntry(ctx context.Context, appID string) (appsvc.RemovedBackup, error)
	RestoreRemovedApp(ctx context.Context, bak appsvc.RemovedBackup) error
	CleanupCaches() (int64, error)
	ReloadExternalConfig() appsvc.ReloadReport

	// 设置与条目表单
	LoadSettingsForm() appsvc.SettingsForm
	SaveSettingsForm(ctx context.Context, form appsvc.SettingsForm, opts appsvc.SettingsSaveOptions) (appsvc.SaveSettingsOutcome, error)
	ClearGitHubToken(ctx context.Context) error
	ClearProxyPassword(ctx context.Context) error
	HasToken() bool
	HasProxyPassword() bool
	TestConnectionFormAsync(form appsvc.SettingsForm) bool
	RefreshToolsAsync()
	AppsBaseHash() string
	SaveAppForm(ctx context.Context, in appsvc.AppFormInput, opts appsvc.SaveAppFormOptions) (domain.AppEntry, error)
	NeedsRenameDecision(before domain.AppEntry, afterInput appsvc.AppFormInput) (bool, string)
	MatchPreview(ctx context.Context, req appsvc.MatchPreviewRequest, forceFetch bool) (appsvc.MatchPreviewResult, error)
	ReleaseInfoForApp(appID string) appsvc.ReleaseInfoView

	// 等待会话与预览
	SessionInfoForApp(appID string) (appsvc.SessionInfoView, bool)
	ResolveWait(appID string, dec appsvc.WaitDecision) bool
	ListTreeChildren(rootC, rel string) ([]appsvc.TreeChildInfo, error)
	ComputeRootSelectionPreview(ctx context.Context, rootC, selectedRel string, topIgnores []string, launchFile, appName, repoName, payloadRule, targetDir string) appsvc.RootPreview
	PreviewUninstall(appID string) (appsvc.UninstallPreview, error)
	PreviewRollback(appID string) (appsvc.RollbackPreview, error)
}

// 编译期断言：生产服务必须完整实现 Backend 契约。
var _ Backend = (*appsvc.Service)(nil)
