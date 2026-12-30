package extract

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, full string, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRootPatternVersionGeneralization(t *testing.T) {
	cases := map[string]string{
		".":                                     ".",
		"":                                      ".",
		"1.2.3":                                 "*",
		"v1.2":                                  "*",
		"2.0.0-rc.1":                            "*",
		"pot-3.0.7":                             "pot-*",
		"MyApp 1.2.0":                           "MyApp *",
		"app-64":                                "app-64", // 架构目录绝不泛化！
		"app-arm64":                             "app-arm64",
		"{app}":                                 "{app}",
		"Pot":                                   "Pot",
		"{app}/bin":                             `{app}\bin`,
		`pot-3.0.7\bin`:                         `pot-*\bin`,
		"SourceDir/PFiles/Pot":                  `SourceDir\PFiles\Pot`,
		"ripgrep-16.0.0-x86_64-pc-windows-msvc": "ripgrep-*",
	}
	for in, want := range cases {
		if got := ToRootPattern(in); got != want {
			t.Errorf("ToRootPattern(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMatchSegmentLiteralBracketsAndResolve(t *testing.T) {
	if !MatchSegment("*", "abc") || MatchSegment("*", "") {
		t.Fatal("* 必须匹配任意非空段名且不匹配空串")
	}
	if !MatchSegment("Pot[1]", "pot[1]") || MatchSegment("Pot[1]", "Pot1") {
		t.Fatal("含 [ 的目录名必须按字面量匹配而非 filepath.Match 字符组")
	}
	if !MatchSegment("App-64", "app-64") {
		t.Fatal("字面量段比较应忽略大小写")
	}

	base := t.TempDir()
	writeTestFile(t, filepath.Join(base, "SourceDir", "PFiles", "Pot", "pot.exe"), "exe")
	writeTestFile(t, filepath.Join(base, "Pot[1]", "x.exe"), "exe")
	writeTestFile(t, filepath.Join(base, "pot-1.0", "a.exe"), "exe")
	writeTestFile(t, filepath.Join(base, "pot-2.0", "b.exe"), "exe")

	// 精确多级匹配
	m, err := ResolveRootPattern(base, `SourceDir\PFiles\Pot`)
	if err != nil || len(m) != 1 || filepath.Base(m[0]) != "Pot" {
		t.Fatalf("多级精确匹配失败: %v %v", m, err)
	}
	// 含 [ 字面量匹配
	m2, err := ResolveRootPattern(base, "Pot[1]")
	if err != nil || len(m2) != 1 || filepath.Base(m2[0]) != "Pot[1]" {
		t.Fatalf("含 [ 目录字面量匹配失败: %v %v", m2, err)
	}
	// 通配 * 匹配多目录 -> 返回 2 个（由上层判歧义）
	m3, _ := ResolveRootPattern(base, "pot-*")
	if len(m3) != 2 {
		t.Fatalf("pot-* 应匹配 pot-1.0 与 pot-2.0 两个目录，got %v", m3)
	}
	// 0 匹配
	m0, _ := ResolveRootPattern(base, `NotExist\Sub`)
	if len(m0) != 0 {
		t.Fatalf("不存在路径应返回 0 个匹配: %v", m0)
	}
	// 越界 pattern 拒绝
	if _, err := ResolveRootPattern(base, `..\outside`); err == nil {
		t.Fatal("root_pattern 含 .. 必须拒绝")
	}
}

func TestTopIgnoresOnlyOnRootDotAndConfirmMapping(t *testing.T) {
	base := t.TempDir()
	// 总根 C
	writeTestFile(t, filepath.Join(base, "Pot.exe"), "main-binary")
	writeTestFile(t, filepath.Join(base, "unins000.exe"), "uninstaller")
	writeTestFile(t, filepath.Join(base, "$PLUGINSDIR", "helper.dll"), "helper")
	writeTestFile(t, filepath.Join(base, "bin", "app.exe"), "sub-exe")
	writeTestFile(t, filepath.Join(base, "bin", "keep.ini"), "keep")

	ignores := []string{"$PLUGINSDIR", "unins000.exe"}
	// 1) 总根 "." 应用 top_ignores
	valRoot, err := ValidateMappedSelection(context.Background(), base, ".", ignores, "", "Pot", "pot-desktop")
	if err != nil || !valRoot.OK || !valRoot.IgnoresApplied {
		t.Fatalf("总根校验失败: %+v err=%v", valRoot, err)
	}
	joined := strings.Join(valRoot.TopLevelItems, ",")
	if strings.Contains(joined, "$PLUGINSDIR") || strings.Contains(joined, "unins000.exe") || !strings.Contains(joined, "Pot.exe") {
		t.Fatalf("总根落地预览未正确应用 top_ignores: %v", valRoot.TopLevelItems)
	}
	if valRoot.MainExe != "Pot.exe" {
		t.Fatalf("主程序推断应为 Pot.exe，got %q", valRoot.MainExe)
	}

	// 2) 子目录 bin 即使 topIgnores 含 app.exe 也不应用 top_ignores
	valSub, err := ValidateMappedSelection(context.Background(), base, "bin", []string{"app.exe"}, "", "Pot", "")
	if err != nil || !valSub.OK || valSub.IgnoresApplied {
		t.Fatalf("子目录校验失败: %+v err=%v", valSub, err)
	}
	if !strings.Contains(strings.Join(valSub.TopLevelItems, ","), "app.exe") || !strings.Contains(strings.Join(valSub.TopLevelItems, ","), "keep.ini") {
		t.Fatalf("子目录模式不得应用 top_ignores，所有子项应原样保留: %v", valSub.TopLevelItems)
	}
	if valSub.MainExe != "app.exe" {
		t.Fatalf("子目录主程序应为 app.exe，got %q", valSub.MainExe)
	}

	// 3) 真实映射到暂存目录并生成 RootRule
	p := &Pipeline{Tools: ToolPaths{SevenZipExe: "7z.exe", SevenZipReady: true}}
	rRes := &Result{LogicalRoot: base, OuterTool: "7z", PayloadRuleSuggested: "$PLUGINSDIR/app-64.7z", AppName: "Pot", Repo: "pot-desktop"}
	crRoot, err := p.ConfirmSelection(context.Background(), rRes, ".", ignores, "", filepath.Join(t.TempDir(), "st1"))
	if err != nil {
		t.Fatalf("ConfirmSelection 总根失败: %v", err)
	}
	if crRoot.RootRule.RootPattern != "." || crRoot.RootRule.RootDirLabel != "解包输出总根" {
		t.Fatalf("总根 RootRule 字段不符: %+v", crRoot.RootRule)
	}
	if crRoot.RootRule.PayloadRule != "$PLUGINSDIR/app-64.7z" {
		t.Fatalf("内层 payload_rule 未保留: %+v", crRoot.RootRule)
	}
	if !fileExistsNonDir(filepath.Join(crRoot.StagingDir, "Pot.exe")) ||
		isDir(filepath.Join(crRoot.StagingDir, "$PLUGINSDIR")) ||
		fileExistsNonDir(filepath.Join(crRoot.StagingDir, "unins000.exe")) {
		t.Fatalf("映射后暂存目录内容不符合 top_ignores 过滤: %v", crRoot.Mapping.TopLevel)
	}

	// 子目录确认：RootPattern 泛化且 TopIgnores 为空
	writeTestFile(t, filepath.Join(base, "pot-3.0.7", "bin", "app.exe"), "x")
	crSub, err := p.ConfirmSelection(context.Background(), rRes, `pot-3.0.7\bin`, []string{"app.exe"}, "", filepath.Join(t.TempDir(), "st2"))
	if err != nil {
		t.Fatalf("ConfirmSelection 子目录失败: %v", err)
	}
	if crSub.RootRule.RootPattern != `pot-*\bin` || len(crSub.RootRule.TopIgnores) != 0 {
		t.Fatalf("子目录 RootRule 不符: %+v", crSub.RootRule)
	}
	if !fileExistsNonDir(filepath.Join(crSub.StagingDir, "app.exe")) {
		t.Fatal("子目录映射应把子目录里的内容直接放到暂存目录根下")
	}

	// 空目录（映射后无文件）不允许确认
	emptyDir := filepath.Join(t.TempDir(), "empty")
	_ = os.MkdirAll(emptyDir, 0o755)
	rEmpty := &Result{LogicalRoot: emptyDir, OuterTool: "7z"}
	if _, err := p.ConfirmSelection(context.Background(), rEmpty, ".", nil, "", filepath.Join(t.TempDir(), "st3")); err == nil {
		t.Fatal("映射后无有效文件的目录必须拒绝确认")
	}
}

func TestInferMainExePrioritiesAndExclusions(t *testing.T) {
	// 排除卸载器与 WebView2/VC++ 运行库安装器
	exes := []string{"uninstall.exe", "MicrosoftEdgeWebView2Setup.exe", "vc_redist.x64.exe", "bin/Pot.exe"}
	got, warns := InferMainExe(exes, "Pot", "pot-app/pot-desktop", "")
	if got != "bin/Pot.exe" {
		t.Fatalf("应从子目录按名称唯一推断 bin/Pot.exe，got %q warns=%v", got, warns)
	}

	// 根目录第一层唯一非 setup 的 .exe 直接选
	got2, _ := InferMainExe([]string{"setup.exe", "MyTool.exe", "unins.exe"}, "OtherName", "other-repo", "")
	if got2 != "MyTool.exe" {
		t.Fatalf("顶层唯一非 setup exe 应优先选中: %q", got2)
	}

	// 多候选无法确定时返回空但 Warn 提示，启动按钮置灰
	got3, warns3 := InferMainExe([]string{"a.exe", "b.exe"}, "Unknown", "unknown", "")
	if got3 != "" || len(warns3) == 0 {
		t.Fatalf("多候选歧义应留空并给警告: %q %v", got3, warns3)
	}

	// 仅有 setup.exe 不自动当启动程序（安全护栏：绝不随便启动安装器）
	got4, warns4 := InferMainExe([]string{"setup.exe"}, "Setup", "setup", "")
	if got4 != "" || len(warns4) == 0 {
		t.Fatalf("仅有 setup.exe 不应自动作为启动程序: %q", got4)
	}
	// 但显式指定 launch_file="setup.exe" 时用户说了算
	got5, _ := InferMainExe([]string{"setup.exe"}, "Setup", "setup", "setup.exe")
	if got5 != "setup.exe" {
		t.Fatalf("显式 launch_file=setup.exe 应生效: %q", got5)
	}

	// launch_file 优先于一切启发式
	got6, _ := InferMainExe([]string{"a.exe", "bin/custom.exe"}, "A", "a", `bin\custom.exe`)
	if got6 != "bin/custom.exe" {
		t.Fatalf("显式 launch_file 优先未生效: %q", got6)
	}
}

func TestSuggestedTopIgnoresTempConditional(t *testing.T) {
	// $TEMP 只有 WebView2 等运行库安装器 -> 建议忽略 $TEMP
	dir1 := t.TempDir()
	writeTestFile(t, filepath.Join(dir1, "$PLUGINSDIR", "a.dll"), "x")
	writeTestFile(t, filepath.Join(dir1, "$TEMP", "MicrosoftEdgeWebView2Setup.exe"), "x")
	writeTestFile(t, filepath.Join(dir1, "$TEMP", "vc_redist.x64.exe"), "x")
	writeTestFile(t, filepath.Join(dir1, "uninstall.exe"), "x")
	writeTestFile(t, filepath.Join(dir1, "install.log"), "log")

	ign1, notes1, err := SuggestedTopIgnores(dir1)
	if err != nil {
		t.Fatal(err)
	}
	low1 := strings.ToLower(strings.Join(ign1, ","))
	for _, want := range []string{"$pluginsdir", "$temp", "uninstall.exe", "install.log"} {
		if !strings.Contains(low1, want) {
			t.Fatalf("建议忽略列表缺少 %s: %v", want, ign1)
		}
	}
	_ = notes1

	// $TEMP 含真实主程序（useZip 便携包）-> 不建议忽略 $TEMP 且给出提示
	dir2 := t.TempDir()
	writeTestFile(t, filepath.Join(dir2, "$TEMP", "MyTool-1.0", "MyTool.exe"), "exe")
	writeTestFile(t, filepath.Join(dir2, "$PLUGINSDIR", "x.dll"), "x")
	ign2, notes2, _ := SuggestedTopIgnores(dir2)
	low2 := strings.ToLower(strings.Join(ign2, ","))
	if strings.Contains(low2, "$temp") {
		t.Fatalf("$TEMP 含主程序候选时不应默认忽略 $TEMP: %v", ign2)
	}
	if !strings.Contains(strings.Join(notes2, ","), "$TEMP") {
		t.Fatalf("应给出 $TEMP 未忽略原因提示: %v", notes2)
	}
}
