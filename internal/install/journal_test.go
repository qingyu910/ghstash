package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/state"
)

// newTestInstallEnv 建立隔离的 state.Store（data 在 temp 下）与 Safety 禁区目录。
func newTestInstallEnv(t *testing.T) (Env, string) {
	t.Helper()
	base := t.TempDir()
	dataDir := filepath.Join(base, "ghstash-tool", "data")
	st, err := state.NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if _, err := st.Load(); err != nil {
		t.Fatal(err)
	}
	sc := SafetyContext{AppDir: filepath.Join(base, "ghstash-tool"), DataDir: dataDir}
	env := Env{
		Safety: sc, State: st,
		Recycle: func(paths []string) (bool, error) {
			// 默认测试假回收站：物理移到测试内临时垃圾桶目录而不影响真实回收站（需要真回收站的集成测试覆盖为 win32.RecyclePaths）
			return false, nil
		},
	}
	return env, base
}

func mkInstalledTarget(t *testing.T, parent, name, tagContent string) string {
	t.Helper()
	dir := filepath.Join(parent, name)
	mkF(t, filepath.Join(dir, "Pot.exe"), tagContent)
	mkF(t, filepath.Join(dir, "version.txt"), tagContent)
	return dir
}

func readVersionInDir(dir string) string {
	b, _ := os.ReadFile(filepath.Join(dir, "version.txt"))
	return string(b)
}

