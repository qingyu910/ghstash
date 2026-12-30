package install

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/state"
)

// RecoveryReport 启动时崩溃/断电恢复结果汇总（供 UI 显示 Toast 或警示横幅）。
type RecoveryReport struct {
	Scanned             int
	RestoredOld         []string // 已自动恢复原版本的目录
	CompletedAndCleaned []string // 已成功提交并完成收尾的事务
	UncommittedRemoved  []string // 交换前中断已清理的暂存目录
	MoveReconciled      []string // 目录迁移事务已对齐
	UnsafeBanners       []string // 损坏或路径不安全的 journal：绝不执行任何删除/改名，只挂警示横幅
	Notes               []string
}

// ExecuteRecoveryOnStartup 启动时后台执行一次事务崩溃恢复（完成前应用层禁止发起新安装/更新）。
func ExecuteRecoveryOnStartup(env Env) (RecoveryReport, error) {
	env = env.normalized()
	rep := RecoveryReport{}
	if env.State == nil {
		return rep, errors.New("事务恢复缺少 state.Store")
	}
	st := env.State
	valid, corruptPaths, err := st.ListJournals()
	if err != nil {
		return rep, err
	}
	rep.Scanned = len(valid) + len(corruptPaths)

	for _, p := range corruptPaths {
		// Journal 损坏：绝不自动执行任何删除或改名！保留现场挂警示横幅（§10.6.4）
		rep.UnsafeBanners = append(rep.UnsafeBanners,
			"检测到损坏的更新事务记录文件 "+filepath.Base(p)+"。为保护您的文件，未自动执行任何目录改动，请查看 "+st.StateDir()+" 下的该文件。")
	}

	stData, _ := st.Load()

	for _, j := range valid {
		// 路径安全校验：任何 target 越界/系统目录/AppDir/非受管命名一律保留现场挂横幅
		if serr := validateJournalSafety(j, env.Safety); serr != nil {
			rep.UnsafeBanners = append(rep.UnsafeBanners, fmt.Sprintf(
				"事务日志 %s 记录的路径未通过安全校验（%v，涉及目录 %s）。已保留现场不做自动改动，请手动检查。", j.AppID[:minIntLocal(8, len(j.AppID))], serr, j.Target))
			continue
		}
		inst := stData.Installs[j.AppID]
		curStateTag := inst.InstalledTag

		switch j.Kind {
		case "move":
			recoverMoveTx(env, st, j, &rep, &stData)
		case "rollback":
			recoverRollbackTx(env, st, j, curStateTag, &rep)
		default:
			recoverInstallTx(env, st, j, curStateTag, &rep)
		}
	}
	return rep, nil
}

// validateJournalSafety 严格核对 journal 中所有涉及路径（仅允许 target 同级受管命名目录，绝不碰用户任意路径）。
func validateJournalSafety(j state.TxJournal, sc SafetyContext) error {
	target := filepath.Clean(j.Target)
	if !filepath.IsAbs(target) {
		return errors.New("target 不是绝对路径")
	}
	vroot := volumeRootOf(target)
	if vroot == "" || strings.EqualFold(target, vroot) || filepath.Dir(target) == target {
		return errors.New("target 为空目录根或盘符根目录")
	}
	if PathOverlapsAny(target, sc.AppDir) || PathOverlapsAny(target, sc.effectiveDataDir()) {
		return errors.New("target 与工具自身目录重叠")
	}
	if wd := os.Getenv("WINDIR"); wd != "" && PathOverlapsAny(target, wd) {
		return errors.New("target 与 Windows 系统目录重叠")
	}
	parent := filepath.Dir(target)
	id8 := domain.AppID8(j.AppID)

	if j.Kind == "move" {
		// 迁移事务：Staging 字段存 newDir，可以是用户目标盘任意安全新路径（改名前须安全非已存在，这里只做基本禁区复核）
		if strings.TrimSpace(j.Staging) == "" || !filepath.IsAbs(j.Staging) {
			return errors.New("迁移目标路径为空或非绝对路径")
		}
		nt := filepath.Clean(j.Staging)
		wd := os.Getenv("WINDIR")
		if PathOverlapsAny(nt, sc.AppDir) || (wd != "" && PathOverlapsAny(nt, wd)) {
			return errors.New("迁移目标路径与禁区重叠")
		}
		return nil
	}

	if j.Staging != "" {
		kindStr := "staging"
		if j.Kind == "rollback" {
			kindStr = "rollback"
		}
		wantBase := domain.ManagedTempDirName(kindStr, id8)
		if filepath.Dir(filepath.Clean(j.Staging)) != parent || filepath.Base(filepath.Clean(j.Staging)) != wantBase {
			return fmt.Errorf("staging 路径不符合受管命名（期望父目录下 %s）", wantBase)
		}
	}
	if j.Backup != "" {
		if filepath.Dir(filepath.Clean(j.Backup)) != parent || filepath.Base(filepath.Clean(j.Backup)) != domain.ManagedTempDirName("backup", id8) {
			return errors.New("backup 路径不符合 .ghstash-backup-<id8> 受管命名")
		}
	}
	if j.PrevBackupToPurge != "" {
		if filepath.Dir(filepath.Clean(j.PrevBackupToPurge)) != parent || filepath.Base(filepath.Clean(j.PrevBackupToPurge)) != domain.ManagedTempDirName("oldbackup", id8) {
			return errors.New("prev_backup_to_purge 路径不符合 .ghstash-oldbackup-<id8> 受管命名")
		}
	}
	return nil
}

