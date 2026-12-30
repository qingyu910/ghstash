package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qingyu910/ghstash/internal/config"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/win32"
)

// UninstallItem 卸载确认对话框中逐项展示的动作目标（完整路径与各自占用大小）。
type UninstallItem struct {
	Kind      string // install_dir | backup | shortcut
	Path      string
	Exists    bool
	SizeBytes int64
}

// UninstallPlan 卸载弹窗预览数据。
type UninstallPlan struct {
	AppID              string
	AppName            string
	TargetDir          string
	Items              []UninstallItem
	TotalBytes         int64
	LargeVolumeWarning string // 体积超过所在卷总容量 5% 时的黄色软提示（§10.9.1）
	Warnings           []string
}

// BuildUninstallPlan 生成卸载确认弹窗的逐项路径与大小清单（未做任何删除）。
func BuildUninstallPlan(app domain.AppEntry, ins domain.InstallState, dirs ShortcutDirs) UninstallPlan {
	p := UninstallPlan{
		AppID: app.ID, AppName: app.Name, TargetDir: ins.InstalledDir,
		Items: []UninstallItem{}, Warnings: []string{},
	}
	addItem := func(kind, path string) {
		if strings.TrimSpace(path) == "" {
			return
		}
		clean := filepath.Clean(path)
		exists := false
		var size int64
		if st, err := os.Lstat(clean); err == nil {
			exists = true
			if st.IsDir() {
				size = dirSizeNoFollow(clean)
			} else {
				size = st.Size()
			}
		}
		p.Items = append(p.Items, UninstallItem{Kind: kind, Path: clean, Exists: exists, SizeBytes: size})
		p.TotalBytes += size
	}

	if strings.TrimSpace(ins.InstalledDir) != "" {
		addItem("install_dir", ins.InstalledDir)
	}
	// 同级隐藏备份：last_backup_dir 以及按命名规则推导的同级 .ghstash-backup-<id8>（去重）
	seenBak := map[string]bool{}
	addBackupIfValid := func(b string) {
		if strings.TrimSpace(b) == "" || ins.InstalledDir == "" {
			return
		}
		if err := verifyBackupDirForTarget(b, ins.InstalledDir, app.ID); err != nil {
			return // 不符合同级精确命名白名单的不放进回收计划
		}
		key := strings.ToLower(filepath.Clean(b))
		if !seenBak[key] {
			seenBak[key] = true
			addItem("backup", b)
		}
	}
	addBackupIfValid(ins.LastBackupDir)
	if ins.InstalledDir != "" {
		parent := filepath.Dir(filepath.Clean(ins.InstalledDir))
		addBackupIfValid(filepath.Join(parent, domain.ManagedTempDirName("backup", domain.AppID8(app.ID))))
	}

	// 本工具管理的快捷方式（managed_shortcuts 中确实存在且后缀 .lnk 的项）
	for _, lnk := range ins.ManagedShortcuts {
		if !strings.EqualFold(filepath.Ext(lnk), ".lnk") {
			p.Warnings = append(p.Warnings, "跳过非 .lnk 快捷方式记录："+lnk)
			continue
		}
		if fileExistsNonDirLocal(lnk) {
			addItem("shortcut", lnk)
		}
	}

	// 若体积超过所在卷总容量 5%，额外提示 Windows 原生确认框（点“否”即可取消卸载）
	if ins.InstalledDir != "" && p.TotalBytes > 0 {
		probe := ins.InstalledDir
		if !isExistingDir(probe) {
			probe = nearestExistingDir(probe)
		}
		if _, totalBytes, err := win32.DiskSpace(probe); err == nil && totalBytes > 0 {
			if float64(p.TotalBytes) > float64(totalBytes)*0.05 {
				p.LargeVolumeWarning = "所选内容体积较大，若超出回收站容量，Windows 会弹出是否永久删除的原生确认框，点击“否”即可取消卸载（不删除文件）。"
			}
		}
	}
	return p
}

