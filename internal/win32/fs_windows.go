//go:build windows

package win32

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

// DiskFreeSpace 返回 path 所在卷的可用磁盘空间字节数（调用方给任意位于该卷的已存在目录）。
func DiskFreeSpace(dir string) (uint64, error) {
	free, _, err := DiskSpace(dir)
	return free, err
}

// DiskSpace 同时返回当前用户可用空间字节数与卷总容量字节数（供空间预算与回收站 5% 容量软提示）。
func DiskSpace(dir string) (freeAvailable, totalBytes uint64, err error) {
	p := LongPathDir(dir)
	root := syscall.StringToUTF16Ptr(p)
	var fa, tb, tf uint64
	err = windows.GetDiskFreeSpaceEx(root, &fa, &tb, &tf)
	if err != nil {
		return 0, 0, fmt.Errorf("查询磁盘空间失败（%s）：%w", dir, err)
	}
	return fa, tb, nil
}

// SetHidden 给目录或文件设置 FILE_ATTRIBUTE_HIDDEN 隐藏属性（用于 .ghstash-staging / .ghstash-backup / .ghstash-dl 目录）。
func SetHidden(path string) error {
	ptr := syscall.StringToUTF16Ptr(LongPathDir(path))
	return windows.SetFileAttributes(ptr, windows.FILE_ATTRIBUTE_HIDDEN)
}

// IsReparsePointInfo 检查 FileInfo 是否带 FILE_ATTRIBUTE_REPARSE_POINT（符号链接 / Junction / 挂载点）。
func IsReparsePointInfo(info os.FileInfo) bool {
	if info == nil || info.Sys() == nil {
		return false
	}
	if wd, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		return wd.FileAttributes&uint32(windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0
	}
	return info.Mode()&os.ModeSymlink != 0
}
