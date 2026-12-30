package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
)

func TestBaselinePureHelpersAndPreserveDirAndRetryLock(t *testing.T) {
	// 纯函数后缀/目录段/文件名规则矩阵
	if !IsCarryBinarySuffix("app.EXE") || !IsCarryBinarySuffix("a/b.pak") || IsCarryBinarySuffix("cfg.json") || IsCarryBinarySuffix("data.db") || IsCarryBinarySuffix("a.dat") {
		t.Fatal("二进制后缀判断不符（.json/.db/.dat 不应被当二进制排除）")
	}
	if !IsCarryCacheDirPath("logs/a.txt") || !IsCarryCacheDirPath("GPUCache/sub/x.json") || IsCarryCacheDirPath("mylogs/a.txt") || IsCarryCacheDirPath("logs") {
		t.Fatal("缓存目录段只应按完整目录段精确匹配，logs 作为文件名本身或 mylogs 兄弟前缀不应误判")
	}
	if !IsCarryExcludedFileName("x.lock") || !IsCarryExcludedFileName("SingletonCookie") || !IsCarryExcludedFileName("UnInstall.exe") || IsCarryExcludedFileName("app.ini") {
		t.Fatal("文件名排除规则不符")
	}

	// preserve_extra_paths 指定目录（含嵌套 .dll / .exe 全部豁免保留）与 Windows 反斜杠越界拒绝
	cur := t.TempDir()
	mkF(t, filepath.Join(cur, "portable-data", "nested", "config.dll"), "user-dll")
	mkF(t, filepath.Join(cur, "portable-data", "readme.txt"), "txt")
	mkF(t, filepath.Join(cur, "config", "app.ini"), "ini")
	mkF(t, filepath.Join(cur, "new-auto.ini"), "auto-ini")
	plan, err := ComputeCarryPlan(cur, nil, true, []string{"portable-data", `..\escape`})
	if err != nil {
		t.Fatal(err)
	}
	s := strings.ToLower(strings.Join(plan.Selected, ","))
	if !strings.Contains(s, "portable-data/nested/config.dll") || !strings.Contains(s, "portable-data/readme.txt") {
		t.Fatalf("preserve_extra_paths 指定目录应递归包含全部文件（含 .dll 豁免）: %v", plan.Selected)
	}
	if strings.Contains(s, "escape") {
		t.Fatal("反斜杠越界 ..\\escape 不应被保留")
	}
	// 确认无基线提示存在
	if len(plan.Warnings) == 0 {
		t.Fatal("无基线自动带回应给出提示警告")
	}

	// validateCarryRelPath 分支
	for _, bad := range []string{"", "/abs", "C:\\x", "a//b", "a:b", "a\x01b"} {
		if err := validateCarryRelPath(bad); err == nil {
			t.Errorf("非法带回相对路径未拦截: %q", bad)
		}
	}
	if err := validateCarryRelPath("ok/dir/file.ini"); err != nil {
		t.Fatalf("正常带回路径被误拒: %v", err)
	}

	// CopyCarriedFilesToStaging 对不存在文件重试 2 次（共 3 次约 1s）后返回 E_DIR_LOCKED
	_, err = CopyCarriedFilesToStaging(context.Background(), t.TempDir(), t.TempDir(), []string{"missing-file.ini"})
	if domain.AsAppError(err, "", "").Code != domain.ErrDirLocked || !strings.Contains(err.Error(), "missing-file.ini") {
		t.Fatalf("带回复制重试仍失败应报 E_DIR_LOCKED 并指出具体文件: %v", err)
	}
}

