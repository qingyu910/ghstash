package github

import (
	"strings"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
)

func namesOf(assets []Asset) string {
	var out []string
	for _, a := range assets {
		out = append(out, a.Name)
	}
	return strings.Join(out, ", ")
}

func TestMatcherArchAliasesAndX86NotConfused(t *testing.T) {
	// x86_64 / amd64 / x64 / win64 都识别为 x64；win32 不误杀为 x86；x86_64 不被拆出 x86 误判
	for _, name := range []string{
		"App-x86_64.zip", "App-amd64.zip", "App-x64.zip", "App-win64.exe",
		"App-win32-x64.zip", "App-x86-64.zip", "App-64bit.zip",
	} {
		res := MatchAssets([]Asset{{Name: name}}, MatchOptions{Arch: "x64"})
		if res.Status != MatchUnique || res.Selected == nil || res.Selected.Name != name {
			t.Fatalf("%s 应在 x64 下唯一命中，got status=%s excluded=%+v", name, res.Status, res.Excluded)
		}
	}
	// 明确 32 位 x86 在 x64 下排除
	for _, name := range []string{"App-x86.zip", "App-i386.zip", "App-i686.zip", "App-ia32.zip"} {
		res := MatchAssets([]Asset{{Name: name}}, MatchOptions{Arch: "x64"})
		if res.Status != MatchNoAsset {
			t.Fatalf("%s 是 x86，不应在 x64 下命中: %+v", name, res.Status)
		}
	}
	// win32 单独（无 x86 字样）标记 unknown，不是 x86 -> 在 x64 下降权保留
	if lbl := assetArchLabel("App-win32.zip"); lbl == "x86" {
		t.Fatal("win32 不应被当作 x86 架构标签")
	}
	// app-64 不等于 arm64；app-arm64 在 x64 下排除
	res := MatchAssets([]Asset{{Name: "app-64.7z"}, {Name: "app-arm64.7z"}}, MatchOptions{Arch: "x64"})
	// app-64.7z 扩展名 .7z 保留（unknown），app-arm64.7z 被 arch 排除 -> app-64.7z 唯一命中
	if res.Status != MatchUnique || res.Selected.Name != "app-64.7z" {
		t.Fatalf("app-64 vs app-arm64 区分失败: %+v", res)
	}
	// 含 "86" 子串但非 x86 词（如 x86_64 或 machine 类）
	if lbl := assetArchLabel("tool-x86_64-v1.86.zip"); lbl != "x64" {
		t.Fatalf("x86_64 标签被误判: %s", lbl)
	}
}

func TestMatcherHardExclusions(t *testing.T) {
	excludedNames := []string{
		"App-Web-Setup-1.0.exe", "App_websetup.exe", "App Web Setup.exe",
		"latest.yml", "latest-mac.yml", "app-update.yml", "app-1.0.exe.blockmap", "update-info.json",
		"SHA256SUMS.txt", "checksums.txt", "app.zip.sha256", "app.sig", "release.asc", "notes.txt",
		"symbols-win-x64.zip", "app-pdb.zip", "App.dSYM.zip",
		"App-macos-arm64.zip", "App-mac-x64.zip", "App-darwin-amd64.tar.gz",
		"App-linux-x64.tar.gz", "App-ubuntu.zip", "App.deb", "App.rpm", "App.dmg", "App.AppImage", "App.msixbundle",
		"App-android-arm64.apk", "app.tar.gz", "app.7z.001",
	}
	for _, name := range excludedNames {
		res := MatchAssets([]Asset{{Name: name}}, MatchOptions{Arch: "x64", PackagePreference: domain.PkgArchiveFirst})
		if res.Status != MatchNoAsset {
			t.Fatalf("硬排除文件竟被选中: %s -> %+v", name, res)
		}
	}

	// 反误伤用例：machine 含 "mac" 子串但 token 是 machine，不是 mac，且是合法 zip，应保留！
	res := MatchAssets([]Asset{{Name: "machine-tool-x64.zip"}}, MatchOptions{Arch: "x64"})
	if res.Status != MatchUnique {
		t.Fatalf("machine-tool-x64.zip 被 mac 子串误杀: %+v", res)
	}
	// linux token 但同时声明 win token 的包不硬排除
	res2 := MatchAssets([]Asset{{Name: "cross-win-linux-x64.zip"}}, MatchOptions{Arch: "x64"})
	if res2.Status != MatchUnique {
		t.Fatalf("含 win 声明的双平台标注包不应被 linux 硬排除: %+v", res2)
	}

	// 硬排除统计分类齐全
	statsRes := MatchAssets([]Asset{
		{Name: "App-mac.zip"}, {Name: "App-Web-Setup.exe"}, {Name: "latest.yml"}, {Name: "App-arm64.zip"},
	}, MatchOptions{Arch: "x64"})
	if statsRes.ExcludedStats["other_os"] != 1 || statsRes.ExcludedStats["web_setup"] != 1 || statsRes.ExcludedStats["metadata"] != 1 || statsRes.ExcludedStats["arch"] != 1 {
		t.Fatalf("排除统计分类不正确: %+v", statsRes.ExcludedStats)
	}
}

