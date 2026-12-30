//go:build windows

package filex

import "golang.org/x/sys/windows"

// moveFileReplace 使用 MoveFileEx(MOVEFILE_REPLACE_EXISTING | MOVEFILE_WRITE_THROUGH)
// 确保替换元数据落盘（§5.1 说明：目录 fsync 在 Windows 不可用，文件替换用 WRITE_THROUGH 加强持久性）。
func moveFileReplace(from, to string) error {
	return windows.MoveFileEx(
		windows.StringToUTF16Ptr(from),
		windows.StringToUTF16Ptr(to),
		windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH,
	)
}
