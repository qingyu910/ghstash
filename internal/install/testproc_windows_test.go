//go:build windows

package install

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func noWindowAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

func winOpenSync(pid uint32) (windows.Handle, error) {
	return windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
}

func winCloseHandle(h windows.Handle) { _ = windows.CloseHandle(h) }

func winWaitZero(h windows.Handle) bool {
	r, _, _ := procWaitSingleObjectLocal.Call(uintptr(h), 0)
	return r == 0 // WAIT_OBJECT_0 = 0 表示进程已退出
}

var procWaitSingleObjectLocal = syscall.NewLazyDLL("kernel32.dll").NewProc("WaitForSingleObject")

var _ = unsafe.Pointer(nil)
