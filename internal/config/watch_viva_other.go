//go:build !windows

package config

import "errors"

// NewVivaWatchBackend 非 Windows 平台无 Viva 桌面 Watch 后端（返回错误由上层降级为手动重载按钮，§5.3）。
func NewVivaWatchBackend() WatchBackend {
	return func(dir string, wake func()) (WatcherHandle, error) {
		return nil, errors.New("当前平台不支持 Viva WatchDirectory")
	}
}
