//go:build !windows

package win32

// RecyclePaths 非 Windows 平台占位实现（不在非 Windows 平台发布）。
func RecyclePaths(paths []string) (bool, error) {
	return false, ErrUnsupported
}
