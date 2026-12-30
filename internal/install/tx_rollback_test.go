package install

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
)

func TestInstallSwapUpdateBackupAndStepBFailRestore(t *testing.T) {
	env, _ := newTestInstallEnv(t)
	ctx := context.Background()

	appID := "6f2b9c40-aaaa-bbbb-cccc-000000000001"
	parent := t.TempDir()
	target := mkInstalledTarget(t, parent, "Pot", "1.0.0-old")
	// 预置旧纯净基线与 state
	oldPure := domain.Baseline{AppID: appID, InstalledDir: target, Files: []domain.BaselineFileInfo{{P: "version.txt", S: int64(len("1.0.0-old")), M: 1}, {P: "Pot.exe", S: 4, M: 2}}}
	_ = env.State.SaveBaseline(appID, oldPure)
	_ = env.State.PutInstall(appID, domain.InstallState{
		InstalledDir: target, InstalledTag: "1.0.0", InstalledReleaseID: 1001,
		InstalledAssetName: "pot_1.0.0_x64-setup.exe", InstalledMainExe: "Pot.exe",
	})

	// 1) 正常更新到 2.0.0 并保留备份
	staging := filepath.Join(parent, ".ghstash-staging-"+domain.AppID8(appID))
	mkF(t, filepath.Join(staging, "version.txt"), "2.0.0-new")
	mkF(t, filepath.Join(staging, "Pot.exe"), "new-exe")
	mkF(t, filepath.Join(staging, "default.json"), `{"default":2}`)

	newPure := domain.Baseline{AppID: appID, InstalledDir: staging, Files: []domain.BaselineFileInfo{
		{P: "version.txt", S: int64(len("2.0.0-new")), M: 10}, {P: "default.json", S: 14, M: 11},
	}}
	// 模拟用户带回了一个修改文件 config.ini（不在纯净基线中）
	mkF(t, filepath.Join(staging, "config.ini"), "user-edited-config")

	res, err := ExecuteInstallSwap(ctx, env, SwapRequest{
		AppID: appID, Kind: "update", TargetDir: target, StagingDir: staging,
		AppName: "Pot", TargetTag: "2.0.0", ExpectedMainExe: "Pot.exe", KeepBackup: true,
		OldInstall:   domain.InstallState{InstalledDir: target, InstalledTag: "1.0.0", InstalledReleaseID: 1001, InstalledAssetName: "pot_1.0.0_x64-setup.exe"},
		PureBaseline: newPure, CarriedFiles: []string{"config.ini"},
		Meta: NewInstallMeta{Tag: "2.0.0", ReleaseID: 2002, AssetName: "pot_2.0.0_x64-setup.exe"},
	})
	if err != nil {
		t.Fatalf("正常更新交换失败: %v", err)
	}
	if readVersionInDir(target) != "2.0.0-new" || res.Inst.InstalledTag != "2.0.0" || res.Inst.InstalledReleaseID != 2002 {
		t.Fatalf("更新后 target 或版本指纹不符: %+v", res.Inst)
	}
	backupDir := res.BackupDir
	if backupDir == "" || !isExistingDir(backupDir) || readVersionInDir(backupDir) != "1.0.0-old" {
		t.Fatalf("上一版备份目录未正确保留: %s", backupDir)
	}
	// 备份元数据应从旧记录拷贝
	if res.Inst.BackupTag != "1.0.0" || res.Inst.BackupReleaseID != 1001 {
		t.Fatalf("备份版本元数据未记录: %+v", res.Inst)
	}
	// 纯净基线不含带回的用户修改 config.ini
	savedBase, err := env.State.LoadBaseline(appID)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range savedBase.Files {
		if strings.EqualFold(f.P, "config.ini") {
			t.Fatal("纯净基线被混入带回的用户文件 config.ini！")
		}
	}
	// 配对备份基线应是旧纯净基线
	bakBase, err := env.State.LoadBackupBaseline(appID)
	if err != nil || len(bakBase.Files) != len(oldPure.Files) {
		t.Fatalf("备份基线配对文件不符: %+v %v", bakBase, err)
	}
	// journal 已删除
	if _, jerr := env.State.LoadJournal(appID); jerr == nil {
		t.Fatal("事务成功后 journal 应删除")
	}

	// 2) 步骤 B 失败自动恢复原版本：注入 BeforeStepB 删除 staging 目录，使 os.Rename(staging, target) 必然失败
	targetBeforeB := res.TargetDir
	stagingB := filepath.Join(parent, ".ghstash-staging-"+domain.AppID8(appID))
	mkF(t, filepath.Join(stagingB, "version.txt"), "3.0.0-will-fail")
	mkF(t, filepath.Join(stagingB, "Pot.exe"), "exe")
	_, err = ExecuteInstallSwap(ctx, env, SwapRequest{
		AppID: appID, Kind: "update", TargetDir: targetBeforeB, StagingDir: stagingB,
		TargetTag: "3.0.0", ExpectedMainExe: "Pot.exe", KeepBackup: true,
		Hooks: SwapHooks{BeforeStepB: func() error {
			// 在步骤 B 前把 staging 改名藏起来模拟文件消失（而不是用钩子直接报错，验证真实补偿回滚路径！）
			hidden := stagingB + "-hidden"
			return os.Rename(stagingB, hidden)
		}},
	})
	if err == nil || domain.AsAppError(err, "", "").Code != domain.ErrRenameFailed {
		t.Fatalf("步骤 B 失败应返回 E_RENAME_FAILED，got %v", err)
	}
	// 清理 hook 藏起来的目录
	_ = os.RemoveAll(stagingB + "-hidden")
	if readVersionInDir(target) != "2.0.0-new" {
		t.Fatalf("步骤 B 失败后 target 未恢复为旧版本 2.0.0-new，实际 %q", readVersionInDir(target))
	}
	if cur, _ := env.State.Get(); cur.Installs[appID].InstalledTag != "2.0.0" {
		t.Fatal("步骤 B 失败后 state 版本不应改变")
	}

	// 3) 步骤 A 因文件句柄无 DELETE 共享锁导致旧目录改名失败（真 Windows 目录锁）→ 报 E_DIR_LOCKED 且 target 与 state 原样不动
	if isWindowsOS() {
		lockFile, lerr := os.Open(filepath.Join(target, "version.txt"))
		if lerr == nil {
			stagingC := filepath.Join(parent, ".ghstash-staging-"+domain.AppID8(appID))
			mkF(t, filepath.Join(stagingC, "version.txt"), "locked-target-try")
			mkF(t, filepath.Join(stagingC, "Pot.exe"), "exe")
			_, errC := ExecuteInstallSwap(ctx, env, SwapRequest{
				AppID: appID, Kind: "update", TargetDir: target, StagingDir: stagingC,
				TargetTag: "9.9.9", ExpectedMainExe: "Pot.exe", KeepBackup: true,
			})
			_ = lockFile.Close()
			aeC := domain.AsAppError(errC, "", "")
			if errC == nil || aeC.Code != domain.ErrDirLocked {
				t.Fatalf("打开句柄锁住目录后步骤 A 应返回 E_DIR_LOCKED: %v", errC)
			}
			if readVersionInDir(target) != "2.0.0-new" || isExistingDir(stagingC) {
				t.Fatalf("步骤 A 失败旧目录受损或 staging 未清理: ver=%q stagingExists=%v", readVersionInDir(target), isExistingDir(stagingC))
			}
		}
	}

	// 4) keep_backup=false 时不保留新备份目录
	stagingD := filepath.Join(parent, ".ghstash-staging-"+domain.AppID8(appID))
	mkF(t, filepath.Join(stagingD, "version.txt"), "4.0.0-nobak")
	mkF(t, filepath.Join(stagingD, "Pot.exe"), "exe")
	resD, err := ExecuteInstallSwap(ctx, env, SwapRequest{
		AppID: appID, Kind: "update", TargetDir: target, StagingDir: stagingD,
		TargetTag: "4.0.0", ExpectedMainExe: "Pot.exe", KeepBackup: false,
		Meta: NewInstallMeta{Tag: "4.0.0"},
	})
	if err != nil || resD.Inst.LastBackupDir != "" || isExistingDir(resD.BackupDir) {
		t.Fatalf("keep_backup=false 时不应保留备份目录: %+v err=%v", resD, err)
	}
}

