package domain

import "testing"

func TestDirectExeConstantsAndEffectivePref(t *testing.T) {
	a := AppEntry{PackagePreference: PkgExeOnly, Extractor: ExtractorAuto}
	if !a.EffectiveDirectExe() {
		t.Fatal("PackagePreference=exe_only 应视为单体直通")
	}
	if got := a.EffectivePackagePreference(PkgArchiveOnly); got != PkgExeOnly {
		t.Fatalf("直通时生效包优先级应为 exe_only，实际 %q", got)
	}
	n := NormalizeAppEntry(a)
	if n.PackagePreference != PkgExeOnly || n.Extractor != ExtractorNone {
		t.Fatalf("归一结果不符: %+v", n)
	}

	// 只把 extractor 写为 none、package_preference 留空跟随全局：自动补齐为直通
	b := NormalizeAppEntry(AppEntry{Extractor: ExtractorNone})
	if b.PackagePreference != PkgExeOnly || b.Extractor != ExtractorNone || !b.EffectiveDirectExe() {
		t.Fatalf("extractor=none + pref 空应联动为直通: %+v", b)
	}
	if b.EffectivePackagePreference(PkgArchiveFirst) != PkgExeOnly {
		t.Fatal("直通不应被全局 archive_first 覆盖")
	}

	// 显式指定非直通 package_preference 但残留 extractor=none：以包优先级为准
	c := NormalizeAppEntry(AppEntry{PackagePreference: PkgArchiveFirst, Extractor: ExtractorNone})
	if c.PackagePreference != PkgArchiveFirst || c.Extractor != ExtractorAuto {
		t.Fatalf("显式普通包优先级应优先，extractor 归位 auto: %+v", c)
	}
	if c.EffectiveDirectExe() {
		t.Fatal("普通模式不应判为直通")
	}

	// 普通跟随全局不受影响
	d := NormalizeAppEntry(AppEntry{})
	if d.Extractor != ExtractorAuto || d.PackagePreference != "" || d.EffectiveDirectExe() {
		t.Fatalf("默认归一不应开启直通: %+v", d)
	}
	if d.EffectivePackagePreference(PkgExeFirst) != PkgExeFirst {
		t.Fatal("跟随全局应返回全局包优先级")
	}
}

func TestValidateSettingsRejectsGlobalExeOnly(t *testing.T) {
	s := DefaultSettings()
	s.PackagePreference = PkgExeOnly
	if err := ValidateSettings(s); err == nil {
		t.Fatal("全局 config.toml 的 package_preference 不应允许 exe_only（仅单软件可用）")
	}
}
