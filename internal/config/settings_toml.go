package config

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/qingyu910/ghstash/internal/domain"
)

// DefaultSettingsTemplate 返回 §4.1 首次启动生成的带注释 TOML 模板。
// 注意：log_retention_days 必须放在 [tools] 段之前——若放在 [tools] 之后，TOML 会把它解释为
// tools.log_retention_days，触发 DisallowUnknownFields 未知字段错误且根键丢失（已修正文档旧顺序）。
func DefaultSettingsTemplate(installRoot string) []byte {
	root := strings.TrimSpace(installRoot)
	if root == "" {
		root = domain.DefaultInstallRootDir()
	}
	rootLit, err := formatTOMLValue(root, "\n")
	if err != nil {
		rootLit = `"` + strings.ReplaceAll(root, `\`, `\\`) + `"`
	}
	return []byte(`schema_version = 1

# 默认安装上级目录：软件实际安装到 <默认安装位置>\<软件名称>
default_install_root = ` + rootLit + `

# 同时执行安装/更新的最大任务数（1-3，默认 2）
# 注意：处于「等待确认根目录」或「等待处理运行占用」的任务不占用该名额
max_parallel_installs = 2

# 启动时自动检查更新（只检查不下载）
auto_check_on_launch = true

# 默认包含预览版 Release（单个软件可在 apps.json 中覆盖；false 时排除 prerelease 与 draft）
include_prerelease_default = false

# 默认包类型优先级：archive_first（优先 zip/7z）| exe_first（优先离线 NSIS exe）| archive_only（只用 zip/7z）
package_preference = "archive_first"

# 更新时是否自动对比基线并带回「安装后新增或修改的用户文件」（排除二进制与缓存日志）
auto_carry_user_changes = true

# 更新成功后是否保留最近 1 份上一版备份目录（供手动回滚）
keep_backup = true

# 全局额外排除关键词（与内置硬排除叠加，语法见 §7.3）
extra_exclude_keywords = []

# 代理模式：system（跟随系统，支持 WinHTTP 静态代理/PAC/WPAD）| direct（直连）| custom（自定义）
proxy_mode = "system"
# 自定义代理地址，仅在 proxy_mode = "custom" 时生效；支持 http://、https://、socks5://
# 若代理有密码，不要把密码写在这里，程序会剥离 userinfo 中的密码并转存 Windows 凭据管理器
proxy_url = ""

# 日志保留天数
log_retention_days = 30

# 外部解包工具路径手动覆盖；留空表示自动检测（设置页「解包工具」卡片可视化查看）
[tools]
seven_zip = ""
innounp = ""
dark = ""
`)
}

type toolsWire struct {
	SevenZip *string `toml:"seven_zip"`
	Innounp  *string `toml:"innounp"`
	Dark     *string `toml:"dark"`
}

// settingsWire 用指针字段区分“未写字段（取默认值）”与“显式写了 0/空串（必须校验拒绝）”。
type settingsWire struct {
	SchemaVersion        *int      `toml:"schema_version"`
	DefaultInstallRoot   *string   `toml:"default_install_root"`
	MaxParallelInstalls  *int      `toml:"max_parallel_installs"`
	AutoCheckOnLaunch    *bool     `toml:"auto_check_on_launch"`
	IncludePrerelease    *bool     `toml:"include_prerelease_default"`
	PackagePreference    *string   `toml:"package_preference"`
	AutoCarryUserChanges *bool     `toml:"auto_carry_user_changes"`
	KeepBackup           *bool     `toml:"keep_backup"`
	ExtraExcludeKeywords *[]string `toml:"extra_exclude_keywords"`
	ProxyMode            *string   `toml:"proxy_mode"`
	ProxyURL             *string   `toml:"proxy_url"`
	Tools                toolsWire `toml:"tools"`
	LogRetentionDays     *int      `toml:"log_retention_days"`
}

// decodeSettingsTOML 严格解码 config.toml，返回未展开环境变量的原始设置与已展开的内存设置。
func decodeSettingsTOML(data []byte) (raw domain.Settings, expanded domain.Settings, err error) {
	var w settingsWire
	if err := DecodeStrict(data, &w); err != nil {
		return domain.Settings{}, domain.Settings{}, err
	}
	raw = domain.DefaultSettings()
	if w.SchemaVersion != nil {
		raw.SchemaVersion = *w.SchemaVersion
	}
	if w.DefaultInstallRoot != nil {
		raw.DefaultInstallRoot = *w.DefaultInstallRoot
	}
	if w.MaxParallelInstalls != nil {
		raw.MaxParallelInstalls = *w.MaxParallelInstalls
	}
	if w.AutoCheckOnLaunch != nil {
		raw.AutoCheckOnLaunch = *w.AutoCheckOnLaunch
	}
	if w.IncludePrerelease != nil {
		raw.IncludePrerelease = *w.IncludePrerelease
	}
	if w.PackagePreference != nil {
		raw.PackagePreference = *w.PackagePreference
	}
	if w.AutoCarryUserChanges != nil {
		raw.AutoCarryUserChanges = *w.AutoCarryUserChanges
	}
	if w.KeepBackup != nil {
		raw.KeepBackup = *w.KeepBackup
	}
	if w.ExtraExcludeKeywords != nil {
		raw.ExtraExcludeKeywords = append([]string(nil), (*w.ExtraExcludeKeywords)...)
	}
	if w.ProxyMode != nil {
		raw.ProxyMode = *w.ProxyMode
	}
	if w.ProxyURL != nil {
		raw.ProxyURL = *w.ProxyURL
	}
	if w.Tools.SevenZip != nil {
		raw.Tools.SevenZip = *w.Tools.SevenZip
	}
	if w.Tools.Innounp != nil {
		raw.Tools.Innounp = *w.Tools.Innounp
	}
	if w.Tools.Dark != nil {
		raw.Tools.Dark = *w.Tools.Dark
	}
	if w.LogRetentionDays != nil {
		raw.LogRetentionDays = *w.LogRetentionDays
	}
	if raw.ExtraExcludeKeywords == nil {
		raw.ExtraExcludeKeywords = []string{}
	}

	expanded = raw
	expanded.ExpandEnvPaths()
	if err := domain.ValidateSettings(expanded); err != nil {
		return domain.Settings{}, domain.Settings{}, err
	}
	return raw, expanded, nil
}

// validateSettingsTOML 供 ApplyUpdates 写回自检使用。
func validateSettingsTOML(data []byte) error {
	_, _, err := decodeSettingsTOML(data)
	return err
}

// SettingsUpdatesFromDiff 计算从 prevRaw 到 nextExpanded 的局部 TOML 键更新列表。
// 规则：
//   - 只输出发生变化的键（保留未改动行上的原始字面量格式与注释）；
//   - default_install_root 若未改动（等于 prevRaw 或其环境变量展开结果）则不写入，保留用户手写的 %ENV% 形式；
//     若用户改了，写入展开后的绝对路径；
//   - proxy_url 与七z/innounp/dark 路径环境变量同理，未改保留原文字面量。
func SettingsUpdatesFromDiff(prevRaw domain.Settings, prevExpanded domain.Settings, next domain.Settings) []KeyUpdate {
	var updates []KeyUpdate
	add := func(path []string, val any) { updates = append(updates, KeyUpdate{Path: path, Value: val}) }

	if next.SchemaVersion != prevExpanded.SchemaVersion {
		add([]string{"schema_version"}, next.SchemaVersion)
	}
	if next.DefaultInstallRoot != prevRaw.DefaultInstallRoot && next.DefaultInstallRoot != prevExpanded.DefaultInstallRoot {
		add([]string{"default_install_root"}, domain.ExpandEnvString(next.DefaultInstallRoot))
	}
	if next.MaxParallelInstalls != prevExpanded.MaxParallelInstalls {
		add([]string{"max_parallel_installs"}, next.MaxParallelInstalls)
	}
	if next.AutoCheckOnLaunch != prevExpanded.AutoCheckOnLaunch {
		add([]string{"auto_check_on_launch"}, next.AutoCheckOnLaunch)
	}
	if next.IncludePrerelease != prevExpanded.IncludePrerelease {
		add([]string{"include_prerelease_default"}, next.IncludePrerelease)
	}
	if next.PackagePreference != prevExpanded.PackagePreference {
		add([]string{"package_preference"}, next.PackagePreference)
	}
	if next.AutoCarryUserChanges != prevExpanded.AutoCarryUserChanges {
		add([]string{"auto_carry_user_changes"}, next.AutoCarryUserChanges)
	}
	if next.KeepBackup != prevExpanded.KeepBackup {
		add([]string{"keep_backup"}, next.KeepBackup)
	}
	if !slices.Equal(nonNilStrings(next.ExtraExcludeKeywords), nonNilStrings(prevExpanded.ExtraExcludeKeywords)) {
		add([]string{"extra_exclude_keywords"}, nonNilStrings(next.ExtraExcludeKeywords))
	}
	if next.ProxyMode != prevExpanded.ProxyMode {
		add([]string{"proxy_mode"}, next.ProxyMode)
	}
	if next.ProxyURL != prevRaw.ProxyURL && next.ProxyURL != prevExpanded.ProxyURL {
		clean, _, err := SanitizeProxyURL(next.ProxyURL)
		if err == nil {
			add([]string{"proxy_url"}, clean)
		}
	}
	if next.LogRetentionDays != prevExpanded.LogRetentionDays {
		add([]string{"log_retention_days"}, next.LogRetentionDays)
	}
	if next.Tools.SevenZip != prevRaw.Tools.SevenZip && next.Tools.SevenZip != prevExpanded.Tools.SevenZip {
		add([]string{"tools", "seven_zip"}, next.Tools.SevenZip)
	}
	if next.Tools.Innounp != prevRaw.Tools.Innounp && next.Tools.Innounp != prevExpanded.Tools.Innounp {
		add([]string{"tools", "innounp"}, next.Tools.Innounp)
	}
	if next.Tools.Dark != prevRaw.Tools.Dark && next.Tools.Dark != prevExpanded.Tools.Dark {
		add([]string{"tools", "dark"}, next.Tools.Dark)
	}
	return updates
}

// SanitizeProxyURL 按 §4.1 剥离 proxy_url 中的密码（供转存凭据管理器），返回不含密码的 URL 与被剥离的密码。
// 保留用户名（如 http://user@host:7890）以便调试；密码绝不返回在落盘 URL 中。
func SanitizeProxyURL(raw string) (cleanURL string, password string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", "", fmt.Errorf("代理地址无法解析：%w", err)
	}
	if u.User != nil {
		if pw, ok := u.User.Password(); ok && pw != "" {
			password = pw
		}
		username := u.User.Username()
		if username != "" {
			u.User = url.User(username)
		} else {
			u.User = nil
		}
	}
	return u.String(), password, nil
}

// handleProxyPassword 在保存前把 proxy_url 里夹带的密码提取转存并剥离（若配置了 sink）。
func handleProxyPassword(ctx context.Context, next *domain.Settings, sink func(context.Context, string) error) (bool, error) {
	clean, pw, err := SanitizeProxyURL(next.ProxyURL)
	if err != nil {
		return false, domain.NewAppError(domain.ErrConfigParse, "validate_config", err.Error(), err)
	}
	next.ProxyURL = clean
	if pw == "" {
		return false, nil
	}
	if sink == nil {
		// 未配置凭据转存回调时宁可报错也绝不把明文密码写进 config.toml
		return false, domain.NewAppError(domain.ErrConfigParse, "save_config",
			"代理地址包含密码，但未配置系统凭据存储通道，已拒绝写入 config.toml（请改用单独密码框保存）", nil)
	}
	if err := sink(ctx, pw); err != nil {
		return false, domain.NewAppError(domain.ErrConfigParse, "save_config", "保存代理密码到系统凭据管理器失败："+err.Error(), err)
	}
	return true, nil
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
