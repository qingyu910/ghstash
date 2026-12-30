//go:build !windows

package win32

import (
	"context"
	"time"
)

// RunManaged 非 Windows 平台占位实现（不在非 Windows 平台发布；纯逻辑包测试走 stub）。
func RunManaged(ctx context.Context, exe string, args []string, workDir string, timeout time.Duration, tailCap int) (RunResult, error) {
	return RunResult{}, ErrUnsupported
}

// RunManagedEx 非 Windows 占位实现。
func RunManagedEx(ctx context.Context, opts ManagedOptions) (ManagedResult, error) {
	return ManagedResult{}, ErrUnsupported
}
