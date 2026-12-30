//go:build !windows

package win32

// ShortcutSpec 在非 Windows 平台保留结构定义供纯逻辑编译。
type ShortcutSpec struct {
	LinkPath     string
	Target       string
	WorkingDir   string
	Arguments    string
	Description  string
	IconLocation string
}

// ShortcutInfo 非 Windows 平台保留结构。
type ShortcutInfo struct {
	Target      string
	WorkingDir  string
	Arguments   string
	Description string
}

func CreateShortcut(spec ShortcutSpec) error             { return ErrUnsupported }
func ReadShortcut(linkPath string) (ShortcutInfo, error) { return ShortcutInfo{}, ErrUnsupported }
func RemoveManagedShortcut(lnkPath string) error         { return ErrUnsupported }
