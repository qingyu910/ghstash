package win32

import "errors"

var (
	// ErrUnsupported 表示当前平台未实现该 Win32 能力（供跨平台纯逻辑测试编译）。
	ErrUnsupported = errors.New("win32: 当前平台不支持该操作")

	// ErrUserCancelled 表示用户在 Windows 原生确认框（如“文件太大，是否永久删除”）中选择了取消/否，
	// 属于正常用户取消而非删除失败。
	ErrUserCancelled = errors.New("用户取消了回收站操作")
)

const (
	fofAllowUndo           uint32 = 0x0040 // FOF_ALLOWUNDO
	fofNoConfirmMkdir      uint32 = 0x0200 // FOF_NOCONFIRMMKDIR
	fofNoConnectedElements uint32 = 0x2000 // FOF_NO_CONNECTED_ELEMENTS

	// 仅用于安全断言：以下两个标志严禁传给 SetOperationFlags。
	forbiddenFofNoConfirmation uint32 = 0x0010 // FOF_NOCONFIRMATION
	forbiddenFofSilent         uint32 = 0x0004 // FOF_SILENT
)

// RecycleOperationFlags 返回 IFileOperation 使用的 Flags 组合。
// 绝不设置 FOF_NOCONFIRMATION 或 FOF_SILENT：当文件过大超出回收站容量时，
// 由 Windows 原生对话框询问用户是否永久删除，杜绝静默永久删除。
func RecycleOperationFlags() uint32 {
	return fofAllowUndo | fofNoConfirmMkdir | fofNoConnectedElements
}
