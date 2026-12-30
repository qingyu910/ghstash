package domain

// 本包为纯领域类型、枚举与错误码，不 import 任何 ui 或 windows 专用包，也不依赖其他 internal 包（§3.1 硬规则）。

const SchemaVersion = 1

// 全局设置枚举值
const (
	PkgArchiveFirst = "archive_first"
	PkgExeFirst     = "exe_first"
	PkgArchiveOnly  = "archive_only"
	// PkgExeOnly 仅用于单个软件的包类型优先级：只匹配单体 EXE，配合解包器 none 不解包直接落地。
	PkgExeOnly = "exe_only"

	ProxySystem = "system"
	ProxyDirect = "direct"
	ProxyCustom = "custom"

	ArchAuto  = "auto"
	ArchX64   = "x64"
	ArchArm64 = "arm64"
	ArchX86   = "x86"

	ExtractorAuto = "auto"
	// ExtractorNone 表示不解包（单体 EXE 直通），要求 PackagePreference 为 exe_only。
	ExtractorNone = "none"
)

// ToolPaths 对应 config.toml 的 [tools] 段；空字符串表示自动检测。
type ToolPaths struct {
	SevenZip string `toml:"seven_zip"`
	Innounp  string `toml:"innounp"`
	Dark     string `toml:"dark"`
}

// Settings 对应 config.toml（支持注释的保注释局部写回）。
type Settings struct {
	SchemaVersion        int       `toml:"schema_version"`
	DefaultInstallRoot   string    `toml:"default_install_root"`
	MaxParallelInstalls  int       `toml:"max_parallel_installs"`
	AutoCheckOnLaunch    bool      `toml:"auto_check_on_launch"`
	IncludePrerelease    bool      `toml:"include_prerelease_default"`
	PackagePreference    string    `toml:"package_preference"`
	AutoCarryUserChanges bool      `toml:"auto_carry_user_changes"`
	KeepBackup           bool      `toml:"keep_backup"`
	ExtraExcludeKeywords []string  `toml:"extra_exclude_keywords"`
	ProxyMode            string    `toml:"proxy_mode"`
	ProxyURL             string    `toml:"proxy_url"`
	Tools                ToolPaths `toml:"tools"`
	LogRetentionDays     int       `toml:"log_retention_days"`
}

// RootRule 是首次确认程序根目录后保存到 apps.json 的规则。
type RootRule struct {
	RootPattern        string   `json:"root_pattern"`
	PayloadRule        string   `json:"payload_rule"`
	TopIgnores         []string `json:"top_ignores"`
	ConfirmedExtractor string   `json:"confirmed_extractor"`
	RootDirLabel       string   `json:"root_dir_label"`
}

// AppEntry 对应 apps.json 中单条软件配置。
// 可空字符串字段（InstallRootOverride / PackagePreference / LaunchFile）用 "" 表示 null（JSON null 反序列化到 string 也得 ""）。
// 三态布尔（IncludePrerelease / CarryUserChanges）用 *bool，nil 表示跟随全局。
type AppEntry struct {
	ID                  string    `json:"id"`
	Name                string    `json:"name"`
	NameLocked          bool      `json:"name_locked"`
	Repo                string    `json:"repo"`
	InstallRootOverride string    `json:"install_root_override,omitempty"`
	Arch                string    `json:"arch"`
	PackagePreference   string    `json:"package_preference,omitempty"`
	IncludePrerelease   *bool     `json:"include_prerelease"`
	Extractor           string    `json:"extractor"`
	IncludeKeywords     []string  `json:"include_keywords"`
	ExcludeKeywords     []string  `json:"exclude_keywords"`
	RootRule            *RootRule `json:"root_rule"`
	CarryUserChanges    *bool     `json:"carry_user_changes"`
	PreserveExtraPaths  []string  `json:"preserve_extra_paths"`
	LaunchFile          string    `json:"launch_file,omitempty"`
	InjectPortableEnv   bool      `json:"inject_portable_env,omitempty"`
	ShortcutStartMenu   bool      `json:"shortcut_start_menu"`
	ShortcutDesktop     bool      `json:"shortcut_desktop"`
	Note                string    `json:"note"`
	CreatedAt           string    `json:"created_at"`
	UpdatedAt           string    `json:"updated_at"`
}

// EffectivePackagePreference 返回生效的包优先级（单体直通时固定为 exe_only）。
func (a AppEntry) EffectivePackagePreference(global string) string {
	if a.EffectiveDirectExe() {
		return PkgExeOnly
	}
	if a.PackagePreference != "" {
		return a.PackagePreference
	}
	if global != "" {
		return global
	}
	return PkgArchiveFirst
}

// EffectiveIncludePrerelease 返回生效的是否包含预览版。
func (a AppEntry) EffectiveIncludePrerelease(global bool) bool {
	if a.IncludePrerelease != nil {
		return *a.IncludePrerelease
	}
	return global
}

// EffectiveCarry 返回生效的是否自动带回用户文件。
func (a AppEntry) EffectiveCarry(global bool) bool {
	if a.CarryUserChanges != nil {
		return *a.CarryUserChanges
	}
	return global
}

// EffectiveDirectExe 是否启用「单体 EXE 直通」（只匹配 EXE 且不解包直接复制落地）。
// NormalizeAppEntry 已保证两者一致；这里任一字段满足即视为直通，兼容未经归一化的内存构造。
func (a AppEntry) EffectiveDirectExe() bool {
	return a.Extractor == ExtractorNone || a.PackagePreference == PkgExeOnly
}

// AssetSummary 是存于 state.json 的附件摘要。
type AssetSummary struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	Digest             string `json:"digest"`
	UpdatedAt          string `json:"updated_at"`
	BrowserDownloadURL string `json:"browser_download_url,omitempty"`
}

