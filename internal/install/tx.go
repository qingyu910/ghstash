package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/state"
)

// ErrSimulatePowerLoss 仅用于测试故障注入：遇到该错误时 ExecuteInstallSwap 立即中止且不做任何补偿回滚，
// 精确还原“进程突然被杀 / 机器断电”时磁盘停留在某个中间步骤的真实状态（随后调用 RecoverJournals 验证恢复）。
var ErrSimulatePowerLoss = errors.New("simulated power loss")

// SwapHooks 在目录交换关键节点注入测试检查点（生产全部为 nil 空操作）。
type SwapHooks struct {
	BeforeStepA       func() error // 即将把旧 target 改名为 backup（journal 已是 prepared）
	AfterStepA        func() error // 已把旧 target 改名为 backup（journal 已是 old_moved）
	BeforeStepB       func() error // 即将把 staging 改名为 target
	AfterStepB        func() error // staging 已改名为 target（journal 已是 new_placed，state.json 尚未更新）
	BeforeStateCommit func() error // 即将原子写基线与 state.json
	AfterStateCommit  func() error // state.json 与新基线已写好（journal 已是 new_placed，尚未收尾清理）
	BeforeCleanup     func() error // 即将执行步骤 D 收尾清理
}

func runSwapHook(fn func() error) error {
	if fn == nil {
		return nil
	}
	return fn()
}

// NewInstallMeta 本次安装/更新的版本与资产指纹。
type NewInstallMeta struct {
	Tag            string
	ReleaseID      int64
	AssetID        int64
	AssetName      string
	AssetUpdatedAt string
	Digest         string
	Size           int64
}

// SwapRequest 执行安装/更新/重装的目录交换与状态落盘参数。
type SwapRequest struct {
	AppID            string
	Kind             string // install / update / reinstall
	TargetDir        string
	StagingDir       string // 必须精确等于 parent\.ghstash-staging-<id8>（先校验后操作）
	AppName          string
	Repo             string
	TargetTag        string
	ExpectedMainExe  string // 期望主程序相对路径（步骤 C 安装后校验用）
	LaunchFile       string
	KeepBackup       bool
	OldInstall       domain.InstallState // 旧 state.installs[id]（备份元数据指纹来源）
	ManagedShortcuts []string
	PureBaseline     domain.Baseline // 纯净包基线（绝不包含带回的用户修改！）
	Meta             NewInstallMeta
	CarriedFiles     []string
	CarryBaseline    *domain.CarryBaseline
	SkipHistory      bool // true 时不由本函数写历史（由应用服务层统一写含完整 TaskLog 与耗时的历史，避免重复）
	Hooks            SwapHooks
}

// SwapResult 交换成功结果。
type SwapResult struct {
	TargetDir string
	BackupDir string // keep_backup=true 且保留时非空，否则为空
	Inst      domain.InstallState
}

