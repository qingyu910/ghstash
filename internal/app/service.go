// Package app 是应用服务层：连接 domain 与各后端子系统，向 UI 暴露用例方法与只读快照。
// 依赖硬规则（§3.1）：本包绝不 import vivaui/viva/ui，绝不直接改 UI model；worker 通过回调通知 UI 投递。
package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/qingyu910/ghstash/internal/config"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/download"
	"github.com/qingyu910/ghstash/internal/extract"
	"github.com/qingyu910/ghstash/internal/github"
	"github.com/qingyu910/ghstash/internal/install"
	"github.com/qingyu910/ghstash/internal/netx"
	"github.com/qingyu910/ghstash/internal/secrets"
	"github.com/qingyu910/ghstash/internal/state"
	"github.com/qingyu910/ghstash/internal/tools"
	"github.com/qingyu910/ghstash/internal/win32"
	vapp "github.com/vivaui/viva/app"
)

// ServiceCallbacks 由 UI 层注入（UI 负责桥接到窗口 Delivery.Post / PostLatest，确保只在窗口线程改 model）。
type ServiceCallbacks struct {
	// OnDiscrete 离散事件（任务创建/完成、进入等待、检查完成、外部配置重载等）：UI 用 del.Post 投递。
	OnDiscrete func(ev ServiceEvent)
	// OnProgress 高频进度快照（UI 用 del.PostLatest 按 taskID 对应的 Latest 槽合并）。
	OnProgress func(taskID string, appID string)
}

// ServiceEvent 服务层发给 UI 的离散事件。
type ServiceEvent struct {
	Kind     string // init_ready / check_one_done / check_all_progress / check_all_done / task_finished / wait_user / toast / tools_ready / settings_saved / external_reload / log_updated
	AppID    string
	TaskID   string
	WaitKind string
	Level    string // info | success | warning | error
	Title    string
	Message  string
	Extra    any
}

// 常用 ServiceEvent.Kind 常量
const (
	EvInitReady        = "init_ready"
	EvCheckOneDone     = "check_one_done"
	EvCheckAllStart    = "check_all_start"
	EvCheckAllProg     = "check_all_progress"
	EvCheckAllDone     = "check_all_done"
	EvTaskFinished     = "task_finished"
	EvWaitUser         = "wait_user"
	EvToast            = "toast"
	EvToolsReady       = "tools_ready"
	EvSettingsSaved    = "settings_saved"
	EvExternalReload   = "external_reload"
	EvProbeDone        = "probe_done"
	EvMatchPreviewDone = "match_preview_done"
)

// ServiceOptions 构造参数。
type ServiceOptions struct {
	AppDir              string // 工具 exe 所在目录（安全禁区基准）；留空自动取 os.Executable 目录
	Callbacks           ServiceCallbacks
	Secrets             secrets.SecretStore // nil 则用 Viva WinCredStore（测试传 MemoryStore 完全隔离）
	ToolsExecFn         tools.ExecFunc      // 可注入测试执行器；nil 用真实 DefaultExecFunc
	ProxyTransportReady bool
	// 测试可注入平台动作函数，避免打开真实浏览器/记事本/资源管理器
	OpenURLFn   func(string) error
	LaunchExeFn func(string, []string) error
	OpenDirFn   func(string) error
	HTTPClient  *http.Client
	RecycleFn   install.RecycleFunc
	// SpaceBudgetFn 可注入磁盘空间预算检查（测试故障注入用）；nil 用 install.VerifySpaceBudget。
	SpaceBudgetFn func(targetDir string, newBytes, oldDirSize int64) error
}

// Service 应用服务门面（所有方法均可安全从 UI 窗口线程或后台 worker goroutine 调用）。
type Service struct {
	cbMu sync.RWMutex
	cb   ServiceCallbacks

	monitor   *config.DirectoryMonitor
	closeOnce sync.Once

	mu        sync.RWMutex
	cfg       *config.Store
	st        *state.Store
	sec       secrets.SecretStore
	netMu     sync.RWMutex
	net       *netx.SharedClient
	gh        *github.Client
	dl        *download.Downloader
	tools     *tools.StatusCache
	tasks     *install.Manager
	toolsExec tools.ExecFunc
	flog      *fileLogger

	settings domain.Settings
	dataDir  string
	appDir   string

	// 任务实时进度与日志缓冲（worker 写入，UI 窗口线程经回调后读取快照）
	progMu   sync.Mutex
	progMap  map[string]TaskProgressInfo // key = taskID
	logBufs  map[string][]string
	logOrder []string
	lastLine map[string]time.Time

	// 写任务句柄按 taskID / appID 索引（供取消与定位等待会话）
	taskMu   sync.Mutex
	taskByID map[string]*taskRef

	// 等待用户决策会话（按 appID 索引，支持 task 取消）
	waitMu sync.Mutex
	waits  map[string]*WaitSession

	// 批量检查状态
	chkMu      sync.Mutex
	chkRunning bool
	chkDone    int
	chkTotal   int
	chkCancel  context.CancelFunc

	// 外部配置监听降级状态
	watchNote string

	// 测试/自定义平台动作
	openURL        func(string) error
	launchExe      func(string, []string) error
	launchCustomFn bool
	openDir        func(string) error
	httpHC         *http.Client
	recycleFn      install.RecycleFunc
	spaceBudgetFn  func(targetDir string, newBytes, oldDirSize int64) error
}

