package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/filex"
)

// 文件名常量
const (
	ConfigFileName = "config.toml"
	AppsFileName   = "apps.json"
)

// AppsFile 是 apps.json 的标准磁盘根结构（兼容读取裸数组 [...]，写出统一带 schema_version）。
type AppsFile struct {
	SchemaVersion int               `json:"schema_version"`
	Apps          []domain.AppEntry `json:"apps"`
}

// StoreOptions 存储构造参数。
type StoreOptions struct {
	// ProxySecretSink 把代理 URL 中夹带的密码转存到系统凭据管理器（internal/secrets）。
	// 为 nil 时若用户传入带密码的 proxy_url 会拒绝落盘，绝不把密码写进 TOML。
	ProxySecretSink func(ctx context.Context, password string) error
	// NowFunc 可注入时钟（默认 time.Now），便于测试时间戳。
	NowFunc func() time.Time
}

// Store 管理 data\config.toml 与 data\apps.json 的加载、last-known-good、保存与自写哈希抑制。
// 线程安全；不 import ui / windows，可在后台 goroutine 安全调用。
type Store struct {
	mu       sync.Mutex
	dataDir  string
	cfgPath  string
	appsPath string
	opts     StoreOptions

	settingsRaw      domain.Settings // 最后一次有效配置（原始未展开环境变量）
	settingsExpanded domain.Settings // 展开环境变量后的有效设置（last-known-good）
	apps             []domain.AppEntry

	knownDiskHash     map[string]string // 我们已知的最近磁盘文件哈希（读取/加载/写入时更新）
	lastSelfWriteHash map[string]string // 本进程写入内容的 SHA-256，用于忽略 Watch 回声
	baseHash          map[string]string // 上次成功加载/保存对应的磁盘哈希（表单 baseHash 默认取此值）

	lastConfigErrStr string // 当前外部配置语法错误提示（修好后自动清空）
	lastAppsErrStr   string
}

// ConflictError 表示磁盘文件在表单打开后被外部修改（E_CONFIG_CONFLICT）。
type ConflictError struct {
	Path         string
	ExpectedHash string
	ActualHash   string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("磁盘文件已被外部修改（%s）：期望哈希 %s，实际 %s", filepath.Base(e.Path), shortHash(e.ExpectedHash), shortHash(e.ActualHash))
}

func shortHash(h string) string {
	if len(h) > 10 {
		return h[:10]
	}
	if h == "" {
		return "(不存在)"
	}
	return h
}

// ReloadReport 外部热重载结果。解析失败时 SettingsReloaded/AppsReloaded 为 false 且内存保留 last-known-good。
type ReloadReport struct {
	SettingsReloaded bool
	AppsReloaded     bool
	// SettingsChanged / AppsChanged 仅在本次重载成功且磁盘哈希相对上次已知磁盘哈希发生变化时为 true（供 UI 判断是否需要刷新表单）。
	SettingsChanged bool
	AppsChanged     bool
	ConfigCreated   bool
	AppsCreated     bool
	SettingsErr     error
	AppsErr         error
	// BannerCleared 表示此前有外部格式错误横幅，本次重载成功后自动消失（§5.3）。
	BannerCleared bool
}

// SaveResult 保存成功后的返回信息。
type SaveResult struct {
	Hash                string // 新落盘内容的 SHA-256（即下一次表单应使用的 baseHash）
	ProxyPasswordSaved  bool   // 本次是否把 proxy_url 中夹带的密码转入了凭据管理器（供 UI Toast 轻提示）
	MergedExternalItems int    // 合并时保留的外部新增条目数（merge 模式统计用）
}

func NewStore(dataDir string, opts StoreOptions) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("data 目录路径不能为空")
	}
	if err := filex.TestDirWritable(dataDir); err != nil {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "init_data_dir",
			fmt.Sprintf("当前工具所在目录无写入权限（%s）。请将工具移动到普通可写目录（如 D:\\Tools\\ghstash），本工具不会静默改用 %%APPDATA%% 存储。", dataDir), err)
	}
	if opts.NowFunc == nil {
		opts.NowFunc = time.Now
	}
	return &Store{
		dataDir:           dataDir,
		cfgPath:           filepath.Join(dataDir, ConfigFileName),
		appsPath:          filepath.Join(dataDir, AppsFileName),
		opts:              opts,
		knownDiskHash:     make(map[string]string),
		lastSelfWriteHash: make(map[string]string),
		baseHash:          make(map[string]string),
		settingsRaw:       domain.DefaultSettings(),
		settingsExpanded:  domain.DefaultSettings(),
		apps:              []domain.AppEntry{},
	}, nil
}

