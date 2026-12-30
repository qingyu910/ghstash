package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/state"
	"github.com/qingyu910/ghstash/internal/win32"
)

// 改名/改覆盖位置引起目录变化的三选一值（§10.8）
const (
	RenameChoiceMove      = "move"               // 移动文件夹到新路径
	RenameChoiceKeepOld   = "keep_old_dir"       // 保留旧文件夹（仅改显示名/设置）
	RenameChoiceCancelChg = "cancel_path_change" // 取消本次路径相关修改（回退 name 与 install_root_override，其他字段照常保存）
)

// RenameFormDecision 根据用户在改名三选一弹窗中的选择计算最终应保存的 AppEntry 与是否执行磁盘移动。
type RenameFormDecision struct {
	EntryToSave      domain.AppEntry // 最终应写回 apps.json 的条目内容
	ShouldMoveFolder bool            // 选 1 时为 true：须先成功 MoveInstalledDirectory 再保存 EntryToSave
	NewExpectedDir   string
	ToastMessage     string
}

// ResolveRenameChoice 纯逻辑处理三选一（choice == "" 拒绝）：
// - move：返回待保存新名称与待移动目录信息（调用方先 MoveInstalledDirectory 成功后保存，移动失败不保存名称修改）；
// - keep_old_dir：返回新名称/覆盖位置，不动 state.installed_dir；
// - cancel_path_change：仅回退 name 和 install_root_override 为 before 原值，表单里其他非路径字段照常保留！
func ResolveRenameChoice(choice string, before, after domain.AppEntry, settings domain.Settings, currentInstalledDir string) (RenameFormDecision, error) {
	if choice == "" {
		return RenameFormDecision{}, errors.New("请先选择一种处理方式后再确认（移动文件夹 / 保留旧文件夹 / 取消本次路径修改）")
	}
	out := RenameFormDecision{EntryToSave: after}
	switch choice {
	case RenameChoiceMove:
		out.ShouldMoveFolder = true
		root := after.InstallRootOverride
		if strings.TrimSpace(root) == "" {
			root = settings.DefaultInstallRoot
		}
		root = domain.ExpandEnvString(root)
		if strings.TrimSpace(root) != "" {
			dirName, err := domain.SanitizeDirName(after.Name)
			if err != nil {
				return RenameFormDecision{}, err
			}
			out.NewExpectedDir = filepath.Clean(filepath.Join(root, dirName))
		}
		if currentInstalledDir != "" && strings.EqualFold(filepath.Clean(currentInstalledDir), out.NewExpectedDir) {
			out.ShouldMoveFolder = false // 路径实际未变
		}
		out.ToastMessage = "文件夹移动后将保存新的显示名称与路径设置"
		return out, nil

	case RenameChoiceKeepOld:
		out.ToastMessage = "已保留旧文件夹，后续更新仍将写入原安装目录"
		return out, nil

	case RenameChoiceCancelChg:
		out.EntryToSave.Name = before.Name
		out.EntryToSave.InstallRootOverride = before.InstallRootOverride
		out.ToastMessage = "已保留原安装路径，其他设置已保存"
		return out, nil

	default:
		return RenameFormDecision{}, fmt.Errorf("未知的改名选择项：%q", choice)
	}
}

// MoveDirRequest 移动已安装目录到新路径参数（§10.8 选 1）。
type MoveDirRequest struct {
	AppID      string
	AppName    string
	OldDir     string // state.installs[id].installed_dir（原目录）
	NewDir     string // newExpected（必须尚不存在）
	MainExeRel string // state.installs[id].installed_main_exe
	RepoApps   []domain.AppEntry

	// ForceCrossVolumeCopy 测试注入开关：强制走跨卷复制分支以便完整验证复制→切入→旧目录入回收站逻辑。
	ForceCrossVolumeCopy bool
}

// MoveDirResult 迁移结果。
type MoveDirResult struct {
	NewDir           string
	OldDir           string
	CrossVolume      bool
	CopiedFiles      int
	CopiedBytes      int64
	OldDirRecycled   bool // 跨卷迁移后旧目录是否成功移入回收站（false 时保留旧目录并给出 Warning）
	ManagedShortcuts []string
	Warning          string
	Message          string
}

