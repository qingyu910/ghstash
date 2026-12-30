package win32

import (
	"path/filepath"
	"strings"
)

// LongPathDir 为已存在目录或新目录路径返回适合 Win32 调用的形式（路径过长且绝对时加 \\?\ 前缀）。
// 对普通短路径原样返回 filepath.Clean 结果，避免破坏资源管理器或工具对常规路径的显示。
func LongPathDir(p string) string {
	clean := filepath.Clean(p)
	if len(clean) < 240 || !filepath.IsAbs(clean) || strings.HasPrefix(clean, `\\?\`) {
		return clean
	}
	if strings.HasPrefix(clean, `\\`) {
		// UNC \\server\share -> \\?\UNC\server\share
		return `\\?\UNC\` + strings.TrimPrefix(clean, `\\`)
	}
	return `\\?\` + clean
}

// LongPathForFile 给任意文件/目录绝对路径按需加 \\?\ 前缀（用于长路径场景下的 os 文件操作）。
func LongPathForFile(p string) string { return LongPathDir(p) }

// EnsureTrailingSepRemoved 等价于 filepath.Clean（明确语义：保留盘符根 \，去掉非根目录末尾 \）。
func EnsureTrailingSepRemoved(p string) string { return filepath.Clean(p) }
