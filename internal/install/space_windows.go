//go:build windows

package install

import (
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

const (
	winDriveUnknown   = 0
	winDriveNoRootDir = 1
	winDriveFixed     = 3
	winDriveRemovable = 2
	winDriveRemote    = 4
)

func isExistingDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func getDriveType(dir string) uint32 {
	vol := volumeRootOf(dir)
	if vol == "" {
		return winDriveRemote // UNC 或非法盘符路径按网络/非本地处理
	}
	ptr := syscall.StringToUTF16Ptr(vol)
	return windows.GetDriveType(ptr)
}