// MoveInstalledDirectory 执行“移动文件夹到新路径”（§10.8 选 1：同卷原子改名 或 跨卷完整复制后旧目录入回收站）。
// 任何中间失败都保留旧目录不动；只有成功完成后 state.installed_dir 才更新为新路径。
func MoveInstalledDirectory(ctx context.Context, env Env, app domain.AppEntry, req MoveDirRequest) (*MoveDirResult, error) {
	env = env.normalized()
	st := env.State
	if st == nil {
		return nil, errors.New("迁移目录缺少 state.Store")
	}

	oldDir := filepath.Clean(req.OldDir)
	newDir := filepath.Clean(req.NewDir)
	if strings.EqualFold(oldDir, newDir) {
		return nil, domain.NewAppError(domain.ErrConfigParse, "move_dir", "新路径与原路径相同，无需移动", nil)
	}
	if !isExistingDir(oldDir) {
		return nil, domain.NewAppError(domain.ErrInstallDriveOffline, "move_dir", "原安装目录不存在或磁盘离线："+oldDir, nil)
	}
	if _, err := os.Lstat(newDir); err == nil {
		return nil, domain.NewAppError(domain.ErrTargetDirNonEmpty, "move_dir",
			"新安装位置已存在文件或目录，为避免覆盖未做移动，请换一个路径或先自行移走原有内容："+newDir, nil)
	} else if !os.IsNotExist(err) {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "move_dir", "无法访问新安装位置路径："+err.Error(), err)
	}

	warns, err := ValidateTargetPath(newDir, env.Safety)
	if err != nil {
		return nil, err
	}
	stData, _ := st.Load()
	otherDirs := resolveOtherInstalledDirs(req.RepoApps, stData.Installs, app.ID)
	for _, od := range otherDirs {
		if strings.TrimSpace(od) == "" {
			continue
		}
		if IsPathInsideOrEqual(newDir, od) || IsPathInsideOrEqual(od, newDir) {
			return nil, domain.NewAppError(domain.ErrPermissionDenied, "move_dir", "新安装位置与另一个软件条目的安装目录重叠："+od, nil)
		}
	}

	// 进程运行占用检查（不强杀）
	procs, _ := env.ProcessFinder(oldDir)
	if len(procs) > 0 {
		return nil, newRunningAppsError(procs)
	}

	ins := stData.Installs[app.ID]
	mainExeRel := firstNonEmpty(req.MainExeRel, ins.InstalledMainExe)
	res := &MoveDirResult{NewDir: newDir, OldDir: oldDir}

	sameVol := strings.EqualFold(filepath.VolumeName(oldDir), filepath.VolumeName(newDir)) && !req.ForceCrossVolumeCopy
	if sameVol {
		// ---- 同卷移动：写 journal → os.Rename 原子移动 → 更新 state/基线/快捷方式 → 删 journal ----
		j := state.TxJournal{
			Version: 1, AppID: app.ID, Kind: "move",
			Target: oldDir, Staging: newDir, // move 的 Staging 字段存 newDir（validateJournalSafety 对 kind=move 走专用校验）
			TargetTag: ins.InstalledTag, Step: state.TxStepPrepared,
		}
		if err := st.SaveJournal(j); err != nil {
			return nil, domain.NewAppError(domain.ErrPermissionDenied, "move_dir", "写入迁移事务 journal 失败："+err.Error(), err)
		}
		if err := os.MkdirAll(filepath.Dir(newDir), 0o755); err != nil {
			_ = st.DeleteJournal(app.ID)
			return nil, domain.NewAppError(domain.ErrPermissionDenied, "move_dir", "创建新安装位置上级目录失败："+err.Error(), err)
		}
		if err := renameDirWithRetry(oldDir, newDir, 5, 200*time.Millisecond); err != nil {
			_ = st.DeleteJournal(app.ID)
			return nil, domain.NewAppError(domain.ErrDirLocked, "move_dir",
				"目录改名移动失败（原目录保持不变，请检查是否有窗口或程序正在浏览该目录）："+err.Error(), err)
		}

		ins.InstalledDir = newDir
		ins.ManagedShortcuts = updateManagedShortcutsTarget(ins.ManagedShortcuts, oldDir, newDir, mainExeRel)
		_ = st.PutInstall(app.ID, ins)
		if b, berr := st.LoadBaseline(app.ID); berr == nil && b != nil {
			b.InstalledDir = newDir
			_ = st.SaveBaseline(app.ID, *b)
		}
		_ = st.DeleteJournal(app.ID)
		_ = st.AddHistory(domain.HistoryEntry{
			AppID: app.ID, AppName: app.Name, Action: "move_dir", Result: "ok",
			Message: fmt.Sprintf("已将安装目录从 %s 移动至 %s（同卷原子改名）", oldDir, newDir), Time: env.Now().Format(time.RFC3339),
		})
		res.ManagedShortcuts = ins.ManagedShortcuts
		res.Message = "已原子移动文件夹到新路径"
		res.Warning = strings.Join(warns, "；")
		return res, nil
	}

	// ---- 跨卷移动：目标盘建 .ghstash-staging-<id8> → 完整复制（含用户配置，不做基线过滤） → 核对文件数与字节数 → 原子切入 → 更新 state/lnk → 最后旧目录入回收站 ----
	res.CrossVolume = true
	newParent := filepath.Dir(newDir)
	staging := filepath.Join(newParent, domain.ManagedTempDirName("staging", domain.AppID8(app.ID)))
	if isExistingDir(staging) {
		if err := removeOwnTempDir(staging, newParent, app.ID, TempStaging); err != nil {
			return nil, domain.NewAppError(domain.ErrUnsafeArchive, "move_dir", "目标盘存在旧暂存目录无法安全清理，请检查后重试："+err.Error(), err)
		}
	}
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "move_dir", "在目标磁盘创建暂存目录失败："+err.Error(), err)
	}
	_ = win32.SetHidden(staging)

	srcStats, err := copyTreeFullWithStats(ctx, oldDir, staging)
	if err != nil {
		_ = removeOwnTempDir(staging, newParent, app.ID, TempStaging)
		return nil, domain.NewAppError(domain.ErrDiskSpace, "move_dir",
			"跨磁盘复制安装目录失败（原目录未做任何改动，已清理目标盘暂存）："+err.Error(), err)
	}
	srcFiles, srcBytes := countDirRegularFiles(oldDir)
	dstFiles, dstBytes := countDirRegularFiles(staging)
	if srcFiles != dstFiles || srcBytes != dstBytes {
		_ = removeOwnTempDir(staging, newParent, app.ID, TempStaging)
		return nil, domain.NewAppError(domain.ErrExtractFailed, "move_dir",
			"跨磁盘复制完整性校验不一致（文件数或字节数不符），已保留原目录不动并清理暂存目录", nil)
	}
	res.CopiedFiles = srcStats.Files
	res.CopiedBytes = srcStats.Bytes

	if err := os.Rename(staging, newDir); err != nil {
		_ = removeOwnTempDir(staging, newParent, app.ID, TempStaging)
		return nil, domain.NewAppError(domain.ErrRenameFailed, "move_dir", "将迁移暂存目录切入新路径失败（原目录未动）："+err.Error(), err)
	}

	ins.InstalledDir = newDir
	ins.ManagedShortcuts = updateManagedShortcutsTarget(ins.ManagedShortcuts, oldDir, newDir, mainExeRel)
	_ = st.PutInstall(app.ID, ins)
	if b, berr := st.LoadBaseline(app.ID); berr == nil && b != nil {
		b.InstalledDir = newDir
		_ = st.SaveBaseline(app.ID, *b)
	}
	res.ManagedShortcuts = ins.ManagedShortcuts

	// 最后把旧 installed_dir 移入回收站（失败则保留旧目录并明确提示手动处理，绝不直接永久删旧目录！）
	aborted, rerr := env.Recycle([]string{oldDir})
	if aborted || rerr != nil || pathStillExists(oldDir) {
		res.OldDirRecycled = false
		res.Warning = "新目录已就位，但旧目录未能移入回收站（可能被取消或文件被占用）。原目录完整保留在磁盘上，请稍后手动处理：" + oldDir
		res.Message = "已跨磁盘复制到新路径（旧目录保留待处理）"
	} else {
		res.OldDirRecycled = true
		res.Message = "已跨磁盘移动到新路径，旧目录已移入回收站"
	}
	_ = st.AddHistory(domain.HistoryEntry{
		AppID: app.ID, AppName: app.Name, Action: "move_dir", Result: "ok",
		Message: res.Message + "：" + newDir, Time: env.Now().Format(time.RFC3339),
	})
	res.Warning = strings.Join(appendNonEmptyStr(append([]string{res.Warning}, warns...)), "；")
	return res, nil
}