type taskRef struct {
	handle *install.TaskHandle
	appID  string
}

func defaultAppDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil && r != "" {
		exe = r
	}
	return filepath.Dir(exe)
}

// NewService 构造服务层（先对 dataDir 做真实写权限预检；写权限失败返回 E_PERMISSION_DENIED 供启动阻断提示）。
func NewService(dataDir string, opts ServiceOptions) (*Service, error) {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = filepath.Join(defaultAppDir(), "data")
	}
	appDir := opts.AppDir
	if appDir == "" {
		appDir = defaultAppDir()
	}
	sec := opts.Secrets
	if sec == nil {
		sec = secrets.NewWinCredStore()
	}

	// 先把凭据库准备好以便 config.toml 里的代理密码能自动转存到同一凭据库
	cfgStore, err := config.NewStore(dataDir, config.StoreOptions{
		ProxySecretSink: func(ctx context.Context, pw string) error {
			return sec.Set(ctx, secrets.AccountProxyPass, []byte(pw))
		},
	})
	if err != nil {
		return nil, err // 已含写权限预检错误（不静默退回 %APPDATA%）
	}
	stStore, err := state.NewStore(dataDir)
	if err != nil {
		return nil, err
	}

	s := &Service{
		cb:             opts.Callbacks,
		cfg:            cfgStore,
		st:             stStore,
		sec:            sec,
		tools:          tools.NewStatusCache(),
		toolsExec:      opts.ToolsExecFn,
		flog:           newFileLogger(filepath.Join(stStore.StateDir(), "logs"), domain.DefaultSettings().LogRetentionDays),
		settings:       domain.DefaultSettings(),
		dataDir:        dataDir,
		appDir:         appDir,
		progMap:        make(map[string]TaskProgressInfo),
		logBufs:        make(map[string][]string),
		lastLine:       make(map[string]time.Time),
		taskByID:       make(map[string]*taskRef),
		waits:          make(map[string]*WaitSession),
		tasks:          install.NewManager(domain.DefaultSettings().MaxParallelInstalls),
		openURL:        opts.OpenURLFn,
		launchExe:      opts.LaunchExeFn,
		launchCustomFn: opts.LaunchExeFn != nil,
		openDir:        opts.OpenDirFn,
		httpHC:         opts.HTTPClient,
		recycleFn:      opts.RecycleFn,
		spaceBudgetFn:  opts.SpaceBudgetFn,
	}
	if s.openURL == nil {
		s.openURL = vapp.OpenURL
	}
	if s.launchExe == nil {
		s.launchExe = func(exe string, args []string) error { return win32.LaunchApp(exe, args) }
	}
	if s.openDir == nil {
		s.openDir = win32.OpenDirectory
	}
	s.tasks.OnEvent = func(ev install.TaskEvent) {
		lvl := "info"
		if ev.Snapshot.Status == install.TaskStatusFailed {
			lvl = "error"
		}
		s.emit(ServiceEvent{Kind: "task_event", AppID: ev.Snapshot.AppID, TaskID: ev.Snapshot.TaskID, Level: lvl, Title: ev.Type, Message: ev.Snapshot.Message})
	}
	s.tasks.OnProgress = func(snap install.TaskSnapshot) {
		s.emitProgress(snap.TaskID, snap.AppID)
	}
	if s.spaceBudgetFn == nil {
		s.spaceBudgetFn = install.VerifySpaceBudget
	}
	// 构造即初始化默认网络客户端，确保 Initialize 后台完成前窗口首帧调用 NetworkStatusLabel 等也不会 nil 解引用
	s.applySettingsAndNetwork(domain.DefaultSettings(), "", "")
	return s, nil
}

// SetCallbacks 设置或替换事件回调（线程安全；建议在 Initialize 与启动任务前由 UI 调用）。
func (s *Service) SetCallbacks(cb ServiceCallbacks) {
	s.cbMu.Lock()
	s.cb = cb
	s.cbMu.Unlock()
}

func (s *Service) emit(ev ServiceEvent) {
	s.cbMu.RLock()
	fn := s.cb.OnDiscrete
	s.cbMu.RUnlock()
	if fn != nil {
		fn(ev)
	}
}

// emitProgress 发送高频进度通知（由 UI 桥接到 del.PostLatest 合并刷新快照缓存）。
func (s *Service) emitProgress(taskID, appID string) {
	s.cbMu.RLock()
	fn := s.cb.OnProgress
	s.cbMu.RUnlock()
	if fn != nil {
		fn(taskID, appID)
	}
}

