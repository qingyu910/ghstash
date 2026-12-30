package domain

import (
	"errors"
	"fmt"
	"regexp"
	"testing"
)

func TestAppErrorHelpersAndAllMetaCodes(t *testing.T) {
	// 遍历全部错误码常量，确认都有默认元数据（不允许漏配默认 action）
	codes := []string{
		ErrRepoURLInvalid, ErrRepoNotFound, ErrRepoMoved, ErrProxyTimeout, ErrNetworkUnreachable, ErrTLSCert,
		ErrRateLimit, ErrSecondaryRateLimit, ErrNoRelease, ErrOnlyPrerelease, ErrNoAsset, ErrAssetAmbiguous,
		ErrAssetDigestMismatch, ErrDiskSpace, ErrExtractorMissing, ErrExtractTimeout, ErrEncryptedArchive,
		ErrExtractFailed, ErrPayloadAmbiguous, ErrUnsafeArchive, ErrWaitingRootRule, ErrTargetDirNonEmpty,
		ErrAppRunning, ErrDirLocked, ErrRenameFailed, ErrSwapRollbackFailed, ErrUninstallPartial, ErrRecycleFailed,
		ErrUninstallCancelled, ErrPermissionDenied, ErrConfigConflict, ErrConfigParse, ErrInstallDriveOffline,
		ErrUnsupportedVolume, ErrTaskConflict,
	}
	for _, c := range codes {
		e := NewAppError(c, "stage_x", "msg", errors.New("root cause"))
		if e.Action == "" || e.Stage != "stage_x" {
			t.Fatalf("错误码 %s 未配置完整元数据: %+v", c, e)
		}
		if !errors.Is(e, e.Cause) && e.Unwrap() == nil {
			t.Fatalf("Unwrap 应返回 Cause: %+v", e)
		}
		_ = e.Error()
	}
	if (*AppError)(nil).Error() != "<nil>" {
		t.Fatal("nil AppError Error() 应为 <nil>")
	}
	noStage := NewAppError(ErrNoRelease, "", "无 Release", nil)
	if noStage.Error() != fmt.Sprintf("[%s] 无 Release", ErrNoRelease) {
		t.Fatalf("无 Stage 格式不符: %s", noStage.Error())
	}
	if AsAppError(nil, ErrNetworkUnreachable, "x") != nil {
		t.Fatal("AsAppError(nil) 应返回 nil")
	}
	wrapped := AsAppError(errors.New("dial timeout"), ErrProxyTimeout, "check_release")
	if wrapped.Code != ErrProxyTimeout || wrapped.Stage != "check_release" || wrapped.Retryable != true {
		t.Fatalf("AsAppError fallback 不符: %+v", wrapped)
	}
	inner := NewAppError(ErrDiskSpace, "swap", "空间不足", nil)
	if got := AsAppError(fmt.Errorf("outer: %w", inner), ErrNetworkUnreachable, "other"); got != inner {
		t.Fatal("AsAppError 应提取错误链中原有的 *AppError")
	}
}

func TestUUIDv4AppID8AndEnvExpansion(t *testing.T) {
	uuidRe := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		u := NewUUIDv4()
		if !uuidRe.MatchString(u) {
			t.Fatalf("UUIDv4 格式不合法: %s", u)
		}
		if seen[u] {
			t.Fatalf("UUID 重复: %s", u)
		}
		seen[u] = true
	}

	if AppID8("6F2B9C40-1A2B-4C3D-8E4F-112233445566") != "6f2b9c40" {
		t.Fatal("大写 UUID 去连字符前 8 位不符")
	}
	a, b := AppID8("short"), AppID8("other-short")
	if len(a) != 8 || len(b) != 8 || a == b {
		t.Fatalf("非 hex 短 ID 的 FNV 兜底应为 8 位 hex 且区分输入: %q %q", a, b)
	}
	if AppID8("") == "" || len(AppID8("")) != 8 {
		t.Fatal("空 ID 也应产出 8 位稳定兜底标识")
	}

	t.Setenv("GHSTASH_UT_ROOT", `C:\TestRoot`)
	s := Settings{
		DefaultInstallRoot: `%GHSTASH_TEST_UNSET_KEEP%\sub`,
		ProxyURL:           `$GHSTASH_UT_ROOT\proxy`,
		Tools:              ToolPaths{SevenZip: `${GHSTASH_UT_ROOT}\7z.exe`},
	}
	s.ExpandEnvPaths()
	if s.DefaultInstallRoot != `%GHSTASH_TEST_UNSET_KEEP%\sub` {
		t.Fatalf("未定义环境变量应原样保留以便用户发现拼错: %s", s.DefaultInstallRoot)
	}
	if s.ProxyURL != `C:\TestRoot\proxy` || s.Tools.SevenZip != `C:\TestRoot\7z.exe` {
		t.Fatalf("ExpandEnvString 展开 $VAR/${VAR} 失败: %+v", s)
	}
	if ExpandEnvString(`%GHSTASH_UT_ROOT%\bin`) != `C:\TestRoot\bin` {
		t.Fatal("Windows %VAR% 未展开")
	}
}

func TestSettingsDefaultsAndPathRules(t *testing.T) {
	var s Settings
	s.FillDefaults()
	if s.SchemaVersion != 1 || s.MaxParallelInstalls != 2 || s.LogRetentionDays != 30 || s.ExtraExcludeKeywords == nil {
		t.Fatalf("FillDefaults 不符: %+v", s)
	}
	// 已非零字段不被覆盖
	s.MaxParallelInstalls = 3
	s.FillDefaults()
	if s.MaxParallelInstalls != 3 {
		t.Fatal("FillDefaults 不应覆盖显式非零值")
	}

	if !IsPathWithinOrEqual(`D:\Apps\Pot\bin`, `d:\apps\pot`) {
		t.Fatal("子目录在父目录内应返回 true")
	}
	if IsPathWithinOrEqual(`D:\Apps\Pot-2`, `D:\Apps\Pot`) || IsPathWithinOrEqual(`D:\Apps2\Pot`, `D:\Apps`) {
		t.Fatal("兄弟前缀目录不能被 IsPathWithinOrEqual 误判")
	}

	a := NormalizeAppEntry(AppEntry{})
	if a.Arch != ArchAuto || a.Extractor != ExtractorAuto || a.IncludeKeywords == nil || a.PreserveExtraPaths == nil {
		t.Fatalf("NormalizeAppEntry 默认值不符: %+v", a)
	}
	// 三态布尔与包偏好覆盖
	if a.EffectivePackagePreference(PkgExeFirst) != PkgExeFirst || a.EffectivePackagePreference("") != PkgArchiveFirst {
		t.Fatal("EffectivePackagePreference 回退不符")
	}
	tr, fa := true, false
	a.PackagePreference = PkgArchiveOnly
	a.IncludePrerelease = &tr
	a.CarryUserChanges = &fa
	if a.EffectivePackagePreference(PkgArchiveFirst) != PkgArchiveOnly ||
		!a.EffectiveIncludePrerelease(false) || a.EffectiveCarry(true) {
		t.Fatal("AppEntry 三态覆盖逻辑错误")
	}
}