func TestMatcherPackagePreference(t *testing.T) {
	assets := []Asset{
		{Name: "App-1.2-win.zip"},
		{Name: "App-1.2-setup.exe"},
		{Name: "App-1.2.msi"},
	}
	// archive_first 默认选 zip
	r1 := MatchAssets(assets, MatchOptions{Arch: "x64", PackagePreference: domain.PkgArchiveFirst})
	if r1.Status != MatchUnique || r1.Selected.Name != "App-1.2-win.zip" {
		t.Fatalf("archive_first 选错: %+v", r1)
	}
	// exe_first 选离线 exe
	r2 := MatchAssets(assets, MatchOptions{Arch: "x64", PackagePreference: domain.PkgExeFirst})
	if r2.Status != MatchUnique || r2.Selected.Name != "App-1.2-setup.exe" {
		t.Fatalf("exe_first 选错: %+v", r2)
	}
	// 无 zip/7z 时 archive_first 才选 exe；exe 也没有才兜底 msi 并附注提示
	r3 := MatchAssets([]Asset{{Name: "App.msi"}, {Name: "App-setup.exe"}}, MatchOptions{Arch: "x64", PackagePreference: domain.PkgArchiveFirst})
	if r3.Status != MatchUnique || r3.Selected.Name != "App-setup.exe" {
		t.Fatalf("archive_first 回退 exe 失败: %+v", r3)
	}
	r4 := MatchAssets([]Asset{{Name: "App.msi"}}, MatchOptions{Arch: "x64", PackagePreference: domain.PkgArchiveFirst})
	if r4.Status != MatchUnique || r4.Selected.Name != "App.msi" || len(r4.Notes) == 0 {
		t.Fatalf("MSI 兜底应命中并附提示: %+v", r4)
	}
	// archive_only 无压缩包时不偷下 EXE
	r5 := MatchAssets([]Asset{{Name: "App-setup.exe"}, {Name: "App.msi"}}, MatchOptions{Arch: "x64", PackagePreference: domain.PkgArchiveOnly})
	if r5.Status != MatchNoAsset || r5.SubReason != "archive_only_empty" {
		t.Fatalf("archive_only 应显示需调整规则而非偷下 EXE: %+v", r5)
	}
}

