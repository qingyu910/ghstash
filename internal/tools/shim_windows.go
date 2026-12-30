//go:build windows

package tools

import (
	"os"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

func defaultLookupEnv(key string) string { return os.Getenv(key) }

// decodeANSI 用 Windows 当前系统 ANSI 代码页（CP_ACP，通常 GBK 936）把非 UTF-8 字节解码为 UTF-8 字符串。
func decodeANSI(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	proc := kernel32.NewProc("MultiByteToWideChar")
	// CP_ACP = 0
	n, _, _ := proc.Call(0, 0, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 0, 0)
	if n == 0 {
		return string(b)
	}
	buf := make([]uint16, n)
	r, _, _ := proc.Call(0, 0, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), uintptr(unsafe.Pointer(&buf[0])), n)
	if r == 0 {
		return string(b)
	}
	return string(utf16.Decode(buf[:r]))
}