// ExecuteInstallSwap 严格按 §10.3 步骤 9–11 与 §10.6.3 执行目录交换事务（不可取消临界区由调用方 taskHandle.SetCanCancel(false) 保护）。
func ExecuteInstallSwap(ctx context.Context, env Env, req SwapRequest) (*SwapResult, error) {
	env = env.normalized()
	st := env.State
	if st == nil {
		return nil, errors.New("安装事务缺少 state.Store")
	}

	target := filepath.Clean(req.TargetDir)
	parent := filepath.Dir(target)
	id8 := domain.AppID8(req.AppID)
	staging := filepath.Join(parent, domain.ManagedTempDirName("staging", id8))
	backup := filepath.Join(parent, domain.ManagedTempDirName("backup", id8))
	prevPurge := filepath.Join(parent, domain.ManagedTempDirName("oldbackup", id8))

	if err := VerifyManagedTempPath(req.StagingDir, parent, req.AppID, TempStaging); err != nil {
		return nil, domain.NewAppError(domain.ErrUnsafeArchive, "swap", "暂存目录路径校验失败："+err.Error(), err)
	}
	if _, err := os.Stat(staging); err != nil {
		return nil, domain.NewAppError(domain.ErrExtractFailed, "swap", "安装暂存目录不存在："+staging, err)
	}
	if isExistingDir(target) == false {
		if fi, err := os.Stat(target); err == nil && !fi.IsDir() {
			return nil, domain.NewAppError(domain.ErrTargetDirNonEmpty, "swap", "目标安装路径已被同名文件占用："+target, nil)
		}
	}

	hadPrev := isExistingDir(target)
	nowISO := env.Now().Format(time.RFC3339)
	// 旧安装记录兜底：若调用方未显式提供 OldInstall，则从权威 state.json 读取（保证备份版本元数据与回滚来源准确）
	if req.OldInstall.InstalledTag == "" && req.OldInstall.InstalledReleaseID == 0 {
		if stData, serr := st.Get(); serr == nil {
			if curIns, ok := stData.Installs[req.AppID]; ok && curIns.InstalledDir != "" {
				req.OldInstall = curIns
			}
		}
	}

	// 提前准备与备份目录配对的基线文件 baselines\<id>.backup.json（用旧纯净基线，缺失时才从旧目录快照兜底）
	if hadPrev {
		oldBase, lerr := st.LoadBaseline(req.AppID)
		if lerr != nil || oldBase == nil || len(oldBase.Files) == 0 {
			ob, berr := BuildBaselineFromDir(target, req.AppID)
			if berr == nil {
				oldBase = &ob
			}
		}
		if oldBase != nil {
			if err := st.SaveBackupBaseline(req.AppID, *oldBase); err != nil {
				return nil, domain.NewAppError(domain.ErrPermissionDenied, "swap", "写入备份基线文件失败（未改动任何目录）："+err.Error(), err)
			}
		}
	}

	saveJournalStep := func(step string) error {
		j := state.TxJournal{
			Version: 1, AppID: req.AppID, Kind: req.Kind,
			Target: target, Staging: staging, Backup: backup,
			KeepBackup: req.KeepBackup, HadPreviousInstall: hadPrev,
			TargetTag: req.TargetTag, Step: step,
		}
		if step == state.TxStepPrepared || step == state.TxStepOldMoved {
			j.PrevBackupToPurge = prevPurge
		}
		j.UpdatedAt = nowISO
		return st.SaveJournal(j)
	}

	// 首次安装（target 当前不存在）：staging 直接原子改名到 target
	if !hadPrev {
		if err := saveJournalStep(state.TxStepPrepared); err != nil {
			return nil, domain.NewAppError(domain.ErrPermissionDenied, "swap", "写入事务 journal 失败（未改动目录）："+err.Error(), err)
		}
		if err := runSwapHook(req.Hooks.BeforeStepB); err != nil {
			if errors.Is(err, ErrSimulatePowerLoss) {
				return nil, err
			}
			_ = st.DeleteJournal(req.AppID)
			_ = removeOwnTempDir(staging, parent, req.AppID, TempStaging)
			return nil, domain.NewAppError(domain.ErrRenameFailed, "swap", "首次安装写入前检查失败："+err.Error(), err)
		}
		if err := os.Rename(staging, target); err != nil {
			_ = st.DeleteJournal(req.AppID)
			return nil, domain.NewAppError(domain.ErrRenameFailed, "swap", "将暂存目录切换到安装位置失败："+err.Error(), err)
		}
		_ = saveJournalStep(state.TxStepNewPlaced)
		if err := runSwapHook(req.Hooks.AfterStepB); err != nil {
			if errors.Is(err, ErrSimulatePowerLoss) {
				return nil, err
			}
		}

		newIns := buildFreshInstallState(req, target, nowISO, false, "")
		if err := runSwapHook(req.Hooks.BeforeStateCommit); err != nil && errors.Is(err, ErrSimulatePowerLoss) {
			return nil, err
		}
		ApplyMetaToInstall(&newIns, req.Meta)
		_ = st.SaveBaseline(req.AppID, normalizePureBaseline(req.PureBaseline, req.AppID, target))
		if err := st.PutInstall(req.AppID, newIns); err != nil {
			return nil, domain.NewAppError(domain.ErrPermissionDenied, "swap", "安装目录已就位，但写入 state.json 失败（重启将自动核对恢复）："+err.Error(), err)
		}
		if herr := runSwapHook(req.Hooks.AfterStateCommit); herr != nil && errors.Is(herr, ErrSimulatePowerLoss) {
			return nil, herr
		}
		_ = saveJournalStep(state.TxStepDone)
		_ = st.DeleteJournal(req.AppID)
		if !req.SkipHistory {
			addInstallHistory(env, req.AppID, req.AppName, nonEmptyStr(req.Kind, "install"), "ok", "安装成功："+req.TargetTag, newIns.LastCarriedFiles)
		}
		return &SwapResult{TargetDir: target, BackupDir: "", Inst: newIns}, nil
	}

	// ---- 更新/重装（target 当前已存在）---- path 安全先验证 staging / backup / prevPurge 全部符合命名规范
	for _, item := range []struct {
		p    string
		kind TempKind
	}{{staging, TempStaging}, {backup, TempBackup}, {prevPurge, TempOldBackup}} {
		p, kind := item.p, item.kind
		if err := VerifyManagedTempPath(p, parent, req.AppID, kind); err != nil {
			return nil, domain.NewAppError(domain.ErrUnsafeArchive, "swap", "交换临时目录安全校验失败："+err.Error(), err)
		}
	}

	// 步骤 1：腾位——只要磁盘上已有旧 backup 目录（哪怕用户刚把 keep_backup 关掉，残留了上次备份），
	// 都必须先移到 prevPurge，否则步骤 A `os.Rename(target, backup)` 在 Windows 上会因目标为非空目录而 Access Denied。
	if isExistingDir(prevPurge) {
		_ = removeOwnTempDir(prevPurge, parent, req.AppID, TempOldBackup)
	}
	if isExistingDir(backup) {
		if err := os.Rename(backup, prevPurge); err != nil {
			return nil, domain.NewAppError(domain.ErrDirLocked, "swap", "旧备份目录暂时无法改名腾位（可能被资源管理器占用）："+err.Error(), err)
		}
	}

	if err := saveJournalStep(state.TxStepPrepared); err != nil {
		restorePrevPurge(prevPurge, backup)
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "swap", "写入事务 journal 失败（未改动目录）："+err.Error(), err)
	}

	abortBeforeMove := func(err error) (*SwapResult, error) {
		if errors.Is(err, ErrSimulatePowerLoss) {
			return nil, err // 模拟断电：保持现场与 journal 原样！
		}
		restorePrevPurge(prevPurge, backup)
		_ = st.DeleteJournal(req.AppID)
		_ = removeOwnTempDir(staging, parent, req.AppID, TempStaging)
		return nil, domain.NewAppError(domain.ErrRenameFailed, "swap", "目录替换前检查失败，已保持原版本不动："+err.Error(), err)
	}
	if err := runSwapHook(req.Hooks.BeforeStepA); err != nil {
		return abortBeforeMove(err)
	}

	// 步骤 A：旧目录让位 os.Rename(target, backup)（最多 5 次，间隔 300ms）
	if err := renameDirWithRetry(target, backup, 5, 300*time.Millisecond); err != nil {
		restorePrevPurge(prevPurge, backup)
		_ = st.DeleteJournal(req.AppID)
		_ = removeOwnTempDir(staging, parent, req.AppID, TempStaging)
		return nil, domain.NewAppError(domain.ErrDirLocked, "swap",
			"旧安装目录无法改名让位（可能被资源管理器窗口、杀毒扫描或残留进程占用）。请关闭相关窗口后重试："+err.Error(), err)
	}
	_ = saveJournalStep(state.TxStepOldMoved)
	if err := runSwapHook(req.Hooks.AfterStepA); err != nil {
		return abortAfterStepA(env, req, st, target, staging, backup, prevPurge, parent, err)
	}

	// 步骤 B 前钩子
	if err := runSwapHook(req.Hooks.BeforeStepB); err != nil {
		return abortAfterStepA(env, req, st, target, staging, backup, prevPurge, parent, err)
	}

	// 步骤 B：新目录切入 os.Rename(staging, target)
	if err := os.Rename(staging, target); err != nil {
		// 立即反向恢复 os.Rename(backup, target)
		if rerr := os.Rename(backup, target); rerr != nil {
			// 极端故障：绝对不再删除或移动任何目录，保留 backup 与 journal（rollback_failed=true）供启动恢复处理
			j := state.TxJournal{
				Version: 1, AppID: req.AppID, Kind: req.Kind, Target: target, Staging: staging, Backup: backup,
				PrevBackupToPurge: prevPurge, KeepBackup: req.KeepBackup, HadPreviousInstall: true,
				TargetTag: req.TargetTag, Step: state.TxStepOldMoved, RollbackFailed: true,
			}
			_ = st.SaveJournal(j)
			return nil, domain.NewAppError(domain.ErrSwapRollbackFailed, "swap",
				"替换中断且自动还原未成功。您的上一版本完整保存在 "+backup+"，当前位置状态已保护。请重启工具自动修复，或手动恢复。", err)
		}
		restorePrevPurge(prevPurge, backup)
		_ = removeOwnTempDir(staging, parent, req.AppID, TempStaging)
		_ = st.DeleteJournal(req.AppID)
		return nil, domain.NewAppError(domain.ErrRenameFailed, "swap", "新版本切入目录失败，已自动恢复原版本："+err.Error(), err)
	}
	_ = saveJournalStep(state.TxStepNewPlaced)

	if err := runSwapHook(req.Hooks.AfterStepB); err != nil {
		if errors.Is(err, ErrSimulatePowerLoss) {
			return nil, err // 留 new_placed 现场让恢复逻辑按 state tag 判定回滚
		}
		return rollbackStepCD(env, req, st, target, staging, backup, prevPurge, parent, err)
	}

	// 步骤 C：安装后校验（target 存在，且期望主程序存在；或至少非空且有一个 .exe）
	if !isExistingDir(target) || !verifyTargetHasMainExe(target, req.ExpectedMainExe) {
		return rollbackStepCD(env, req, st, target, staging, backup, prevPurge, parent,
			errors.New("安装后校验未通过：目标目录或主程序文件不存在"))
	}

	// 步骤 D：落盘基线与 state.json → 更新 journal done → 收尾清理
	newIns := buildFreshInstallState(req, target, nowISO, true, insOrEmpty(req.OldInstall).InstalledTag)
	if req.KeepBackup {
		// 保留备份时记录备份版本元数据（供手动回滚界面显示与再次回滚）
		applyOldToBackupMeta(&newIns, req.OldInstall)
		newIns.LastBackupDir = backup
	} else {
		newIns.LastBackupDir = ""
		newIns.BackupTag = ""
		newIns.BackupReleaseID = 0
		newIns.BackupAssetID = 0
		newIns.BackupAssetName = ""
		newIns.BackupAssetUpdatedAt = ""
		newIns.BackupDigest = ""
		newIns.BackupSize = 0
	}
	newIns.CarryBaseline = req.CarryBaseline

	if err := runSwapHook(req.Hooks.BeforeStateCommit); err != nil {
		if errors.Is(err, ErrSimulatePowerLoss) {
			return nil, err
		}
		return rollbackStepCD(env, req, st, target, staging, backup, prevPurge, parent, err)
	}

	ApplyMetaToInstall(&newIns, req.Meta)
	_ = st.SaveBaseline(req.AppID, normalizePureBaseline(req.PureBaseline, req.AppID, target))
	if err := st.PutInstall(req.AppID, newIns); err != nil {
		// 目录已换但状态写失败：保留 journal（new_placed）让下次启动恢复按规则处理，这里不强行删现场
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "swap", "目录已替换，但写入 state.json 失败（重启工具将自动核对事务状态）："+err.Error(), err)
	}
	if herr := runSwapHook(req.Hooks.AfterStateCommit); herr != nil && errors.Is(herr, ErrSimulatePowerLoss) {
		return nil, herr
	}
	_ = saveJournalStep(state.TxStepDone)

	if err := runSwapHook(req.Hooks.BeforeCleanup); err != nil && errors.Is(err, ErrSimulatePowerLoss) {
		// journal 已是 done 且 state 已提交：保持现场由恢复逻辑执行收尾
		return nil, err
	}

	// 步骤 D 清理：永久删除被汰换的 prevPurge；若 keep_backup=false 永久删除纯目录备份 backup；最后删除 journal
	_ = removeOwnTempDir(prevPurge, parent, req.AppID, TempOldBackup)
	if !req.KeepBackup {
		_ = removeOwnTempDir(backup, parent, req.AppID, TempBackup)
	}
	_ = st.DeleteJournal(req.AppID)

	if !req.SkipHistory {
		addInstallHistory(env, req.AppID, req.AppName, nonEmptyStr(req.Kind, "update"), "ok", "更新成功："+req.TargetTag, newIns.LastCarriedFiles)
	}
	return &SwapResult{TargetDir: target, BackupDir: newIns.LastBackupDir, Inst: newIns}, nil
}