func TestMatcherKeywordsANDORAndEmpty(t *testing.T) {
	rules := ParseKeywordRules([]string{"portable, x64|amd64", " a||b ", " , ", "c|"})
	// 期望 4 条有效规则：["portable"], ["x64","amd64"], ["a","b"], ["c"]
	if len(rules) != 4 || len(rules[1]) != 2 || len(rules[2]) != 2 || len(rules[3]) != 1 {
		t.Fatalf("关键词解析错误: %#v", rules)
	}

	assets := []Asset{
		{Name: "App-portable-x64.zip"},
		{Name: "App-portable-amd64.zip"},
		{Name: "App-installer-x64.zip"},
		{Name: "App-portable-arm64.zip"},
	}
	res := MatchAssets(assets, MatchOptions{
		Arch: "x64", IncludeKeywords: []string{"portable", "x64|amd64"},
	})
	// portable 命中 AND 后剩 App-portable-x64 / App-portable-amd64 两个同分（arm64 已被硬排除） -> ambiguous！
	if res.Status != MatchAmbiguous || len(res.Tied) != 2 {
		t.Fatalf("两条 OR 规则命中两个同分候选应判 ambiguous: %+v", res)
	}
	// 再加关键词收敛或直接单条规则测试唯一
	res2 := MatchAssets(assets, MatchOptions{Arch: "x64", IncludeKeywords: []string{"portable-x64"}})
	if res2.Status != MatchUnique || res2.Selected.Name != "App-portable-x64.zip" {
		t.Fatalf("单包含关键词应唯一命中: %+v", res2)
	}

	// 排除关键词任一命中即排除
	res3 := MatchAssets([]Asset{{Name: "App-full-x64.zip"}, {Name: "App-lite-x64.zip"}}, MatchOptions{
		Arch: "x64", ExcludeKeywords: []string{"full|debug"}, GlobalExcludeKeywords: []string{"lite"},
	})
	// full 和 lite 都被排除 -> MatchNoAsset filtered_by_keywords
	if res3.Status != MatchNoAsset || res3.SubReason != "filtered_by_keywords" {
		t.Fatalf("包含/排除过滤结果不符: %+v", res3)
	}
}

func TestMatcherAmbiguousAndSuggestedKeywordRoundTrip(t *testing.T) {
	tiedAssets := []Asset{
		{Name: "tool_2.4.0_win.zip"},
		{Name: "tool_2.4.0_cli.zip"},
	}
	r := MatchAssets(tiedAssets, MatchOptions{Arch: "x64"})
	if r.Status != MatchAmbiguous || len(r.Tied) != 2 {
		t.Fatalf("应判 ambiguous: %+v", r)
	}
	// 用户选用 cli 那个：自动建议关键词并本地重测到唯一，且不记录 asset ID
	kws := SuggestKeywords(tiedAssets, "tool_2.4.0_cli.zip", MatchOptions{Arch: "x64"})
	if len(kws) == 0 {
		t.Fatal("应能推导出收敛关键词")
	}
	r2 := MatchAssets(tiedAssets, MatchOptions{Arch: "x64", IncludeKeywords: kws})
	if r2.Status != MatchUnique || r2.Selected == nil || r2.Selected.Name != "tool_2.4.0_cli.zip" {
		t.Fatalf("建议关键词重测未唯一命中: kws=%v r=%+v", kws, r2)
	}

	// portable 加分只对 archive 组生效且能打破 non-portable 平分（同组内评分非并列即取最高）
	rp := MatchAssets([]Asset{{Name: "App-1.0-x64.zip"}, {Name: "App-1.0-portable-x64.zip"}}, MatchOptions{Arch: "x64"})
	if rp.Status != MatchUnique || rp.Selected.Name != "App-1.0-portable-x64.zip" {
		t.Fatalf("portable 加分未生效: %+v", rp)
	}
}

func TestMatcherArm64FallbackToX64(t *testing.T) {
	// arm64 目标：有原生 arm64 时绝不混拿 x64
	r1 := MatchAssets([]Asset{{Name: "App-arm64.zip"}, {Name: "App-x64.zip"}}, MatchOptions{Arch: "arm64"})
	if r1.Status != MatchUnique || r1.Selected.Name != "App-arm64.zip" || len(r1.Warnings) != 0 {
		t.Fatalf("arm64 有原生包时不应选 x64: %+v", r1)
	}
	// 无 arm64 时回退 x64 并附警告
	r2 := MatchAssets([]Asset{{Name: "App-x64.zip"}}, MatchOptions{Arch: "arm64"})
	if r2.Status != MatchUnique || r2.Selected.Name != "App-x64.zip" || len(r2.Warnings) == 0 {
		t.Fatalf("arm64 无原生包回退 x64 应带警告: %+v", r2)
	}
}

