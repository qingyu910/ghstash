//go:build windows

package win32

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	coInitApartmentThreaded = 0x2
	coInitDisableOLE1DDE    = 0x4
	clsctxInprocServer      = 0x1

	hrSOK            uint32 = 0x00000000
	hrSFalse         uint32 = 0x00000001
	hrRPCChangedMode uint32 = 0x80010106
	hrEAbort         uint32 = 0x80004004
	hrFromWinCancel  uint32 = 0x800704C7 // HRESULT_FROM_WIN32(ERROR_CANCELLED = 1223)
)

var (
	modOle32                = windows.NewLazySystemDLL("ole32.dll")
	procOleCoInitializeEx   = modOle32.NewProc("CoInitializeEx")
	procOleCoUninitialize   = modOle32.NewProc("CoUninitialize")
	procOleCoCreateInstance = modOle32.NewProc("CoCreateInstance")
)

func mustGUID(s string) *windows.GUID {
	g, err := windows.GUIDFromString(s)
	if err != nil {
		panic("win32: invalid GUID literal " + s + ": " + err.Error())
	}
	return &g
}

// rawCoInitializeEx 返回原始 HRESULT（S_OK=0 / S_FALSE=1 均视为成功并需配对 CoUninitialize）。
func rawCoInitializeEx() uint32 {
	r, _, _ := syscall.SyscallN(procOleCoInitializeEx.Addr(), 0, coInitApartmentThreaded|coInitDisableOLE1DDE)
	return uint32(r)
}

func rawCoUninitialize() {
	_, _, _ = syscall.SyscallN(procOleCoUninitialize.Addr())
}

// withSTA 在当前线程（或 RPC_E_CHANGED_MODE 时换新的独立 goroutine 线程）以 STA 模式执行 COM 调用。
func withSTA(fn func() error) error {
	r, err := runSTAOnLockedThread(fn)
	if err == nil && r == hrRPCChangedMode {
		type res struct {
			r   uint32
			err error
		}
		ch := make(chan res, 1)
		go func() {
			r2, e2 := runSTAOnLockedThread(fn)
			ch <- res{r: r2, err: e2}
		}()
		res2 := <-ch
		if res2.r != 0 && res2.r != hrSOK && res2.r != hrSFalse {
			return fmt.Errorf("COM STA 初始化失败（HRESULT 0x%08X）", res2.r)
		}
		return res2.err
	}
	if r != 0 && r != hrSOK && r != hrSFalse {
		return fmt.Errorf("COM 初始化失败（HRESULT 0x%08X）", r)
	}
	return err
}

func runSTAOnLockedThread(fn func() error) (uint32, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr := rawCoInitializeEx()
	if hr != hrSOK && hr != hrSFalse {
		return hr, nil
	}
	defer rawCoUninitialize()
	return 0, fn()
}

func coCreateInstance(clsid, iid *windows.GUID) (unsafe.Pointer, error) {
	var pv unsafe.Pointer
	hr, _, _ := syscall.SyscallN(
		procOleCoCreateInstance.Addr(),
		uintptr(unsafe.Pointer(clsid)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(iid)),
		uintptr(unsafe.Pointer(&pv)),
	)
	if uint32(hr) != hrSOK || pv == nil {
		return nil, fmt.Errorf("CoCreateInstance 失败（HRESULT 0x%08X）", uint32(hr))
	}
	return pv, nil
}

func comQueryInterface(obj unsafe.Pointer, iid *windows.GUID) (unsafe.Pointer, error) {
	if obj == nil {
		return nil, syscall.EINVAL
	}
	var out unsafe.Pointer
	fn := comMethod(obj, 0) // IUnknown::QueryInterface
	hr, _, _ := syscall.SyscallN(fn, uintptr(obj), uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	if int32(hr) < 0 || out == nil {
		return nil, fmt.Errorf("QueryInterface 失败（HRESULT 0x%08X）", uint32(hr))
	}
	return out, nil
}

func comRelease(obj unsafe.Pointer) {
	if obj == nil {
		return
	}
	fn := comMethod(obj, 2) // IUnknown::Release
	_, _, _ = syscall.SyscallN(fn, uintptr(obj))
}

type comVTable [64]uintptr

type comInterfaceLayout struct {
	lpVtbl *comVTable
}

// comMethod 返回 COM 接口 vtable 中指定下标的方法地址（全程保持指针类型以通过 unsafeptr 检查）。
func comMethod(obj unsafe.Pointer, index int) uintptr {
	if obj == nil || index < 0 || index >= 64 {
		panic("win32: invalid COM method slot")
	}
	layout := (*comInterfaceLayout)(unsafe.Pointer(obj))
	return layout.lpVtbl[index]
}

func hresultError(op string, hr uint32) error {
	if int32(hr) >= 0 {
		return nil
	}
	// HRESULT_FROM_WIN32: Facility == 7
	if (hr & 0xFFFF0000) == 0x80070000 {
		return fmt.Errorf("%s 失败：%w (HRESULT 0x%08X)", op, syscall.Errno(hr&0xFFFF), hr)
	}
	return fmt.Errorf("%s 失败（HRESULT 0x%08X）", op, hr)
}
