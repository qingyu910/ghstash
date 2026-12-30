package domain

import (
	"encoding/json"
	"testing"
)

func TestSanitizeDirNameRules(t *testing.T) {
	if s, err := SanitizeDirName(`My Tool: v1.`); err != nil || s != "My Tool_ v1" {
		t.Fatalf("sanitize basic: %q %v", s, err)
	}
	for _, bad := range []string{"", "...", "   ", "CON", "con.txt", "PRN", "aux", "NUL", "COM1", "lpt9.log"} {
		if s, err := SanitizeDirName(bad); err == nil {
			t.Fatalf("应拒绝名称 %q，却得到 %q", bad, s)
		}
	}
	if s, err := SanitizeDirName("COM10"); err != nil || s != "COM10" {
		t.Fatalf("COM10 不应被误判为保留名: %q %v", s, err)
	}
}

func TestSettingsValidation(t *testing.T) {
	s := DefaultSettings()
	if err := ValidateSettings(s); err != nil {
		t.Fatalf("默认配置应合法: %v", err)
	}
	bad := s
	bad.MaxParallelInstalls = 5
	if err := ValidateSettings(bad); err == nil {
		t.Fatal("并发数 5 应被拒绝")
	}
	bad = s
	bad.ProxyMode = ProxyCustom
	bad.ProxyURL = "ftp://127.0.0.1:21"
	if err := ValidateSettings(bad); err == nil {
		t.Fatal("ftp 代理 scheme 应被拒绝")
	}
	bad.ProxyURL = "socks5://127.0.0.1:7890"
	if err := ValidateSettings(bad); err != nil {
		t.Fatalf("socks5 代理应合法: %v", err)
	}
	bad = s
	bad.LogRetentionDays = 0
	if err := ValidateSettings(bad); err == nil {
		t.Fatal("日志保留 0 天应被拒绝")
	}
}

func TestAppEntryNullableJSONRoundTrip(t *testing.T) {
	raw := `{"id":"a1","name":"Pot","repo":"https://github.com/pot-app/pot-desktop","install_root_override":null,"package_preference":null,"include_prerelease":null,"carry_user_changes":null,"root_rule":null}`
	var a AppEntry
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		t.Fatalf("null 字段解码: %v", err)
	}
	if a.InstallRootOverride != "" || a.PackagePreference != "" || a.IncludePrerelease != nil || a.RootRule != nil {
		t.Fatalf("null 默认值不符: %+v", a)
	}
	global := false
	if a.EffectiveIncludePrerelease(global) != false || a.EffectivePackagePreference(PkgExeFirst) != PkgExeFirst {
		t.Fatal("跟随全局逻辑不符")
	}
	tr := true
	a.IncludePrerelease = &tr
	if !a.EffectiveIncludePrerelease(false) {
		t.Fatal("单软件覆盖预览版未生效")
	}
}

func TestHasUpdateFingerprintRules(t *testing.T) {
	inst := InstallState{
		InstalledTag: "3.0.6", InstalledReleaseID: 100,
		InstalledAssetID: 5, InstalledAssetName: "pot_3.0.6_x64-setup.exe",
		InstalledAssetUpdatedAt: "2026-11-01T08:00:00Z",
		InstalledDigest:         "sha256:abc", InstalledSize: 1000,
	}
	// 完全相同 -> 无更新
	chk := CheckState{LatestTag: "3.0.6", LatestReleaseID: 100, SelectedAsset: &AssetSummary{ID: 5, Name: inst.InstalledAssetName, Size: 1000, Digest: "sha256:abc", UpdatedAt: inst.InstalledAssetUpdatedAt}}
	if ok, _ := HasUpdate(inst, chk); ok {
		t.Fatal("完全相同不应判有更新")
	}
	// 新 Release ID -> 有更新
	chk.LatestReleaseID = 101
	if ok, _ := HasUpdate(inst, chk); !ok {
		t.Fatal("新 Release ID 应判有更新")
	}
	// 同名 Tag 删旧发新（Release ID 不同） -> 有更新且原因明确
	chk.LatestReleaseID = 102
	inst.InstalledTag = "3.0.6"
	chk.LatestTag = "3.0.6"
	if ok, why := HasUpdate(inst, chk); !ok || why != "版本号未变但 Release 已重新发布" {
		t.Fatalf("同名 Tag 重发判定失败: %v %s", ok, why)
	}
	// 同 Release 同 Tag 但 digest 变了 -> 有更新
	chk = CheckState{LatestTag: "3.0.6", LatestReleaseID: 100, SelectedAsset: &AssetSummary{ID: 5, Name: inst.InstalledAssetName, Size: 1000, Digest: "sha256:CHANGED", UpdatedAt: inst.InstalledAssetUpdatedAt}}
	if ok, _ := HasUpdate(inst, chk); !ok {
		t.Fatal("同 Tag 同 Release 但 digest 变化应判有更新")
	}
	// updated_at 更新 -> 有更新
	chk.SelectedAsset.Digest = "sha256:abc"
	chk.SelectedAsset.UpdatedAt = "2026-12-01T08:00:00Z"
	if ok, _ := HasUpdate(inst, chk); !ok {
		t.Fatal("资产 updated_at 变新应判有更新")
	}
}

func TestGroupOfStatusMatchesIssueRule(t *testing.T) {
	for _, st := range []string{StNeedRule, StCheckFailed, StWaitingRoot, StWaitingProcess} {
		if GroupOfStatus(st) != "issue" {
			t.Fatalf("%s 应归入 issue 分组", st)
		}
	}
	if GroupOfStatus(StRunning) == "issue" {
		t.Fatal("运行中不应归入异常组")
	}
}