func TestMatcherPreviousAssetSkeletonBonus(t *testing.T) {
	// 上次装的是 portable 形态（名称骨架 tool-portable-<ver>.zip）时，骨架相似度加分让同名骨架胜出
	assets := []Asset{{Name: "tool-2.0-x64.zip"}, {Name: "tool-2.0-portable-x64.zip"}}
	// portable 本身已 +40；换一个无 portable 的区分测试：上次装 full 骨架 tool-full-<ver>.zip vs 非 full 但带关键词?
	// 骨架分 (+50) > portable (+40)：即使新候选里另一个带 portable，上次装过的同骨架依然胜出
	assets = []Asset{{Name: "tool-2.0-portable-x64.zip"}, {Name: "tool-2.0-x64.zip"}}
	r := MatchAssets(assets, MatchOptions{Arch: "x64", PreviousAssetName: "tool-1.0-x64.zip"})
	if r.Status != MatchUnique || r.Selected.Name != "tool-2.0-x64.zip" {
		t.Fatalf("上次资产骨架相似度加分不符预期: %+v", r)
	}
}

func TestSelectTargetReleaseRules(t *testing.T) {
	s := func(v string) *string { return &v }
	rels := []Release{
		{ID: 1, TagName: "v9.9.9-draft", Draft: true, PublishedAt: s("2026-12-29T00:00:00Z")},
		{ID: 2, TagName: "nightly-2026", Prerelease: true, PublishedAt: s("2026-12-28T00:00:00Z")},
		{ID: 3, TagName: "1.2.0", Prerelease: false, PublishedAt: s("2026-12-20T00:00:00Z")},
		{ID: 4, TagName: "0.9.0", Prerelease: false, PublishedAt: s("2026-12-01T00:00:00Z")},
	}
	// 不含预览版：选第一条正式已发布 1.2.0（不按版本号大小猜）
	r, code, _ := SelectTargetRelease(rels, false)
	if code != "" || r == nil || r.TagName != "1.2.0" {
		t.Fatalf("目标 Release 选错: %+v %s", r, code)
	}
	// 含预览版：选第一条非 draft（nightly-2026），仍按 GitHub 返回顺序
	r2, code2, _ := SelectTargetRelease(rels, true)
	if code2 != "" || r2.TagName != "nightly-2026" {
		t.Fatalf("含预览版选错: %+v %s", r2, code2)
	}
	// 只有预览版且关闭包含 -> E_ONLY_PRERELEASE
	_, code3, _ := SelectTargetRelease([]Release{{TagName: "v1-rc1", Prerelease: true, PublishedAt: s("2026-12-01T00:00:00Z")}}, false)
	if code3 != domain.ErrOnlyPrerelease {
		t.Fatalf("全是预览版应报 E_ONLY_PRERELEASE，got %s", code3)
	}
	// 空列表 -> E_NO_RELEASE
	_, code4, _ := SelectTargetRelease(nil, false)
	if code4 != domain.ErrNoRelease {
		t.Fatalf("空 Release 列表应报 E_NO_RELEASE，got %s", code4)
	}
}

