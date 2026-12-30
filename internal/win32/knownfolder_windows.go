//go:build windows

package win32

import "golang.org/x/sys/windows"

// DesktopDir 返回当前用户桌面真实路径（自动兼容 OneDrive 重定向）。
func DesktopDir() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_Desktop, 0)
}

// StartMenuProgramsDir 返回当前用户开始菜单 Programs 目录。
func StartMenuProgramsDir() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_Programs, 0)
}
