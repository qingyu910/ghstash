//go:build windows

package win32

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// LaunchApp 启动用户软件（脱离解包 Job Object，关闭本工具后软件照常运行）。
// 工作目录设为程序所在目录；调用方须保证 exePath 属于该软件的安装目录且存在。
func LaunchApp(exePath string, args []string, extraEnv ...string) error {
	if exePath == "" {
		return errors.New("启动文件路径为空")
	}
	clean := filepath.Clean(exePath)
	if !strings.EqualFold(filepath.Ext(clean), ".exe") {
		return errors.New("拒绝启动非 .exe 文件")
	}
	info, err := os.Stat(clean)
	if err != nil || info.IsDir() {
		return errors.New("启动文件不存在：" + clean)
	}
	cmd := exec.Command(clean, args...)
	cmd.Dir = filepath.Dir(clean)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	// 新建进程组但不放入解包 Job Object；不附加控制台窗口创建标志以免干扰 GUI 程序。
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	// 不等待用户软件退出；释放 Go 持有的进程句柄，避免资源句柄泄漏。
	return cmd.Process.Release()
}

// OpenDirectory 用受控 explorer.exe 打开指定目录（绕开 ShellExecute / app.OpenPath 限制）。
func OpenDirectory(dir string) error {
	clean := filepath.Clean(dir)
	info, err := os.Stat(clean)
	if err != nil || !info.IsDir() {
		return errors.New("目录不存在：" + clean)
	}
	cmd := exec.Command("explorer.exe", clean)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// OpenInNotepad 用记事本打开指定文件（仅用于本工具自己的配置文件与日志）。
func OpenInNotepad(path string) error {
	clean := filepath.Clean(path)
	if _, err := os.Stat(clean); err != nil {
		return err
	}
	cmd := exec.Command("notepad.exe", clean)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