func recoverInstallTx(env Env, st *state.Store, j state.TxJournal, curStateTag string, rep *RecoveryReport) {
	target := filepath.Clean(j.Target)
	staging := filepath.Clean(j.Staging)
	backup := filepath.Clean(j.Backup)
	prevPurge := strings.TrimSpace(j.PrevBackupToPurge)
	appID := j.AppID

	cleanPurgeToBackup := func() {
		if prevPurge != "" && isExistingDir(prevPurge) && !isExistingDir(backup) {
			_ = os.Rename(prevPurge, backup)
		}
	}
	cleanupStepD := func() {
		_ = removeOwnTempDir(prevPurge, filepath.Dir(target), appID, TempOldBackup)
		if !j.KeepBackup {
			_ = removeOwnTempDir(backup, filepath.Dir(target), appID, TempBackup)
		}
		_ = st.DeleteJournal(appID)
		rep.CompletedAndCleaned = append(rep.CompletedAndCleaned, target)
	}

	// 步骤 B 回滚失败保护标志：优先尝试把 backup 恢复回 target（当 target 不存在时）
	if j.RollbackFailed {
		if !isExistingDir(target) && isExistingDir(backup) {
			if os.Rename(backup, target) == nil {
				cleanPurgeToBackup()
				_ = st.DeleteJournal(appID)
				rep.RestoredOld = append(rep.RestoredOld, target)
				rep.Notes = append(rep.Notes, "检测到上次替换中断且保护标记，已自动把上一版本恢复到 "+target)
				return
			}
		}
		rep.UnsafeBanners = append(rep.UnsafeBanners,
			"检测到上次替换回滚未完全恢复，现场已按保护策略保留（备份目录 "+backup+"）。请检查文件后手动处理，工具未删除任何目录。")
		return
	}

	switch j.Step {
	case state.TxStepPrepared:
		// 交换尚未发生：按 verifyManagedTempPath 校验后删除 staging，prevPurge 在 backup 不存在时改回 backup；删 journal
		if err := VerifyManagedTempPath(staging, filepath.Dir(target), appID, TempStaging); err == nil {
			_ = removeOwnTempDir(staging, filepath.Dir(target), appID, TempStaging)
		}
		cleanPurgeToBackup()
		_ = st.DeleteJournal(appID)
		rep.UncommittedRemoved = append(rep.UncommittedRemoved, staging)

	case state.TxStepOldMoved:
		targetExists := isExistingDir(target)
		backupExists := isExistingDir(backup)
		switch {
		case !targetExists && backupExists:
			// 崩在步骤 A 后、步骤 B 前的空窗期：立即把 backup 改回 target 恢复原版本！
			if err := os.Rename(backup, target); err == nil {
				cleanPurgeToBackup()
				_ = removeOwnTempDir(staging, filepath.Dir(target), appID, TempStaging)
				_ = st.DeleteJournal(appID)
				rep.RestoredOld = append(rep.RestoredOld, target)
				rep.Notes = append(rep.Notes, "检测到上次更新中断，已自动恢复原有版本")
			} else {
				rep.UnsafeBanners = append(rep.UnsafeBanners, "中断恢复时改名失败，请检查目录占用："+backup+" → "+target)
			}

		case targetExists && backupExists:
			// target 已存在但 journal 还停在 old_moved（说明步骤 B 改名发生过但状态不明）：
			// 若当前 state.json 仍是旧版本号（不等于 target_tag）→ 把新出现的 target 隔离移走，再把 backup 改回 target 保证旧版一致！
			isCommitted := j.TargetTag != "" && strings.EqualFold(curStateTag, j.TargetTag)
			if isCommitted {
				cleanupStepD()
				return
			}
			quarantine := staging + ".failed-" + env.Now().Format("20060102150405")
			if os.Rename(target, quarantine) == nil {
				if os.Rename(backup, target) == nil {
					cleanPurgeToBackup()
					// 清理 staging 原暂存残留（quarantine 保留不删以防万一，并明确告知路径）
					_ = removeOwnTempDir(staging, filepath.Dir(target), appID, TempStaging)
					_ = st.DeleteJournal(appID)
					rep.RestoredOld = append(rep.RestoredOld, target)
					rep.Notes = append(rep.Notes, fmt.Sprintf("检测到上次更新在状态提交前中断，已恢复原版本（未提交的新目录隔离在 %s 供核对）", quarantine))
				} else {
					// backup 改回失败：把 quarantine 再改回 target 避免用户目录丢失！
					_ = os.Rename(quarantine, target)
					rep.UnsafeBanners = append(rep.UnsafeBanners, "恢复过程中 backup 改名失败，已保留原目录不动："+target)
				}
			} else {
				rep.UnsafeBanners = append(rep.UnsafeBanners, "隔离未提交新目录失败（可能被占用），已保持现状："+target)
			}

		default:
			// 例如 target 与 backup 都不存在，或 target 存在但 backup 不存在：绝不乱删现有内容，挂横幅请用户检查
			rep.UnsafeBanners = append(rep.UnsafeBanners,
				fmt.Sprintf("更新事务中断现场异常（target 存在=%v，backup 存在=%v，目录 %s），已保留现状不做删除，请手动检查。", targetExists, backupExists, target))
		}

	case state.TxStepNewPlaced, state.TxStepDone:
		// 新版已就位（target 存在且 staging 不存在）：比对 state.json 的 installed_tag 是否等于本次目标 tag
		isCommitted := isExistingDir(target) && j.TargetTag != "" && strings.EqualFold(curStateTag, j.TargetTag)
		if j.Step == state.TxStepDone || isCommitted {
			// 视为已成功：直接执行步骤 D 收尾（清理 prevPurge、按 keep_backup 处理 backup、删 journal）
			cleanupStepD()
			return
		}
		// 崩在写 state.json 之前：把当前 target（未提交新版）改到 staging 临时位置 → backup 改回 target → 清理 staging → 删 journal
		if isExistingDir(target) && isExistingDir(backup) {
			if os.Rename(target, staging) == nil {
				if os.Rename(backup, target) == nil {
					cleanPurgeToBackup()
					_ = removeOwnTempDir(staging, filepath.Dir(target), appID, TempStaging)
					_ = st.DeleteJournal(appID)
					rep.RestoredOld = append(rep.RestoredOld, target)
					rep.Notes = append(rep.Notes, "检测到上次更新在写入状态前中断，已自动恢复原有版本")
				} else {
					_ = os.Rename(staging, target) // 补偿还原，不丢目录
					rep.UnsafeBanners = append(rep.UnsafeBanners, "恢复旧目录改名失败，已保持新目录在原位："+target)
				}
			} else {
				rep.UnsafeBanners = append(rep.UnsafeBanners, "暂存目录改名失败（可能被占用），已保持现状："+target)
			}
		} else {
			rep.UnsafeBanners = append(rep.UnsafeBanners, "事务恢复所需目录缺失（target 或 backup），已保留现场请手动核查："+target)
		}
	}
}

