package install

import (
	"context"
	"os"
	"path/filepath"

	"github.com/qingyu910/ghstash/internal/config"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/state"
)

func TestBuildUninstallPlanAndVerifySpaceBudget(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "Pot")
	backup := filepath.Join(base, ".ghstash-backup-"+domain.AppID8("a1"))
	mkF(t, filepath.Join(target, "a.bin"), "1234567890")
	mkF(t, filepath.Join(backup, "a.bin"), "12345")
	appID := "a1"
	ins := domain.InstallState{InstalledDir: target, LastBackupDir: backup, ManagedShortcuts: []string{filepath.Join(base, "missing.lnk")}}

	p := BuildUninstallPlan(domain.AppEntry{ID: appID, Name: "Pot"}, ins, ShortcutDirs{Desktop: base, StartMenu: base})
	if len(p.Items) < 2 || p.TotalBytes <= 0 || p.TargetDir != target {
		t.Fatalf("卸载预览统计异常: %+v", p)
	}
	// 非空已存在的目录标记 Exists=true 且有大小，不存在的快捷方式未列入待回收项
	var dirItem *UninstallItem
	for i := range p.Items {
		if p.Items[i].Kind == "install_dir" {
			dirItem = &p.Items[i]
		}
	}
	if dirItem == nil || !dirItem.Exists || dirItem.SizeBytes != 10 {
		t.Fatalf("安装目录项大小统计错误: %+v", dirItem)
	}

	// 空间预算
	if err := VerifySpaceBudget(target, 1024*1024, 0); err != nil {
		t.Logf("小空间预算返回（磁盘极满时合理）: %v", err)
	}
	if err := VerifySpaceBudget(target, 10*(1<<40), 0); domain.AsAppError(err, "", "").Code != domain.ErrDiskSpace {
		t.Fatalf("超大空间预算应报 E_DISK_SPACE: %v", err)
	}
}

