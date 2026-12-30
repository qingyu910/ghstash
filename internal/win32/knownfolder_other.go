//go:build !windows

package win32

func DesktopDir() (string, error)           { return "", ErrUnsupported }
func StartMenuProgramsDir() (string, error) { return "", ErrUnsupported }