// ValidateUninstallSafety 卸载路径白名单硬校验（§10.9.1 步骤 1：任何一条不过立即中止整个卸载，不删任何东西）。
// 返回允许移入回收站的现存目标绝对路径列表（已去重、按类型排序）。
func ValidateUninstallSafety(
	ins domain.InstallState,
	appID string,
	otherInstalledDirs []string,
	sc SafetyContext,
	shortcutDirs ShortcutDirs,
) ([]string, error) {
	rd, err := shortcutDirs.resolved()
	if err != nil {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "uninstall", "无法解析桌面与开始菜单目录用于白名单校验："+err.Error(), err)
	}

	target := strings.TrimSpace(ins.InstalledDir)
	var recycleTargets []string
	seen := map[string]bool{}
	addTarget := func(p string) {
		clean := filepath.Clean(p)
		k := strings.ToLower(clean)
		if !seen[k] {
			seen[k] = true
			recycleTargets = append(recycleTargets, clean)
		}
	}

	// 1) installed_dir 路径安全（即使目录已被用户删掉，也先做路径合法性检查再跳过回收项，绝不盲信 state 记录）
	if target != "" {
		clean := filepath.Clean(target)
		if !filepath.IsAbs(clean) || strings.HasPrefix(clean, `\\`) {
			return nil, domain.NewAppError(domain.ErrPermissionDenied, "uninstall", "卸载中止：安装目录不是本地绝对盘符路径（"+target+"）", nil)
		}
		vroot := volumeRootOf(clean)
		if vroot == "" || strings.EqualFold(clean, vroot) || filepath.Dir(clean) == clean {
			return nil, domain.NewAppError(domain.ErrPermissionDenied, "uninstall", "卸载中止：拒绝删除盘符根目录或非法目录（"+target+"）", nil)
		}
		if wd := os.Getenv("WINDIR"); wd != "" && PathOverlapsAny(clean, wd) {
			return nil, domain.NewAppError(domain.ErrPermissionDenied, "uninstall", "卸载中止：安装目录位于 Windows 系统目录内或与系统目录重叠", nil)
		}
		if PathOverlapsAny(clean, sc.AppDir) || PathOverlapsAny(clean, sc.effectiveDataDir()) {
			return nil, domain.NewAppError(domain.ErrPermissionDenied, "uninstall", "卸载中止：安装目录与工具自身目录或数据目录重叠", nil)
		}
		// EvalSymlinks 真实路径也不命中禁区
		if real, rerr := filepath.EvalSymlinks(clean); rerr == nil && real != "" {
			rc := filepath.Clean(real)
			wd := os.Getenv("WINDIR")
			if strings.EqualFold(rc, vroot) || (wd != "" && PathOverlapsAny(rc, wd)) ||
				PathOverlapsAny(rc, sc.AppDir) || PathOverlapsAny(rc, sc.effectiveDataDir()) {
				return nil, domain.NewAppError(domain.ErrPermissionDenied, "uninstall", "卸载中止：安装目录解析链接后命中安全禁区（真实路径 "+rc+"）", nil)
			}
		}
		// 与其他仍保留在列表中的条目 installed_dir 不相等也不互为父子
		for _, other := range otherInstalledDirs {
			if strings.TrimSpace(other) == "" {
				continue
			}
			if IsPathInsideOrEqual(clean, other) || IsPathInsideOrEqual(other, clean) {
				return nil, domain.NewAppError(domain.ErrPermissionDenied, "uninstall",
					"卸载中止：安装目录与其他软件条目的安装目录相同或存在父子包含关系（"+clean+" 与 "+other+"），拒绝删除以免波及另一软件", nil)
			}
		}
		if isExistingDir(clean) {
			addTarget(clean)
		}
	}

	// 2) 备份目录白名单（只要记录了非空 last_backup_dir 就必须满足“与 installed_dir 同父目录 + 精确 .ghstash-backup-<id8>”，否则硬中止）
	checkBackupWhitelist := func(b string, mustPassStrict bool) error {
		if strings.TrimSpace(b) == "" {
			return nil
		}
		if target == "" || verifyBackupDirForTarget(b, target, appID) != nil {
			if mustPassStrict || isExistingDir(b) {
				return domain.NewAppError(domain.ErrPermissionDenied, "uninstall",
					"卸载中止：备份路径未通过同级精确命名白名单校验（"+b+"）。为防止误删已中止，未删除任何文件", nil)
			}
		}
		return nil
	}
	if err := checkBackupWhitelist(ins.LastBackupDir, true); err != nil {
		return nil, err
	}
	if target != "" {
		parentDir := filepath.Dir(filepath.Clean(target))
		expectedBak := filepath.Join(parentDir, domain.ManagedTempDirName("backup", domain.AppID8(appID)))
		if isExistingDir(expectedBak) {
			addTarget(expectedBak)
		}
		if strings.TrimSpace(ins.LastBackupDir) != "" {
			b := filepath.Clean(ins.LastBackupDir)
			if verifyBackupDirForTarget(b, target, appID) == nil && isExistingDir(b) {
				addTarget(b)
			}
		}
	}

	// 3) 快捷方式白名单：必须后缀 .lnk、直接位于桌面或开始菜单 Programs 目录下一层、且在 managed_shortcuts 记录中
	for _, lnk := range ins.ManagedShortcuts {
		if strings.TrimSpace(lnk) == "" {
			continue
		}
		clean := filepath.Clean(lnk)
		if !strings.EqualFold(filepath.Ext(clean), ".lnk") {
			return nil, domain.NewAppError(domain.ErrPermissionDenied, "uninstall", "卸载中止：归属快捷方式后缀不是 .lnk（"+lnk+"）", nil)
		}
		dir := filepath.Clean(filepath.Dir(clean))
		if !strings.EqualFold(dir, rd.StartMenu) && !strings.EqualFold(dir, rd.Desktop) {
			return nil, domain.NewAppError(domain.ErrPermissionDenied, "uninstall",
				"卸载中止：快捷方式不在当前用户开始菜单 Programs 或桌面直接下一层目录内（"+lnk+"）。已中止未删除任何文件", nil)
		}
		if fileExistsNonDirLocal(clean) {
			addTarget(clean)
		}
	}

	// 排序使安装目录在前（稳定可预期）
	sortStringsKeepDirsFirst(recycleTargets, target)
	return recycleTargets, nil
}

