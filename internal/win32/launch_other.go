//go:build !windows

package win32

func LaunchApp(exePath string, args []string, extraEnv ...string) error { return ErrUnsupported }
func OpenDirectory(dir string) error                                    { return ErrUnsupported }
func OpenInNotepad(path string) error                                   { return ErrUnsupported }