func TestMoveAndRollbackJournalRecovery(t *testing.T) {
	appID := "move-rb-recovery-appid-123456"

	// ---- A) move 事务恢复两种情形 ----
	t.Run("move_completed_dir_reconcile_state", func(t *testing.T) {
		env, _ := newTestInstallEnv(t)
		oldDir := filepath.Join(t.TempDir(), "OldName")
		newDir := filepath.Join(t.TempDir(), "NewName")
		// 模拟断电时已从 oldDir 改名到 newDir
		mkF(t, filepath.Join(newDir, "app.exe"), "exe")
		_ = env.State.PutInstall(appID, domain.InstallState{InstalledDir: oldDir, InstalledTag: "1.0"})
		_ = env.State.SaveJournal(state.TxJournal{
			Version: 1, AppID: appID, Kind: "move", Target: oldDir, Staging: newDir, Step: state.TxStepPrepared,
		})
		rep, err := ExecuteRecoveryOnStartup(env)
		if err != nil || len(rep.MoveReconciled) != 1 {
			t.Fatalf("move 恢复失败: %+v %v", rep, err)
		}
		d, _ := env.State.Load()
		if d.Installs[appID].InstalledDir != newDir {
			t.Fatalf("断电时已完成改名的 move 应把 state.installed_dir 对齐到 newDir: %s", d.Installs[appID].InstalledDir)
		}
	})

	t.Run("move_not_renamed_keep_old_dir", func(t *testing.T) {
		env, _ := newTestInstallEnv(t)
		oldDir := filepath.Join(t.TempDir(), "OldStill")
		newDir := filepath.Join(t.TempDir(), "NeverCreated")
		mkF(t, filepath.Join(oldDir, "app.exe"), "exe")
		_ = env.State.PutInstall(appID, domain.InstallState{InstalledDir: newDir, InstalledTag: "1.0"}) // 极端 state 不一致也按 oldDir 纠正
		_ = env.State.SaveJournal(state.TxJournal{
			Version: 1, AppID: appID, Kind: "move", Target: oldDir, Staging: newDir, Step: state.TxStepPrepared,
		})
		_, _ = ExecuteRecoveryOnStartup(env)
		d, _ := env.State.Load()
		if d.Installs[appID].InstalledDir != oldDir || !isExistingDir(oldDir) {
			t.Fatalf("未完成的 move 应保持原目录不变: %+v", d.Installs[appID])
		}
	})

	// ---- B) rollback 事务各阶段崩溃恢复 ----
	t.Run("rollback_old_moved_restore", func(t *testing.T) {
		env, _ := newTestInstallEnv(t)
		parent := t.TempDir()
		target := filepath.Join(parent, "Pot") // 当前不存在（已移到 rollbackTmp）
		id8 := domain.AppID8(appID)
		rbTmp := filepath.Join(parent, ".ghstash-rollback-"+id8)
		backup := filepath.Join(parent, ".ghstash-backup-"+id8)
		mkF(t, filepath.Join(rbTmp, "version.txt"), "CURRENT-2.0")
		mkF(t, filepath.Join(backup, "version.txt"), "BACKUP-1.0")
		_ = env.State.SaveJournal(state.TxJournal{
			Version: 1, AppID: appID, Kind: "rollback", Target: target, Staging: rbTmp, Backup: backup,
			TargetTag: "1.0", Step: state.TxStepOldMoved,
		})
		rep, _ := ExecuteRecoveryOnStartup(env)
		if readVersionInDir(target) != "CURRENT-2.0" || len(rep.RestoredOld) != 1 {
			t.Fatalf("rollback old_moved 应把 rollbackTmp 改回 target: %s %+v", readVersionInDir(target), rep)
		}
	})

	t.Run("rollback_new_placed_uncommitted_symmetric_restore", func(t *testing.T) {
		env, _ := newTestInstallEnv(t)
		parent := t.TempDir()
		target := filepath.Join(parent, "Pot") // 已被切入旧备份 1.0
		id8 := domain.AppID8(appID)
		rbTmp := filepath.Join(parent, ".ghstash-rollback-"+id8) // 原当前 2.0 在这里
		backup := filepath.Join(parent, ".ghstash-backup-"+id8)  // 已腾空
		mkF(t, filepath.Join(target, "version.txt"), "BACKUP-1.0")
		mkF(t, filepath.Join(rbTmp, "version.txt"), "ORIGINAL-2.0")
		_ = env.State.PutInstall(appID, domain.InstallState{InstalledDir: target, InstalledTag: "2.0"}) // state 仍是 2.0（未提交回滚）
		_ = env.State.SaveJournal(state.TxJournal{
			Version: 1, AppID: appID, Kind: "rollback", Target: target, Staging: rbTmp, Backup: backup,
			TargetTag: "1.0", Step: state.TxStepNewPlaced,
		})
		rep, _ := ExecuteRecoveryOnStartup(env)
		// 对称恢复：target 回到 2.0，原 backup 目录位置重新拿回 1.0，无目录丢失
		if readVersionInDir(target) != "ORIGINAL-2.0" || readVersionInDir(backup) != "BACKUP-1.0" || len(rep.UnsafeBanners) != 0 {
			t.Fatalf("未提交回滚对称恢复失败: target=%s backup=%s rep=%+v", readVersionInDir(target), readVersionInDir(backup), rep)
		}
	})

	t.Run("rollback_new_placed_committed_finish", func(t *testing.T) {
		env, _ := newTestInstallEnv(t)
		parent := t.TempDir()
		target := filepath.Join(parent, "Pot") // 已回滚为 1.0 且 state 已更新为 1.0
		id8 := domain.AppID8(appID)
		rbTmp := filepath.Join(parent, ".ghstash-rollback-"+id8)
		backup := filepath.Join(parent, ".ghstash-backup-"+id8)
		mkF(t, filepath.Join(target, "version.txt"), "BACKUP-1.0")
		mkF(t, filepath.Join(rbTmp, "version.txt"), "OLD-CURRENT-2.0")
		_ = env.State.PutInstall(appID, domain.InstallState{InstalledDir: target, InstalledTag: "1.0"})
		_ = env.State.SaveJournal(state.TxJournal{
			Version: 1, AppID: appID, Kind: "rollback", Target: target, Staging: rbTmp, Backup: backup,
			TargetTag: "1.0", Step: state.TxStepNewPlaced,
		})
		rep, _ := ExecuteRecoveryOnStartup(env)
		if readVersionInDir(backup) != "OLD-CURRENT-2.0" || len(rep.CompletedAndCleaned) != 1 {
			t.Fatalf("已提交回滚收尾应把 rollbackTmp 放到 backup: backup=%s rep=%+v", readVersionInDir(backup), rep)
		}
	})

	t.Run("rollback_prepared_cleanup", func(t *testing.T) {
		env, _ := newTestInstallEnv(t)
		parent := t.TempDir()
		target := mkInstalledTarget(t, parent, "Pot", "STILL-2.0")
		id8 := domain.AppID8(appID)
		rbTmp := filepath.Join(parent, ".ghstash-rollback-"+id8)
		_ = env.State.SaveJournal(state.TxJournal{
			Version: 1, AppID: appID, Kind: "rollback", Target: target, Staging: rbTmp,
			Backup: filepath.Join(parent, ".ghstash-backup-"+id8), Step: state.TxStepPrepared,
		})
		_, _ = ExecuteRecoveryOnStartup(env)
		if readVersionInDir(target) != "STILL-2.0" {
			t.Fatal("rollback prepared 恢复不应改动 target")
		}
	})
}

