//go:build windows

package config

import "github.com/vivaui/viva/app"

type vivaWatchHandle struct{ w *app.DirectoryWatch }

func (h *vivaWatchHandle) Changes(buf []string) ([]string, bool) {
	ch := h.w.Changes(buf)
	return ch.Names, ch.Resync
}

func (h *vivaWatchHandle) Close() { h.w.Close() }

// NewVivaWatchBackend 返回基于 Viva app.WatchDirectory（Windows ReadDirectoryChangesW）的监听后端。
// 满足 wake 契约：wake 只被 DirectoryMonitor 传入的非阻塞函数，内部绝不读文件或调 Close。
func NewVivaWatchBackend() WatchBackend {
	return func(dir string, wake func()) (WatcherHandle, error) {
		w, err := app.WatchDirectory(dir, wake)
		if err != nil {
			return nil, err
		}
		return &vivaWatchHandle{w: w}, nil
	}
}