func (s *Service) toast(level, title, msg string) {
	s.emit(ServiceEvent{Kind: EvToast, Level: level, Title: title, Message: msg})
}

// DataDir 返回当前数据目录路径。
func (s *Service) DataDir() string { return s.dataDir }

// ConfigPath / AppsPath / StateDir 暴露只读路径供设置页展示。
func (s *Service) ConfigPath() string { return s.cfg.ConfigPath() }
func (s *Service) AppsPath() string   { return s.cfg.AppsPath() }
func (s *Service) StateDir() string   { return s.st.StateDir() }
func (s *Service) LogsDir() string    { return filepath.Join(s.st.StateDir(), "logs") }

// ConfigBaseHash / AppsBaseHash 供 UI 表单打开时记录 baseHash。
func (s *Service) ConfigBaseHash() string { return s.cfg.SettingsBaseHash() }
func (s *Service) AppsBaseHash() string   { return s.cfg.AppsBaseHash() }

// ConfigStore / StateStore 只读暴露底层存储（仅读方法由 UI 使用；写配置必须走服务方法）。
func (s *Service) ConfigStore() *config.Store { return s.cfg }
func (s *Service) StateStore() *state.Store   { return s.st }

// Initialize 完成启动初始化（在后台 worker goroutine 调用，完成后发 EvInitReady 离散事件）。
// 顺序：加载配置与状态（保留 last-known-good）→ 从凭据库读 Token/代理密码 → 配置网络栈 → 启动事务恢复 → 清理遗留解包临时目录 → 异步检测工具 → 可选启动自动检查。
func (s *Service) Initialize(ctx context.Context) (InitSummary, error) {
	sum := InitSummary{}

	rep, err := s.cfg.Load(ctx)
	if err != nil {
		// data 目录写权限或严重 IO 问题：仍返回报告让 UI 显示阻断横幅
		sum.BlockingError = err.Error()
	}
	sum.ConfigCreated = rep.ConfigCreated
	sum.AppsCreated = rep.AppsCreated
	if rep.SettingsErr != nil {
		sum.ConfigBanner = config.FormatParseError("config.toml", rep.SettingsErr)
	}
	if rep.AppsErr != nil {
		sum.AppsBanner = config.FormatParseError("apps.json", rep.AppsErr)
	}

	// 读取密钥（LoadSecretIfUnlocked 避免解锁弹窗，后台 goroutine 执行）
	token := s.loadSecretString(ctx, secrets.AccountGitHubToken)
	proxyPw := s.loadSecretString(ctx, secrets.AccountProxyPass)
	s.applySettingsAndNetwork(s.cfg.Settings(), token, proxyPw)

	// 启动落盘双日志：更新保留天数与脱敏密钥，并清理超期的 app-*.log / task-*.log
	if s.flog != nil {
		s.flog.setSecrets(token, proxyPw)
		s.flog.setRetentionDays(s.cfg.Settings().LogRetentionDays)
		if removedLogs := s.flog.maybeCleanExpired(); removedLogs > 0 {
			s.flog.LogApp("INFO", fmt.Sprintf("启动清理超期日志文件 %d 个（保留天数 %d 天）", removedLogs, s.cfg.Settings().LogRetentionDays))
		}
		s.flog.LogApp("INFO", fmt.Sprintf("GhStash 启动初始化：dataDir=%s 版本=0.1.0", s.dataDir))
	}

	// 启动事务崩溃恢复（在发起任何安装/更新前完成）
	summaryEnv := s.installEnv()
	recRep, rerr := install.ExecuteRecoveryOnStartup(summaryEnv)
	if rerr != nil {
		sum.RecoveryBanners = append(sum.RecoveryBanners, "事务恢复检查出错："+rerr.Error())
	}
	sum.RecoveryBanners = append(sum.RecoveryBanners, recRep.UnsafeBanners...)
	if len(recRep.Notes) > 0 {
		sum.RecoveryNotes = append(sum.RecoveryNotes, recRep.Notes...)
	}
	for _, t := range recRep.RestoredOld {
		sum.RecoveryNotes = append(sum.RecoveryNotes, "检测到上次更新中断，已自动恢复原有目录："+t)
	}
	if len(recRep.UnsafeBanners) > 0 {
		s.flog.LogApp("WARN", "启动事务恢复安全提示："+strings.Join(recRep.UnsafeBanners, "；"))
	}
	if len(recRep.Notes) > 0 || len(sum.RecoveryNotes) > 0 {
		s.flog.LogApp("WARN", "启动事务恢复提示："+strings.Join(append(append([]string{}, recRep.Notes...), sum.RecoveryNotes...), "；"))
	}
	if rerr != nil {
		s.flog.LogApp("ERROR", "启动事务恢复检查出错："+rerr.Error())
	}

	// 跨会话不恢复半成品解包目录：清理带本工具归属标记的 %TEMP%\ghstash-extract-* 遗留目录（§9.7.3）
	removed, wnotes := extract.CleanupStaleExtractDirs()
	sum.CleanedTempDirs = removed
	sum.RecoveryBanners = append(sum.RecoveryBanners, wnotes...)

	// 保存初始恢复提示
	s.mu.Lock()
	s.settings = s.cfg.Settings()
	settingsSnap := s.settings
	s.mu.Unlock()

	// 后台异步检测解包工具能力缓存
	go func() {
		list := s.tools.Refresh(context.Background(), tools.DiscoverOptions{Manual: settingsSnap.Tools}, s.toolsExec)
		s.emit(ServiceEvent{Kind: EvToolsReady, Title: "解包工具检测完成", Extra: list})
	}()

	s.emit(ServiceEvent{Kind: EvInitReady, Title: "初始化完成"})

	// 若开启启动自动检查且有软件条目，启动后台检查（只检查不下载，自动检查失败只显示在列表不刷历史）
	if settingsSnap.AutoCheckOnLaunch && len(s.cfg.Apps()) > 0 {
		go func() { _, _ = s.RunCheckAll(false) }()
	}
	return sum, nil
}