func TestMoveDirAdditionalGuardBranches(t *testing.T) {
	ctx := context.Background()
	env, _, st, app, base := newRepoEnvWindowsCompatible(t)

	oldDir := filepath.Join(base, "src", "Pot")
	mkF(t, filepath.Join(oldDir, "app.exe"), "exe")
	_ = st.PutInstall(app.ID, domain.InstallState{InstalledDir: oldDir, InstalledTag: "1.0"})
	app.InstallRootOverride = filepath.Join(base, "src")

	// 1) 路径本身重叠 AppDir 被拒绝
	newBad := filepath.Join(env.Safety.AppDir, "move-in")
	if _, err := MoveInstalledDirectory(ctx, env, app, MoveDirRequest{AppID: app.ID, AppName: app.Name, OldDir: oldDir, NewDir: newBad, RepoApps: nil}); err == nil {
		t.Fatal("移动目标落入 AppDir 禁区必须拒绝")
	}

	// 2) 与另一软件目录重叠拒绝
	otherAppDir := filepath.Join(base, "other-soft")
	otherEntry := domain.AppEntry{ID: "other-id", Name: "Other"}
	_ = st.PutInstall("other-id", domain.InstallState{InstalledDir: otherAppDir})
	if _, err := MoveInstalledDirectory(ctx, env, app, MoveDirRequest{
		AppID: app.ID, AppName: app.Name, OldDir: oldDir, NewDir: filepath.Join(otherAppDir, "sub"), RepoApps: []domain.AppEntry{otherEntry},
	}); err == nil {
		t.Fatal("移动到另一软件安装目录内部必须拒绝")
	}

	// 3) 跨卷复制过程中 ctx 已取消：原目录不动、暂存清理干净
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	newCross := filepath.Join(base, "cross-fail-target", "Pot")
	_, err := MoveInstalledDirectory(cctx, env, app, MoveDirRequest{
		AppID: app.ID, AppName: app.Name, OldDir: oldDir, NewDir: newCross, ForceCrossVolumeCopy: true,
	})
	if err == nil || !isExistingDir(oldDir) || isExistingDir(newCross) {
		t.Fatalf("取消跨卷复制时原目录必须保持不动且新目录未生成: err=%v", err)
	}
	// staging 也被清理干净
	stgExpected := filepath.Join(filepath.Dir(newCross), ".ghstash-staging-"+domain.AppID8(app.ID))
	if isExistingDir(stgExpected) {
		t.Fatal("失败时跨卷暂存目录应被清理")
	}

	// 4) ResolveRenameChoice 分支补齐
	settings := domain.DefaultSettings()
	after := domain.AppEntry{Name: "Pot", InstallRootOverride: filepath.Dir(oldDir)}
	d1, err := ResolveRenameChoice(RenameChoiceMove, app, after, settings, oldDir)
	// currentInstalledDir 为 base/src/Pot，after.Name="Pot" -> NewExpectedDir == oldDir 路径未变 => ShouldMoveFolder=false
	if err != nil || d1.ShouldMoveFolder {
		t.Fatalf("路径未变化时 ShouldMoveFolder 应为 false: %+v %v", d1, err)
	}
	if _, err := ResolveRenameChoice("bogus-choice", app, after, settings, oldDir); err == nil {
		t.Fatal("非法 choice 字符串应报错")
	}

	// 5) 不可写盘符离线报错（构造不存在的盘符路径）
	offline := `Q:\DefinitelyOfflineDriveXYZ\Sub\Tool`
	if _, err := ValidateTargetPath(offline, env.Safety); err == nil {
		// 若本机真有 Q: 盘则跳过该假设
		if !isExistingDir(`Q:\`) {
			t.Fatal("不存在的盘符应报 E_INSTALL_DRIVE_OFFLINE")
		}
	}
}

func newRepoEnvWindowsCompatible(t *testing.T) (Env, *config.Store, *state.Store, domain.AppEntry, string) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	cs, err := config.NewStore(dataDir, config.StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Load(ctx); err != nil {
		t.Fatal(err)
	}
	ss, err := state.NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = ss.Load()
	sc := SafetyContext{AppDir: filepath.Join(root, "tool-bin"), DataDir: dataDir}
	shortRoot := filepath.Join(root, "sc")
	_ = os.MkdirAll(shortRoot, 0o755)
	app := domain.AppEntry{ID: domain.NewUUIDv4(), Name: "Pot", Repo: "o/pot"}
	env := Env{Safety: sc, State: ss, Config: cs, Shortcuts: ShortcutDirs{StartMenu: shortRoot, Desktop: shortRoot}}
	return env, cs, ss, app, root
}