type copyStats struct {
	Files int
	Bytes int64
}

// copyTreeFullWithStats 完整递归复制普通文件与目录（含用户配置，不做基线过滤；拒绝符号链接/重解析点防穿透）。
func copyTreeFullWithStats(ctx context.Context, srcDir, dstDir string) (copyStats, error) {
	st := copyStats{}
	err := filepath.WalkDir(srcDir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if err := ctx.Err(); err != nil {
			return context.Canceled
		}
		rel, rerr := filepath.Rel(srcDir, p)
		if rerr != nil {
			return rerr
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		if win32.IsReparsePointInfo(info) || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("目录中包含符号链接或目录联接，跨磁盘搬家拒绝自动复制以防链接逃逸：%s", p)
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if err := copyOneWholeFile(p, target, info); err != nil {
			return err
		}
		st.Files++
		st.Bytes += info.Size()
		return nil
	})
	return st, err
}

func copyOneWholeFile(src, dst string, info os.FileInfo) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, cErr := io.Copy(out, in)
	clErr := out.Close()
	if cErr != nil {
		return cErr
	}
	if clErr != nil {
		return clErr
	}
	_ = os.Chmod(dst, 0o644)
	_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
	return nil
}

func countDirRegularFiles(dir string) (int, int64) {
	n, b := 0, int64(0)
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if fi, ierr := d.Info(); ierr == nil && fi.Mode().IsRegular() {
			n++
			b += fi.Size()
		}
		return nil
	})
	return n, b
}

func appendNonEmptyStr(in []string) []string {
	var out []string
	for _, s := range in {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}