func (s *Store) DataDir() string    { return s.dataDir }
func (s *Store) ConfigPath() string { return s.cfgPath }
func (s *Store) AppsPath() string   { return s.appsPath }

// Load 启动加载：首次不存在则生成默认模板；存在但解析失败时保留默认 last-known-good 并在 Report 中给出错误。
// 仅目录写权限等致命问题返回非 nil error。
func (s *Store) Load(ctx context.Context) (ReloadReport, error) {
	_ = ctx
	s.mu.Lock()
	defer s.mu.Unlock()

	rep := ReloadReport{}
	cfgData, cfgHash, cfgExists, err := filex.ReadFileWithHash(s.cfgPath)
	if err != nil {
		return rep, domain.NewAppError(domain.ErrPermissionDenied, "load_config", "读取 config.toml 失败："+err.Error(), err)
	}
	if !cfgExists {
		tpl := DefaultSettingsTemplate(domain.DefaultInstallRootDir())
		if err := filex.AtomicWriteFile(s.cfgPath, tpl, false); err != nil {
			return rep, domain.NewAppError(domain.ErrPermissionDenied, "init_config", "初始化默认 config.toml 失败："+err.Error(), err)
		}
		raw, exp, derr := decodeSettingsTOML(tpl)
		if derr != nil {
			return rep, domain.NewAppError(domain.ErrConfigParse, "init_config", "默认配置模板自检失败："+derr.Error(), derr)
		}
		s.settingsRaw, s.settingsExpanded = raw, exp
		s.recordSelfWriteLocked(s.cfgPath, tpl, cfgFileSHA(tpl))
		s.knownDiskHash[s.cfgPath] = filex.SHA256Hex(tpl)
		s.baseHash[s.cfgPath] = filex.SHA256Hex(tpl)
		s.lastConfigErrStr = ""
		rep.ConfigCreated = true
		rep.SettingsReloaded = true
	} else {
		s.knownDiskHash[s.cfgPath] = cfgHash
		s.baseHash[s.cfgPath] = cfgHash
		raw, exp, derr := decodeSettingsTOML(cfgData)
		if derr != nil {
			s.lastConfigErrStr = FormatParseError(ConfigFileName, derr)
			rep.SettingsErr = derr // settingsExpanded 保持内存 last-known-good（初值为 DefaultSettings）
		} else {
			s.settingsRaw, s.settingsExpanded = raw, exp
			s.lastConfigErrStr = ""
			rep.SettingsReloaded = true
		}
	}

	appsData, appsHash, appsExists, err := filex.ReadFileWithHash(s.appsPath)
	if err != nil {
		return rep, domain.NewAppError(domain.ErrPermissionDenied, "load_apps", "读取 apps.json 失败："+err.Error(), err)
	}
	if !appsExists {
		empty := AppsFile{SchemaVersion: domain.SchemaVersion, Apps: []domain.AppEntry{}}
		b, _ := marshalAppsBytes(empty)
		if err := filex.AtomicWriteFile(s.appsPath, b, false); err != nil {
			return rep, domain.NewAppError(domain.ErrPermissionDenied, "init_apps", "初始化默认 apps.json 失败："+err.Error(), err)
		}
		h := filex.SHA256Hex(b)
		s.apps = []domain.AppEntry{}
		s.recordSelfWriteLocked(s.appsPath, b, h)
		s.knownDiskHash[s.appsPath] = h
		s.baseHash[s.appsPath] = h
		s.lastAppsErrStr = ""
		rep.AppsCreated = true
		rep.AppsReloaded = true
	} else {
		s.knownDiskHash[s.appsPath] = appsHash
		s.baseHash[s.appsPath] = appsHash
		apps, derr := parseAppsBytes(appsData)
		if derr != nil {
			s.lastAppsErrStr = FormatParseError(AppsFileName, derr)
			rep.AppsErr = derr
		} else {
			if verr := ValidateApps(apps, s.settingsExpanded.DefaultInstallRoot); verr != nil {
				s.lastAppsErrStr = verr.Error() + "（当前仍使用内存中的有效配置。）"
				rep.AppsErr = verr
			} else {
				s.apps = apps
				s.lastAppsErrStr = ""
				rep.AppsReloaded = true
			}
		}
	}
	return rep, nil
}

