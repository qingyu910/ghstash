package install

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/qingyu910/ghstash/internal/domain"
)

// ProcessInfo 正在运行的占用进程信息（用于运行占用弹窗展示）。
type ProcessInfo struct {
	PID     uint32 `json:"pid"`
	Name    string `json:"name"`
	ExePath string `json:"exe_path"`
}

// RunningAppsError 包装 E_APP_RUNNING 并附带结构化进程列表，UI 弹窗直接渲染列表无需解析字符串。
type RunningAppsError struct {
	AppError  *domain.AppError
	Processes []ProcessInfo
}

func (e *RunningAppsError) Error() string {
	if e == nil || e.AppError == nil {
		return ""
	}
	return e.AppError.Error()
}

func (e *RunningAppsError) Unwrap() error { return e.AppError }

func newRunningAppsError(procs []ProcessInfo) *RunningAppsError {
	msg := fmt.Sprintf("检测到 %d 个程序进程正在从该安装目录运行，请先关闭后再继续", len(procs))
	ae := domain.NewAppError(domain.ErrAppRunning, "process_check", msg, nil)
	return &RunningAppsError{AppError: ae, Processes: procs}
}

// NormalizeExePath 规范化可执行文件路径用于比较：去 \\?\ 前缀、filepath.Clean、去末尾反斜杠、转小写。
func NormalizeExePath(p string) string {
	p = strings.TrimSpace(p)
	switch {
	case strings.HasPrefix(p, `\\?\UNC\`):
		p = `\\` + strings.TrimPrefix(p, `\\?\UNC\`)
	case strings.HasPrefix(p, `\??\UNC\`):
		p = `\\` + strings.TrimPrefix(p, `\??\UNC\`)
	case strings.HasPrefix(p, `\\?\`):
		p = strings.TrimPrefix(p, `\\?\`)
	case strings.HasPrefix(p, `\??\`):
		p = strings.TrimPrefix(p, `\??\`)
	}
	clean := filepath.Clean(p)
	clean = strings.TrimRight(clean, `\`)
	return strings.ToLower(clean)
}

// IsExePathInsideDir 判断 exePath 是否位于 targetDir 目录内部（防兄弟前缀误判：
// D:\Apps\Pot 只命中 D:\Apps\Pot\a.exe，绝不命中 D:\Apps\Pot-2\b.exe 或 D:\Apps\Potx.exe）。
func IsExePathInsideDir(exePath, targetDir string) bool {
	exe := NormalizeExePath(exePath)
	root := NormalizeExePath(targetDir)
	if exe == "" || root == "" {
		return false
	}
	rootWithSep := root + `\`
	return strings.HasPrefix(exe, rootWithSep)
}

// IsPathInsideOrEqual 判断 path 是否等于 parent 或位于 parent 内部（纯字符串路径层级比较，大小写不敏感，防兄弟前缀）。
func IsPathInsideOrEqual(path, parent string) bool {
	p := NormalizeExePath(path)
	r := NormalizeExePath(parent)
	if p == "" || r == "" {
		return false
	}
	return p == r || strings.HasPrefix(p, r+`\`)
}