type InitSummary struct {
	ConfigCreated   bool
	AppsCreated     bool
	ConfigBanner    string
	AppsBanner      string
	RecoveryBanners []string
	RecoveryNotes   []string
	CleanedTempDirs int
	BlockingError   string
}

func (s *Service) loadSecretString(ctx context.Context, key string) string {
	b, err := s.sec.Get(ctx, key)
	if err != nil || len(b) == 0 {
		return ""
	}
	return string(b)
}

// applySettingsAndNetwork 应用设置与代理/Token 到网络栈与任务信号量（更新内存快照）。
func (s *Service) applySettingsAndNetwork(st domain.Settings, token, proxyPw string) {
	s.netMu.Lock()
	defer s.netMu.Unlock()

	opts := netx.ProxyOptions{
		Mode:          st.ProxyMode,
		CustomURL:     st.ProxyURL,
		ProxyPassword: proxyPw,
	}
	if s.net == nil {
		sc, err := netx.NewSharedClient(opts, token, "0.1.0")
		if err == nil {
			s.net = sc
		}
	} else {
		if err := s.net.Reload(opts, token); err != nil {
			// 代理配置非法已在 ValidateSettings 校验；此处失败保留旧 Transport
		}
	}
	hc := s.httpHC
	if hc == nil && s.net != nil {
		hc = s.net.Client()
	}
	if hc == nil {
		hc = &http.Client{}
	}
	if s.gh == nil {
		s.gh = github.NewClient(github.Options{HTTPClient: hc, Token: token})
	} else {
		s.gh.SetHTTPClient(hc)
		s.gh.SetToken(token)
	}
	s.dl = download.New(download.Options{HTTPClient: hc})

	s.mu.Lock()
	s.settings = st
	s.mu.Unlock()
	if s.flog != nil {
		s.flog.setSecrets(token, proxyPw)
		s.flog.setRetentionDays(st.LogRetentionDays)
	}
	if s.tasks != nil {
		s.tasks.SetMaxParallel(st.MaxParallelInstalls)
	}
}

func (s *Service) netClient() *http.Client {
	s.netMu.RLock()
	defer s.netMu.RUnlock()
	if s.httpHC != nil {
		return s.httpHC
	}
	if s.net != nil {
		return s.net.Client()
	}
	return &http.Client{}
}

func (s *Service) ghClient() *github.Client {
	s.netMu.RLock()
	defer s.netMu.RUnlock()
	return s.gh
}

func (s *Service) installEnv() install.Env {
	return install.Env{
		Safety:    install.SafetyContext{AppDir: s.appDir, DataDir: s.dataDir},
		State:     s.st,
		Config:    s.cfg,
		Recycle:   s.recycleFn, // nil 时由 Env.normalized 默认使用真实 win32.RecyclePaths
		Shortcuts: install.ShortcutDirs{},
	}
}

// ---- 快照查询方法（线程安全，UI 窗口线程在刷新 model 缓存时调用） ----

// SnapshotApps 返回全部条目计算后的视图模型快照（顺序与 apps.json 一致）。
func (s *Service) SnapshotApps() []AppViewItem {
	apps := s.cfg.Apps()
	stData, _ := s.st.Get()
	settings := s.CurrentSettings()
	sevenReady := s.SevenZipReady()
	tasksByApp := s.activeTaskSnapshotByApp()

	out := make([]AppViewItem, 0, len(apps))
	for _, a := range apps {
		ins := stData.Installs[a.ID]
		chk := stData.Checks[a.ID]
		var tSnap *install.TaskSnapshot
		if t, ok := tasksByApp[a.ID]; ok {
			tCopy := t
			tSnap = &tCopy
		}
		var prog *TaskProgressInfo
		if tSnap != nil {
			if p, ok := s.ProgressForTask(tSnap.TaskID); ok {
				pCopy := p
				prog = &pCopy
			}
		}
		out = append(out, ComputeAppView(a, ins, chk, settings, tSnap, prog, sevenReady))
	}
	return out
}

