package extract

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
)

// fakeEngine 在测试目录内模拟外部解包器写出的目录结构，并记录每次调用以便断言“用了哪个工具解哪个包”。
type fakeEngine struct {
	probe    ArchiveProbe
	probeErr error
	// layouts 按“输入压缩包名或特殊键 -> 目标目录下要生成的相对文件列表”定义
	layouts     map[string][]string
	failInno    map[string]error // 按包名指定 innounp 错误
	darkResults map[string]*DarkExtractResult
	calls       []string // 记录如 "7z:<archive>-><basename(outDir)>" / "inno:..." / "dark:..."
}

func (f *fakeEngine) writeLayout(outDir string, files []string) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	for _, rel := range files {
		p := filepath.Join(outDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		// 若 rel 以 '/' 结尾视作空目录标记
		if strings.HasSuffix(rel, "/") {
			continue
		}
		if err := os.WriteFile(p, []byte("fake-content-"+rel), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeEngine) lookupLayout(archive string) []string {
	if f.layouts == nil {
		return nil
	}
	base := filepath.Base(archive)
	if l, ok := f.layouts[base]; ok {
		return l
	}
	return f.layouts["*"]
}

func (f *fakeEngine) ProbeArchive(_ context.Context, archivePath string) (ArchiveProbe, error) {
	f.calls = append(f.calls, "probe:"+filepath.Base(archivePath))
	if f.probeErr != nil {
		return f.probe, f.probeErr
	}
	return f.probe, nil
}

func (f *fakeEngine) Extract7z(_ context.Context, archivePath, outDir string, _ func(int)) error {
	f.calls = append(f.calls, "7z:"+filepath.Base(archivePath)+"->"+filepath.Base(outDir))
	return f.writeLayout(outDir, f.lookupLayout(archivePath))
}

func (f *fakeEngine) Extract7zNSIS(_ context.Context, archivePath, outDir string, _ func(int)) error {
	f.calls = append(f.calls, "7z-nsis:"+filepath.Base(archivePath)+"->"+filepath.Base(outDir))
	return f.writeLayout(outDir, f.lookupLayout(archivePath))
}

func (f *fakeEngine) ExtractInno(_ context.Context, archivePath, outDir string) error {
	f.calls = append(f.calls, "inno:"+filepath.Base(archivePath))
	key := filepath.Base(archivePath)
	if err, ok := f.failInno[key]; ok {
		return err
	}
	return f.writeLayout(outDir, f.lookupLayout(archivePath))
}

func (f *fakeEngine) ExtractDark(_ context.Context, archivePath, outRoot string, isWixCLI bool) (*DarkExtractResult, error) {
	f.calls = append(f.calls, "dark:"+filepath.Base(archivePath))
	scanRoot := outRoot
	dr := &DarkExtractResult{OutRoot: outRoot, ScanRoot: scanRoot}
	if prev, ok := f.darkResults[filepath.Base(archivePath)]; ok && prev != nil {
		dr = prev
		scanRoot = dr.ScanRoot
		if scanRoot == "" {
			scanRoot = outRoot
			dr.ScanRoot = scanRoot
		}
	}
	if f.layouts != nil {
		key := filepath.Base(archivePath) + ":dark"
		if l, ok := f.layouts[key]; ok {
			_ = f.writeLayout(scanRoot, l)
		}
	}
	return dr, nil
}

func countPrefixCalls(calls []string, prefix string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func testTools() ToolPaths {
	return ToolPaths{
		SevenZipExe: `D:\tools\7z\7z.exe`, SevenZipReady: true,
		InnoUnpExe: `D:\tools\innounp\innounp.exe`, InnoUnpReady: true,
		DarkExe: `D:\tools\dark\dark.exe`, DarkReady: true,
	}
}

func TestPipelineLockStrictnessAndToolBoundaries(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	zipPkg := filepath.Join(tmp, "pkg.zip")
	writeTestFile(t, zipPkg, "pk")

	// 1) 锁定 dark 不能解 .zip -> 直接报配置矛盾，不调用任何工具
	eng := &fakeEngine{}
	p := NewPipeline(eng, testTools())
	_, err := p.Run(ctx, Request{AppID: "a", PackagePath: zipPkg, ExtractorLock: "dark"})
	if err == nil || !strings.Contains(err.Error(), "不能解压缩包") || len(eng.calls) != 0 {
		t.Fatalf("锁定 dark 解 zip 应拒绝且不调用工具: err=%v calls=%v", err, eng.calls)
	}

	// 2) 锁定 innounp 遇到非 Inno 失败 -> 绝不回退 7z（锁定的意义就是只用这个工具）
	exePkg := filepath.Join(tmp, "app.exe")
	writeTestFile(t, exePkg, "exe")
	eng2 := &fakeEngine{
		failInno: map[string]error{"app.exe": errors.New("not valid inno")},
	}
	p2 := NewPipeline(eng2, testTools())
	_, err2 := p2.Run(ctx, Request{AppID: "a", PackagePath: exePkg, ExtractorLock: "innounp"})
	if err2 == nil {
		t.Fatal("锁定 innounp 失败必须报错")
	}
	if countPrefixCalls(eng2.calls, "7z:") != 0 {
		t.Fatalf("锁定 innounp 时绝不能回退 7z，实际调用了: %v", eng2.calls)
	}
	if countPrefixCalls(eng2.calls, "probe:") != 0 {
		t.Fatalf("锁定 innounp 时无需先跑 7z l 探测: %v", eng2.calls)
	}

	// 3) 锁定 7z 绝不调用 innounp 或 dark
	eng3 := &fakeEngine{layouts: map[string][]string{"*": {"bin/tool.exe"}}}
	p3 := NewPipeline(eng3, testTools())
	r3, err3 := p3.Run(ctx, Request{AppID: "a", PackagePath: exePkg, ExtractorLock: "7z"})
	if err3 != nil || r3.OuterTool != "7z" {
		t.Fatalf("锁定 7z 运行异常: %+v %v", r3, err3)
	}
	if countPrefixCalls(eng3.calls, "inno:") != 0 || countPrefixCalls(eng3.calls, "dark:") != 0 {
		t.Fatalf("锁定 7z 不应调用 innounp/dark: %v", eng3.calls)
	}

	// 4) 全局缺 7z 时 auto 直接报 E_EXTRACTOR_MISSING（§8.1 核心必需横幅语义）
	eng4 := &fakeEngine{}
	tpNo7z := testTools()
	tpNo7z.SevenZipExe = ""
	tpNo7z.SevenZipReady = false
	p4 := NewPipeline(eng4, tpNo7z)
	_, err4 := p4.Run(ctx, Request{AppID: "a", PackagePath: zipPkg, ExtractorLock: "auto"})
	if domain.AsAppError(err4, "", "").Code != domain.ErrExtractorMissing {
		t.Fatalf("缺 7z 必须返回 E_EXTRACTOR_MISSING: %v", err4)
	}
}

func TestPipelineElectronInnerArchRulesAndPayloadRuleMemory(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	exePkg := filepath.Join(tmp, "setup.exe")
	writeTestFile(t, exePkg, "nsis-exe")

	eng := &fakeEngine{
		probe: ArchiveProbe{Type: "Nsis"},
		layouts: map[string][]string{
			"setup.exe":  {"$PLUGINSDIR/app-64.7z", "$PLUGINSDIR/app-64.zip", "$PLUGINSDIR/app-32.7z"},
			"app-64.7z":  {"MyApp.exe", "resources/app.asar"},
			"app-64.zip": {"SHOULD_NOT_USE_ZIP_WHEN_7Z_EXISTS.exe"},
			"app-32.7z":  {"SHOULD_NEVER_UNPACK_32BIT.exe"},
		},
	}

	p := NewPipeline(eng, testTools())
	r, err := p.Run(ctx, Request{AppID: "app-1", PackagePath: exePkg, Arch: "x64", AppName: "MyApp", Repo: "org/myapp"})
	if err != nil {
		t.Fatalf("Run 失败: %v", err)
	}
	// 首次安装必弹根目录确认，但内层已经解到 L2
	if r.Kind != OutcomeNeedRootConfirm || r.PackageKind != "electron-nsis" || r.Depth != 2 {
		t.Fatalf("Electron NSIS 内层解包结果不符: %+v", r)
	}
	if r.PayloadUsedRel != "$PLUGINSDIR/app-64.7z" || r.PayloadRuleSuggested != "$PLUGINSDIR/app-64.7z" {
		t.Fatalf("内层载荷应选中 app-64.7z（.7z 优先于 .zip）: %q / %q", r.PayloadUsedRel, r.PayloadRuleSuggested)
	}
	// 绝不解 app-32 和 app-64.zip
	if countPrefixCalls(eng.calls, "7z:app-32.7z") != 0 || countPrefixCalls(eng.calls, "7z:app-64.zip") != 0 {
		t.Fatalf("错误解开了非目标内层包: %v", eng.calls)
	}
	// L2 里有 MyApp.exe，$PLUGINSDIR 留在 L1 不在 L2 根下
	if !fileExistsNonDir(filepath.Join(r.LogicalRoot, "MyApp.exe")) || isDir(filepath.Join(r.LogicalRoot, "$PLUGINSDIR")) {
		t.Fatalf("逻辑根 C 应指向内层解包目录 L2 而非外层 L1: %s", r.LogicalRoot)
	}

	// 模拟用户在确认窗口点选总根 "." -> 确认后得到 RootRule -> 第二次更新自动复用
	confirmRes, err := p.ConfirmSelection(ctx, r, ".", nil, "", filepath.Join(t.TempDir(), "st"))
	if err != nil {
		t.Fatalf("ConfirmSelection 失败: %v", err)
	}
	if confirmRes.RootRule.RootPattern != "." || confirmRes.RootRule.PayloadRule != "$PLUGINSDIR/app-64.7z" {
		t.Fatalf("确认后生成的 RootRule 不符: %+v", confirmRes.RootRule)
	}
	if !fileExistsNonDir(filepath.Join(confirmRes.StagingDir, "resources", "app.asar")) {
		t.Fatal("暂存目录缺少 Electron resources/app.asar")
	}

	// 第二次 Run 携带 RootRule（payload_rule 指向已解压目录? 注意 payload_rule 相对 L1，更新时外层重新解到全新 L1 所以有效！）
	eng.calls = nil
	r2, err := p.Run(ctx, Request{
		AppID: "app-1", PackagePath: exePkg, Arch: "x64", AppName: "MyApp", Repo: "org/myapp",
		RootRule: confirmRes.RootRule, WorkRoot: filepath.Join(tmp, "second-update"),
	})
	if err != nil || r2.Kind != OutcomeAutoMapped {
		t.Fatalf("携带已保存 RootRule 的第二次更新应自动匹配无需再弹窗: kind=%v reason=%s err=%v", r2.Kind, r2.NeedRootReason, err)
	}
	if r2.MainExe != "MyApp.exe" || r2.RuleReuseNote == "" {
		t.Fatalf("自动复用结果字段不符: mainExe=%q note=%q", r2.MainExe, r2.RuleReuseNote)
	}

	// payload_rule 匹配多个内层文件时返回 NeedPayloadChoice -> 用户用 SelectedPayloadRel 选择后成功且记住规则
	engMulti := &fakeEngine{
		probe: ArchiveProbe{Type: "Nsis"},
		layouts: map[string][]string{
			"setup.exe":  {"$PLUGINSDIR/extra-a.7z", "$PLUGINSDIR/extra-b.7z", "$PLUGINSDIR/app-64.7z"},
			"extra-a.7z": {"A.exe"},
			"extra-b.7z": {"B.exe"},
		},
	}
	pm := NewPipeline(engMulti, testTools())
	rm, err := pm.Run(ctx, Request{
		AppID: "m", PackagePath: exePkg, Arch: "x64",
		RootRule: &domain.RootRule{RootPattern: ".", PayloadRule: "$PLUGINSDIR/extra-*.7z"},
	})
	if err != nil || rm.Kind != OutcomeNeedPayloadChoice || len(rm.PayloadCandidates) != 2 {
		t.Fatalf("payload_rule 多匹配应返回载荷选择: %+v err=%v", rm, err)
	}
	// 用户选择 extra-b.7z（相对 L1 的路径）
	chosenRel := rm.PayloadCandidates[1].RelPath
	rm2, err := pm.Run(ctx, Request{
		AppID: "m", PackagePath: exePkg, Arch: "x64",
		SelectedPayloadRel: chosenRel, WorkRoot: rm.WorkRoot,
	})
	if err != nil || rm2.Depth != 2 || rm2.PayloadRuleSuggested == "" {
		t.Fatalf("按用户所选内层包推进失败: %+v err=%v", rm2, err)
	}
	// 校验暂存映射：用户选的是 extra-b 则里面是 B.exe
	rc, err := pm.ConfirmSelection(ctx, rm2, ".", nil, "", filepath.Join(t.TempDir(), "st-m"))
	if err != nil {
		t.Fatalf("载荷选择后确认失败: %v", err)
	}
	if !fileExistsNonDir(filepath.Join(rc.StagingDir, "B.exe")) {
		t.Fatalf("用户选择 extra-b 后暂存目录应包含 B.exe，got %v", rc.Mapping.TopLevel)
	}
}

func TestPipelineArm64X64FallbackConfirmFlow(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	exePkg := filepath.Join(tmp, "arm-setup.exe")
	writeTestFile(t, exePkg, "nsis")

	eng := &fakeEngine{
		probe: ArchiveProbe{Type: "Nsis"},
		layouts: map[string][]string{
			"arm-setup.exe": {"$PLUGINSDIR/app-64.7z"},
			"app-64.7z":     {"X64App.exe"},
		},
	}
	p := NewPipeline(eng, testTools())

	// arm64 目标且只有 app-64.7z：第一次返回需确认兼容运行警告，且尚未解内层 7z
	r1, err := p.Run(ctx, Request{AppID: "a", PackagePath: exePkg, Arch: "arm64"})
	if err != nil || r1.Kind != OutcomeNeedArm64X64Confirm {
		t.Fatalf("arm64 仅有 x64 内层包时应要求用户确认兼容警告: %+v err=%v", r1, err)
	}
	if countPrefixCalls(eng.calls, "7z:app-64.7z") != 0 {
		t.Fatal("用户确认前绝不能偷解 x64 内层包")
	}

	// 用户确认后携带 AllowX64OnArm64=true 与 WorkRoot 继续推进
	r2, err := p.Run(ctx, Request{
		AppID: "a", PackagePath: exePkg, Arch: "arm64", WorkRoot: r1.WorkRoot, AllowX64OnArm64: true,
	})
	if err != nil || r2.Depth != 2 || r2.PayloadUsedRel != "$PLUGINSDIR/app-64.7z" {
		t.Fatalf("确认兼容模式后应解开 x64 内层包到 L2: %+v err=%v", r2, err)
	}

	// 若同时存在 app-arm64.7z 则优先原生 arm64 无需警告
	engNative := &fakeEngine{
		probe: ArchiveProbe{Type: "Nsis"},
		layouts: map[string][]string{
			"arm-setup.exe": {"$PLUGINSDIR/app-64.7z", "$PLUGINSDIR/app-arm64.7z"},
			"app-arm64.7z":  {"NativeArmApp.exe"},
		},
	}
	r3, err := NewPipeline(engNative, testTools()).Run(ctx, Request{AppID: "a", PackagePath: exePkg, Arch: "arm64"})
	if err != nil || r3.Kind == OutcomeNeedArm64X64Confirm || r3.PayloadUsedRel != "$PLUGINSDIR/app-arm64.7z" {
		t.Fatalf("存在 arm64 原生内层包时必须优先原生: %+v err=%v", r3, err)
	}
}

func TestPipelineTauriFlatAndElectronPortableTemp(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// 1) Tauri NSIS：Pot.exe 与 resources 在 L1 根平铺 -> Depth=1，SuggestedRel="."，默认忽略 $PLUGINSDIR 与卸载器
	potPkg := filepath.Join(tmp, "pot-setup.exe")
	writeTestFile(t, potPkg, "exe")
	engTauri := &fakeEngine{
		probe: ArchiveProbe{Type: "Nsis"},
		layouts: map[string][]string{
			"pot-setup.exe": {
				"Pot.exe", "resources/app.dat", "$PLUGINSDIR/plugin.dll",
				"$PLUGINSDIR/MicrosoftEdgeWebView2Setup.exe", "uninstall.exe",
			},
		},
	}
	p := NewPipeline(engTauri, testTools())
	rt, err := p.Run(ctx, Request{AppID: "t", PackagePath: potPkg, Arch: "x64", AppName: "Pot", Repo: "pot-app/pot-desktop"})
	if err != nil || rt.Depth != 1 || rt.PackageKind != "nsis" || rt.SuggestedRel != "." {
		t.Fatalf("Tauri 平铺 NSIS 识别不符: %+v err=%v", rt, err)
	}
	if countPrefixCalls(engTauri.calls, "7z-nsis:") != 1 || countPrefixCalls(engTauri.calls, "7z:") != 0 {
		t.Fatalf("Tauri 外层不应做第 2 层解包: %v", engTauri.calls)
	}
	lowIgn := strings.ToLower(strings.Join(rt.SuggestedIgnores, ","))
	if !strings.Contains(lowIgn, "$pluginsdir") || !strings.Contains(lowIgn, "uninstall.exe") {
		t.Fatalf("Tauri 顶层默认忽略项应包含 $PLUGINSDIR 与卸载器: %v", rt.SuggestedIgnores)
	}
	crT, err := p.ConfirmSelection(ctx, rt, ".", rt.SuggestedIgnores, "", filepath.Join(t.TempDir(), "st-t"))
	if err != nil {
		t.Fatalf("Tauri 确认映射失败: %v", err)
	}
	if crT.MainExe != "Pot.exe" || isDir(filepath.Join(crT.StagingDir, "$PLUGINSDIR")) {
		t.Fatalf("Tauri 映射后结果不符: mainExe=%q top=%v", crT.MainExe, crT.Mapping.TopLevel)
	}

	// 2) Electron portable useZip：主程序在 $TEMP\随机目录\ 下 -> $TEMP 不默认忽略，SuggestedRel 指向 $TEMP 内子目录
	portPkg := filepath.Join(tmp, "portable.exe")
	writeTestFile(t, portPkg, "exe")
	engPort := &fakeEngine{
		probe: ArchiveProbe{Type: "Nsis"},
		layouts: map[string][]string{
			"portable.exe": {"$TEMP/nszip123/MyPortable.exe", "$TEMP/nszip123/resources/app.asar", "$PLUGINSDIR/MicrosoftEdgeWebView2Setup.exe"},
		},
	}
	rp, err := NewPipeline(engPort, testTools()).Run(ctx, Request{AppID: "p", PackagePath: portPkg, Arch: "x64", AppName: "MyPortable"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.ToLower(strings.Join(rp.SuggestedIgnores, ",")) == "$temp" || strings.Contains(strings.ToLower(strings.Join(rp.SuggestedIgnores, ",")), "$temp") {
		t.Fatalf("$TEMP 内有主程序时不应默认忽略 $TEMP: %v", rp.SuggestedIgnores)
	}
	if !strings.HasPrefix(strings.ToLower(rp.SuggestedRel), "$temp/") {
		t.Fatalf("SuggestedRel 应高亮 $TEMP 下的真实程序子目录: %q", rp.SuggestedRel)
	}
	crP, err := NewPipeline(engPort, testTools()).ConfirmSelection(ctx, rp, rp.SuggestedRel, rp.SuggestedIgnores, "", filepath.Join(t.TempDir(), "st-p"))
	if err != nil {
		t.Fatalf("便携子目录映射失败: %v", err)
	}
	if !fileExistsNonDir(filepath.Join(crP.StagingDir, "MyPortable.exe")) || crP.MainExe != "MyPortable.exe" {
		t.Fatalf("便携子目录映射后应直接得到主程序文件: %+v", crP)
	}
}

func TestPipelineInnoRouteFallbackAndMSICABAndWiXChoice(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// 1) Inno 首选 innounp 路由 + {app} 预选中 + 更新复用 root_pattern={app}
	nppPkg := filepath.Join(tmp, "npp.Installer.exe")
	writeTestFile(t, nppPkg, "inno-exe")
	engInno := &fakeEngine{
		probe: ArchiveProbe{Type: "PE", OpenFailed: true},
		layouts: map[string][]string{
			"npp.Installer.exe": {"{app}/notepad++.exe", "{app}/readme.txt", "{tmp}/setup.tmp"},
		},
	}
	pi := NewPipeline(engInno, testTools())
	ri, err := pi.Run(ctx, Request{AppID: "i", PackagePath: nppPkg, Arch: "x64", AppName: "Notepad++"})
	if err != nil || ri.PackageKind != "inno" || ri.OuterTool != "innounp" || ri.SuggestedRel != "{app}" {
		t.Fatalf("Inno 首选 innounp 路由失败: %+v err=%v", ri, err)
	}
	if countPrefixCalls(engInno.calls, "7z:") != 0 {
		t.Fatalf("innounp 成功时不应再跑 7z x 外层: %v", engInno.calls)
	}
	ci, err := pi.ConfirmSelection(ctx, ri, ri.SuggestedRel, nil, "", filepath.Join(t.TempDir(), "st-i"))
	if err != nil || ci.RootRule.RootPattern != "{app}" || ci.MainExe != "notepad++.exe" {
		t.Fatalf("Inno {app} 映射或 RootPattern 不符: %+v err=%v", ci, err)
	}
	// 子目录 {app} 更新时再次匹配应复用且不应用 top_ignores
	ri2, err := pi.Run(ctx, Request{
		AppID: "i", PackagePath: nppPkg, Arch: "x64", RootRule: ci.RootRule,
		WorkRoot: filepath.Join(tmp, "inno-update-2"),
	})
	if err != nil || ri2.Kind != OutcomeAutoMapped || ri2.SelectedRel != "{app}" || !fileExistsNonDir(filepath.Join(ri2.Validation.SrcDir, "readme.txt")) {
		t.Fatalf("Inno {app} 规则复用失败: %+v err=%v", ri2, err)
	}

	// 2) innounp 非 Inno 失败自动回退 7z（不锁定情况下）
	otherPkg := filepath.Join(tmp, "other.exe")
	writeTestFile(t, otherPkg, "exe")
	engFb := &fakeEngine{
		probe:    ArchiveProbe{Type: "PE"},
		layouts:  map[string][]string{"other.exe": {"out.exe"}}, // 7z 用
		failInno: map[string]error{"other.exe": errors.New("exit 1 not valid inno")},
	}
	// 注意：fakeEngine 的 layout 对同包名 innounp 失败与 7z 成功分别生效
	rfb, err := NewPipeline(engFb, testTools()).Run(ctx, Request{AppID: "f", PackagePath: otherPkg, Arch: "x64"})
	if err != nil || rfb.OuterTool != "7z" {
		t.Fatalf("innounp 失败应回退 7z 成功: outer=%v err=%v", rfb.OuterTool, err)
	}
	if countPrefixCalls(engFb.calls, "inno:") != 1 || countPrefixCalls(engFb.calls, "7z:") != 1 {
		t.Fatalf("应先 1 次 innounp 再 1 次 7z 兜底: %v", engFb.calls)
	}

	// 3) MSI 内直接有 SourceDir 程序树 -> 停；MSI 仅顶层 media1.cab -> 自动解 CAB 到独立子目录并列候选
	msiPkg := filepath.Join(tmp, "tool.msi")
	writeTestFile(t, msiPkg, "msi")
	engMsiTree := &fakeEngine{
		probe:   ArchiveProbe{Type: "Compound"},
		layouts: map[string][]string{"tool.msi": {"SourceDir/PFiles/MyApp/app.exe", "SourceDir/PFiles/MyApp/app.dll"}},
	}
	rms := NewPipeline(engMsiTree, testTools())
	rMsi, err := rms.Run(ctx, Request{AppID: "m", PackagePath: msiPkg, Arch: "x64", AppName: "MyApp"})
	if err != nil || rMsi.Depth != 1 || rMsi.PackageKind != "msi" {
		t.Fatalf("MSI 有程序目录树时不应继续拆 CAB: %+v err=%v", rMsi, err)
	}

	engCab := &fakeEngine{
		probe: ArchiveProbe{Type: "Compound"},
		layouts: map[string][]string{
			"tool.msi":   {"media1.cab"},
			"media1.cab": {"MyApp.exe", "lib.dll"},
		},
	}
	rCab, err := NewPipeline(engCab, testTools()).Run(ctx, Request{AppID: "m", PackagePath: msiPkg, Arch: "x64", AppName: "MyApp"})
	if err != nil || rCab.Depth != 2 || rCab.PackageKind != "msi-cab" {
		t.Fatalf("MSI 顶层 CAB 应自动再解一层到独立目录: %+v err=%v", rCab, err)
	}
	cC, err := NewPipeline(engCab, testTools()).ConfirmSelection(ctx, rCab, "media1", nil, "", filepath.Join(t.TempDir(), "st-c"))
	if err != nil || !fileExistsNonDir(filepath.Join(cC.StagingDir, "MyApp.exe")) {
		t.Fatalf("选择 CAB 子目录映射应得到主程序: %+v %v", cC, err)
	}

	// 4) WiX Bundle：缺 dark -> E_EXTRACTOR_MISSING；多 .msi 载荷 -> 选择一次并泛化 payload_rule 后自动复用
	wixPkg := filepath.Join(tmp, "bundle.exe")
	writeTestFile(t, wixPkg, "bundle")
	tpNoDark := testTools()
	tpNoDark.DarkExe, tpNoDark.DarkReady = "", false
	engWNoD := &fakeEngine{probe: ArchiveProbe{Type: "PE", Files: []string{"UX/manifest.xml"}}}
	_, errWD := NewPipeline(engWNoD, tpNoDark).Run(ctx, Request{AppID: "w", PackagePath: wixPkg, Arch: "x64"})
	if aeWD := domain.AsAppError(errWD, "", ""); aeWD == nil || aeWD.Code != domain.ErrExtractorMissing {
		t.Fatalf("WiX Bundle 缺 dark 应返回 E_EXTRACTOR_MISSING: %v", errWD)
	}

	// 4b) WiX dark 就绪：2 个非运行库 .msi 候选 -> NeedPayloadChoice -> 用户选 a 后生成泛化 payload_rule，下次更新自动复用
	engW := &fakeEngine{
		probe: ArchiveProbe{Type: "PE", Files: []string{"UX/manifest.xml"}},
		layouts: map[string][]string{
			"bundle.exe:dark": {"AttachedContainer/MyApp-1.2.3.msi", "AttachedContainer/Helper-2.0.msi", "UX/Bootstrapper.exe"},
			"MyApp-1.2.3.msi": {"MyApp.exe"},
			"Helper-2.0.msi":  {"Helper.exe"},
		},
	}
	tpW := testTools()
	pw := NewPipeline(engW, tpW)
	rw1, err := pw.Run(ctx, Request{AppID: "w", PackagePath: wixPkg, Arch: "x64", AppName: "MyApp"})
	if err != nil || rw1.Kind != OutcomeNeedPayloadChoice || len(rw1.PayloadCandidates) != 2 {
		t.Fatalf("WiX 多 .msi 载荷应触发内层选择窗口: kind=%v n=%d err=%v", rw1.Kind, len(rw1.PayloadCandidates), err)
	}
	// 选中 MyApp-1.2.3.msi（非运行库优先排在前面）
	selRel := ""
	for _, pc := range rw1.PayloadCandidates {
		if strings.HasPrefix(pc.Name, "MyApp-") {
			selRel = pc.RelPath
		}
	}
	if selRel == "" {
		t.Fatalf("未在候选中找到 MyApp msi: %+v", rw1.PayloadCandidates)
	}
	rw2, err := pw.Run(ctx, Request{
		AppID: "w", PackagePath: wixPkg, Arch: "x64", AppName: "MyApp",
		SelectedPayloadRel: selRel, WorkRoot: rw1.WorkRoot,
	})
	if err != nil || rw2.PayloadRuleSuggested == "" {
		t.Fatalf("按所选内层 .msi 解包失败: %+v err=%v", rw2, err)
	}
	cw, err := pw.ConfirmSelection(ctx, rw2, ".", nil, "", filepath.Join(t.TempDir(), "st-w"))
	if err != nil || cw.RootRule.PayloadRule == "" || !fileExistsNonDir(filepath.Join(cw.StagingDir, "MyApp.exe")) {
		t.Fatalf("WiX 内层 msi 确认映射失败: %+v err=%v", cw, err)
	}
	t.Logf("WiX 保存的 payload_rule = %s，root_pattern = %s", cw.RootRule.PayloadRule, cw.RootRule.RootPattern)

	// 下次更新（同名不同版本 payload 文件名变为 MyApp-1.3.0.msi）：payload_rule 泛化命中唯一 -> 不再弹内层选择
	engW.layouts["bundle.exe:dark"] = []string{"AttachedContainer/MyApp-1.3.0.msi", "AttachedContainer/Helper-2.1.msi"}
	engW.layouts["MyApp-1.3.0.msi"] = []string{"MyApp.exe"}
	rwNext, err := pw.Run(ctx, Request{
		AppID: "w", PackagePath: wixPkg, Arch: "x64", AppName: "MyApp",
		RootRule: cw.RootRule, WorkRoot: filepath.Join(tmp, "wix-next-update"),
	})
	if err != nil || rwNext.Kind != OutcomeAutoMapped || rwNext.Depth != 2 {
		t.Fatalf("WiX 更新携带 RootRule（含 payload_rule）应全自动映射不再弹窗: kind=%v depth=%d reason=%s err=%v",
			rwNext.Kind, rwNext.Depth, rwNext.NeedRootReason, err)
	}
	return

}
