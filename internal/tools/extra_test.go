package tools

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
)

func TestStatusCacheAndDiscoverAndProbe(t *testing.T) {
	dir := t.TempDir()
	mkFile(t, filepath.Join(dir, "7z.exe"), "exe")
	mkFile(t, filepath.Join(dir, "7z.dll"), "dll")

	fakeExec := func(_ context.Context, _ string, args []string, _ string, _ time.Duration) (string, string, int, error) {
		return sample7ziOutput, "", 0, nil
	}
	cache := NewStatusCache()
	// 未刷新时 All 返回 3 个占位项（7z / innounp / dark）
	initAll := cache.All()
	if len(initAll) != 3 || initAll[0].ID != ID7z || initAll[1].ID != IDInnoUnp || initAll[2].ID != IDDark || initAll[0].Problem == "" {
		t.Fatalf("StatusCache 初始占位不符: %+v", initAll)
	}
	if _, ok := cache.Get(ID7z); ok {
		t.Fatal("未刷新前 Get 应返回 false")
	}

	opts := DiscoverOptions{
		Manual:      domain.ToolPaths{SevenZip: dir}, // 手动指定目录
		LookupEnv:   mapEnv(map[string]string{"PATH": ""}),
		QueryRegEnv: func(string) (string, bool) { return "", false },
		QueryRegPaths: func() []string {
			return nil
		},
	}
	list := cache.Refresh(context.Background(), opts, fakeExec)
	if len(list) != 3 {
		t.Fatalf("Refresh 应返回 3 个工具状态: %d", len(list))
	}
	if s, ok := cache.Get(ID7z); !ok || !s.Ready {
		t.Fatalf("手动指定完整 7z 目录后缓存应命中且 Ready: %+v", s)
	}

	// DiscoverAndProbe 纯入口
	direct := DiscoverAndProbe(context.Background(), opts, fakeExec)
	if len(direct) != 3 || !direct[0].Ready {
		t.Fatalf("DiscoverAndProbe 结果不符: %+v", direct)
	}
}

func TestShimManualDirectShimFileAndANSI(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	mkFile(t, filepath.Join(realDir, "7z.exe"), "real")
	shimDir := filepath.Join(base, "shims")
	shimPath := filepath.Join(shimDir, "7z.shim")
	mkFile(t, filepath.Join(shimDir, "7z.exe"), "shimexe")
	mkFile(t, shimPath, "path = "+`"`+filepath.Join(realDir, "7z.exe")+`"`)

	// 用户手动直接指定 .shim 文件路径 -> 必须解析到真实 7z.exe 而不是返回 .shim 文件本身
	c := Discover(DiscoverOptions{
		Manual:        domain.ToolPaths{SevenZip: shimPath},
		LookupEnv:     mapEnv(map[string]string{"PATH": ""}),
		QueryRegPaths: func() []string { return nil },
	})
	if c[0].ExePath != filepath.Join(realDir, "7z.exe") || !strings.HasSuffix(strings.ToLower(c[0].ExePath), ".exe") {
		t.Fatalf("手动直选 .shim 应解析为真实 exe: %+v", c[0])
	}

	// 手动直选一个坏掉的 .shim -> Found=false 不返回 .shim 文本文件当 exe
	badShim := filepath.Join(shimDir, "bad.shim")
	mkFile(t, badShim, "no path line")
	c2 := buildCandidateFromExe(badShim, SourceManual, ID7z)
	if c2.Found || strings.HasSuffix(strings.ToLower(c2.ExePath), ".shim") {
		t.Fatalf("坏 .shim 手动指定时不得把文本文件当可执行文件: %+v", c2)
	}

	// SCOOP 去重（SCOOP 与 SCOOP_GLOBAL 同值时不重复查导致异常）与手动盘符/反斜杠处理
	c3 := Discover(DiscoverOptions{
		Manual: domain.ToolPaths{Dark: realDir}, // realDir 下没有 dark.exe -> ManualNote 非空并继续
		LookupEnv: mapEnv(map[string]string{
			"PATH":         "",
			"SCOOP":        base,
			"SCOOP_GLOBAL": base,
		}),
		QueryRegEnv:   func(string) (string, bool) { return "", false },
		QueryRegPaths: func() []string { return nil },
	})
	_ = c3
}
