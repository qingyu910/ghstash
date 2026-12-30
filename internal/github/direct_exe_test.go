package github

import (
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
)

func TestMatchAssetsExeOnly(t *testing.T) {
	assets := []Asset{
		{ID: 1, Name: "tool_2.1.0_windows_x64.zip", Size: 100},
		{ID: 2, Name: "tool_2.1.0_x64.msi", Size: 120},
		{ID: 3, Name: "tool_2.1.0_setup.exe", Size: 200},
		{ID: 4, Name: "tool_2.1.0_portable_x64.exe", Size: 90},
		{ID: 5, Name: "tool_2.1.0_portable_x64.exe.blockmap", Size: 1},
		{ID: 6, Name: "tool-web-setup.exe", Size: 2},
		{ID: 7, Name: "tool_2.1.0_macos_arm64.exe", Size: 80},
	}

	// 1. exe_only 只从 .exe 中选，排除 zip/msi/blockmap/web-setup/非目标架构；portable 优先于 setup
	res := MatchAssets(assets, MatchOptions{Arch: domain.ArchX64, PackagePreference: domain.PkgExeOnly})
	if res.Status != MatchUnique || res.Selected == nil || res.Selected.ID != 4 {
		t.Fatalf("exe_only 应唯一命中 portable_x64.exe，实际: %+v (sel=%+v)", res.Status, res.Selected)
	}
	if res.ExcludedStats["pkg_pref"] != 2 {
		t.Fatalf("zip 与 msi 应计入 pkg_pref 排除统计 2 个，实际 %d", res.ExcludedStats["pkg_pref"])
	}

	// 2. 只有 ZIP/MSI 时返回 no_asset 且 SubReason=exe_only_empty，绝不偷下压缩包
	resEmpty := MatchAssets([]Asset{
		{Name: "tool-2.1.0-win-x64.zip", Size: 100},
		{Name: "tool-2.1.0-win-x64.msi", Size: 100},
	}, MatchOptions{Arch: domain.ArchX64, PackagePreference: domain.PkgExeOnly})
	if resEmpty.Status != MatchNoAsset || resEmpty.SubReason != "exe_only_empty" || resEmpty.ExcludedStats["pkg_pref"] != 2 {
		t.Fatalf("仅压缩包时应报 exe_only_empty: %+v", resEmpty)
	}

	// 3. 若只有 setup.exe 和 portable.exe 同分时 setup 降权让 portable 胜出；若同名架构不同选目标架构
	res2 := MatchAssets([]Asset{
		{Name: "app-amd64-setup.exe", Size: 50},
		{Name: "app-amd64-portable.exe", Size: 50},
	}, MatchOptions{Arch: domain.ArchX64, PackagePreference: domain.PkgExeOnly})
	if res2.Status != MatchUnique || res2.Selected == nil || res2.Selected.Name != "app-amd64-portable.exe" {
		t.Fatalf("exe_only 下 portable 应优先于 setup: %+v", res2.Status)
	}

	// 4. 原有 archive_first / exe_first / archive_only 行为完全不受新分支影响
	rArch := MatchAssets(assets, MatchOptions{Arch: domain.ArchX64, PackagePreference: domain.PkgArchiveFirst})
	if rArch.Status != MatchUnique || rArch.Selected == nil || rArch.Selected.ID != 1 {
		t.Fatalf("archive_first 仍应优先 zip: %+v", rArch.Status)
	}
	rAO := MatchAssets(assets, MatchOptions{Arch: domain.ArchX64, PackagePreference: domain.PkgArchiveOnly})
	if rAO.Status != MatchUnique || rAO.Selected == nil || rAO.Selected.ID != 1 {
		t.Fatalf("archive_only 仍只选 zip: %+v", rAO.Status)
	}
}