// ReloadFromDisk 供外部 Watch 防抖后调用：逐个文件读取并重新校验。
// 只有解析与业务校验全部通过才替换内存 last-known-good；失败时保留旧内存值、不清空 apps、不崩溃。
func (s *Store) ReloadFromDisk(ctx context.Context) ReloadReport {
	_ = ctx
	s.mu.Lock()
	defer s.mu.Unlock()

	rep := ReloadReport{}
	hadBanner := s.lastConfigErrStr != "" || s.lastAppsErrStr != ""

	prevCfgHash := s.knownDiskHash[s.cfgPath]
	prevAppsHash := s.knownDiskHash[s.appsPath]

	cfgData, cfgHash, cfgExists, err := filex.ReadFileWithHash(s.cfgPath)
	if err != nil {
		rep.SettingsErr = err
	} else if cfgExists {
		// 已经从磁盘读取了该文件：清除旧的自写标记，防止后续外部改回相同字节时被误当成自写忽略
		delete(s.lastSelfWriteHash, s.cfgPath)
		s.knownDiskHash[s.cfgPath] = cfgHash
		rep.SettingsChanged = cfgHash != prevCfgHash
		raw, exp, derr := decodeSettingsTOML(cfgData)
		if derr != nil {
			s.lastConfigErrStr = FormatParseError(ConfigFileName, derr)
			rep.SettingsErr = derr
		} else {
			s.settingsRaw, s.settingsExpanded = raw, exp
			s.baseHash[s.cfgPath] = cfgHash
			s.lastConfigErrStr = ""
			rep.SettingsReloaded = true
		}
	} else {
		s.lastConfigErrStr = "配置文件 config.toml 已被外部删除。当前仍使用内存中的有效配置。"
		rep.SettingsErr = errors.New("config.toml 被外部删除")
	}

	appsData, appsHash, appsExists, err := filex.ReadFileWithHash(s.appsPath)
	if err != nil {
		rep.AppsErr = err
	} else if appsExists {
		delete(s.lastSelfWriteHash, s.appsPath)
		s.knownDiskHash[s.appsPath] = appsHash
		rep.AppsChanged = appsHash != prevAppsHash
		apps, derr := parseAppsBytes(appsData)
		if derr != nil {
			s.lastAppsErrStr = FormatParseError(AppsFileName, derr)
			rep.AppsErr = derr
		} else if verr := ValidateApps(apps, s.settingsExpanded.DefaultInstallRoot); verr != nil {
			s.lastAppsErrStr = verr.Error() + " 当前仍使用内存中的有效配置。"
			rep.AppsErr = verr
		} else {
			s.apps = apps
			s.baseHash[s.appsPath] = appsHash
			s.lastAppsErrStr = ""
			rep.AppsReloaded = true
		}
	} else {
		s.lastAppsErrStr = "软件条目文件 apps.json 已被外部删除。当前仍使用内存中的有效条目列表，保存时将重新创建。"
		rep.AppsErr = errors.New("apps.json 被外部删除")
	}

	if hadBanner && s.lastConfigErrStr == "" && s.lastAppsErrStr == "" {
		rep.BannerCleared = true
	}
	return rep
}

// Settings 返回当前 last-known-good 设置（环境变量已展开，切片已深拷贝）。
func (s *Store) Settings() domain.Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.settingsExpanded
	out.ExtraExcludeKeywords = append([]string{}, s.settingsExpanded.ExtraExcludeKeywords...)
	return out
}

// RawSettings 返回未展开环境变量的设置原文（供表单基准比较）。
func (s *Store) RawSettings() domain.Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.settingsRaw
	out.ExtraExcludeKeywords = append([]string{}, s.settingsRaw.ExtraExcludeKeywords...)
	return out
}

// Apps 返回深拷贝的当前有效条目列表。
func (s *Store) Apps() []domain.AppEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneApps(s.apps)
}

// SettingsBaseHash 返回当前内存对应/已知的 config.toml baseHash。
func (s *Store) SettingsBaseHash() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.baseHash[s.cfgPath]
}

// AppsBaseHash 返回当前已知的 apps.json baseHash。
func (s *Store) AppsBaseHash() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.baseHash[s.appsPath]
}

// LastConfigErrorBanner 返回当前 config.toml 错误横幅文本（为空表示无错误）。
func (s *Store) LastConfigErrorBanner() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastConfigErrStr
}

