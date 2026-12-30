//go:build windows

package tools

import (
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	envSubKeyHKCU = `Environment`
	envSubKeyHKLM = `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`
)

func openEnvKey(root registry.Key, sub string) (registry.Key, bool) {
	k, err := registry.OpenKey(root, sub, registry.QUERY_VALUE)
	if err != nil {
		return 0, false
	}
	return k, true
}

// queryRegistryEnv 查询 SCOOP / SCOOP_GLOBAL 等环境变量（HKCU 优先，再查 HKLM；不启动 reg.exe）。
func queryRegistryEnv(name string) (string, bool) {
	hives := []struct {
		root registry.Key
		sub  string
	}{
		{registry.CURRENT_USER, envSubKeyHKCU},
		{registry.LOCAL_MACHINE, envSubKeyHKLM},
	}
	for _, h := range hives {
		k, ok := openEnvKey(h.root, h.sub)
		if !ok {
			continue
		}
		val, _, err := k.GetStringValue(name)
		_ = k.Close()
		if err != nil || strings.TrimSpace(val) == "" {
			continue
		}
		return expandWindowsEnv(val), true
	}
	return "", false
}

// queryRegistryPaths 返回 [系统 Path, 用户 Path]（与 Windows 真实进程 PATH 拼装顺序一致）。
func queryRegistryPaths() []string {
	var out []string
	// HKLM 系统 Path 在前，HKCU 用户 Path 在后（与 Explorer 启动进程 PATH 一致）
	machine := struct {
		root registry.Key
		sub  string
	}{registry.LOCAL_MACHINE, envSubKeyHKLM}
	user := struct {
		root registry.Key
		sub  string
	}{registry.CURRENT_USER, envSubKeyHKCU}
	for _, h := range []struct {
		root registry.Key
		sub  string
	}{machine, user} {
		k, ok := openEnvKey(h.root, h.sub)
		if !ok {
			continue
		}
		val, _, err := k.GetStringValue("Path")
		_ = k.Close()
		if err == nil && strings.TrimSpace(val) != "" {
			out = append(out, expandWindowsEnv(val))
		}
	}
	return out
}

// expandWindowsEnv 调用 Win32 ExpandEnvironmentStringsW 展开 REG_EXPAND_SZ 中的系统环境变量，
// 再补一次 domain 风格展开兜底（如果返回值里仍含 %VAR% 说明变量未定义）。
func expandWindowsEnv(s string) string {
	if s == "" {
		return ""
	}
	src, err := windows.UTF16PtrFromString(s)
	if err != nil {
		return s
	}
	// 先查所需缓冲区长度
	n, err := windows.ExpandEnvironmentStrings(src, nil, 0)
	if err != nil || n == 0 || n > 32768 {
		return s
	}
	buf := make([]uint16, n)
	got, err := windows.ExpandEnvironmentStrings(src, &buf[0], n)
	if err != nil || got == 0 {
		return s
	}
	return windows.UTF16ToString(buf[:got])
}
