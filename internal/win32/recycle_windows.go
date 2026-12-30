//go:build windows

package win32

import (
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	clsidFileOperation = mustGUID("{3AD05575-8857-4850-9277-11B85BDB8E09}")
	iidIFileOperation  = mustGUID("{947AAB5F-0A5C-4C13-B4D6-4BF7836FC9F8}")
	iidIShellItem      = mustGUID("{43826D1E-E718-42EE-BC55-A1E261C37BFE}")

	modShell32                      = windows.NewLazySystemDLL("shell32.dll")
	procSHCreateItemFromParsingName = modShell32.NewProc("SHCreateItemFromParsingName")
)

// RecyclePaths 将给定路径逐项移入 Windows 回收站。
// 返回 (aborted, err)：当用户在系统原生确认框中点“否”或中止操作时，返回 (true, ErrUserCancelled)。
// 只有所有项都被接受移入回收站时才返回 (false, nil)；是否全部已从磁盘消失由调用方进一步检查。
func RecyclePaths(paths []string) (bool, error) {
	if len(paths) == 0 {
		return false, nil
	}
	absPaths := make([]string, len(paths))
	for i, p := range paths {
		ap, e := filepath.Abs(p)
		if e != nil {
			return false, e
		}
		absPaths[i] = ap
	}
	var abortedRes bool
	err := withSTA(func() error {
		var errIn error
		abortedRes, errIn = recycleInSTA(absPaths)
		return errIn
	})
	return abortedRes, err
}

func recycleInSTA(paths []string) (bool, error) {
	// IFileOperation 只在 STA 中工作。
	fo, err := coCreateInstance(clsidFileOperation, iidIFileOperation)
	if err != nil {
		return false, err
	}
	// 释放顺序：所有创建的 IShellItem 逆序释放，最后释放 IFileOperation。
	items := make([]unsafe.Pointer, 0, len(paths))
	defer func() {
		for i := len(items) - 1; i >= 0; i-- {
			comRelease(items[i])
		}
		comRelease(fo)
	}()

	// SetOperationFlags vtable slot = 5（IUnknown 0-2，Advise 3，Unadvise 4，SetOperationFlags 5）
	flags := RecycleOperationFlags()
	r, _, _ := syscall.SyscallN(comMethod(fo, 5), uintptr(fo), uintptr(flags))
	if e := hresultError("IFileOperation.SetOperationFlags", uint32(r)); e != nil {
		return false, e
	}

	for _, p := range paths {
		var item unsafe.Pointer
		p16, e := syscall.UTF16PtrFromString(p)
		if e != nil {
			return false, e
		}
		hr, _, _ := syscall.SyscallN(
			procSHCreateItemFromParsingName.Addr(),
			uintptr(unsafe.Pointer(p16)),
			0, // IBindCtx = nil
			uintptr(unsafe.Pointer(iidIShellItem)),
			uintptr(unsafe.Pointer(&item)),
		)
		if uint32(hr) != 0 || item == nil {
			return false, hresultError("SHCreateItemFromParsingName("+p+")", uint32(hr))
		}
		items = append(items, item)

		// DeleteItem vtable slot = 18
		r, _, _ = syscall.SyscallN(comMethod(fo, 18), uintptr(fo), uintptr(item), 0)
		if e := hresultError("IFileOperation.DeleteItem("+p+")", uint32(r)); e != nil {
			return false, e
		}
	}

	// PerformOperations vtable slot = 21
	r, _, _ = syscall.SyscallN(comMethod(fo, 21), uintptr(fo))
	hrPerform := uint32(r)
	if hrPerform == hrFromWinCancel || hrPerform == hrEAbort {
		return true, ErrUserCancelled
	}
	if e := hresultError("IFileOperation.PerformOperations", hrPerform); e != nil {
		// 即使用户在确认框中取消导致系统返回其他包装码，仍检查 aborted 标志兜底。
		var abortedFlag int32
		ra, _, _ := syscall.SyscallN(comMethod(fo, 22), uintptr(fo), uintptr(unsafe.Pointer(&abortedFlag)))
		if uint32(ra) == 0 && abortedFlag != 0 {
			return true, ErrUserCancelled
		}
		return false, e
	}

	// GetAnyOperationsAborted vtable slot = 22
	var abortedFlag int32
	r, _, _ = syscall.SyscallN(comMethod(fo, 22), uintptr(fo), uintptr(unsafe.Pointer(&abortedFlag)))
	if e := hresultError("IFileOperation.GetAnyOperationsAborted", uint32(r)); e != nil {
		return false, e
	}
	if abortedFlag != 0 {
		return true, ErrUserCancelled
	}
	return false, nil
}
