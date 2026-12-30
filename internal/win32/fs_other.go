//go:build !windows

package win32

import "os"

func DiskFreeSpace(dir string) (uint64, error) { return 0, ErrUnsupported }

func DiskSpace(dir string) (freeAvailable, totalBytes uint64, err error) {
	return 0, 0, ErrUnsupported
}

func SetHidden(path string) error { return ErrUnsupported }

func IsReparsePointInfo(info os.FileInfo) bool {
	return info != nil && info.Mode()&os.ModeSymlink != 0
}
