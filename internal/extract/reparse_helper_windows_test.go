//go:build windows

package extract

import (
	"os"
	"os/exec"
	"syscall"
)

func reparseCreationLikelyAllowed() bool { return true }

func tryCreateSymlinkOrJunction(link, target string) error {
	// 目录联接（mklink /J）普通用户即可创建，无需管理员权限
	cmd := exec.Command("cmd.exe", "/c", "mklink", "/J", link, target)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	if _, err := cmd.CombinedOutput(); err == nil {
		return nil
	}
	// 回退符号链接（开发者模式下可用）
	return os.Symlink(target, link)
}