// LastAppsErrorBanner 返回当前 apps.json 错误横幅文本（为空表示无错误）。
func (s *Store) LastAppsErrorBanner() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastAppsErrStr
}

// IsSelfWriteEcho 判断文件变化是否由本进程刚才的原子写触发：
// 读取磁盘文件计算 SHA-256，若等于 lastSelfWriteHash 则返回 true（忽略，不触发重载）。
func (s *Store) IsSelfWriteEcho(fileName string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	full := filepath.Join(s.dataDir, fileName)
	want, ok := s.lastSelfWriteHash[full]
	if !ok {
		return false
	}
	got, exists, err := filex.FileSHA256(full)
	if err != nil || !exists {
		return false
	}
	return got == want
}

// ShouldProcessExternalFile 给定 Watch 报告的文件名，判断是否需要走外部重载（过滤临时文件、.bak 与自写回声）。
func (s *Store) ShouldProcessExternalFile(fileName string) bool {
	base := strings.ToLower(filepath.Base(fileName))
	if base != strings.ToLower(ConfigFileName) && base != strings.ToLower(AppsFileName) {
		return false
	}
	return !s.IsSelfWriteEcho(base)
}

// SaveSettingsOptions 控制设置保存时的冲突与合并语义。
type SaveSettingsOptions struct {
	// Merge 为 true 时：以最新磁盘文本为底，仅写入用户相对 Base 修改过的键（三方合并，外部无关改动与注释不丢）。
	// Merge 为 false 时：把表单完整值写入（若 baseHash 与当前磁盘不一致且非自写，报 ErrConfigConflict 要求用户三选一）。
	Merge bool
	// Base 是打开设置表单时的设置快照（Merge 时用于识别用户改了哪些字段；nil 时相对磁盘当前值 diff）。
	Base *domain.Settings
}