func TestJournalRecoveryAllSixCrashStates(t *testing.T) {
	appID := "6f2b9c40-1111-2222-3333-444455556666"
	id8 := domain.AppID8(appID)

	setupBase := func(t *testing.T, stateTag string) (Env, string, string, string, string) {
		env, _ := newTestInstallEnv(t)
		parent := t.TempDir()
		target := filepath.Join(parent, "Pot")
		backup := filepath.Join(parent, ".ghstash-backup-"+id8)
		staging := filepath.Join(parent, ".ghstash-staging-"+id8)
		_ = stateTag
		return env, parent, target, backup, staging
	}
	saveOldState := func(t *testing.T, env Env, appID, target, tag string) {
		_ = env.State.PutInstall(appID, domain.InstallState{InstalledDir: target, InstalledTag: tag, InstalledMainExe: "Pot.exe"})
	}

	// ---- 状态 1：step=prepared，target 旧版存在、staging 新版存在（交换未发生） ----
	t.Run("1_prepared_untouched_old", func(t *testing.T) {
		env, _, target, backup, staging := setupBase(t, "1.0")
		mkInstalledTarget(t, filepath.Dir(target), "Pot", "OLD-1.0")
		mkF(t, filepath.Join(staging, "version.txt"), "NEW-2.0")
		mkF(t, filepath.Join(staging, "Pot.exe"), "NEW-2.0")
		saveOldState(t, env, appID, target, "1.0")
		if err := env.State.SaveJournal(state.TxJournal{
			Version: 1, AppID: appID, Kind: "update", Target: target, Staging: staging, Backup: backup,
			HadPreviousInstall: true, KeepBackup: true, TargetTag: "2.0", Step: state.TxStepPrepared,
		}); err != nil {
			t.Fatal(err)
		}

		rep, err := ExecuteRecoveryOnStartup(env)
		if err != nil || len(rep.UnsafeBanners) != 0 {
			t.Fatalf("状态 1 恢复不应报错: %+v %v", rep, err)
		}
		if got := readVersionInDir(target); got != "OLD-1.0" {
			t.Fatalf("target 应仍为旧版 OLD-1.0，got %q", got)
		}
		if isExistingDir(staging) {
			t.Fatal("prepared 中断后残留 staging 应被安全清理")
		}
		if _, jerr := env.State.LoadJournal(appID); jerr == nil {
			t.Fatal("恢复完成后 journal 必须删除")
		}
	})

	// ---- 状态 2：step=old_moved，target 不存在、backup 存在（崩在步骤 A 后步骤 B 前空窗） ----
	t.Run("2_old_moved_target_missing_restore_backup", func(t *testing.T) {
		env, _, target, backup, staging := setupBase(t, "1.0")
		mkF(t, filepath.Join(backup, "version.txt"), "OLD-1.0")
		mkF(t, filepath.Join(backup, "Pot.exe"), "OLD-1.0")
		saveOldState(t, env, appID, target, "1.0")
		_ = env.State.SaveJournal(state.TxJournal{
			Version: 1, AppID: appID, Kind: "update", Target: target, Staging: staging, Backup: backup,
			HadPreviousInstall: true, KeepBackup: true, TargetTag: "2.0", Step: state.TxStepOldMoved,
		})
		rep, err := ExecuteRecoveryOnStartup(env)
		if err != nil || len(rep.UnsafeBanners) != 0 {
			t.Fatalf("状态 2 恢复失败: %+v %v", rep, err)
		}
		if readVersionInDir(target) != "OLD-1.0" {
			t.Fatalf("target 必须由 backup 改回恢复原版本，got %q", readVersionInDir(target))
		}
		if len(rep.RestoredOld) != 1 || len(rep.Notes) == 0 {
			t.Fatalf("应报告自动恢复原有版本: %+v", rep)
		}
		if _, jerr := env.State.LoadJournal(appID); jerr == nil {
			t.Fatal("journal 未删")
		}
	})

	// ---- 状态 3：step=old_moved，target 存在（未提交新版）且 backup 存在且 staging 存在，state.json 仍是旧版本号 ----
	t.Run("3_old_moved_target_exists_state_old_quarantine_new", func(t *testing.T) {
		env, _, target, backup, staging := setupBase(t, "1.0")
		mkF(t, filepath.Join(backup, "version.txt"), "OLD-1.0")
		mkF(t, filepath.Join(backup, "Pot.exe"), "OLD-1.0")
		mkF(t, filepath.Join(target, "version.txt"), "NEW-2.0-UNCOMMITTED")
		mkF(t, filepath.Join(target, "Pot.exe"), "NEW-2.0")
		mkF(t, filepath.Join(staging, "leftover.txt"), "left")
		saveOldState(t, env, appID, target, "1.0")
		_ = env.State.SaveJournal(state.TxJournal{
			Version: 1, AppID: appID, Kind: "update", Target: target, Staging: staging, Backup: backup,
			HadPreviousInstall: true, KeepBackup: true, TargetTag: "2.0", Step: state.TxStepOldMoved,
		})
		rep, err := ExecuteRecoveryOnStartup(env)
		if err != nil || len(rep.UnsafeBanners) != 0 {
			t.Fatalf("状态 3 恢复失败: %+v %v", rep, err)
		}
		if readVersionInDir(target) != "OLD-1.0" {
			t.Fatalf("state 仍是旧版时 target 必须恢复为旧版本，got %q", readVersionInDir(target))
		}
		// 未提交的新目录被隔离保留不丢失（§10.6.4 不删 target 也不乱丢文件原则）
		foundQuarantine := false
		matches, _ := filepath.Glob(staging + ".failed-*")
		for _, m := range matches {
			if readVersionInDir(m) == "NEW-2.0-UNCOMMITTED" {
				foundQuarantine = true
			}
		}
		if !foundQuarantine {
			t.Fatal("未提交的新目录应被隔离保留而非丢失")
		}
		if cur, _ := env.State.Get(); cur.Installs[appID].InstalledTag != "1.0" {
			t.Fatal("state 版本号应保持旧版一致")
		}
	})

	// ---- 状态 4：step=new_placed，target 新版就位、staging 不存在、backup 存在，但 state.json 未更新（仍是旧 tag） ----
	t.Run("4_new_placed_state_not_written_rollback_to_old", func(t *testing.T) {
		env, _, target, backup, staging := setupBase(t, "1.0")
		mkF(t, filepath.Join(target, "version.txt"), "NEW-2.0")
		mkF(t, filepath.Join(target, "Pot.exe"), "NEW-2.0")
		mkF(t, filepath.Join(backup, "version.txt"), "OLD-1.0")
		mkF(t, filepath.Join(backup, "Pot.exe"), "OLD-1.0")
		saveOldState(t, env, appID, target, "1.0")
		_ = env.State.SaveJournal(state.TxJournal{
			Version: 1, AppID: appID, Kind: "update", Target: target, Staging: staging, Backup: backup,
			HadPreviousInstall: true, KeepBackup: true, TargetTag: "2.0", Step: state.TxStepNewPlaced,
		})
		rep, err := ExecuteRecoveryOnStartup(env)
		if err != nil || len(rep.UnsafeBanners) != 0 {
			t.Fatalf("状态 4 恢复失败: %+v %v", rep, err)
		}
		if readVersionInDir(target) != "OLD-1.0" {
			t.Fatalf("崩在写 state.json 前应回滚为旧版，got %q", readVersionInDir(target))
		}
		if isExistingDir(staging) {
			t.Fatal("回滚后临时 staging 应已清理")
		}
		if _, jerr := env.State.LoadJournal(appID); jerr == nil {
			t.Fatal("journal 未删")
		}
	})

	// ---- 状态 5：step=new_placed / done 且 state.json installed_tag == target_tag（已提交成功，仅未收尾） ----
	for _, step := range []string{state.TxStepNewPlaced, state.TxStepDone} {
		t.Run("5_committed_finish_cleanup_"+step, func(t *testing.T) {
			env, _, target, backup, staging := setupBase(t, "2.0")
			mkF(t, filepath.Join(target, "version.txt"), "NEW-2.0")
			mkF(t, filepath.Join(target, "Pot.exe"), "NEW-2.0")
			mkF(t, filepath.Join(backup, "version.txt"), "OLD-1.0")
			prevPurge := filepath.Join(filepath.Dir(target), ".ghstash-oldbackup-"+id8)
			mkF(t, filepath.Join(prevPurge, "version.txt"), "OLDER-0.9")
			saveOldState(t, env, appID, target, "2.0")
			_ = env.State.SaveJournal(state.TxJournal{
				Version: 1, AppID: appID, Kind: "update", Target: target, Staging: staging, Backup: backup,
				PrevBackupToPurge: prevPurge, HadPreviousInstall: true, KeepBackup: true, TargetTag: "2.0", Step: step,
			})
			rep, err := ExecuteRecoveryOnStartup(env)
			if err != nil || len(rep.UnsafeBanners) != 0 {
				t.Fatalf("状态 5 恢复失败: %+v %v", rep, err)
			}
			if readVersionInDir(target) != "NEW-2.0" {
				t.Fatalf("已提交成功的新版本必须保留为 NEW-2.0，got %q", readVersionInDir(target))
			}
			if isExistingDir(prevPurge) {
				t.Fatal("收尾应清理 prev_backup_to_purge")
			}
			if !isExistingDir(backup) {
				t.Fatal("keep_backup=true 时应保留上一版备份 backup")
			}
			if _, jerr := env.State.LoadJournal(appID); jerr == nil {
				t.Fatal("收尾完成后 journal 必须删除")
			}
		})
	}

	// ---- 状态 6：损坏 journal 或路径不安全 -> 绝不自动删除/改名，保留现场挂警示横幅 ----
	t.Run("6_corrupt_or_unsafe_journal_preserve_scene", func(t *testing.T) {
		env, _, _, _, _ := setupBase(t, "1.0")
		// 损坏 JSON journal
		corruptPath := filepath.Join(env.State.StateDir(), "tx-deadbeef.json")
		mkF(t, corruptPath, "{broken-json!!")

		// 路径不安全 journal（target 在 Windows 目录 或 staging 指向普通用户目录）
		unsafeDir := filepath.Join(t.TempDir(), "user-important-dir")
		mkF(t, filepath.Join(unsafeDir, "do-not-delete.txt"), "precious")
		// 构造 staging 名字不符合 .ghstash-staging-<id8> 的 journal（模拟被篡改指向任意目录）
		fakeJournalPath := filepath.Join(env.State.StateDir(), "tx-"+appID[:8]+"f.json")
		// 使用合法 appID 生成默认 journal 名，直接手写 JSON 改 staging 字段：
		tampered := `{"version":1,"app_id":"` + appID + `","kind":"update","target":"` +
			filepath.ToSlash(filepath.Join(filepath.Dir(unsafeDir), "Pot")) + `","staging":"` +
			filepath.ToSlash(unsafeDir) + `","backup":"","keep_backup":true,"had_previous_install":true,"step":"prepared"}`
		// 把 target 也放进真实可识别目录但 staging 为非受管目录：直接写进 Store 的 journal 路径（用 appID 对应名）
		jPath := filepath.Join(env.State.StateDir(), "tx-"+domain.AppID8(appID)+".json")
		mkF(t, jPath, tampered)
		_ = fakeJournalPath

		rep, err := ExecuteRecoveryOnStartup(env)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.UnsafeBanners) < 2 {
			t.Fatalf("损坏与不安全的 journal 都应产生警示横幅: %+v", rep)
		}
		if !fileExistsNonDirLocal(filepath.Join(unsafeDir, "do-not-delete.txt")) {
			t.Fatal("不安全的 staging 指向用户目录却被删了！严重安全违规")
		}
		if !fileExistsNonDirLocal(corruptPath) {
			t.Fatal("损坏 journal 应保留现场而不是悄悄删掉")
		}
	})
}

