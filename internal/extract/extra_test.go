package extract

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
)

func TestCleanupStaleExtractDirsRespectsOwnershipMarker(t *testing.T) {
	// 在系统临时目录下创建本工具命名的测试专用前缀目录（避免与真实/其他测试并行目录互相干扰）
	tmpDir := os.TempDir()
	unique := strings.ToLower(filepath.Base(t.TempDir())) // 随机唯一串
	ownedDir := filepath.Join(tmpDir, "ghstash-extract-ut-owned-"+unique)
	unownedDir := filepath.Join(tmpDir, "ghstash-extract-ut-unowned-"+unique)
	writeTestFile(t, filepath.Join(ownedDir, markerFileName), "ghstash extract workdir")
	writeTestFile(t, filepath.Join(ownedDir, "layer-1", "a.txt"), "x")
	writeTestFile(t, filepath.Join(unownedDir, "user-file.txt"), "DO NOT DELETE")

	// 将 ownedDir 的目录与归属标记 mtime 回拨到 2 小时前，模拟上次崩溃遗留的旧目录
	oldTime := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(ownedDir, markerFileName), oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(ownedDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	// 同时建一个刚创建的活跃目录（正在被另一个并行进程/测试使用），验证不会被误删
	activeDir := filepath.Join(tmpDir, "ghstash-extract-ut-active-"+unique)
	writeTestFile(t, filepath.Join(activeDir, markerFileName), "ghstash extract workdir")
	defer os.RemoveAll(activeDir)

	removed, warns := CleanupStaleExtractDirs()
	_ = removed
	// 核心断言：1) 超期旧目录被删；2) 无归属标记目录完好；3) 近期活跃的并行任务目录完好
	if isDir(ownedDir) {
		t.Fatalf("带归属标记且超期的旧解包目录应被清理: %s", ownedDir)
	}
	if !isDir(activeDir) {
		t.Fatal("近期创建的活跃解包目录（可能被其他并行任务正在使用）绝不能被启动清理误删！")
	}
	if !fileExistsNonDir(filepath.Join(unownedDir, "user-file.txt")) {
		t.Fatal("无归属标记的用户同名目录绝不能被删除！")
	}
	foundWarn := false
	for _, w := range warns {
		if strings.Contains(w, unownedDir) {
			foundWarn = true
		}
	}
	if !foundWarn {
		t.Fatalf("应在 warnings 中报告跳过无归属标记目录: %v", warns)
	}
	_ = os.RemoveAll(unownedDir)

	// CleanupWorkDir 对非前缀目录和无标记目录拒绝删除
	if err := CleanupWorkDir(unownedDir); err == nil {
		t.Fatal("无标记目录调用 CleanupWorkDir 必须拒绝")
	}
	if err := CleanupWorkDir(filepath.Join(tmpDir, "not-ghstash-dir")); err == nil {
		t.Fatal("非 ghstash-extract- 前缀目录必须拒绝清理")
	}
}

func TestPayloadPatternGeneralizeAndResolve(t *testing.T) {
	if got := GeneralizePayloadPattern(`AttachedContainer\MyApp-1.2.3.msi`); got != "AttachedContainer/MyApp-*.msi" {
		t.Fatalf("GeneralizePayloadPattern msi 版本泛化不符: %q", got)
	}
	if got := GeneralizePayloadPattern(`$PLUGINSDIR\app-64.7z`); got != "$PLUGINSDIR/app-64.7z" {
		t.Fatalf("app-64.7z 架构名应保持不变: %q", got)
	}

	base := t.TempDir()
	writeTestFile(t, filepath.Join(base, "AttachedContainer", "data", "MyApp-1.2.3.msi"), "msi")
	writeTestFile(t, filepath.Join(base, "AttachedContainer", "data", "MyApp-1.2.3.msi.bak"), "bak")
	writeTestFile(t, filepath.Join(base, "Other[1]", "a[2]-2.0.0.7z"), "7z")

	hits, err := ResolvePayloadPattern(base, `AttachedContainer/data/MyApp-*.msi`)
	if err != nil || len(hits) != 1 || !strings.HasSuffix(hits[0], "MyApp-1.2.3.msi") {
		t.Fatalf("ResolvePayloadPattern 通配 msi 匹配失败: %v %v", hits, err)
	}
	// 含 [ 的文件名在通配模式下也按字面量处理（只 * 是通配）
	h2, err := ResolvePayloadPattern(base, `Other[1]/a[2]-*.7z`)
	if err != nil || len(h2) != 1 {
		t.Fatalf("含 [ 路径的 payload_rule 匹配失败: %v %v", h2, err)
	}
	// 越界 payload_rule 拒绝
	if _, err := ResolvePayloadPattern(base, `../../outside.exe`); err == nil {
		t.Fatal("payload_rule 含 .. 必须拒绝")
	}
}

func TestLockedInnoSuccessAndLock7zZipAndMSIRoutes(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// 锁定 innounp 成功路径：输出含 {app}
	exePkg := filepath.Join(tmp, "myinno.exe")
	writeTestFile(t, exePkg, "exe")
	engInno := &fakeEngine{
		layouts: map[string][]string{"myinno.exe": {"{app}/foo.exe"}},
	}
	ri, err := NewPipeline(engInno, testTools()).Run(ctx, Request{AppID: "li", PackagePath: exePkg, ExtractorLock: "innounp"})
	if err != nil || ri.OuterTool != "innounp" || ri.PackageKind != "locked-inno" || ri.SuggestedRel != "{app}" {
		t.Fatalf("锁定 innounp 成功路径结果不符: %+v err=%v", ri, err)
	}
	// 锁定 innounp 但扩展名是 zip -> 拒绝
	zipPkg := filepath.Join(tmp, "a.zip")
	writeTestFile(t, zipPkg, "pk")
	if _, err := NewPipeline(engInno, testTools()).Run(ctx, Request{AppID: "x", PackagePath: zipPkg, ExtractorLock: "innounp"}); err == nil {
		t.Fatal("锁定 innounp 解 zip 应报错")
	}
	// 锁定 innounp 但未安装 innounp -> E_EXTRACTOR_MISSING
	tpNoInno := testTools()
	tpNoInno.InnoUnpReady = false
	tpNoInno.InnoUnpExe = ""
	_, err = NewPipeline(engInno, tpNoInno).Run(ctx, Request{AppID: "x", PackagePath: exePkg, ExtractorLock: "innounp"})
	if ae := domain.AsAppError(err, "", ""); ae == nil || ae.Code != domain.ErrExtractorMissing {
		t.Fatalf("缺 innounp 时锁定 innounp 应报 E_EXTRACTOR_MISSING: %v", err)
	}

	// 锁定 7z 解普通 zip 走 1 层 zip 分支
	engZip := &fakeEngine{layouts: map[string][]string{"a.zip": {"sub/hello.exe"}}}
	rz, err := NewPipeline(engZip, testTools()).Run(ctx, Request{AppID: "z", PackagePath: zipPkg, ExtractorLock: "7z"})
	if err != nil || rz.Depth != 1 || rz.PackageKind != "zip" || rz.OuterTool != "7z" {
		t.Fatalf("锁定 7z 解 zip 分支不符: %+v err=%v", rz, err)
	}
}

func TestDarkWixCLIBranchAndContainerMerge(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	eng := &fakeRunner{res: RunCmdResult{ExitCode: 0, StdoutTail: "ok"}}
	// wix-cli 分支调用 fake Runner 并检查参数
	wixExe := filepath.Join(tmp, "wix.exe")
	writeTestFile(t, wixExe, "exe")
	// 在 fake Runner 执行时模拟 wix 输出目录创建（ExtractDarkWith 在返回前扫描 outDir 仅把 ScanRoot 设为 outDir，不强制检查存在）
	expectedRoot := filepath.Clean(filepath.Join(tmp, "out-root"))
	expectedScan := filepath.Join(expectedRoot, "wix-out")
	dr, err := ExtractDarkWith(ctx, eng, wixExe, `D:\dl\bundle.exe`, expectedRoot, true)
	if err != nil || !dr.WixCLI || dr.ScanRoot != expectedScan {
		t.Fatalf("wix-cli 分支结果不符: %+v err=%v", dr, err)
	}
	if len(eng.calls) != 1 || eng.calls[0].Args[0] != "burn" || eng.calls[0].Args[1] != "extract" {
		t.Fatalf("wix-cli 参数调用不符: %+v", eng.calls)
	}

	// WixAttachedContainer 与已存在 AttachedContainer 同时存在 -> 合并非冲突文件、跳过同名冲突并记警告
	root := t.TempDir()
	wAc := filepath.Join(root, "WixAttachedContainer")
	ac := filepath.Join(root, "AttachedContainer")
	writeTestFile(t, filepath.Join(wAc, "only-in-wix.txt"), "from-wix")
	writeTestFile(t, filepath.Join(wAc, "conflict.txt"), "WIX-VERSION")
	writeTestFile(t, filepath.Join(ac, "conflict.txt"), "AC-VERSION")

	renames, warns, err := MapWiXPayloadNames(root)
	if err != nil || len(renames) != 0 {
		t.Fatalf("合并场景不应产生重命名: %v %v", renames, err)
	}
	if b, _ := os.ReadFile(filepath.Join(ac, "conflict.txt")); string(b) != "AC-VERSION" {
		t.Fatalf("合并时不得覆盖 AttachedContainer 已有的同名文件: %q", b)
	}
	if !fileExistsNonDir(filepath.Join(ac, "only-in-wix.txt")) {
		t.Fatal("WixAttachedContainer 中非冲突文件应被合并移动进 AttachedContainer")
	}
	if len(warns) == 0 {
		t.Fatal("合并同名冲突跳过应给出警告")
	}
}