// SaveSettings 保存全局设置。baseHash 传打开设置页时记录到的磁盘哈希（可用 SettingsBaseHash()）。
func (s *Store) SaveSettings(ctx context.Context, next domain.Settings, baseHash string, opts SaveSettingsOptions) (SaveResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if baseHash == "" {
		baseHash = s.baseHash[s.cfgPath]
	}
	next.DefaultInstallRoot = strings.TrimSpace(next.DefaultInstallRoot)
	next.ExtraExcludeKeywords = nonNilStrings(next.ExtraExcludeKeywords)

	// 代理密码剥离与转存（在 ValidateSettings 之前处理，保证 URL 合法）
	pwSaved, err := handleProxyPassword(ctx, &next, s.opts.ProxySecretSink)
	if err != nil {
		return SaveResult{}, err
	}

	curData, curHash, curExists, err := filex.ReadFileWithHash(s.cfgPath)
	if err != nil {
		return SaveResult{}, domain.NewAppError(domain.ErrPermissionDenied, "save_config", "读取磁盘 config.toml 失败："+err.Error(), err)
	}
	if !curExists {
		curData = DefaultSettingsTemplate(next.DefaultInstallRoot)
		curHash = ""
	}

	diskRaw, diskExpanded, derr := decodeSettingsTOML(curData)
	if derr != nil {
		// 磁盘文本当前损坏：非 Merge 允许用户用内存有效表单覆盖修复（baseHash 须匹配或显式 force）；Merge 禁止盲合
		if opts.Merge {
			return SaveResult{}, domain.NewAppError(domain.ErrConfigParse, "save_config",
				"磁盘上的 config.toml 存在语法错误，无法在其上合并。请先选择「重新加载外部版本」修复文件或手动编辑。", derr)
		}
		diskRaw = s.settingsRaw
		diskExpanded = s.settingsExpanded
	}

	if !opts.Merge && curExists {
		if curHash != baseHash && curHash != s.lastSelfWriteHash[s.cfgPath] {
			ce := &ConflictError{Path: s.cfgPath, ExpectedHash: baseHash, ActualHash: curHash}
			return SaveResult{}, domain.NewAppError(domain.ErrConfigConflict, "save_config",
				"磁盘上的 config.toml 已被外部修改。请选择「重新加载外部版本」「合并并保存」或「取消」。", ce)
		}
	}
	// Merge 且 baseHash 不相等时也需保证非自写冲突已获用户确认（调用方传 Merge=true 即代表用户已选「合并并保存」）

	nextCopy := next // 已剥离密码；若 next.DefaultInstallRoot 为空保持校验拦截
	if err := domain.ValidateSettings(nextCopy); err != nil {
		return SaveResult{}, err
	}

	var updates []KeyUpdate
	if opts.Merge {
		// 只把用户在表单里相对基准改动过的字段写回最新磁盘文本（三方字段级合并）
		if opts.Base != nil {
			baseRaw := *opts.Base
			baseExp := *opts.Base
			baseExp.ExpandEnvPaths()
			updates = SettingsUpdatesFromDiff(baseRaw, baseExp, nextCopy)
		} else {
			updates = SettingsUpdatesFromDiff(diskRaw, diskExpanded, nextCopy)
		}
		// 若磁盘原文 proxy_url 原本就夹带密码但本次未产生 diff，也需剥离保证不落盘明文密码
		if cleanDisk, _, _ := SanitizeProxyURL(diskRaw.ProxyURL); cleanDisk != diskRaw.ProxyURL && !hasKeyUpdate(updates, "proxy_url") {
			updates = append(updates, KeyUpdate{Path: []string{"proxy_url"}, Value: cleanDisk})
		}
	} else {
		// 非 Merge 覆盖保存（含用户点「保留我的修改（保存时覆盖）」）：全量写入表单值；
		// default_install_root / proxy_url 未改时保留磁盘原文字面量（保留 %ENV% 形式）。
		updates = fullSettingsUpdates(nextCopy, diskRaw)
	}

	out, err := ApplyUpdates(curData, updates, validateSettingsTOML)
	if err != nil {
		return SaveResult{}, domain.NewAppError(domain.ErrConfigParse, "save_config",
			"写回 config.toml 自检失败（原文件未改动）："+err.Error(), err)
	}
	// 保证落盘后包含完整的 schema_version（若模板缺失）
	if len(out) == 0 {
		out = DefaultSettingsTemplate(nextCopy.DefaultInstallRoot)
	}

	if err := filex.AtomicWriteFile(s.cfgPath, out, true); err != nil {
		return SaveResult{}, domain.NewAppError(domain.ErrPermissionDenied, "save_config", "保存 config.toml 失败："+err.Error(), err)
	}
	rawOut, exp, verr := decodeSettingsTOML(out)
	if verr != nil {
		return SaveResult{}, domain.NewAppError(domain.ErrConfigParse, "save_config", "写后回读校验失败："+verr.Error(), verr)
	}
	h := filex.SHA256Hex(out)
	s.recordSelfWriteLocked(s.cfgPath, out, h)
	s.knownDiskHash[s.cfgPath] = h
	s.baseHash[s.cfgPath] = h
	s.settingsExpanded = exp
	s.settingsRaw = rawOut
	s.lastConfigErrStr = ""
	return SaveResult{Hash: h, ProxyPasswordSaved: pwSaved}, nil
}

func hasKeyUpdate(ups []KeyUpdate, lastKey string) bool {
	for _, u := range ups {
		if len(u.Path) > 0 && u.Path[len(u.Path)-1] == lastKey {
			return true
		}
	}
	return false
}

// fullSettingsUpdates 输出全部设置键；未改动的 default_install_root / proxy_url 直接不进 updates，
// 以 100% 保留用户磁盘上的原始字面量写法（例如单引号 '%LOCALAPPDATA%\Programs' 而非改写成双引号转义形式）。
func fullSettingsUpdates(next domain.Settings, diskRaw domain.Settings) []KeyUpdate {
	ups := []KeyUpdate{
		{Path: []string{"schema_version"}, Value: next.SchemaVersion},
		{Path: []string{"max_parallel_installs"}, Value: next.MaxParallelInstalls},
		{Path: []string{"auto_check_on_launch"}, Value: next.AutoCheckOnLaunch},
		{Path: []string{"include_prerelease_default"}, Value: next.IncludePrerelease},
		{Path: []string{"package_preference"}, Value: next.PackagePreference},
		{Path: []string{"auto_carry_user_changes"}, Value: next.AutoCarryUserChanges},
		{Path: []string{"keep_backup"}, Value: next.KeepBackup},
		{Path: []string{"extra_exclude_keywords"}, Value: nonNilStrings(next.ExtraExcludeKeywords)},
		{Path: []string{"proxy_mode"}, Value: next.ProxyMode},
		{Path: []string{"log_retention_days"}, Value: next.LogRetentionDays},
		{Path: []string{"tools", "seven_zip"}, Value: next.Tools.SevenZip},
		{Path: []string{"tools", "innounp"}, Value: next.Tools.Innounp},
		{Path: []string{"tools", "dark"}, Value: next.Tools.Dark},
	}
	if next.DefaultInstallRoot != diskRaw.DefaultInstallRoot && next.DefaultInstallRoot != domain.ExpandEnvString(diskRaw.DefaultInstallRoot) {
		ups = append(ups, KeyUpdate{Path: []string{"default_install_root"}, Value: next.DefaultInstallRoot})
	}
	cleanDisk, _, _ := SanitizeProxyURL(diskRaw.ProxyURL)
	if next.ProxyURL != cleanDisk || diskRaw.ProxyURL != cleanDisk {
		ups = append(ups, KeyUpdate{Path: []string{"proxy_url"}, Value: next.ProxyURL})
	}
	return ups
}