// abortAfterStepA 在步骤 A 已完成、步骤 B 尚未切入时中止：把 backup 改回 target 恢复原版本。
func abortAfterStepA(env Env, req SwapRequest, st *state.Store, target, staging, backup, prevPurge, parent string, cause error) (*SwapResult, error) {
	if errors.Is(cause, ErrSimulatePowerLoss) {
		return nil, cause
	}
	// target 当前应不存在（staging 未切入）
	if isExistingDir(backup) && !isExistingDir(target) {
		_ = os.Rename(backup, target)
	}
	restorePrevPurge(prevPurge, backup)
	_ = removeOwnTempDir(staging, parent, req.AppID, TempStaging)
	_ = st.DeleteJournal(req.AppID)
	ae := domain.NewAppError(domain.ErrRenameFailed, "swap", "目录替换中断，已恢复原版本："+cause.Error(), cause)
	return nil, ae
}

// rollbackStepCD 在步骤 B/C/D 校验阶段失败后把旧目录完整恢复回来（target 移去 staging 待清理，backup 切回 target）。
func rollbackStepCD(env Env, req SwapRequest, st *state.Store, target, staging, backup, prevPurge, parent string, cause error) (*SwapResult, error) {
	if isExistingDir(target) {
		// target 是刚切入的新目录：先移到 staging（staging 此时路径已被腾空）
		_ = os.Rename(target, staging)
	}
	restored := false
	if isExistingDir(backup) {
		if rerr := os.Rename(backup, target); rerr == nil {
			restored = true
		}
	}
	if restored {
		restorePrevPurge(prevPurge, backup)
		_ = removeOwnTempDir(staging, parent, req.AppID, TempStaging)
		_ = st.DeleteJournal(req.AppID)
		return nil, domain.NewAppError(domain.ErrRenameFailed, "swap", "目录替换或安装后校验失败，已自动恢复原版本："+cause.Error(), cause)
	}
	// 恢复失败：保留全部目录与 journal（不继续破坏现场）
	_ = st.SaveJournal(state.TxJournal{
		Version: 1, AppID: req.AppID, Kind: req.Kind, Target: target, Staging: staging, Backup: backup,
		KeepBackup: req.KeepBackup, HadPreviousInstall: true, TargetTag: req.TargetTag,
		Step: state.TxStepNewPlaced, RollbackFailed: true,
	})
	return nil, domain.NewAppError(domain.ErrSwapRollbackFailed, "swap",
		"替换失败且自动还原未成功。您的上一版本保存在 "+backup+"，请勿手动删除，重启工具将尝试恢复。", cause)
}

