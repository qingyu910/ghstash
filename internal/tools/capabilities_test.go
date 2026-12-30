package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sample7ziOutput = `7-Zip 26.03 (x64) : Copyright (c) 1999-2026 Igor Pavlov : 2026-09-03

Libs:
 0 : 26.03 : C:\Tools\7z.dll

Formats:
 0 C...F..........c.a.m+.. w...0  7z       7z            7 z BC AF ' 1C
 0  ......................  Cab      cab           M S C F 00 00 00 00
 0  ......................  Compound msi msp msm doc xls ppt aaf D0 CF 11 E0 A1 B1 1A E1
 0 ...F.G................  Nsis     nsis          offset=4 EF BE AD DE N u l l s o f t
 0 CK.................m+.. .u..1  gzip     gz gzip tgz (.tar)
 0 C...FMG........c.a.m+.. wud.0  zip      zip z01 zipx jar P K 03 04
   CK.....O.....XC........  Hash     sha256 sha512
Codecs:
 0  ED 7zBCAF  lzma2
`

func TestParse7zFormatsRealStructure(t *testing.T) {
	formats := parse7zFormats(sample7ziOutput)
	want := map[string]bool{"7z": false, "Cab": false, "Compound": false, "Nsis": false, "gzip": false, "zip": false, "Hash": false}
	for _, f := range formats {
		for k := range want {
			if strings.EqualFold(f, k) {
				want[k] = true
			}
		}
		// flags2 绝不能被误判为格式名
		if f == "w...0" || f == ".u..1" || f == "wud.0" || f == "0" || f == "CK" {
			t.Fatalf("掩码 token 被误判为格式名: %v", formats)
		}
	}
	for k, ok := range want {
		if !ok {
			t.Fatalf("格式 %s 未解析到: %v", k, formats)
		}
	}
	if parse7zVersion(sample7ziOutput) != "26.03" {
		t.Fatalf("版本解析错误: %q", parse7zVersion(sample7ziOutput))
	}
}

func TestProbeOneCapabilitiesBranches(t *testing.T) {
	dir := t.TempDir()
	mkFile(t, filepath.Join(dir, "7z.exe"), "exe")
	c7 := ToolCandidate{ID: ID7z, ExePath: filepath.Join(dir, "7z.exe"), Dir: dir, Source: SourcePath, Kind: Kind7z, Found: true}

	// 1) 无 7z.dll：即使 7z i 列出 Nsis 也不 Ready（§8.3 精简版判定）
	exec7 := func(_ context.Context, _ string, args []string, workDir string, timeout time.Duration) (string, string, int, error) {
		if workDir != dir {
			t.Errorf("7z 探测工作目录必须设为 exe 所在目录，got %s", workDir)
		}
		if timeout != 10*time.Second {
			t.Errorf("探测超时必须 10s，got %v", timeout)
		}
		return sample7ziOutput, "", 0, nil
	}
	sNoDll := ProbeOne(context.Background(), c7, exec7)
	if sNoDll.Ready || !strings.Contains(sNoDll.Problem, "7z.dll") {
		t.Fatalf("缺 7z.dll 时必须标记不支持完整模式: %+v", sNoDll)
	}

	// 2) 有 7z.dll + Formats 完整 → Ready
	mkFile(t, filepath.Join(dir, "7z.dll"), "dll")
	sOK := ProbeOne(context.Background(), c7, exec7)
	if !sOK.Ready || sOK.Version != "26.03" || !sOK.HasFormat("Nsis") || !sOK.HasFormat("Compound") || !strings.Contains(sOK.CapSummary, "Compound") {
		t.Fatalf("完整 7z 探测 Ready 失败: %+v", sOK)
	}

	// 3) innounp 无参调用（绝不传 -h）解析版本
	cInno := ToolCandidate{ID: IDInnoUnp, ExePath: filepath.Join(dir, "innounp.exe"), Dir: dir, Found: true}
	sInno := ProbeOne(context.Background(), cInno, func(_ context.Context, _ string, args []string, _ string, _ time.Duration) (string, string, int, error) {
		if len(args) != 0 {
			t.Errorf("innounp 能力检测必须不带参数（不能带 -h），got %v", args)
		}
		return "\r\ninnounp - the Inno Setup Unpacker, version 2.72.0 (2026-11-30)\r\nUsage: ...", "", 0, nil
	})
	if !sInno.Ready || sInno.Version != "2.72.0" {
		t.Fatalf("innounp 版本检测失败: %+v", sInno)
	}

	// 4) dark -? 解析 3.14.1.8722
	cDark := ToolCandidate{ID: IDDark, ExePath: filepath.Join(dir, "dark.exe"), Dir: dir, Kind: KindDark, Found: true}
	sDark := ProbeOne(context.Background(), cDark, func(_ context.Context, _ string, args []string, _ string, _ time.Duration) (string, string, int, error) {
		if len(args) != 1 || args[0] != "-?" {
			t.Errorf("dark 探测应调用 -?，got %v", args)
		}
		return "Windows Installer XML Toolset Decompiler version 3.14.1.8722\nCopyright (c) .NET Foundation", "", 0, nil
	})
	if !sDark.Ready || sDark.Version != "3.14.1.8722" {
		t.Fatalf("dark 版本检测失败: %+v", sDark)
	}

	// 5) wix-cli 分支
	cWix := ToolCandidate{ID: IDDark, ExePath: filepath.Join(dir, "wix.exe"), Dir: dir, Kind: KindWixCLI, Found: true}
	sWix := ProbeOne(context.Background(), cWix, func(_ context.Context, _ string, args []string, _ string, _ time.Duration) (string, string, int, error) {
		if args[0] != "--version" {
			t.Errorf("wix 探测参数不符: %v", args)
		}
		return "4.0.5\n", "", 0, nil
	})
	if !sWix.Ready || sWix.Kind != KindWixCLI {
		t.Fatalf("wix-cli 检测失败: %+v", sWix)
	}

	// 6) 未找到工具
	sMiss := ProbeOne(context.Background(), ToolCandidate{ID: ID7z, Found: false}, exec7)
	if sMiss.Ready || sMiss.Found {
		t.Fatal("Found=false 应直接返回未就绪")
	}
	_ = os.Remove(filepath.Join(dir, "7z.dll"))
}