func (s *Store) recordSelfWriteLocked(path string, _ []byte, sum string) {
	s.lastSelfWriteHash[path] = sum
}

// SaveAppsOptions 控制 apps.json 保存时的冲突与按 id 合并语义。
type SaveAppsOptions struct {
	// Merge 为 true：读取最新磁盘 apps.json，仅把 EditedApps 按 id 合并进去（外部新增的条目原样保留）。
	Merge bool
	// EditedApps 是 Merge 模式下要替换/插入的条目（例如当前编辑保存的那一条，或批量勾选的若干条）。
	EditedApps []domain.AppEntry
	// NewIDs 是本次会话新建、因此在外部磁盘列表中还不存在的 id（区别于“被外部删除”）。
	NewIDs []string
	// RestoreDeleted 当条目在打开表单后被外部删除时，true=恢复此条目，false=不写入该条（对应弹窗两选项）。
	RestoreDeleted bool
}

// SaveApps 保存软件条目。非 Merge 全量写 apps；Merge 按 id 合并 EditedApps 到最新磁盘列表。
func (s *Store) SaveApps(ctx context.Context, apps []domain.AppEntry, baseHash string, opts SaveAppsOptions) (SaveResult, error) {
	_ = ctx
	s.mu.Lock()
	defer s.mu.Unlock()

	if baseHash == "" {
		baseHash = s.baseHash[s.appsPath]
	}

	curData, curHash, curExists, err := filex.ReadFileWithHash(s.appsPath)
	if err != nil {
		return SaveResult{}, domain.NewAppError(domain.ErrPermissionDenied, "save_apps", "读取磁盘 apps.json 失败："+err.Error(), err)
	}

	var toWrite []domain.AppEntry
	mergedExternal := 0

	if opts.Merge {
		var diskApps []domain.AppEntry
		if curExists {
			parsed, perr := parseAppsBytes(curData)
			if perr != nil {
				return SaveResult{}, domain.NewAppError(domain.ErrConfigParse, "save_apps",
					"磁盘上的 apps.json 存在格式错误，无法在其上合并。请先修复文件或选择重新加载。", perr)
			}
			diskApps = parsed
		}
		merged := MergeAppsByID(diskApps, opts.EditedApps, opts.NewIDs, opts.RestoreDeleted)
		toWrite = merged
		for _, d := range diskApps {
			found := false
			for _, e := range opts.EditedApps {
				if e.ID == d.ID {
					found = true
					break
				}
			}
			if !found {
				mergedExternal++
			}
		}
	} else {
		if curExists {
			if curHash != baseHash && curHash != s.lastSelfWriteHash[s.appsPath] {
				ce := &ConflictError{Path: s.appsPath, ExpectedHash: baseHash, ActualHash: curHash}
				return SaveResult{}, domain.NewAppError(domain.ErrConfigConflict, "save_apps",
					"软件条目文件 apps.json 已被外部修改。请选择「重新加载外部版本」「合并并保存」或「取消」。", ce)
			}
		}
		toWrite = cloneApps(apps)
	}

	norm := make([]domain.AppEntry, 0, len(toWrite))
	for _, a := range toWrite {
		na := domain.NormalizeAppEntry(a)
		if strings.TrimSpace(na.ID) == "" {
			return SaveResult{}, domain.NewAppError(domain.ErrConfigParse, "save_apps", "存在 id 为空的软件条目", nil)
		}
		if strings.TrimSpace(na.Name) == "" {
			return SaveResult{}, domain.NewAppError(domain.ErrConfigParse, "save_apps", "存在名称为空的软件条目", nil)
		}
		if na.UpdatedAt == "" {
			na.UpdatedAt = s.opts.NowFunc().Format(time.RFC3339)
		}
		norm = append(norm, na)
	}

	if err := ValidateApps(norm, s.settingsExpanded.DefaultInstallRoot); err != nil {
		return SaveResult{}, err
	}

	af := AppsFile{SchemaVersion: domain.SchemaVersion, Apps: norm}
	b, err := marshalAppsBytes(af)
	if err != nil {
		return SaveResult{}, domain.NewAppError(domain.ErrConfigParse, "save_apps", "序列化 apps.json 失败："+err.Error(), err)
	}
	// 写前自检：反序列化并再次校验
	back, verr := parseAppsBytes(b)
	if verr != nil {
		return SaveResult{}, domain.NewAppError(domain.ErrConfigParse, "save_apps", "写前自检失败："+verr.Error(), verr)
	}
	if verr := ValidateApps(back, s.settingsExpanded.DefaultInstallRoot); verr != nil {
		return SaveResult{}, verr
	}

	if err := filex.AtomicWriteFile(s.appsPath, b, true); err != nil {
		return SaveResult{}, domain.NewAppError(domain.ErrPermissionDenied, "save_apps", "保存 apps.json 失败："+err.Error(), err)
	}
	h := filex.SHA256Hex(b)
	s.recordSelfWriteLocked(s.appsPath, b, h)
	s.knownDiskHash[s.appsPath] = h
	s.baseHash[s.appsPath] = h
	s.apps = back
	s.lastAppsErrStr = ""
	return SaveResult{Hash: h, MergedExternalItems: mergedExternal}, nil
}