// UninstallResult 卸载执行结果。
type UninstallResult struct {
	EntryRemoved bool
	RemovedPaths []string
	KeptPaths    []string // 仅移除条目时保留的磁盘路径
	Message      string
}

// UninstallRecycle 执行主按钮「移入回收站并移除条目」完整流程（§10.9.1 步骤 1–4）。
func UninstallRecycle(ctx context.Context, env Env, app domain.AppEntry, otherEntries []domain.AppEntry) (*UninstallResult, error) {
	env = env.normalized()
	st := env.State
	if st == nil {
		return nil, errors.New("卸载缺少 state.Store")
	}
	stData, err := st.Load()
	if err != nil {
		return nil, err
	}
	ins := stData.Installs[app.ID]
	target := ins.InstalledDir

	// 步骤 1：路径白名单硬校验（任何一条不过立即中止，不删任何东西）
	otherDirs := resolveOtherInstalledDirs(otherEntries, stData.Installs, app.ID)
	recycleTargets, err := ValidateUninstallSafety(ins, app.ID, otherDirs, env.Safety, env.Shortcuts)
	if err != nil {
		return nil, err
	}

	// 步骤 2：运行进程检查（提示先关闭，绝不默认强杀）
	if strings.TrimSpace(target) != "" && isExistingDir(target) {
		procs, _ := env.ProcessFinder(target)
		if len(procs) > 0 {
			return nil, newRunningAppsError(procs)
		}
	}

	// 步骤 3：移入回收站（严禁 os.RemoveAll 直接删安装目录！）
	if len(recycleTargets) > 0 {
		aborted, rerr := env.Recycle(recycleTargets)
		if aborted || errors.Is(rerr, win32.ErrUserCancelled) || isWin32CancelError(rerr) {
			// 用户在原生确认框点“否”或中止 → 整个卸载中止，不移除 apps.json 条目！
			_ = st.AddHistory(domain.HistoryEntry{
				AppID: app.ID, AppName: app.Name, Action: "uninstall", Result: "cancel",
				Message: "已取消卸载，本地文件保持不变", Time: env.Now().Format(time.RFC3339),
			})
			return nil, domain.NewAppError(domain.ErrUninstallCancelled, "uninstall", "已取消卸载，本地文件保持不变", rerr)
		}
		// 无论是否返回错误，都逐项检查磁盘是否仍然存在（部分删除检测）
		var remaining []string
		for _, p := range recycleTargets {
			if pathStillExists(p) {
				remaining = append(remaining, p)
			}
		}
		if len(remaining) > 0 {
			msg := fmt.Sprintf("部分文件未能移入回收站（可能被占用），已保留列表条目供您重试。残留路径：%s", strings.Join(remaining, "；"))
			if rerr != nil {
				msg += "（回收站返回：" + rerr.Error() + "）"
			}
			ae := domain.NewAppError(domain.ErrUninstallPartial, "uninstall", msg, rerr)
			_ = st.AddHistory(domain.HistoryEntry{
				AppID: app.ID, AppName: app.Name, Action: "uninstall", Result: "fail",
				Message: msg, ErrorCode: ae.Code, Time: env.Now().Format(time.RFC3339),
			})
			return nil, ae
		}
	}

	// 步骤 4：所有待删项都已离开磁盘 → 从 apps.json 删除条目（基于最新磁盘按 id 合并删除）与清理 state/基线/缓存
	if err := removeAppEntryFromConfig(ctx, env.Config, app.ID); err != nil {
		// 磁盘文件已进回收站但配置删除失败：如实告知，绝不回滚恢复文件
		return &UninstallResult{EntryRemoved: false, RemovedPaths: recycleTargets},
			domain.NewAppError(domain.ErrPermissionDenied, "uninstall",
				"本地文件与备份已移入回收站，但更新 apps.json 移除条目时失败（重启后可再次点卸载清理记录）："+err.Error(), err)
	}
	_ = st.RemoveAppData(app.ID)
	_ = st.DeleteJournal(app.ID)
	_ = st.AddHistory(domain.HistoryEntry{
		AppID: app.ID, AppName: app.Name, Action: "uninstall", Result: "ok",
		Message: fmt.Sprintf("已卸载并移入回收站 %d 项，配置与个人数据保留在系统用户目录", len(recycleTargets)),
		Time:    env.Now().Format(time.RFC3339),
	})
	return &UninstallResult{
		EntryRemoved: true, RemovedPaths: recycleTargets,
		Message: "已移入回收站并移除条目（软件个人配置未删除）",
	}, nil
}

