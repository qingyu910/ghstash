// Package tools 负责外部解包器（7z / innounp / dark 或 wix.exe）的发现、.shim 解析与能力检测缓存。
// 不 import ui，不自动执行包管理器修改系统环境（§8.1）。
package tools

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
)

// 工具 ID 常量（与 AppEntry.Extractor 锁定值一致）
const (
	ID7z      = "7z"
	IDInnoUnp = "innounp"
	IDDark    = "dark"
)

// 来源标识（§8.2）
const (
	SourceManual       = "manual"
	SourcePath         = "path"
	SourceShim         = "shim"
	SourceScoopEnv     = "scoop_env"
	SourceRegistryPath = "registry_path"
	SourceFixed        = "fixed"
)

// 工具 kind（wix.exe 为 wix-cli，命令行分支不同 §9.3.3）
const (
	Kind7z      = "7z"
	KindInnoUnp = "innounp"
	KindDark    = "dark"
	KindWixCLI  = "wix-cli"
)

// ToolCandidate 是发现阶段找到的候选可执行文件（尚未运行探测命令）。
type ToolCandidate struct {
	ID          string // 7z / innounp / dark
	ExePath     string // 解析 .shim 后的真实 exe 完整路径
	Dir         string // ExePath 所在目录（作为子进程 workDir 确保 7z.dll 可加载）
	Source      string // manual / path / scoop_env / registry_path / fixed（shim 解析通过 ViaShim 标识）
	ViaShim     bool
	ShimPath    string // 若经 .shim 解析，记录 shim 路径
	Kind        string // 7z / innounp / dark / wix-cli
	Found       bool   // 文件是否真实存在且非目录
	ManualNote  string // 用户手填路径无效时的提示（例如已回退到自动检测）
	ShimWarning string // .shim 解析失败但回退执行 shim 本体时的提示
}

// SourceLabel 生成设置页展示的中文来源文案（§8.3）。
func (c ToolCandidate) SourceLabel() string {
	base := map[string]string{
		SourceManual:       "手动指定",
		SourcePath:         "PATH",
		SourceShim:         "Scoop .shim",
		SourceScoopEnv:     "Scoop 环境变量",
		SourceRegistryPath: "注册表 PATH",
		SourceFixed:        "默认安装目录",
	}[c.Source]
	if base == "" {
		base = c.Source
	}
	if c.ViaShim {
		base += "（经 .shim 解析）"
	}
	return base
}

// ToolStatus 是能力验证后的工具状态（缓存于内存，设置页直接读取展示）。
type ToolStatus struct {
	ID          string
	ExePath     string
	Dir         string
	Source      string
	ViaShim     bool
	Kind        string // 7z / innounp / dark / wix-cli
	Found       bool
	Ready       bool
	HasDLL      bool // 仅 7z 使用：同级 7z.dll 是否存在
	Version     string
	Formats     []string // 7z i 解析出的格式名集合（如 7z, zip, Nsis, Compound...）
	CapSummary  string
	Problem     string // 不可用原因（设置页黄色/红色说明）
	ManualNote  string
	ShimWarning string
	CheckedAt   time.Time
}

// SourceLabel 同 ToolCandidate.SourceLabel。
func (s ToolStatus) SourceLabel() string {
	return ToolCandidate{Source: s.Source, ViaShim: s.ViaShim}.SourceLabel()
}

// HasFormat 检查 7z 是否声明支持某格式名（大小写不敏感）。
func (s ToolStatus) HasFormat(name string) bool {
	for _, f := range s.Formats {
		if strings.EqualFold(f, name) {
			return true
		}
	}
	return false
}

// DiscoverOptions 发现参数（环境变量与注册表查询函数可注入，方便单测构造任意环境）。
type DiscoverOptions struct {
	Manual        domain.ToolPaths // config.toml [tools] 手动覆盖
	LookupEnv     func(string) string
	QueryRegEnv   func(name string) (string, bool) // 查询 SCOOP / SCOOP_GLOBAL（HKCU/HKLM 合并查找）
	QueryRegPaths func() []string                  // 返回注册表中的用户与系统 Path 原始字符串（已做 REG_EXPAND_SZ 展开）
}

func (o DiscoverOptions) env(key string) string {
	if o.LookupEnv != nil {
		return o.LookupEnv(key)
	}
	// 由 discover.go 里调用 defaultLookupEnv
	return defaultLookupEnv(key)
}

func (o DiscoverOptions) regEnv(key string) (string, bool) {
	if o.QueryRegEnv != nil {
		return o.QueryRegEnv(key)
	}
	return queryRegistryEnv(key)
}

func (o DiscoverOptions) regPaths() []string {
	if o.QueryRegPaths != nil {
		return o.QueryRegPaths()
	}
	return queryRegistryPaths()
}

// DefaultDiscoverOptions 使用系统真实环境与注册表构造发现参数。
func DefaultDiscoverOptions(manual domain.ToolPaths) DiscoverOptions {
	return DiscoverOptions{Manual: manual}
}

// exeDirOf 返回清理后的 exe 目录。
func exeDirOf(p string) string { return filepath.Dir(filepath.Clean(p)) }