// AppViewByID 返回单个条目的当前视图模型（不存在返回 ok=false）。
func (s *Service) AppViewByID(appID string) (AppViewItem, bool) {
	for _, v := range s.SnapshotApps() {
		if v.ID == appID {
			return v, true
		}
	}
	return AppViewItem{}, false
}

func (s *Service) activeTaskSnapshotByApp() map[string]install.TaskSnapshot {
	out := make(map[string]install.TaskSnapshot)
	s.taskMu.Lock()
	refs := make([]*taskRef, 0, len(s.taskByID))
	for _, r := range s.taskByID {
		refs = append(refs, r)
	}
	s.taskMu.Unlock()
	for _, ref := range refs {
		if ref == nil {
			continue
		}
		if snap, ok := s.snapshotByRef(ref); ok {
			out[snap.AppID] = snap
		}
	}
	return out
}

func (s *Service) snapshotByRef(ref *taskRef) (install.TaskSnapshot, bool) {
	if ref.handle == nil {
		return install.TaskSnapshot{}, false
	}
	snap := ref.handle.Snapshot()
	switch snap.Status {
	case install.TaskStatusQueued, install.TaskStatusRunning, install.TaskStatusWaiting:
		return snap, true
	default:
		return install.TaskSnapshot{}, false
	}
}

// TaskSnapshots 返回全部非终态任务快照（供任务页展示活动/等待任务）。
func (s *Service) TaskSnapshots() []install.TaskSnapshot {
	s.taskMu.Lock()
	refs := make([]*taskRef, 0, len(s.taskByID))
	for _, r := range s.taskByID {
		refs = append(refs, r)
	}
	s.taskMu.Unlock()

	out := []install.TaskSnapshot{}
	for _, r := range refs {
		if r == nil || r.handle == nil {
			continue
		}
		snap := r.handle.Snapshot()
		switch snap.Status {
		case install.TaskStatusQueued, install.TaskStatusRunning, install.TaskStatusWaiting:
			out = append(out, snap)
		}
	}
	return out
}

// CurrentSettings 返回当前已保存生效的全局设置快照。
func (s *Service) CurrentSettings() domain.Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := s.settings
	out.ExtraExcludeKeywords = append([]string{}, s.settings.ExtraExcludeKeywords...)
	return out
}

// SevenZipReady 返回当前缓存中完整 7z 是否就绪。
func (s *Service) SevenZipReady() bool {
	if st, ok := s.tools.Get(tools.ID7z); ok {
		return st.Ready
	}
	// 启动初次检测尚未完成时，若有手动或自动找到候选允许继续（解包前 Pipeline 会再报错）
	return true
}

// ToolStatuses 返回工具检测缓存列表。
func (s *Service) ToolStatuses() []tools.ToolStatus { return s.tools.All() }

// RefreshToolsAsync 后台重新检测解包工具，完成后发 EvToolsReady。
func (s *Service) RefreshToolsAsync() {
	go func() {
		st := s.CurrentSettings()
		list := s.tools.Refresh(context.Background(), tools.DiscoverOptions{Manual: st.Tools}, s.toolsExec)
		s.emit(ServiceEvent{Kind: EvToolsReady, Extra: list})
	}()
}

// HistoryEntries 读取最近历史（最新在前）。
func (s *Service) HistoryEntries(limit int, resultFilter string) ([]domain.HistoryEntry, error) {
	return s.st.RecentHistory(limit, resultFilter)
}

// ExternalConfigBanners 返回当前外部配置解析失败提示（为空表示有效）。
func (s *Service) ExternalConfigBanners() (string, string) {
	return s.cfg.LastConfigErrorBanner(), s.cfg.LastAppsErrorBanner()
}

// RecoverBannersDismissible 启动恢复提示默认由 UI 以横幅展示，本方法提供 `忽略本次外部修改`（清除内存错误横幅标记由用户手动重载前保留 last-known-good）。
// config.Store 的 lastConfigErrStr 会在外部文件修复后自动清空。

// ---- 原生动作（UI 只调用服务方法，绝不直接 exec.Command 或写配置） ----

