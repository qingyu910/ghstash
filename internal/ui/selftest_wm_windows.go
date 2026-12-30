//go:build windows

package ui

import (
	"errors"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	stUser32       = windows.NewLazySystemDLL("user32.dll")
	stProcFindWinW = stUser32.NewProc("FindWindowW")
	stProcPostMsgW = stUser32.NewProc("PostMessageW")
)

const stWMClose = 0x0010

func postWindowCloseByTitle(title string) error {
	t16, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return err
	}
	hwnd, _, _ := syscall.SyscallN(stProcFindWinW.Addr(), 0, uintptr(unsafe.Pointer(t16)))
	if hwnd == 0 {
		return errors.New("FindWindowW 未找到测试窗口")
	}
	ok, _, _ := syscall.SyscallN(stProcPostMsgW.Addr(), hwnd, stWMClose, 0, 0)
	if ok == 0 {
		return errors.New("PostMessageW(WM_CLOSE) 失败")
	}
	return nil
}
