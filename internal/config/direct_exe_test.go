package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
)

func TestAppsDirectExeValidationAndPersist(t *testing.T) {
	base := t.TempDir()
	st, err := NewStore(filepath.Join(base, "data"), StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s := domain.DefaultSettings()
	s.DefaultInstallRoot = filepath.Join(base, "apps")
	if _, err := st.SaveSettings(context.Background(), s, st.SettingsBaseHash(), SaveSettingsOptions{}); err != nil {
		t.Fatal(err)
	}

	// 只填 extractor=none（package_preference 跟随全局）：ValidateApps 与 SaveApps 均应接受并归一为两者直通
	apps := []domain.AppEntry{{
		ID: "11111111-1111-4111-8111-111111111111", Name: "green-tool",
		Repo: "https://github.com/acme/green-tool", Arch: "auto",
		Extractor: domain.ExtractorNone,
	}}
	if err := ValidateApps(apps, s.DefaultInstallRoot); err != nil {
		t.Fatalf("extractor=none 应合法: %v", err)
	}
	if _, err := st.SaveApps(context.Background(), apps, st.AppsBaseHash(), SaveAppsOptions{}); err != nil {
		t.Fatalf("保存直通条目失败: %v", err)
	}
	got := st.Apps()
	if len(got) != 1 || got[0].PackagePreference != domain.PkgExeOnly || got[0].Extractor != domain.ExtractorNone {
		t.Fatalf("落盘后联动字段不符: %+v", got)
	}
	raw, rerr := os.ReadFile(st.AppsPath())
	if rerr != nil || !containsBoth(string(raw), `"package_preference": "exe_only"`, `"extractor": "none"`) {
		t.Fatalf("apps.json 应写入两个直通字段:\n%s\nerr=%v", raw, rerr)
	}

	// 非法枚举仍被拒绝
	bad := got[0]
	bad.PackagePreference = "bogus"
	if err := ValidateApps([]domain.AppEntry{bad}, s.DefaultInstallRoot); err == nil {
		t.Fatal("非法 package_preference 应拒绝")
	}
	bad.PackagePreference = domain.PkgExeOnly
	bad.Extractor = "bogus"
	if err := ValidateApps([]domain.AppEntry{bad}, s.DefaultInstallRoot); err == nil {
		t.Fatal("非法 extractor 应拒绝")
	}
}

func containsBoth(s, a, b string) bool {
	return len(s) > 0 && (indexOf(s, a) >= 0) && (indexOf(s, b) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