func TestPowerLossFaultInjectionAcrossAllHooks(t *testing.T) {
	hooks := []string{"BeforeStepA", "AfterStepA", "BeforeStepB", "AfterStepB", "BeforeStateCommit", "AfterStateCommit", "BeforeCleanup"}
	for _, hookName := range hooks {
		t.Run(hookName, func(t *testing.T) {
			env, _ := newTestInstallEnv(t)
			parent := t.TempDir()
			appID := "app-powerloss-" + hookName
			id8 := domain.AppID8(appID)
			target := mkInstalledTarget(t, parent, "Tool", "OLD-1.0")
			staging := filepath.Join(parent, ".ghstash-staging-"+id8)
			mkF(t, filepath.Join(staging, "version.txt"), "NEW-2.0")
			mkF(t, filepath.Join(staging, "Tool.exe"), "NEW-2.0-EXE")
			_ = env.State.PutInstall(appID, domain.InstallState{InstalledDir: target, InstalledTag: "1.0", InstalledMainExe: "Tool.exe"})

			hookFn := func() error { return ErrSimulatePowerLoss }
			h := SwapHooks{}
			switch hookName {
			case "BeforeStepA":
				h.BeforeStepA = hookFn
			case "AfterStepA":
				h.AfterStepA = hookFn
			case "BeforeStepB":
				h.BeforeStepB = hookFn
			case "AfterStepB":
				h.AfterStepB = hookFn
			case "BeforeStateCommit":
				h.BeforeStateCommit = hookFn
			case "AfterStateCommit":
				h.AfterStateCommit = hookFn
			case "BeforeCleanup":
				h.BeforeCleanup = hookFn
			}

			_, err := ExecuteInstallSwap(context.Background(), env, SwapRequest{
				AppID: appID, Kind: "update", TargetDir: target, StagingDir: staging,
				TargetTag: "2.0", ExpectedMainExe: "Tool.exe", KeepBackup: true, Hooks: h,
				PureBaseline: domain.Baseline{Files: []domain.BaselineFileInfo{{P: "version.txt", S: 7}}},
				Meta:         NewInstallMeta{Tag: "2.0"},
			})
			if !errors.Is(err, ErrSimulatePowerLoss) {
				t.Fatalf("故障注入应返回 ErrSimulatePowerLoss，got %v", err)
			}
			// 断电后目录名可能变化（如崩在步骤 A 后 target 暂不存在），此时严禁模拟“进程还活着”写状态，直接启动恢复！
			rep, rerr := ExecuteRecoveryOnStartup(env)
			if rerr != nil || len(rep.UnsafeBanners) != 0 {
				t.Fatalf("断电恢复不应出现不安全横幅: %+v %v", rep, rerr)
			}
			// 核心不变量：target 必须存在且可用；磁盘版本与 state.json 版本严格一致（不能 state 说 1.0 而目录是 2.0，反之亦然）
			if !isExistingDir(target) {
				t.Fatalf("恢复后 target 不存在（丢失用户安装目录！）: %s", target)
			}
			stData, _ := env.State.Get()
			tagInState := stData.Installs[appID].InstalledTag
			verOnDisk := readVersionInDir(target)
			switch tagInState {
			case "1.0":
				if verOnDisk != "OLD-1.0" {
					t.Fatalf("state 记录 1.0 但磁盘内容 %q 不一致！", verOnDisk)
				}
			case "2.0":
				if verOnDisk != "NEW-2.0" {
					t.Fatalf("state 记录 2.0 但磁盘内容 %q 不一致！", verOnDisk)
				}
			default:
				t.Fatalf("恢复后 state 版本号异常: %q（磁盘 %q）", tagInState, verOnDisk)
			}
			// journal 必须已清理，且恢复后可以紧接着正常再执行一次完整更新而不受任何残留阻塞！
			if _, jerr := env.State.LoadJournal(appID); jerr == nil {
				t.Fatal("恢复完成后仍存在 journal 残留")
			}
			staging2 := filepath.Join(parent, ".ghstash-staging-"+id8)
			mkF(t, filepath.Join(staging2, "version.txt"), "FINAL-3.0")
			mkF(t, filepath.Join(staging2, "Tool.exe"), "FINAL-3.0")
			res, err := ExecuteInstallSwap(context.Background(), env, SwapRequest{
				AppID: appID, Kind: "update", TargetDir: target, StagingDir: staging2,
				TargetTag: "3.0", ExpectedMainExe: "Tool.exe", KeepBackup: true,
				Meta: NewInstallMeta{Tag: "3.0"},
			})
			if err != nil || res.Inst.InstalledTag != "3.0" || readVersionInDir(target) != "FINAL-3.0" {
				t.Fatalf("断电恢复后继续正常更新失败: res=%+v err=%v", res, err)
			}
		})
	}
}