func TestTxFirstInstallAndStepCMainMissingRollback(t *testing.T) {
	ctx := context.Background()

	// 1) 首次安装成功（target 事先不存在）
	env, _ := newTestInstallEnv(t)
	parent := t.TempDir()
	appID := "first-install-tx-uuid-0001"
	id8 := domain.AppID8(appID)
	target := filepath.Join(parent, "ToolApp")
	stg := filepath.Join(parent, ".ghstash-staging-"+id8)
	mkF(t, filepath.Join(stg, "ToolApp.exe"), "exe-v1")
	res, err := ExecuteInstallSwap(ctx, env, SwapRequest{
		AppID: appID, Kind: "install", TargetDir: target, StagingDir: stg,
		ExpectedMainExe: "ToolApp.exe", KeepBackup: true, TargetTag: "1.0.0",
		Meta: NewInstallMeta{Tag: "1.0.0", ReleaseID: 10},
	})
	if err != nil || res.BackupDir != "" || res.Inst.InstalledTag != "1.0.0" || res.Inst.InstalledReleaseID != 10 {
		t.Fatalf("首次安装结果不符: %+v err=%v", res, err)
	}
	// 首次安装直接目标切入，不应有上一版本备份目录
	bakPath := filepath.Join(parent, ".ghstash-backup-"+id8)
	if isExistingDir(bakPath) {
		t.Fatal("首次安装不应生成上一版本备份目录")
	}

	// 2) 首次安装 os.Rename 失败（BeforeStepB 把 staging 移走隐藏）→ 报错 E_RENAME_FAILED 且 target 不存在、journal 清理
	app2 := "first-fail-tx-uuid-0002"
	stg2 := filepath.Join(parent, ".ghstash-staging-"+domain.AppID8(app2))
	mkF(t, filepath.Join(stg2, "a.exe"), "x")
	t2 := filepath.Join(parent, "ToolFail")
	_, err = ExecuteInstallSwap(ctx, env, SwapRequest{
		AppID: app2, Kind: "install", TargetDir: t2, StagingDir: stg2, ExpectedMainExe: "a.exe",
		Hooks: SwapHooks{BeforeStepB: func() error {
			return os.Rename(stg2, stg2+"-gone")
		}},
	})
	_ = os.RemoveAll(stg2 + "-gone")
	if domain.AsAppError(err, "", "").Code != domain.ErrRenameFailed || isExistingDir(t2) {
		t.Fatalf("首次安装切入失败应报 E_RENAME_FAILED 且不建 target: %v", err)
	}

	// 3) 更新时步骤 C 主程序缺失校验失败 → rollbackStepCD 自动恢复原版本
	target3 := mkInstalledTarget(t, parent, "CheckApp", "OLD-CHECK-1.0")
	app3 := "check-fail-tx-uuid-0003"
	// 使用新 appID 独立目录避免 id8 冲突：重新建独立父目录
	parent3 := t.TempDir()
	target3 = mkInstalledTarget(t, parent3, "Tool", "OLD-3.0-CONTENT")
	_ = env.State.PutInstall(app3, domain.InstallState{InstalledDir: target3, InstalledTag: "1.0", InstalledMainExe: "Tool.exe"})
	stg3 := filepath.Join(parent3, ".ghstash-staging-"+domain.AppID8(app3))
	// staging 里没有 Tool.exe（模拟新版包损坏或根映射缺主程序）
	mkF(t, filepath.Join(stg3, "other.dll"), "dll-only")

	_, err = ExecuteInstallSwap(ctx, env, SwapRequest{
		AppID: app3, Kind: "update", TargetDir: target3, StagingDir: stg3,
		TargetTag: "2.0", ExpectedMainExe: "Tool.exe", KeepBackup: true,
	})
	if err == nil {
		t.Fatal("步骤 C 期望主程序缺失必须触发失败回滚")
	}
	if got := readVersionInDir(target3); got != "OLD-3.0-CONTENT" {
		t.Fatalf("步骤 C 回滚后 target 应恢复为旧版内容，got %q", got)
	}
	if isExistingDir(stg3) {
		t.Fatal("回滚后失败的新目录 staging 应已清理")
	}

	// 4) BeforeStepA 非断电普通中止：prevPurge 已腾位的原备份完整还原、staging 清理、target 不动
	bak3 := filepath.Join(parent3, ".ghstash-backup-"+domain.AppID8(app3))
	mkF(t, filepath.Join(bak3, "version.txt"), "OLD-PREV-BACKUP-CONTENT")
	stg4 := filepath.Join(parent3, ".ghstash-staging-"+domain.AppID8(app3))
	mkF(t, filepath.Join(stg4, "version.txt"), "NEW-TRY")
	_, err = ExecuteInstallSwap(ctx, env, SwapRequest{
		AppID: app3, Kind: "update", TargetDir: target3, StagingDir: stg4,
		TargetTag: "3.0", ExpectedMainExe: "Tool.exe", KeepBackup: true,
		Hooks: SwapHooks{BeforeStepA: func() error { return errors.New("abort before step A") }},
	})
	if err == nil {
		t.Fatal("BeforeStepA 返回普通错误应中止更新")
	}
	if readVersionInDir(target3) != "OLD-3.0-CONTENT" || readVersionInDir(bak3) != "OLD-PREV-BACKUP-CONTENT" {
		t.Fatalf("BeforeStepA 中止后旧 target 或原 backup 未完整还原: target=%s backup=%s", readVersionInDir(target3), readVersionInDir(bak3))
	}
	if isExistingDir(stg4) {
		t.Fatal("BeforeStepA 中止后 staging 应清理")
	}
	_ = os.ErrNotExist
}