func TestManualRollbackAndRollbackAgainUndo(t *testing.T) {
	env, _ := newTestInstallEnv(t)
	ctx := context.Background()
	appID := "rollback-test-uuid-1234567890"
	parent := t.TempDir()
	target := mkInstalledTarget(t, parent, "Pot", "v1-orig")

	// 第一次更新 1.0 -> 2.0（带独立备份基线）
	baseV1 := domain.Baseline{AppID: appID, InstalledDir: target, Files: []domain.BaselineFileInfo{{P: "version.txt", S: 8, M: 111}}}
	_ = env.State.SaveBaseline(appID, baseV1)
	_ = env.State.PutInstall(appID, domain.InstallState{
		InstalledDir: target, InstalledTag: "1.0", InstalledReleaseID: 11, InstalledAssetName: "v1.zip", InstalledMainExe: "Pot.exe",
	})
	stg := filepath.Join(parent, ".ghstash-staging-"+domain.AppID8(appID))
	mkF(t, filepath.Join(stg, "version.txt"), "v2-newer")
	mkF(t, filepath.Join(stg, "Pot.exe"), "v2-pot-exe")
	_, err := ExecuteInstallSwap(ctx, env, SwapRequest{
		AppID: appID, Kind: "update", TargetDir: target, StagingDir: stg, TargetTag: "2.0",
		ExpectedMainExe: "Pot.exe", KeepBackup: true,
		PureBaseline: domain.Baseline{Files: []domain.BaselineFileInfo{{P: "version.txt", S: 8, M: 222}}},
		Meta:         NewInstallMeta{Tag: "2.0", ReleaseID: 22, AssetName: "v2.zip"},
	})
	if err != nil {
		t.Fatalf("预置更新失败: %v", err)
	}

	// keepBackup=false 时应拒绝回滚
	if _, err := ExecuteRollback(ctx, env, appID, "Pot", false); err == nil {
		t.Fatal("keepBackup=false 时必须拒绝回滚")
	}

	// 执行回滚：2.0 → 1.0
	rb1, err := ExecuteRollback(ctx, env, appID, "Pot", true)
	if err != nil {
		t.Fatalf("第一次回滚失败: %v", err)
	}
	if rb1.FromTag != "2.0" || rb1.ToTag != "1.0" || readVersionInDir(target) != "v1-orig" {
		t.Fatalf("回滚后目录内容或标签错误: %+v disk=%s", rb1, readVersionInDir(target))
	}
	if rb1.Inst.BackupTag != "2.0" || rb1.Inst.BackupReleaseID != 22 || rb1.Inst.LastBackupDir == "" {
		t.Fatalf("回滚后备份元数据未交换为新上一版（2.0）: %+v", rb1.Inst)
	}
	// 基线也应成对交换（当前基线是 v1 基线 M=111）
	curBase, err := env.State.LoadBaseline(appID)
	if err != nil || curBase.Files[0].M != 111 {
		t.Fatalf("回滚后当前基线应为 1.0 基线: %+v %v", curBase, err)
	}
	// 目录内确实装入的是 backup 目录原内容
	if rb1.Inst.InstalledReleaseID != 11 {
		t.Fatalf("回滚后 installed_release_id 应恢复为 11，got %d", rb1.Inst.InstalledReleaseID)
	}

	// 再次回滚 = 撤销回滚回到 2.0（验证 §10.7 “支持再次回滚撤销”）
	rb2, err := ExecuteRollback(ctx, env, appID, "Pot", true)
	if err != nil {
		t.Fatalf("再次回滚撤销失败: %v", err)
	}
	if rb2.ToTag != "2.0" || rb2.Inst.BackupTag != "1.0" || readVersionInDir(target) != "v2-newer" {
		t.Fatalf("再次回滚未回到 2.0: %+v disk=%s", rb2, readVersionInDir(target))
	}
	curBase2, _ := env.State.LoadBaseline(appID)
	if curBase2.Files[0].M != 222 {
		t.Fatalf("再次回滚后当前基线未恢复到 2.0 基线: %+v", curBase2)
	}

	// 运行占用时拒绝回滚（注入假进程）
	envBusy := env
	envBusy.ProcessFinder = func(dir string) ([]ProcessInfo, error) {
		return []ProcessInfo{{PID: 12345, Name: "Pot.exe", ExePath: filepath.Join(dir, "Pot.exe")}}, nil
	}
	_, err = ExecuteRollback(ctx, envBusy, appID, "Pot", true)
	_ = err
	// 确认上面 appID 的 rollback 返回了 RunningAppsError
	_, errRun := ExecuteRollback(ctx, envBusy, appID, "Pot", true)
	var rae *RunningAppsError
	if !errorsAsRunning(errRun, &rae) || rae == nil {
		t.Fatalf("运行中软件回滚应返回 RunningAppsError: %T %v", errRun, errRun)
	}
}

func errorsAsRunning(err error, target **RunningAppsError) bool {
	for err != nil {
		if r, ok := err.(*RunningAppsError); ok {
			*target = r
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
