package domain

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// DefaultInstallRootDir 返回系统默认安装上级目录：Windows 下 %LOCALAPPDATA%\Programs。
func DefaultInstallRootDir() string {
	if runtime.GOOS == "windows" {
		if la, ok := os.LookupEnv("LOCALAPPDATA"); ok && strings.TrimSpace(la) != "" {
			return filepath.Join(la, "Programs")
		}
	}
	return filepath.Join(os.TempDir(), "ghstash-programs")
}

// winPercentEnvRe 匹配 Windows 风格的 %VAR% 环境变量引用。
var winPercentEnvRe = regexp.MustCompile(`%([^%]+)%`)

// ExpandEnvString 同时展开 Windows `%VAR%` 与 POSIX `$VAR` / `${VAR}` 环境变量。
// 注意：标准库 os.ExpandEnv 只处理 `$` 语法，不展开 `%LOCALAPPDATA%`（已修正文档 §4.1 的误写）；
// 未定义的环境变量保留原样，便于用户发现拼写错误。
func ExpandEnvString(s string) string {
	s = winPercentEnvRe.ReplaceAllStringFunc(s, func(m string) string {
		name := m[1 : len(m)-1]
		if v, ok := os.LookupEnv(name); ok {
			return v
		}
		return m
	})
	return os.ExpandEnv(s)
}

// DefaultSettings 返回 §4.1 默认首次启动配置。
func DefaultSettings() Settings {
	return Settings{
		SchemaVersion:        SchemaVersion,
		DefaultInstallRoot:   DefaultInstallRootDir(),
		MaxParallelInstalls:  2,
		AutoCheckOnLaunch:    true,
		IncludePrerelease:    false,
		PackagePreference:    PkgArchiveFirst,
		AutoCarryUserChanges: true,
		KeepBackup:           true,
		ExtraExcludeKeywords: []string{},
		ProxyMode:            ProxySystem,
		ProxyURL:             "",
		LogRetentionDays:     30,
	}
}

// DefaultSettingsNormalized 将磁盘读入的 Settings 补齐缺省零值（例如老配置少了可选字段时）。
func (s *Settings) FillDefaults() {
	d := DefaultSettings()
	if s.SchemaVersion == 0 {
		s.SchemaVersion = SchemaVersion
	}
	if s.DefaultInstallRoot == "" {
		s.DefaultInstallRoot = d.DefaultInstallRoot
	}
	if s.MaxParallelInstalls == 0 {
		s.MaxParallelInstalls = d.MaxParallelInstalls
	}
	if s.PackagePreference == "" {
		s.PackagePreference = d.PackagePreference
	}
	if s.ProxyMode == "" {
		s.ProxyMode = d.ProxyMode
	}
	if s.LogRetentionDays == 0 {
		s.LogRetentionDays = d.LogRetentionDays
	}
	if s.ExtraExcludeKeywords == nil {
		s.ExtraExcludeKeywords = []string{}
	}
}

// ExpandEnvPaths 展开配置中的环境变量（§4.1 支持 %VAR% 与 $VAR 两种写法）。
func (s *Settings) ExpandEnvPaths() {
	s.DefaultInstallRoot = ExpandEnvString(s.DefaultInstallRoot)
	s.ProxyURL = ExpandEnvString(s.ProxyURL)
	s.Tools.SevenZip = ExpandEnvString(s.Tools.SevenZip)
	s.Tools.Innounp = ExpandEnvString(s.Tools.Innounp)
	s.Tools.Dark = ExpandEnvString(s.Tools.Dark)
}

