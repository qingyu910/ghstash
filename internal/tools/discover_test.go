package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
)

func mkFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func mapEnv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestDiscoverManualAndPathOrderAndShimResolution(t *testing.T) {
	base := t.TempDir()
	dirA := filepath.Join(base, "dirA with space")
	dirB := filepath.Join(base, "dirB")
	real7z := filepath.Join(base, "scoop", "apps", "7zip", "current")
	mkFile(t, filepath.Join(dirA, "7z.exe"), "exeA")
	mkFile(t, filepath.Join(dirB, "7z.exe"), "exeB")
	mkFile(t, filepath.Join(real7z, "7z.exe"), "real7z")
	mkFile(t, filepath.Join(real7z, "7z.dll"), "dll")

	// Scoop shim：path = 带双引号的真实路径
	shimDir := filepath.Join(base, "shims")
	mkFile(t, filepath.Join(shimDir, "7z.exe"), "shimexe")
	mkFile(t, filepath.Join(shimDir, "7z.shim"), "path = \""+filepath.Join(real7z, "7z.exe")+"\"\r\n")

	noReg := func(string) (string, bool) { return "", false }
	noRegPaths := func() []string { return nil }

	// 1) PATH 顺序：dirA 排在 dirB 之前（`dirA; "dirB"`）-> 选 dirA
	cands := Discover(DiscoverOptions{LookupEnv: mapEnv(map[string]string{"PATH": dirA + `; "` + dirB + `"`}), QueryRegEnv: noReg, QueryRegPaths: noRegPaths})
	if cands[0].ExePath != filepath.Join(dirA, "7z.exe") || cands[0].Source != SourcePath {
		t.Fatalf("PATH 顺序优先级错误: %+v", cands[0])
	}

	// 2) PATH 第二个位置是 Scoop shim：解析到真实 exe（不是 shim 本体，来源 path 且 ViaShim=true）
	shimFirst := Discover(DiscoverOptions{LookupEnv: mapEnv(map[string]string{"PATH": shimDir + ";" + dirA}), QueryRegEnv: noReg, QueryRegPaths: noRegPaths})
	if shimFirst[0].ExePath != filepath.Join(real7z, "7z.exe") || !shimFirst[0].ViaShim || shimFirst[0].Dir != real7z {
		t.Fatalf("Scoop shim 未解析到真实 7z.exe: %+v", shimFirst[0])
	}
	if shimFirst[0].SourceLabel() != "PATH（经 .shim 解析）" {
		t.Fatalf("SourceLabel 不符: %s", shimFirst[0].SourceLabel())
	}

	// 3) manual 手动覆盖优先于 PATH；manual 给目录自动拼 7z.exe；给 Scoop shim 自动经 .shim 解析
	manual := Discover(DiscoverOptions{
		Manual:      domain.ToolPaths{SevenZip: shimDir}, // 给 shim 所在目录
		LookupEnv:   mapEnv(map[string]string{"PATH": dirA}),
		QueryRegEnv: noReg, QueryRegPaths: noRegPaths,
	})
	if manual[0].ExePath != filepath.Join(real7z, "7z.exe") || manual[0].Source != SourceManual || !manual[0].ViaShim {
		t.Fatalf("manual 目录 + shim 解析失败: %+v", manual[0])
	}

	// 4) manual 路径不存在时回退 PATH 并写 ManualNote
	fallback := Discover(DiscoverOptions{
		Manual:      domain.ToolPaths{SevenZip: filepath.Join(base, "not-exist", "7z.exe")},
		LookupEnv:   mapEnv(map[string]string{"PATH": dirA}),
		QueryRegEnv: noReg, QueryRegPaths: noRegPaths,
	})
	if fallback[0].ExePath != filepath.Join(dirA, "7z.exe") || fallback[0].ManualNote == "" {
		t.Fatalf("manual 失效回退逻辑不符: %+v", fallback[0])
	}

	// 5) .shim 损坏时回退使用 shim 本体并写 ShimWarning（§8.2）
	badShimDir := filepath.Join(base, "badshim")
	mkFile(t, filepath.Join(badShimDir, "7z.exe"), "shimexe")
	mkFile(t, filepath.Join(badShimDir, "7z.shim"), "garbage content no equals")
	bad := Discover(DiscoverOptions{LookupEnv: mapEnv(map[string]string{"PATH": badShimDir}), QueryRegEnv: noReg, QueryRegPaths: noRegPaths})
	if bad[0].ExePath != filepath.Join(badShimDir, "7z.exe") || bad[0].ViaShim || bad[0].ShimWarning == "" {
		t.Fatalf("损坏 .shim 回退 shim 本体不符: %+v", bad[0])
	}
}