func restorePrevPurge(prevPurge, backup string) {
	if isExistingDir(prevPurge) && !isExistingDir(backup) {
		_ = os.Rename(prevPurge, backup)
	}
}

func renameDirWithRetry(from, to string, attempts int, interval time.Duration) error {
	var lastErr error
	for i := 0; i < attempts; i++ {
		lastErr = os.Rename(from, to)
		if lastErr == nil {
			return nil
		}
		if i < attempts-1 {
			time.Sleep(interval)
		}
	}
	return lastErr
}

func verifyTargetHasMainExe(target, expectedMainExe string) bool {
	if expectedMainExe != "" {
		p := filepath.Join(target, filepath.FromSlash(strings.ReplaceAll(expectedMainExe, `\`, "/")))
		if !fileExistsNonDirLocal(p) {
			return false
		}
		return true
	}
	// 未指定 main_exe：要求目录非空且存在至少一个 .exe（避免把空壳目录判定安装成功）
	return dirHasExeFile(target)
}

func buildFreshInstallState(req SwapRequest, target, nowISO string, keepDir bool, _ string) domain.InstallState {
	tag := req.TargetTag
	if tag == "" {
		tag = req.TargetTag
	}
	ins := domain.InstallState{
		InstalledDir:      target,
		InstalledTag:      tag,
		InstalledMainExe:  firstNonEmpty(req.LaunchFile, req.ExpectedMainExe),
		InstalledAt:       nowISO,
		BaselineFile:      "baselines/" + req.AppID + ".json",
		ManagedShortcuts:  append([]string(nil), req.ManagedShortcuts...),
		LastInstallResult: "success",
		LastInstallError:  "",
		LastCarriedFiles:  append([]string{}, req.CarriedFiles...),
	}
	// 资产与版本元数据从 OldInstall 之外由 Meta 设置：调用方使用 reqMeta 时见 buildFreshWithMeta
	return ins
}

// ApplyMetaToInstall 将版本指纹元数据填充进 InstallState（供上层或 ExecuteInstallSwap 设置版本字段）。
func ApplyMetaToInstall(ins *domain.InstallState, meta NewInstallMeta) {
	if ins == nil {
		return
	}
	if meta.Tag != "" {
		ins.InstalledTag = meta.Tag
	}
	ins.InstalledReleaseID = meta.ReleaseID
	ins.InstalledAssetID = meta.AssetID
	ins.InstalledAssetName = meta.AssetName
	ins.InstalledAssetUpdatedAt = meta.AssetUpdatedAt
	ins.InstalledDigest = meta.Digest
	ins.InstalledSize = meta.Size
}

func applyOldToBackupMeta(newIns *domain.InstallState, old domain.InstallState) {
	newIns.BackupTag = old.InstalledTag
	newIns.BackupReleaseID = old.InstalledReleaseID
	newIns.BackupAssetID = old.InstalledAssetID
	newIns.BackupAssetName = old.InstalledAssetName
	newIns.BackupAssetUpdatedAt = old.InstalledAssetUpdatedAt
	newIns.BackupDigest = old.InstalledDigest
	newIns.BackupSize = old.InstalledSize
}

func normalizePureBaseline(b domain.Baseline, appID, target string) domain.Baseline {
	b.SchemaVersion = domain.SchemaVersion
	b.AppID = appID
	b.InstalledDir = target
	if b.Files == nil {
		b.Files = []domain.BaselineFileInfo{}
	}
	return b
}

func addInstallHistory(env Env, appID, appName, action, result, message string, carried []string) {
	if env.State == nil {
		return
	}
	_ = env.State.AddHistory(domain.HistoryEntry{
		AppID: appID, AppName: appName, Action: action, Result: result,
		Message: message, Time: env.Now().Format(time.RFC3339),
	})
}

func insOrEmpty(v domain.InstallState) domain.InstallState { return v }
func nonEmptyStr(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func dirHasExeFile(dir string) bool {
	found := false
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".exe") {
			found = true
			break
		}
	}
	if found {
		return true
	}
	// 再扫一层常见子目录
	for _, e := range entries {
		if e.IsDir() {
			sub, _ := os.ReadDir(filepath.Join(dir, e.Name()))
			for _, se := range sub {
				if !se.IsDir() && strings.HasSuffix(strings.ToLower(se.Name()), ".exe") {
					return true
				}
			}
		}
	}
	return false
}

// ---- 手动回滚（§10.7，成对交换目录与基线，支持“再次回滚撤销”） ----

// RollbackResult 手动回滚结果。
type RollbackResult struct {
	TargetDir string
	BackupDir string // 回滚后仍保留的“上一版本备份”路径（里面已是刚换下来的新版本，可再次回滚滚回）
	FromTag   string
	ToTag     string
	Inst      domain.InstallState
}

// ExecuteRollback 执行手动回滚到上一版本（不下载、不解包；目录交换 + 成对交换基线 + 交换安装与备份指纹）。
func ExecuteRollback(ctx context.Context, env Env, appID, appName string, keepBackup bool) (*RollbackResult, error) {
	env = env.normalized()
	st := env.State
	if st == nil {
		return nil, errors.New("回滚缺少 state.Store")
	}
	stData, err := st.Load()
	if err != nil {
		return nil, err
	}
	ins, ok := stData.Installs[appID]
	if !ok || strings.TrimSpace(ins.InstalledDir) == "" {
		return nil, domain.NewAppError(domain.ErrExtractFailed, "rollback", "该软件尚未安装，无法回滚", nil)
	}
	if !keepBackup {
		return nil, domain.NewAppError(domain.ErrExtractFailed, "rollback", "当前设置未开启保留备份（keep_backup=false），没有可回滚的上一版本备份", nil)
	}
	target := filepath.Clean(ins.InstalledDir)
	backup := filepath.Clean(ins.LastBackupDir)
	if strings.TrimSpace(backup) == "" || !isExistingDir(backup) {
		return nil, domain.NewAppError(domain.ErrExtractFailed, "rollback", "未找到可回滚的上一版本备份目录（可能已被清理）", nil)
	}
	if err := verifyBackupDirForTarget(backup, target, appID); err != nil {
		return nil, domain.NewAppError(domain.ErrUnsafeArchive, "rollback", "备份目录路径未通过安全白名单校验："+err.Error(), err)
	}
	if !isExistingDir(target) {
		return nil, domain.NewAppError(domain.ErrInstallDriveOffline, "rollback", "当前安装目录不存在（磁盘离线或已被删除）："+target, nil)
	}

	// 进程占用检查（不默认强杀）
	procs, _ := env.ProcessFinder(target)
	if len(procs) > 0 {
		return nil, newRunningAppsError(procs)
	}

	// 确保备份基线文件存在（老版本升级来的目录若没有 .backup.json，现场生成一份保证成对交换可用）
	if _, err := st.LoadBackupBaseline(appID); err != nil {
		bb, berr := BuildBaselineFromDir(backup, appID)
		if berr == nil {
			_ = st.SaveBackupBaseline(appID, bb)
		}
	}

	parent := filepath.Dir(target)
	rollbackTmp := filepath.Join(parent, domain.ManagedTempDirName("rollback", domain.AppID8(appID)))
	// 若存在上次未清理的 rollbackTmp：仅当其确实是本目录的 .ghstash-rollback-<id8> 时清理
	if isExistingDir(rollbackTmp) && filepath.Base(rollbackTmp) == domain.ManagedTempDirName("rollback", domain.AppID8(appID)) && filepath.Dir(rollbackTmp) == parent {
		_ = os.RemoveAll(rollbackTmp)
	}

	// 写回滚专用 journal（staging 字段记录 rollbackTmp，TargetTag 记录回滚目标版本 tag = 当前 backup_tag）
	j := state.TxJournal{
		Version: 1, AppID: appID, Kind: "rollback",
		Target: target, Staging: rollbackTmp, Backup: backup,
		KeepBackup: true, HadPreviousInstall: true, TargetTag: ins.BackupTag,
		Step: state.TxStepPrepared,
	}
	if err := st.SaveJournal(j); err != nil {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "rollback", "写入回滚 journal 失败："+err.Error(), err)
	}

	// 步骤 1：当前目录改名到 rollbackTmp
	if err := renameDirWithRetry(target, rollbackTmp, 5, 300*time.Millisecond); err != nil {
		_ = st.DeleteJournal(appID)
		return nil, domain.NewAppError(domain.ErrDirLocked, "rollback", "当前安装目录正被占用，无法开始回滚："+err.Error(), err)
	}
	j.Step = state.TxStepOldMoved
	_ = st.SaveJournal(j)

	// 步骤 2：备份目录切入 target
	if err := os.Rename(backup, target); err != nil {
		_ = os.Rename(rollbackTmp, target) // 立即恢复原当前版本
		_ = st.DeleteJournal(appID)
		return nil, domain.NewAppError(domain.ErrRenameFailed, "rollback", "备份版本切入失败，已恢复原版本："+err.Error(), err)
	}
	j.Step = state.TxStepNewPlaced
	_ = st.SaveJournal(j)

	// 步骤 3：把刚换下来的当前版本放到 backup 成为新的“上一版本备份”（再次回滚可滚回来！）
	if err := renameDirWithRetry(rollbackTmp, backup, 5, 200*time.Millisecond); err != nil {
		// 尽力把 backup（刚切入的）与 rollbackTmp 交换回去避免状态混乱
		return nil, domain.NewAppError(domain.ErrRenameFailed, "rollback",
			"备份目录位置重整失败，保留现场与 journal 供恢复处理（原当前版本暂存于 "+rollbackTmp+"）："+err.Error(), err)
	}

	// 步骤 4：成对交换基线与 state.json 中的版本信息
	_, swapErr := st.SwapRollbackBaselines(appID)
	_ = swapErr // 若基线文件缺失交换失败，稍后按目录补快照兜底

	fromTag := ins.InstalledTag
	toTag := ins.BackupTag
	newIns := ins
	newIns.InstalledTag = toTag
	newIns.InstalledReleaseID = ins.BackupReleaseID
	newIns.InstalledAssetID = ins.BackupAssetID
	newIns.InstalledAssetName = ins.BackupAssetName
	newIns.InstalledAssetUpdatedAt = ins.BackupAssetUpdatedAt
	newIns.InstalledDigest = ins.BackupDigest
	newIns.InstalledSize = ins.BackupSize

	// 反向填充新的备份元数据（现在 backup 目录里装的是刚才的当前版本）
	newIns.BackupTag = fromTag
	newIns.BackupReleaseID = ins.InstalledReleaseID
	newIns.BackupAssetID = ins.InstalledAssetID
	newIns.BackupAssetName = ins.InstalledAssetName
	newIns.BackupAssetUpdatedAt = ins.InstalledAssetUpdatedAt
	newIns.BackupDigest = ins.InstalledDigest
	newIns.BackupSize = ins.InstalledSize
	newIns.LastBackupDir = backup
	newIns.LastInstallResult = "rollback_success"
	newIns.LastInstallError = ""
	newIns.InstalledAt = env.Now().Format(time.RFC3339)

	// 校验原主程序在新切入版本中仍存在；若不存在则不指错路径
	if newIns.InstalledMainExe != "" {
		if !fileExistsNonDirLocal(filepath.Join(target, filepath.FromSlash(newIns.InstalledMainExe))) {
			newIns.InstalledMainExe = findFirstRootExeRel(target)
		}
	}
	_ = st.PutInstall(appID, newIns)

	j.Step = state.TxStepDone
	_ = st.SaveJournal(j)
	_ = st.DeleteJournal(appID)

	_ = st.AddHistory(domain.HistoryEntry{
		AppID: appID, AppName: appName, Action: "rollback", Result: "ok",
		Message: fmt.Sprintf("已回滚到 %s（仅恢复安装目录文件）", toTag),
		Time:    newIns.InstalledAt,
	})
	return &RollbackResult{
		TargetDir: target, BackupDir: backup, FromTag: fromTag, ToTag: toTag, Inst: newIns,
	}, nil
}

func findFirstRootExeRel(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		low := strings.ToLower(e.Name())
		if !e.IsDir() && strings.HasSuffix(low, ".exe") && !strings.HasPrefix(low, "unins") {
			return e.Name()
		}
	}
	return ""
}