// TestMatcherRealWorldRipgrepAndPotDesktop 使用 2026-12-30 真机拉取的真实 Release 附件名回归（ripgrep 16.0.0 与 pot-desktop 3.0.7）。
func TestMatcherRealWorldRipgrepAndPotDesktop(t *testing.T) {
	// 1) ripgrep 16.0.0 Windows zip 与对应 sha256：默认 archive_first 必须唯一命中 msvc（不能 gnu/msvc 同分并列）
	rgNames := []string{
		"ripgrep-16.0.0-x86_64-pc-windows-gnu.zip", "ripgrep-16.0.0-x86_64-pc-windows-gnu.zip.sha256",
		"ripgrep-16.0.0-x86_64-pc-windows-msvc.zip", "ripgrep-16.0.0-x86_64-pc-windows-msvc.zip.sha256",
		"ripgrep-16.0.0-aarch64-pc-windows-msvc.zip", "ripgrep-16.0.0-i686-pc-windows-msvc.zip",
		"ripgrep-16.0.0-x86_64-apple-darwin.tar.gz", "ripgrep-16.0.0-x86_64-unknown-linux-gnu.tar.gz",
		"ripgrep_16.0.0-1_amd64.deb",
	}
	var rgAssets []Asset
	for i, n := range rgNames {
		rgAssets = append(rgAssets, Asset{ID: int64(i + 1), Name: n})
	}
	rg := MatchAssets(rgAssets, MatchOptions{Arch: "x64", PackagePreference: domain.PkgArchiveFirst})
	if rg.Status != MatchUnique || rg.Selected == nil || rg.Selected.Name != "ripgrep-16.0.0-x86_64-pc-windows-msvc.zip" {
		t.Fatalf("ripgrep 应唯一命中 msvc zip，got %+v tied=%+v", rg.Status, rg.Tied)
	}
	// 用户显式指定 gnu 关键词时应选 GNU 版
	rgGNU := MatchAssets(rgAssets, MatchOptions{Arch: "x64", PackagePreference: domain.PkgArchiveFirst, IncludeKeywords: []string{"gnu"}})
	if rgGNU.Status != MatchUnique || rgGNU.Selected == nil || rgGNU.Selected.Name != "ripgrep-16.0.0-x86_64-pc-windows-gnu.zip" {
		t.Fatalf("显式 include=gnu 应选中 GNU zip: %+v", rgGNU.Status)
	}

	// 2) pot-desktop 3.0.7：.nsis.zip 属于 Tauri 更新器中间包硬排除；默认 archive_first 无普通 zip 时回退标准 setup.exe（不选 fix_webview2 特殊版）
	potNames := []string{
		"pot_3.0.7_x64-setup.exe", "pot_3.0.7_x64-setup.nsis.zip", "pot_3.0.7_x64-setup.nsis.zip.sig",
		"pot_3.0.7_x64_fix_webview2_runtime-setup.exe", "pot_3.0.7_x64_fix_webview2_runtime-setup.nsis.zip",
		"pot_3.0.7_arm64-setup.exe", "pot_3.0.7_x86-setup.exe",
		"pot_3.0.7_x64.dmg", "pot_3.0.7_x64.app.tar.gz", "pot_3.0.7_amd64.AppImage", "pot_3.0.7_amd64.deb",
	}
	var potAssets []Asset
	for i, n := range potNames {
		potAssets = append(potAssets, Asset{ID: int64(i + 1), Name: n, Size: 10000})
	}
	pot := MatchAssets(potAssets, MatchOptions{Arch: "x64", PackagePreference: domain.PkgArchiveFirst})
	if pot.Status != MatchUnique || pot.Selected == nil || pot.Selected.Name != "pot_3.0.7_x64-setup.exe" {
		t.Fatalf("pot-desktop 默认 archive_first 应回退唯一选中标准 setup.exe，got status=%s sel=%v tied=%+v",
			pot.Status, pot.Selected, pot.Tied)
	}
	// 确认两个 .nsis.zip 被以 metadata 类硬排除
	foundNsisMeta := false
	for _, ex := range pot.Excluded {
		if ex.Name == "pot_3.0.7_x64-setup.nsis.zip" {
			if ex.Category != "metadata" {
				t.Fatalf(".nsis.zip 应归为 metadata 类排除，got %s", ex.Category)
			}
			foundNsisMeta = true
		}
	}
	if !foundNsisMeta {
		t.Fatal("未在排除列表找到 pot_3.0.7_x64-setup.nsis.zip")
	}
	// archive_only 模式下因无普通压缩包应给 archive_only_empty（绝不偷下 exe 或 updater 的 nsis.zip）
	potAO := MatchAssets(potAssets, MatchOptions{Arch: "x64", PackagePreference: domain.PkgArchiveOnly})
	if potAO.Status != MatchNoAsset || potAO.SubReason != "archive_only_empty" {
		t.Fatalf("archive_only 下 pot-desktop 应返回 archive_only_empty: %+v", potAO)
	}
	// 用户显式 include=webview2 时应能选到特殊修复变体
	potWV := MatchAssets(potAssets, MatchOptions{Arch: "x64", PackagePreference: domain.PkgExeFirst, IncludeKeywords: []string{"webview2"}})
	if potWV.Status != MatchUnique || potWV.Selected == nil || !strings.Contains(potWV.Selected.Name, "fix_webview2_runtime") {
		t.Fatalf("显式 include=webview2 应选中修复变体: %+v", potWV)
	}
}