func TestDiscoverRelativeShimScoopEnvRegistryPathAndFixedFallback(t *testing.T) {
	base := t.TempDir()
	// 相对路径 .shim（正斜杠与反斜杠均兼容）
	shimDir := filepath.Join(base, "scoop", "shims")
	realDir := filepath.Join(base, "scoop", "apps", "innounp", "1.2")
	mkFile(t, filepath.Join(shimDir, "innounp.exe"), "shim")
	mkFile(t, filepath.Join(shimDir, "innounp.shim"), `  Path = "..\apps\innounp\1.2\innounp.exe"  `)
	mkFile(t, filepath.Join(realDir, "innounp.exe"), "real")

	cands := Discover(DiscoverOptions{
		LookupEnv:     mapEnv(map[string]string{"SCOOP": filepath.Join(base, "scoop"), "PATH": `C:\does-not-exist`}),
		QueryRegEnv:   func(string) (string, bool) { return "", false },
		QueryRegPaths: func() []string { return nil },
	})
	if cands[1].ID != IDInnoUnp || cands[1].ExePath != filepath.Join(realDir, "innounp.exe") || cands[1].Source != SourceScoopEnv {
		t.Fatalf("SCOOP 环境变量相对 shim 解析失败: %+v", cands[1])
	}
	if !strings.Contains(cands[1].SourceLabel(), "Scoop 环境变量") {
		t.Fatalf("Scoop 来源标签异常: %s", cands[1].SourceLabel())
	}

	// SCOOP 进程环境为空时走注册表 SCOOP
	cands2 := Discover(DiscoverOptions{
		LookupEnv: mapEnv(map[string]string{"PATH": ""}),
		QueryRegEnv: func(name string) (string, bool) {
			if name == "SCOOP" {
				return filepath.Join(base, "scoop"), true
			}
			return "", false
		},
		QueryRegPaths: func() []string { return nil },
	})
	if cands2[1].ExePath != filepath.Join(realDir, "innounp.exe") {
		t.Fatalf("注册表 SCOOP 兜底失败: %+v", cands2[1])
	}

	// 注册表 PATH 补充（用户刚装完但进程旧 PATH 未刷新，REG_EXPAND_SZ %VAR% 已展开）
	regToolDir := filepath.Join(base, "regtools")
	mkFile(t, filepath.Join(regToolDir, "dark.exe"), "dark")
	mkFile(t, filepath.Join(regToolDir, "wix.exe"), "wix")
	cands3 := Discover(DiscoverOptions{
		LookupEnv:     mapEnv(map[string]string{"PATH": `C:\nope`}),
		QueryRegPaths: func() []string { return []string{regToolDir} },
	})
	if !cands3[2].Found || cands3[2].ExePath != filepath.Join(regToolDir, "dark.exe") || cands3[2].Source != SourceRegistryPath {
		t.Fatalf("注册表 PATH 兜底失败（应优先 dark.exe）: %+v", cands3[2])
	}

	// 同目录只有 wix.exe 时识别为 wix-cli
	wixOnlyDir := filepath.Join(base, "wixonly")
	mkFile(t, filepath.Join(wixOnlyDir, "wix.exe"), "wix")
	cands4 := Discover(DiscoverOptions{LookupEnv: mapEnv(map[string]string{"PATH": wixOnlyDir}), QueryRegEnv: func(string) (string, bool) { return "", false }, QueryRegPaths: func() []string { return nil }})
	if cands4[2].Kind != KindWixCLI || !cands4[2].Found {
		t.Fatalf("wix.exe 未识别为 wix-cli: %+v", cands4[2])
	}

	// ProgramFiles 固定目录兜底仅 7z
	pf := filepath.Join(base, "PF")
	mkFile(t, filepath.Join(pf, "7-Zip", "7z.exe"), "7z")
	mkFile(t, filepath.Join(pf, "7-Zip", "7z.dll"), "dll")
	cands5 := Discover(DiscoverOptions{LookupEnv: mapEnv(map[string]string{"ProgramFiles": pf, "PATH": ""}), QueryRegEnv: func(string) (string, bool) { return "", false }, QueryRegPaths: func() []string { return nil }})
	if !cands5[0].Found || cands5[0].Source != SourceFixed {
		t.Fatalf("ProgramFiles 兜底失败: %+v", cands5[0])
	}

	// 全找不到时 Found=false 不 panic
	empty := Discover(DiscoverOptions{
		LookupEnv:     mapEnv(map[string]string{"PATH": ""}),
		QueryRegPaths: func() []string { return nil },
	})
	if empty[0].Found || empty[1].Found || empty[2].Found {
		t.Fatalf("不存在工具时 Found 应为 false: %+v", empty)
	}
}

func TestParseShimEdgeCases(t *testing.T) {
	cases := []struct {
		in  string
		out string
	}{
		{"\xef\xbb\xbfpath = 'D:\\Tools\\a b\\7z.exe'\n", `D:\Tools\a b\7z.exe`},
		{"# comment\n; other\nPATH=forward/path/7z.exe\n", "forward/path/7z.exe"},
		{"path = D:\\Tools\\7z.exe\r\npath = ignored.exe\r\n", `D:\Tools\7z.exe`},
	}
	for i, tc := range cases {
		got, err := ParseShimText([]byte(tc.in))
		if err != nil || got != tc.out {
			t.Fatalf("case %d: got %q err=%v want %q", i, got, err, tc.out)
		}
	}
	if _, err := ParseShimText([]byte("foo = bar\n")); err == nil {
		t.Fatal("缺少 path 键的 shim 应报错")
	}
}