// MergeAppsByID 把 edited 按 ID 合并进 disk（保持 disk 原有顺序，外部新增条目不受影响）：
// - edited 中已存在于 disk 的 id：原位替换为新值；
// - disk 中不存在但在 newIDs 中声明为新创建的 id：追加到末尾；
// - disk 中不存在的其他 edited id（说明在表单打开期间被外部删除）：仅当 restoreDeleted=true 时恢复追加，否则跳过。
func MergeAppsByID(disk, edited []domain.AppEntry, newIDs []string, restoreDeleted bool) []domain.AppEntry {
	out := cloneApps(disk)
	if out == nil {
		out = []domain.AppEntry{}
	}
	newSet := make(map[string]bool, len(newIDs))
	for _, id := range newIDs {
		newSet[id] = true
	}
	for _, e := range edited {
		ec := domain.NormalizeAppEntry(e)
		idx := -1
		for i := range out {
			if out[i].ID == ec.ID {
				idx = i
				break
			}
		}
		switch {
		case idx >= 0:
			out[idx] = ec
		case newSet[ec.ID] || restoreDeleted:
			out = append(out, ec)
		}
	}
	return out
}

// ValidateApps 按 §4.2 校验条目列表的合法性与目录唯一性（Windows 大小写不敏感）。
func ValidateApps(entries []domain.AppEntry, defaultRoot string) error {
	if strings.TrimSpace(defaultRoot) == "" {
		defaultRoot = domain.DefaultInstallRootDir()
	}
	seenID := make(map[string]bool, len(entries))
	seenDir := make(map[string]string, len(entries))
	for _, a := range entries {
		if strings.TrimSpace(a.ID) == "" {
			return domain.NewAppError(domain.ErrConfigParse, "validate_apps", "软件条目缺少必填 id", nil)
		}
		if seenID[a.ID] {
			return domain.NewAppError(domain.ErrConfigParse, "validate_apps", "软件条目 id 重复："+a.ID, nil)
		}
		seenID[a.ID] = true

		dirName, err := domain.SanitizeDirName(a.Name)
		if err != nil {
			return err
		}
		root := defaultRoot
		if strings.TrimSpace(a.InstallRootOverride) != "" {
			if !filepath.IsAbs(a.InstallRootOverride) {
				return domain.NewAppError(domain.ErrConfigParse, "validate_apps",
					fmt.Sprintf("条目「%s」的覆盖安装位置必须是绝对路径（当前：%s）", a.Name, a.InstallRootOverride), nil)
			}
			root = a.InstallRootOverride
		}
		target := strings.ToLower(filepath.Clean(filepath.Join(root, dirName)))
		if prevName, dup := seenDir[target]; dup {
			return domain.NewAppError(domain.ErrConfigParse, "validate_apps",
				fmt.Sprintf("该安装目录已被另一个条目使用（%s 与 %s 均指向 %s）", prevName, a.Name, filepath.Clean(filepath.Join(root, dirName))), nil)
		}
		seenDir[target] = a.Name

		switch a.Arch {
		case "", domain.ArchAuto, domain.ArchX64, domain.ArchX86, domain.ArchArm64:
		default:
			return domain.NewAppError(domain.ErrConfigParse, "validate_apps",
				fmt.Sprintf("条目「%s」的架构只能是 auto / x64 / x86 / arm64", a.Name), nil)
		}
		switch a.PackagePreference {
		case "", domain.PkgArchiveFirst, domain.PkgExeFirst, domain.PkgArchiveOnly, domain.PkgExeOnly:
		default:
			return domain.NewAppError(domain.ErrConfigParse, "validate_apps",
				fmt.Sprintf("条目「%s」的包优先级设置不合法", a.Name), nil)
		}
		switch a.Extractor {
		case "", domain.ExtractorAuto, "7z", "innounp", "dark", domain.ExtractorNone:
		default:
			return domain.NewAppError(domain.ErrConfigParse, "validate_apps",
				fmt.Sprintf("条目「%s」的解包器只能是 auto / 7z / innounp / dark / none", a.Name), nil)
		}
		if a.LaunchFile != "" {
			lf := filepath.Clean(a.LaunchFile)
			if filepath.IsAbs(lf) || lf == ".." || strings.HasPrefix(lf, ".."+string(filepath.Separator)) {
				return domain.NewAppError(domain.ErrConfigParse, "validate_apps",
					fmt.Sprintf("条目「%s」的启动文件必须位于安装目录内部（相对路径）", a.Name), nil)
			}
		}
	}
	return nil
}

