//go:build windows

package win32

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

var (
	clsidShellLink = mustGUID("{00021401-0000-0000-C000-000000000046}")
	iidIShellLinkW = mustGUID("{000214F9-0000-0000-C000-000000000046}")
	iidIPersistFil = mustGUID("{0000010B-0000-0000-C000-000000000046}")
)

// ShortcutSpec 描述一个由本工具管理的 .lnk。
type ShortcutSpec struct {
	LinkPath     string
	Target       string
	WorkingDir   string
	Arguments    string
	Description  string
	IconLocation string // 形如 "C:\app.exe,0"；留空不设置
}

// ShortcutInfo 是读回的快捷方式内容（用于校验与测试）。
type ShortcutInfo struct {
	Target      string
	WorkingDir  string
	Arguments   string
	Description string
}

// CreateShortcut 创建或覆盖一个 .lnk，并写入 WorkingDirectory。
func CreateShortcut(spec ShortcutSpec) error {
	if spec.LinkPath == "" || spec.Target == "" {
		return errors.New("快捷方式路径与目标不能为空")
	}
	if !strings.EqualFold(filepathExt(spec.LinkPath), ".lnk") {
		return errors.New("快捷方式路径后缀必须是 .lnk")
	}
	return withSTA(func() error {
		return createShortcutInSTA(spec)
	})
}

func createShortcutInSTA(spec ShortcutSpec) error {
	link, err := coCreateInstance(clsidShellLink, iidIShellLinkW)
	if err != nil {
		return err
	}
	defer comRelease(link)

	pf, err := comQueryInterface(link, iidIPersistFil)
	if err != nil {
		return err
	}
	defer comRelease(pf)

	setString := func(slot int, value string) error {
		p16, e := syscall.UTF16PtrFromString(value)
		if e != nil {
			return e
		}
		r, _, _ := syscall.SyscallN(comMethod(link, slot), uintptr(link), uintptr(unsafe.Pointer(p16)))
		return hresultError("IShellLinkW 属性写入", uint32(r))
	}

	// SetPath = 20, SetWorkingDirectory = 9, SetArguments = 11, SetDescription = 7, SetIconLocation = 17
	if err := setString(20, spec.Target); err != nil {
		return err
	}
	if spec.WorkingDir != "" {
		if err := setString(9, spec.WorkingDir); err != nil {
			return err
		}
	}
	if spec.Arguments != "" {
		if err := setString(11, spec.Arguments); err != nil {
			return err
		}
	}
	if spec.Description != "" {
		if err := setString(7, spec.Description); err != nil {
			return err
		}
	}
	if spec.IconLocation != "" {
		if err := setString(17, spec.IconLocation); err != nil {
			return err
		}
	}

	path16, err := syscall.UTF16PtrFromString(spec.LinkPath)
	if err != nil {
		return err
	}
	// IPersistFile::Save slot = 6（参数：pszFileName, fRemember BOOL=TRUE）
	r, _, _ := syscall.SyscallN(comMethod(pf, 6), uintptr(pf), uintptr(unsafe.Pointer(path16)), 1)
	return hresultError("IPersistFile.Save", uint32(r))
}

// ReadShortcut 读回 .lnk 的 TargetPath 与 WorkingDirectory 等字段。
func ReadShortcut(linkPath string) (ShortcutInfo, error) {
	var info ShortcutInfo
	err := withSTA(func() error {
		link, err := coCreateInstance(clsidShellLink, iidIShellLinkW)
		if err != nil {
			return err
		}
		defer comRelease(link)

		pf, err := comQueryInterface(link, iidIPersistFil)
		if err != nil {
			return err
		}
		defer comRelease(pf)

		path16, err := syscall.UTF16PtrFromString(linkPath)
		if err != nil {
			return err
		}
		// IPersistFile::Load slot = 5
		r, _, _ := syscall.SyscallN(comMethod(pf, 5), uintptr(pf), uintptr(unsafe.Pointer(path16)), 0)
		if e := hresultError("IPersistFile.Load", uint32(r)); e != nil {
			return e
		}

		// GetPath slot = 3 (pszFile, cch int32, pfd *WIN32_FIND_DATAW=nil, fFlags=0)
		buf := make([]uint16, 1024)
		r, _, _ = syscall.SyscallN(comMethod(link, 3), uintptr(link), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0)
		if e := hresultError("IShellLinkW.GetPath", uint32(r)); e != nil {
			return e
		}
		info.Target = utf16Decode(buf)

		// GetWorkingDirectory slot = 8
		buf2 := make([]uint16, 1024)
		r, _, _ = syscall.SyscallN(comMethod(link, 8), uintptr(link), uintptr(unsafe.Pointer(&buf2[0])), uintptr(len(buf2)))
		if e := hresultError("IShellLinkW.GetWorkingDirectory", uint32(r)); e != nil {
			return e
		}
		info.WorkingDir = utf16Decode(buf2)

		// GetArguments slot = 10
		buf3 := make([]uint16, 1024)
		r, _, _ = syscall.SyscallN(comMethod(link, 10), uintptr(link), uintptr(unsafe.Pointer(&buf3[0])), uintptr(len(buf3)))
		if uint32(r) == 0 {
			info.Arguments = utf16Decode(buf3)
		}

		// GetDescription slot = 6
		buf4 := make([]uint16, 1024)
		r, _, _ = syscall.SyscallN(comMethod(link, 6), uintptr(link), uintptr(unsafe.Pointer(&buf4[0])), uintptr(len(buf4)))
		if uint32(r) == 0 {
			info.Description = utf16Decode(buf4)
		}
		return nil
	})
	return info, err
}

func utf16Decode(b []uint16) string {
	for i, c := range b {
		if c == 0 {
			return string(utf16.Decode(b[:i]))
		}
	}
	return string(utf16.Decode(b))
}

func filepathExt(p string) string {
	for i := len(p) - 1; i >= 0 && p[i] != '\\' && p[i] != '/'; i-- {
		if p[i] == '.' {
			return p[i:]
		}
	}
	return ""
}

// RemoveManagedShortcut 删除一个 .lnk 文件（调用方须保证路径来自 managed_shortcuts 白名单）。
func RemoveManagedShortcut(lnkPath string) error {
	if !strings.EqualFold(filepathExt(lnkPath), ".lnk") {
		return errors.New("拒绝删除非 .lnk 后缀文件")
	}
	err := os.Remove(lnkPath)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