func recoverRollbackTx(env Env, st *state.Store, j state.TxJournal, curStateTag string, rep *RecoveryReport) {
	// 回滚事务：target 正式目录、staging=rollbackTmp（原当前版本）、backup=旧备份目录
	target := filepath.Clean(j.Target)
	rollbackTmp := filepath.Clean(j.Staging)
	backup := filepath.Clean(j.Backup)

	switch j.Step {
	case state.TxStepPrepared:
		// 尚未移动任何目录：清理可能残留的 rollbackTmp（应为空），删 journal
		if isExistingDir(rollbackTmp) {
			_ = os.RemoveAll(rollbackTmp)
		}
		_ = st.DeleteJournal(j.AppID)
		rep.UncommittedRemoved = append(rep.UncommittedRemoved, rollbackTmp)

	case state.TxStepOldMoved:
		// 已把原当前版本移到 rollbackTmp，还未把 backup 切入 target
		if !isExistingDir(target) && isExistingDir(rollbackTmp) {
			if os.Rename(rollbackTmp, target) == nil {
				_ = st.DeleteJournal(j.AppID)
				rep.RestoredOld = append(rep.RestoredOld, target)
				rep.Notes = append(rep.Notes, "检测到上次回滚在切换前中断，已保持原版本不变")
			} else {
				rep.UnsafeBanners = append(rep.UnsafeBanners, "回滚中断恢复原目录失败，请手动把 "+rollbackTmp+" 改回 "+target)
			}
			return
		}
		// 若 rollbackTmp 不存在而 target 存在：说明当前目录完好未丢，直接删 journal 对齐即可
		if isExistingDir(target) && !isExistingDir(rollbackTmp) {
			_ = st.DeleteJournal(j.AppID)
			rep.RestoredOld = append(rep.RestoredOld, target)
			return
		}
		// 其他异常并存情形：绝不做猜测性改名，保留全部目录挂横幅请用户检查
		rep.UnsafeBanners = append(rep.UnsafeBanners, "回滚事务中断现场目录状态异常（target 与临时目录并存），已保留全部目录请手动检查："+target)

	case state.TxStepNewPlaced:
		// backup 已切入 target；rollbackTmp 里是原当前版本，backup 路径已腾空待放
		isCommitted := j.TargetTag != "" && strings.EqualFold(curStateTag, j.TargetTag)
		if isCommitted {
			// state.json 已更新为回滚后版本：若 rollbackTmp 还在则把它挪到 backup 补齐备份目录后删 journal
			if isExistingDir(rollbackTmp) && !isExistingDir(backup) {
				_ = os.Rename(rollbackTmp, backup)
			}
			_ = st.DeleteJournal(j.AppID)
			rep.CompletedAndCleaned = append(rep.CompletedAndCleaned, target)
			return
		}
		// 崩在 state.json 写之前：把 target（刚切入的备份版）放回 backup，把 rollbackTmp（原当前版本）放回 target —— 完全对称无损！
		if isExistingDir(target) && isExistingDir(rollbackTmp) && !isExistingDir(backup) {
			if os.Rename(target, backup) == nil {
				if os.Rename(rollbackTmp, target) == nil {
					_ = st.DeleteJournal(j.AppID)
					rep.RestoredOld = append(rep.RestoredOld, target)
					rep.Notes = append(rep.Notes, "检测到上次回滚在写入状态前中断，已恢复原版本与备份位置")
					return
				}
			}
		}
		rep.UnsafeBanners = append(rep.UnsafeBanners, "上次回滚中断现场状态不完整，已保留全部目录请手动检查："+target)

	case state.TxStepDone:
		// 已完成，只需确保 rollbackTmp 不存在残留并删 journal
		if isExistingDir(rollbackTmp) {
			_ = os.RemoveAll(rollbackTmp)
		}
		_ = st.DeleteJournal(j.AppID)
		rep.CompletedAndCleaned = append(rep.CompletedAndCleaned, target)
	}
}

func recoverMoveTx(env Env, st *state.Store, j state.TxJournal, rep *RecoveryReport, stData *domain.StateData) {
	oldDir := filepath.Clean(j.Target)
	newDir := filepath.Clean(j.Staging)
	ins, ok := stData.Installs[j.AppID]

	// 断电恢复时若 oldDir 不存在而 newDir 存在 → 改名已完成，核对 state.json 补齐记录（§10.8）
	if !isExistingDir(oldDir) && isExistingDir(newDir) {
		if ok {
			ins.InstalledDir = newDir
			_ = st.PutInstall(j.AppID, ins)
		}
		_ = st.DeleteJournal(j.AppID)
		rep.MoveReconciled = append(rep.MoveReconciled, newDir)
		return
	}
	// oldDir 仍在（改名未完成或已回滚）→ 保持 state 指向 oldDir，删 journal
	if ok && filepath.Clean(ins.InstalledDir) != oldDir {
		ins.InstalledDir = oldDir
		_ = st.PutInstall(j.AppID, ins)
	}
	_ = st.DeleteJournal(j.AppID)
	rep.MoveReconciled = append(rep.MoveReconciled, oldDir)
}

func minIntLocal(a, b int) int {
	if a < b {
		return a
	}
	return b
}