func parseAppsBytes(data []byte) ([]domain.AppEntry, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errors.New("apps.json 内容为空")
	}
	var apps []domain.AppEntry
	if trimmed[0] == '[' {
		// 兼容早期裸数组格式（§4.2）
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&apps); err != nil {
			return nil, fmt.Errorf("%w：%v", ErrConfigParse, err)
		}
	} else {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		var af AppsFile
		if err := dec.Decode(&af); err != nil {
			return nil, fmt.Errorf("%w：%v", ErrConfigParse, err)
		}
		// 拒绝 JSON 尾部多余内容
		if err := ensureJSONEOF(dec); err != nil {
			return nil, fmt.Errorf("%w：%v", ErrConfigParse, err)
		}
		if af.SchemaVersion != 0 && af.SchemaVersion > domain.SchemaVersion {
			return nil, fmt.Errorf("%w：apps.json 由更新版本生成（schema_version=%d）", ErrConfigParse, af.SchemaVersion)
		}
		apps = af.Apps
	}
	if apps == nil {
		apps = []domain.AppEntry{}
	}
	for i := range apps {
		apps[i] = domain.NormalizeAppEntry(apps[i])
	}
	// 校验必须有唯一非空 id（字段级校验放在 ValidateApps 一并做，这里先查基本结构）
	for _, a := range apps {
		if strings.TrimSpace(a.ID) == "" || strings.TrimSpace(a.Name) == "" {
			return nil, fmt.Errorf("%w：存在缺少 id 或 name 的条目", ErrConfigParse)
		}
	}
	return apps, nil
}

func ensureJSONEOF(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("JSON 文件末尾存在多余内容")
		}
		return err
	}
	return nil
}

func marshalAppsBytes(af AppsFile) ([]byte, error) {
	if af.Apps == nil {
		af.Apps = []domain.AppEntry{}
	}
	b, err := json.MarshalIndent(af, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func cloneApps(in []domain.AppEntry) []domain.AppEntry {
	if in == nil {
		return []domain.AppEntry{}
	}
	b, err := json.Marshal(in)
	if err != nil {
		out := make([]domain.AppEntry, len(in))
		copy(out, in)
		return out
	}
	var out []domain.AppEntry
	if err := json.Unmarshal(b, &out); err != nil {
		out := make([]domain.AppEntry, len(in))
		copy(out, in)
		return out
	}
	if out == nil {
		out = []domain.AppEntry{}
	}
	return out
}

// SortAppsByName 返回按名称（不区分大小写）排序的副本，供需要稳定排序的场景使用。
func SortAppsByName(apps []domain.AppEntry) []domain.AppEntry {
	out := cloneApps(apps)
	sort.SliceStable(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func cfgFileSHA(b []byte) string { return filex.SHA256Hex(b) }
