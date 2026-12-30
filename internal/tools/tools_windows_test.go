//go:build windows

package tools

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRealMachineDiscoveryAndCapabilities(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// 走真实进程环境 + 真实注册表 API（不启动 reg.exe）
	cands := Discover(DiscoverOptions{})
	for _, c := range cands {
		t.Logf("发现候选: id=%s exe=%s dir=%s source=%s viaShim=%v kind=%s manualNote=%q", c.ID, c.ExePath, c.Dir, c.Source, c.ViaShim, c.Kind, c.ManualNote)
	}

	statuses := ProbeCapabilities(ctx, cands, nil)
	for _, s := range statuses {
		t.Logf("能力状态: id=%s ready=%v ver=%s hasDLL=%v summary=%q problem=%q", s.ID, s.Ready, s.Version, s.HasDLL, s.CapSummary, s.Problem)
	}

	byID := map[string]ToolStatus{}
	for _, s := range statuses {
		byID[s.ID] = s
	}
	seven := byID[ID7z]
	if !seven.Ready || !seven.HasDLL || !seven.HasFormat("Nsis") || !seven.HasFormat("zip") || !seven.HasFormat("7z") {
		t.Fatalf("本机真实 7z 能力检测未就绪: %+v", seven)
	}
	// 验证执行 workDir 下确实有 7z.dll（真机命令 7z l -slt 自运行不依赖外部系统 PATH）
	if _, err := os.Stat(filepath.Join(seven.Dir, "7z.dll")); err != nil {
		t.Fatalf("7z.dll 不在 7z.Dir 下: %v", err)
	}

	// innounp 与 dark 在本机 Scoop 已安装，且 Scoop shim 在 PATH 中 -> 应 Ready
	if inno := byID[IDInnoUnp]; !inno.Ready || inno.Version != "2.72.0" {
		t.Fatalf("本机 innounp 应为就绪的 2.72.0: %+v", inno)
	}
	if dk := byID[IDDark]; !dk.Ready || dk.Version != "3.14.1.8722" {
		t.Fatalf("本机 dark 应为就绪的 3.14.1.8722: %+v", dk)
	}

	// 注册表 PATH API 直接读取冒烟（允许某些键无权限但不应 panic，HKCU\Environment 本机当前用户应可读）
	_ = queryRegistryPaths()
	v, ok := queryRegistryEnv("ComSpec")
	if ok {
		t.Logf("注册表环境查询验证 ComSpec=%s", v)
	}
}