// ValidateSettings 按 §4.1 规则校验全局配置。
func ValidateSettings(s Settings) error {
	if s.SchemaVersion != SchemaVersion {
		if s.SchemaVersion > SchemaVersion {
			return NewAppError(ErrConfigParse, "load_config", "配置文件由更新版本的工具生成，拒绝覆盖", nil)
		}
		return NewAppError(ErrConfigParse, "load_config", fmt.Sprintf("schema_version 必须为 %d（当前 %d）", SchemaVersion, s.SchemaVersion), nil)
	}
	root := strings.TrimSpace(s.DefaultInstallRoot)
	if root == "" || !filepath.IsAbs(root) {
		return NewAppError(ErrConfigParse, "validate_config", "默认安装位置必须是非空的绝对路径（例如 D:\\Apps）", nil)
	}
	// 系统目录（%WINDIR%）禁止作为默认上级位置
	if winDir := os.Getenv("WINDIR"); winDir != "" {
		if isPathWithinOrEqual(root, winDir) {
			return NewAppError(ErrPermissionDenied, "validate_config", "默认安装位置不能位于 Windows 系统目录内", nil)
		}
	}
	if s.MaxParallelInstalls < 1 || s.MaxParallelInstalls > 3 {
		return NewAppError(ErrConfigParse, "validate_config", "同时执行安装/更新任务数限定为 1–3", nil)
	}
	switch s.PackagePreference {
	case PkgArchiveFirst, PkgExeFirst, PkgArchiveOnly:
	default:
		return NewAppError(ErrConfigParse, "validate_config", "package_preference 只能是 archive_first / exe_first / archive_only（exe_only 单体直通仅支持在单个软件中设置）", nil)
	}
	switch s.ProxyMode {
	case ProxySystem, ProxyDirect, ProxyCustom:
	default:
		return NewAppError(ErrConfigParse, "validate_config", "proxy_mode 只能是 system / direct / custom", nil)
	}
	if s.ProxyMode == ProxyCustom {
		u, err := url.Parse(strings.TrimSpace(s.ProxyURL))
		if err != nil || u.Host == "" {
			return NewAppError(ErrConfigParse, "validate_config", "自定义代理地址格式不正确（需包含主机，例如 http://127.0.0.1:7890）", err)
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "socks5", "socks5h":
		default:
			return NewAppError(ErrConfigParse, "validate_config", "自定义代理 scheme 仅允许 http、https、socks5、socks5h", nil)
		}
	}
	if s.LogRetentionDays < 1 || s.LogRetentionDays > 365 {
		return NewAppError(ErrConfigParse, "validate_config", "日志保留天数限定在 1–365 之间", nil)
	}
	return nil
}

func isPathWithinOrEqual(child, parent string) bool {
	c := strings.ToLower(filepath.Clean(child))
	p := strings.ToLower(filepath.Clean(parent))
	if c == p {
		return true
	}
	sep := string(filepath.Separator)
	if !strings.HasSuffix(p, sep) {
		p += sep
	}
	return strings.HasPrefix(c, p)
}

// IsPathWithinOrEqual 导出路径包含/相等比较（忽略大小写，防兄弟前缀误判），供 install 包路径白名单复用。
func IsPathWithinOrEqual(child, parent string) bool { return isPathWithinOrEqual(child, parent) }

var reservedDeviceNameRe = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[1-9]|lpt[1-9])(\..*)?$`)

// SanitizeDirName 按 §4.2 规则把软件名称转为合法 Windows 文件夹名：
// 1) 非法字符与控制字符替换为 '_'；2) 去掉末尾空格和点；3) 拒绝空/'.'/'..'；
// 4) 拒绝 Windows 保留设备名（含 CON.txt 等带扩展名形式），返回错误而不是静默加前缀改名。
func SanitizeDirName(name string) (string, error) {
	var b strings.Builder
	for _, r := range name {
		if r < 0x20 || strings.ContainsRune(`<>:"/\|?*`, r) {
			b.WriteRune('_')
		} else {
			b.WriteRune(r)
		}
	}
	s := strings.TrimRight(b.String(), " .")
	if s == "" || s == "." || s == ".." {
		return "", NewAppError(ErrRepoURLInvalid, "validate_name", "软件名称不能为空，也不能只由非法字符或点号组成", nil)
	}
	if reservedDeviceNameRe.MatchString(s) {
		return "", NewAppError(ErrRepoURLInvalid, "validate_name", fmt.Sprintf("软件名称 %q 与 Windows 保留设备名冲突（如 CON、PRN、COM1），请换一个名称", s), nil)
	}
	return s, nil
}

// NormalizeAppEntry 补齐 AppEntry 默认值并做包优先级 / 解包器联动归一，返回副本：
// - package_preference = exe_only ⇒ extractor = none；
// - extractor = none 且 package_preference 为空（跟随全局）⇒ package_preference = exe_only；
// - extractor = none 但显式给了其他非直通 package_preference ⇒ 以包优先级为准，extractor 归位 auto。
func NormalizeAppEntry(a AppEntry) AppEntry {
	if a.Arch == "" {
		a.Arch = ArchAuto
	}
	if a.Extractor == "" {
		a.Extractor = ExtractorAuto
	}
	switch {
	case a.PackagePreference == PkgExeOnly:
		a.Extractor = ExtractorNone
	case a.Extractor == ExtractorNone && a.PackagePreference == "":
		a.PackagePreference = PkgExeOnly
	case a.Extractor == ExtractorNone:
		a.Extractor = ExtractorAuto
	}
	if a.IncludeKeywords == nil {
		a.IncludeKeywords = []string{}
	}
	if a.ExcludeKeywords == nil {
		a.ExcludeKeywords = []string{}
	}
	if a.PreserveExtraPaths == nil {
		a.PreserveExtraPaths = []string{}
	}
	return a
}