// LaunchApp 启动已安装软件主程序（脱离 Job Object，工作目录为程序目录；校验在 installed_dir 内且 .exe 存在）。
func (s *Service) LaunchApp(appID string) error {
	apps := s.cfg.Apps()
	var targetApp *domain.AppEntry
	for i := range apps {
		if apps[i].ID == appID {
			targetApp = &apps[i]
			break
		}
	}
	if targetApp == nil {
		return domain.NewAppError(domain.ErrRepoURLInvalid, "launch", "软件条目不存在", nil)
	}
	stData, _ := s.st.Get()
	ins := stData.Installs[appID]
	rel := targetApp.LaunchFile
	if rel == "" {
		rel = ins.InstalledMainExe
	}
	installDir := strings.TrimSpace(ins.InstalledDir)
	if installDir == "" || !isDirExists(installDir) {
		return domain.NewAppError(domain.ErrRepoURLInvalid, "launch", "该软件尚未安装，无法启动", nil)
	}
	if strings.TrimSpace(rel) == "" {
		return domain.NewAppError(domain.ErrRepoURLInvalid, "launch", "未确定主程序文件，请在「编辑软件 → 高级选项」中指定启动文件相对路径", nil)
	}
	absDir := filepath.Clean(installDir)
	absExe := filepath.Clean(filepath.Join(absDir, filepath.FromSlash(strings.ReplaceAll(rel, `\`, "/"))))
	// 防 ../ 逃逸：必须位于安装目录内且扩展名为 .exe 且文件存在
	if !domain.IsPathWithinOrEqual(absExe, absDir) || strings.EqualFold(absExe, absDir) {
		return domain.NewAppError(domain.ErrUnsafeArchive, "launch", "启动文件路径必须位于安装目录内部", nil)
	}
	if !strings.EqualFold(filepath.Ext(absExe), ".exe") || !fileExistsAt(absExe) {
		return domain.NewAppError(domain.ErrRepoURLInvalid, "launch", "启动主程序不存在或不是 .exe 文件："+absExe, nil)
	}
	var err error
	if targetApp.InjectPortableEnv && !s.launchCustomFn {
		err = win32.LaunchApp(absExe, nil, "PORTABLE_EXECUTABLE_DIR="+ins.InstalledDir)
	} else {
		err = s.launchExe(absExe, nil)
	}
	if err != nil {
		return domain.NewAppError(domain.ErrPermissionDenied, "launch", "启动失败："+err.Error(), err)
	}
	s.toast("success", "已启动", targetApp.Name+" 已启动，工作目录为程序所在文件夹")
	return nil
}

// OpenInstallDir 打开已安装软件的目录（受控 explorer.exe，未安装时报错）。
func (s *Service) OpenInstallDir(appID string) error {
	stData, _ := s.st.Get()
	ins := stData.Installs[appID]
	if strings.TrimSpace(ins.InstalledDir) == "" || !isDirExists(ins.InstalledDir) {
		return domain.NewAppError(domain.ErrRepoURLInvalid, "open_dir", "该软件尚未安装或安装目录已不存在", nil)
	}
	return s.openDir(ins.InstalledDir)
}

func (s *Service) OpenDataDir() error { return s.openDir(s.dataDir) }
func (s *Service) OpenLogsDir() error {
	d := s.LogsDir()
	_ = os.MkdirAll(d, 0o755)
	return s.openDir(d)
}

// OpenConfigInNotepad 用记事本打开 config.toml 或 apps.json（§11.1 设置页指定 notepad.exe）。
func (s *Service) OpenConfigInNotepad(which string) error {
	p := s.cfg.ConfigPath()
	if which == "apps" {
		p = s.cfg.AppsPath()
	}
	cmd := exec.Command("notepad.exe", p)
	return cmd.Start()
}

// OpenRepoURL 在浏览器中打开条目对应的 GitHub 仓库页面（vapp.OpenURL 仅允许 http/https/mailto）。
func (s *Service) OpenRepoURL(appID string) error {
	for _, a := range s.cfg.Apps() {
		if a.ID == appID {
			u := normalizedRepoURL(a.Repo)
			if err := s.openURL(u); err != nil {
				return domain.NewAppError(domain.ErrNetworkUnreachable, "open_url", "打开浏览器失败："+err.Error(), err)
			}
			return nil
		}
	}
	return domain.NewAppError(domain.ErrRepoNotFound, "open_url", "未找到对应条目", nil)
}

// OpenWebView2Download 打开微软官方 WebView2 运行时下载页（§10.12）。
func (s *Service) OpenWebView2Download() error {
	return s.openURL("https://developer.microsoft.com/microsoft-edge/webview2/")
}

// CopyText 复制文本到系统剪贴板（如路径、诊断信息、工具路径）。
func (s *Service) CopyText(text string) error {
	return vapp.SetClipboardText(text)
}

// TaskLogTail 返回任务日志尾部文本（合并当前缓冲与历史记录）。
func (s *Service) TaskLogTail(taskID string) string {
	s.progMu.Lock()
	defer s.progMu.Unlock()
	lines := s.logBufs[taskID]
	out := strings.Join(lines, "\n")
	if len(out) > 64*1024 {
		out = out[len(out)-64*1024:]
	}
	return out
}

// HistoryTaskLog 读取一条历史记录关联的日志文本（优先 HistoryEntry.TaskLog）。
func (s *Service) HistoryLog(h domain.HistoryEntry) string {
	// 历史记录若有落盘的完整任务日志文件，优先读文件（信息比 400 行内存截断更全）；否则回退内嵌 TaskLog。
	if h.TaskID != "" && s.flog != nil {
		sname := safeTaskLogName(h.TaskID)
		if sname != "" {
			if b, err := os.ReadFile(filepath.Join(s.LogsDir(), sname)); err == nil {
				sText := strings.TrimSpace(string(b))
				if len(sText) > 64*1024 {
					sText = sText[len(sText)-64*1024:]
				}
				if sText != "" {
					return netx.DefaultRedact(sText)
				}
			}
		}
	}
	if strings.TrimSpace(h.TaskLog) != "" {
		return h.TaskLog
	}
	// 兜底：历史 ID 恰好等于任务 ID 时尝试读取
	if h.ID != "" && s.flog != nil {
		if b, err := os.ReadFile(filepath.Join(s.LogsDir(), safeTaskLogName(h.ID))); err == nil {
			sText := strings.TrimSpace(string(b))
			if len(sText) > 64*1024 {
				sText = sText[len(sText)-64*1024:]
			}
			if sText != "" {
				return sText
			}
		}
	}
	// 历史记录若无单独日志文件，展示该条记录的结构化详情供阅读
	lines := []string{
		fmt.Sprintf("时间：%s", h.Time),
		fmt.Sprintf("软件：%s（%s）", h.AppName, h.AppID),
		fmt.Sprintf("动作：%s", h.Action),
		fmt.Sprintf("结果：%s", h.Result),
	}
	if h.ErrorCode != "" {
		lines = append(lines, "错误码："+h.ErrorCode+" · 阶段 "+h.Stage)
	}
	lines = append(lines, "信息："+h.Message, fmt.Sprintf("耗时：%d ms", h.DurationMS))
	return strings.Join(lines, "\n")
}

// DiagnosticsText 生成一键复制诊断信息（含版本、架构、代理模式、工具检测结果、错误码、脱敏日志尾部）。
func (s *Service) DiagnosticsText(h *domain.HistoryEntry, taskID string) string {
	settings := s.CurrentSettings()
	var b strings.Builder
	b.WriteString("GhStash 诊断信息（已自动脱敏）\n")
	b.WriteString("----------------------------------------\n")
	b.WriteString("工具版本：0.1.0\n")
	b.WriteString("系统架构：" + osArchLabel() + "\n")
	b.WriteString("代理模式：" + settings.ProxyMode + "（地址不含密码：" + configSafeProxyLabel(settings.ProxyURL) + "）\n")
	b.WriteString("Token 状态：" + map[bool]string{true: "已配置", false: "未配置"}[s.loadSecretString(context.Background(), secrets.AccountGitHubToken) != ""] + "\n")
	for _, t := range s.ToolStatuses() {
		b.WriteString(fmt.Sprintf("解包工具 %s：就绪=%v 版本=%s 路径=%s\n", t.ID, t.Ready, t.Version, t.ExePath))
	}
	logText := ""
	if h != nil {
		b.WriteString(fmt.Sprintf("最近记录：软件=%s 动作=%s 结果=%s 错误码=%s 阶段=%s\n信息=%s\n",
			h.AppName, h.Action, h.Result, h.ErrorCode, h.Stage, netx.DefaultRedact(h.Message)))
		logText = s.HistoryLog(*h)
	}
	if logText == "" && taskID != "" {
		logText = s.TaskLogTail(taskID)
	}
	b.WriteString("\n日志尾部（已脱敏）：\n")
	b.WriteString(netx.DefaultRedact(logText))
	return b.String()
}

func configSafeProxyLabel(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return "无"
	}
	clean, _, err := config.SanitizeProxyURL(raw)
	if err != nil {
		return "(已隐藏异常格式)"
	}
	return netx.DefaultRedact(clean)
}

func osArchLabel() string {
	return runtimeGOOSArch()
}

// ---- 缓存清理与条目移除/撤销 ----

// CleanupCaches 清理 data\state\release-notes 与 releases 列表缓存（绝不触碰 installed_dir、backup 或基线文件）。
func (s *Service) CleanupCaches() (freed int64, err error) {
	base := s.st.StateDir()
	for _, sub := range []string{"release-notes", "releases"} {
		dir := filepath.Join(base, sub)
		entries, rerr := os.ReadDir(dir)
		if rerr != nil {
			if os.IsNotExist(rerr) {
				continue
			}
			return freed, rerr
		}
		for _, e := range entries {
			if e.IsDir() {
				continue // 只清缓存文件，不动子目录
			}
			p := filepath.Join(dir, e.Name())
			if fi, ierr := e.Info(); ierr == nil {
				freed += fi.Size()
			}
			_ = os.Remove(p)
		}
	}
	s.toast("success", "缓存已清理", "Release 说明与列表缓存已清理，安装文件与备份未受影响")
	return freed, nil
}

// RemoveEntry 移除未安装条目（带可撤销信息，供 UI Toast 显示“撤销”按钮）。
func (s *Service) RemoveEntry(ctx context.Context, appID string) (RemovedBackup, error) {
	apps := s.cfg.Apps()
	var backup RemovedBackup
	found := false
	for i, a := range apps {
		if a.ID == appID {
			backup.Entry = a
			backup.Index = i
			found = true
			break
		}
	}
	if !found {
		return RemovedBackup{}, domain.NewAppError(domain.ErrRepoNotFound, "remove_entry", "条目不存在", nil)
	}
	stData, _ := s.st.Get()
	backup.Install = stData.Installs[appID]
	backup.Check = stData.Checks[appID]

	res, err := install.UninstallRemoveEntryOnly(ctx, s.installEnv(), backup.Entry)
	if err != nil {
		return RemovedBackup{}, err
	}
	_ = res
	s.toast("info", "已移除条目", fmt.Sprintf("已移除条目「%s」（未删除本地文件）", backup.Entry.Name))
	return backup, nil
}

// RestoreRemovedApp 撤销移除：把先前移除的条目与安装/检查状态记录恢复回去（仅当该 ID 当前不存在时插入）。
func (s *Service) RestoreRemovedApp(ctx context.Context, bak RemovedBackup) error {
	current := s.cfg.Apps()
	for _, a := range current {
		if a.ID == bak.Entry.ID {
			return nil // 已存在不重复插入
		}
	}
	next := append([]domain.AppEntry(nil), current...)
	idx := bak.Index
	if idx < 0 || idx > len(next) {
		idx = len(next)
	}
	next = append(next[:idx], append([]domain.AppEntry{bak.Entry}, next[idx:]...)...)
	// 先合并保存条目，再恢复 state 记录
	_, err := s.cfg.SaveApps(ctx, next, s.cfg.AppsBaseHash(), config.SaveAppsOptions{})
	if err != nil {
		return err
	}
	if bak.Install.InstalledDir != "" {
		_ = s.st.PutInstall(bak.Entry.ID, bak.Install)
	}
	if bak.Check.CheckedAt != "" || bak.Check.LatestTag != "" {
		_ = s.st.PutCheck(bak.Entry.ID, bak.Check)
	}
	s.toast("success", "已撤销移除", "已恢复条目「"+bak.Entry.Name+"」")
	return nil
}

type RemovedBackup struct {
	Entry   domain.AppEntry
	Install domain.InstallState
	Check   domain.CheckState
	Index   int
}

// UpdateTaskConcurrency 外部已改配置时同步（供监听热重载使用）。
func (s *Service) ReloadExternalConfig() config.ReloadReport {
	rep := s.cfg.ReloadFromDisk(context.Background())
	if rep.SettingsReloaded {
		st := s.cfg.Settings()
		s.applySettingsAndNetwork(st, s.loadSecretString(context.Background(), secrets.AccountGitHubToken), s.loadSecretString(context.Background(), secrets.AccountProxyPass))
		s.RefreshToolsAsync()
	}
	if s.flog != nil {
		if rep.SettingsReloaded || rep.AppsReloaded {
			s.flog.LogApp("INFO", fmt.Sprintf("外部配置重载成功：settingsReloaded=%v appsReloaded=%v", rep.SettingsReloaded, rep.AppsReloaded))
		}
		if rep.SettingsErr != nil {
			s.flog.LogApp("ERROR", "外部 config.toml 解析失败，保留内存中最后一次有效配置："+rep.SettingsErr.Error())
		}
		if rep.AppsErr != nil {
			s.flog.LogApp("ERROR", "外部 apps.json 解析失败，保留内存中最后一次有效条目："+rep.AppsErr.Error())
		}
		if rep.BannerCleared {
			s.flog.LogApp("INFO", "外部配置格式错误已修复，阻断/警告横幅已自动消除")
		}
	}
	s.emit(ServiceEvent{Kind: EvExternalReload, Extra: rep})
	return rep
}

// AppByID 返回指定 ID 的条目深拷贝。
func (s *Service) AppByID(appID string) (domain.AppEntry, bool) {
	for _, a := range s.cfg.Apps() {
		if a.ID == appID {
			return a, true
		}
	}
	return domain.AppEntry{}, false
}

// CheckHasUpdateHint 读当前 Release 缓存正文用于展示 Release 说明。
func (s *Service) ReleaseNotesForApp(appID string) (string, error) {
	stData, _ := s.st.Get()
	chk, ok := stData.Checks[appID]
	if !ok {
		return "", errors.New("该软件尚未检查过 Release 信息")
	}
	return s.st.LoadReleaseBody(appID, chk.BodyCacheFile)
}