// UninstallRemoveEntryOnly 执行「仅移除条目（保留本地文件）」：
// 只删 apps.json 条目与对应缓存、基线、journal、state.installs[id]，绝不碰任何磁盘上的安装目录、备份与快捷方式！
func UninstallRemoveEntryOnly(ctx context.Context, env Env, app domain.AppEntry) (*UninstallResult, error) {
	env = env.normalized()
	st := env.State
	// 先记录保留的磁盘路径供界面说明展示
	stData, _ := st.Load()
	ins := stData.Installs[app.ID]
	var kept []string
	for _, p := range append([]string{ins.InstalledDir, ins.LastBackupDir}, ins.ManagedShortcuts...) {
		if strings.TrimSpace(p) != "" && pathStillExists(p) {
			kept = append(kept, filepath.Clean(p))
		}
	}

	if err := removeAppEntryFromConfig(ctx, env.Config, app.ID); err != nil {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "uninstall", "移除条目失败（磁盘文件未做任何改动）："+err.Error(), err)
	}
	if st != nil {
		_ = st.RemoveAppData(app.ID)
		_ = st.DeleteJournal(app.ID)
		_ = st.AddHistory(domain.HistoryEntry{
			AppID: app.ID, AppName: app.Name, Action: "remove_entry", Result: "ok",
			Message: "仅移除条目，本地安装文件已保留", Time: env.Now().Format(time.RFC3339),
		})
	}
	return &UninstallResult{
		EntryRemoved: true, KeptPaths: kept,
		Message: "已仅从列表移除条目，安装目录、备份与快捷方式均保留在磁盘上",
	}, nil
}

// removeAppEntryFromConfig 基于最新磁盘 apps.json 按 id 删除条目（带冲突重读合并，避免覆盖外部并发新增）。
func removeAppEntryFromConfig(ctx context.Context, repo AppRepository, appID string) error {
	if repo == nil {
		return errors.New("未配置软件条目存储 AppRepository")
	}
	const maxTries = 4
	var lastErr error
	for attempt := 0; attempt < maxTries; attempt++ {
		current := repo.Apps()
		next := make([]domain.AppEntry, 0, len(current))
		for _, a := range current {
			if a.ID != appID {
				next = append(next, a)
			}
		}
		_, err := repo.SaveApps(ctx, next, repo.AppsBaseHash(), config.SaveAppsOptions{})
		if err == nil {
			return nil
		}
		lastErr = err
		ae := domain.AsAppError(err, "", "")
		if ae.Code == domain.ErrConfigConflict {
			// 外部刚改过 apps.json：重新读取最新 Apps() 后重试合并删除本 id，不覆盖外部新增条目！
			continue
		}
		return err
	}
	return lastErr
}

func pathStillExists(p string) bool {
	_, err := os.Lstat(filepath.Clean(p))
	return err == nil
}

func dirSizeNoFollow(root string) int64 {
	var total int64
	_ = filepath.WalkDir(filepath.Clean(root), func(p string, d os.DirEntry, err error) error {
		if err != nil || d == nil {
			return nil
		}
		if fi, ierr := d.Info(); ierr == nil {
			if win32.IsReparsePointInfo(fi) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if fi.Mode().IsRegular() {
				total += fi.Size()
			}
		}
		return nil
	})
	return total
}

func isWin32CancelError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	// ERROR_CANCELLED (1223) 的 HRESULT 十六进制包含 4c7 或文本含 cancelled/canceled/操作已取消
	return strings.Contains(msg, "0x800704c7") || strings.Contains(msg, "cancelled") || strings.Contains(msg, "canceled") ||
		strings.Contains(msg, "已取消") || strings.Contains(msg, "操作已被用户取消")
}

func sortStringsKeepDirsFirst(paths []string, target string) {
	// 稳定排序：安装目录本身排最前，其余按字典序
	out := paths
	// 简单插入排序避免额外依赖
	for i := 1; i < len(out); i++ {
		key := out[i]
		j := i - 1
		less := func(a, b string) bool {
			if strings.EqualFold(a, target) && !strings.EqualFold(b, target) {
				return true
			}
			return strings.ToLower(a) < strings.ToLower(b)
		}
		for j >= 0 && less(key, out[j]) {
			out[j+1] = out[j]
			j--
		}
		out[j+1] = key
	}
}