// CarryBaseline 记录带回设置快照。
type CarryBaseline struct {
	Auto       bool     `json:"auto"`
	ExtraPaths []string `json:"extra_paths"`
}

// InstallState 是 state.json 的 installs[appID]。
type InstallState struct {
	InstalledDir            string         `json:"installed_dir"`
	InstalledTag            string         `json:"installed_tag"`
	InstalledReleaseID      int64          `json:"installed_release_id"`
	InstalledAssetID        int64          `json:"installed_asset_id"`
	InstalledAssetName      string         `json:"installed_asset_name"`
	InstalledAssetUpdatedAt string         `json:"installed_asset_updated_at"`
	InstalledDigest         string         `json:"installed_digest"`
	InstalledSize           int64          `json:"installed_size"`
	InstalledMainExe        string         `json:"installed_main_exe"`
	InstalledAt             string         `json:"installed_at"`
	BaselineFile            string         `json:"baseline_file"`
	LastBackupDir           string         `json:"last_backup_dir"`
	BackupTag               string         `json:"backup_tag"`
	BackupReleaseID         int64          `json:"backup_release_id,omitempty"`
	BackupAssetID           int64          `json:"backup_asset_id,omitempty"`
	BackupAssetName         string         `json:"backup_asset_name,omitempty"`
	BackupAssetUpdatedAt    string         `json:"backup_asset_updated_at,omitempty"`
	BackupDigest            string         `json:"backup_digest,omitempty"`
	BackupSize              int64          `json:"backup_size,omitempty"`
	ManagedShortcuts        []string       `json:"managed_shortcuts"`
	LastInstallResult       string         `json:"last_install_result"`
	LastInstallError        string         `json:"last_install_error"`
	LastCarriedFiles        []string       `json:"last_carried_files"`
	CarryBaseline           *CarryBaseline `json:"carry_baseline,omitempty"`
}

// CheckState 是 state.json 的 checks[appID]。
type CheckState struct {
	Etag              string         `json:"etag"`
	CheckedAt         string         `json:"checked_at"`
	LatestTag         string         `json:"latest_tag"`
	LatestReleaseID   int64          `json:"latest_release_id"`
	LatestName        string         `json:"latest_name"`
	LatestHTMLURL     string         `json:"latest_html_url"`
	LatestPublishedAt string         `json:"latest_published_at"`
	BodyCacheFile     string         `json:"body_cache_file"`
	BodyCacheBytes    int            `json:"body_cache_bytes,omitempty"`
	CandidateAssets   []AssetSummary `json:"candidate_assets"`
	SelectedAsset     *AssetSummary  `json:"selected_asset"`
	CheckState        string         `json:"check_state"` // update_available | up_to_date | not_installed | need_rule | check_failed | no_release | only_prerelease
	CheckErrorCode    string         `json:"check_error_code"`
	CheckErrorMessage string         `json:"check_error_message"`
	RateRemaining     int            `json:"rate_remaining"`
	RateResetAt       string         `json:"rate_reset_at"`
	CanonicalRepo     string         `json:"canonical_repo"` // 若仓库迁移记录新 owner/repo
}

// UIState 是 state.json 的 ui 段。
type UIState struct {
	MainViewMode string `json:"main_view_mode"`
	WindowWidth  int    `json:"window_width"`
	WindowHeight int    `json:"window_height"`
	Theme        string `json:"theme"` // dark | light | system
}

// HistoryEntry 是 state.json 的 history 数组元素（持久化最近 200 条，§11.1）。
type HistoryEntry struct {
	ID         string `json:"id"`
	Time       string `json:"time"`
	AppID      string `json:"app_id"`
	AppName    string `json:"app_name"`
	Action     string `json:"action"`
	Result     string `json:"result"` // ok | fail | cancel
	Message    string `json:"message"`
	DurationMS int64  `json:"duration_ms"`
	ErrorCode  string `json:"error_code,omitempty"`
	Stage      string `json:"stage,omitempty"`
	TaskLog    string `json:"task_log,omitempty"`
	TaskID     string `json:"task_id,omitempty"` // 关联 logs/task-<taskid>.log（可选，便于回看完整落盘任务日志）
}

// StateData 是 data\state\state.json 根对象（机器状态，仅程序写）。
type StateData struct {
	SchemaVersion int                     `json:"schema_version"`
	UI            UIState                 `json:"ui"`
	Installs      map[string]InstallState `json:"installs"`
	Checks        map[string]CheckState   `json:"checks"`
	History       []HistoryEntry          `json:"history"`
}

// BaselineFileInfo 是基线清单中的一个文件记录（§10.4）。
type BaselineFileInfo struct {
	P string `json:"p"` // 正斜杠相对路径
	S int64  `json:"s"` // 字节大小
	M int64  `json:"m"` // mtime UnixNano
}

// Baseline 是 data\state\baselines\<id>.json 的纯净包基线清单。
type Baseline struct {
	SchemaVersion int                `json:"schema_version"`
	AppID         string             `json:"app_id"`
	InstalledDir  string             `json:"installed_dir"`
	CreatedAt     string             `json:"created_at"`
	Files         []BaselineFileInfo `json:"files"`
}

// DownloadProgress 是下载进度快照（不可变，用 PostLatest 投递）。
type DownloadProgress struct {
	BytesDone  int64
	BytesTotal int64 // 未知时为 -1 或 0（显示不定进度，不伪造百分比）
	SpeedBPS   float64
	Percent    int // 0..100；-1 表示总量未知（UI 显示不定进度条）
	Stage      string
	Message    string
}
