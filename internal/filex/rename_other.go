//go:build !windows

package filex

import "os"

// moveFileReplace 非 Windows 平台使用 POSIX rename 原子替换。
func moveFileReplace(from, to string) error {
	return os.Rename(from, to)
}
