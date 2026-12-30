package install

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/win32"
)

// RecycleFunc 移入回收站函数签名（默认 win32.RecyclePaths；测试可注入模拟用户取消或部分失败）。
type RecycleFunc func(paths []string) (aborted bool, err error)

// ShortcutDirs 允许放置快捷方式的两个白名单根目录（桌面与当前用户开始菜单 Programs，测试可注入临时目录隔离）。
type ShortcutDirs struct {
	Desktop   string
	StartMenu string
}

func (d ShortcutDirs) resolved() (ShortcutDirs, error) {
	out := d
	var err error
	if out.Desktop == "" {
		out.Desktop, err = win32.DesktopDir()
		if err != nil {
			return out, err
		}
	}
	if out.StartMenu == "" {
		out.StartMenu, err = win32.StartMenuProgramsDir()
		if err != nil {
			return out, err
		}
	}
	out.Desktop = filepath.Clean(out.Desktop)
	out.StartMenu = filepath.Clean(out.StartMenu)
	return out, nil
}

// ShortcutPath 生成指定类型（start_menu / desktop）的 .lnk 绝对路径。
func ShortcutPath(kind string, appName string, dirs ShortcutDirs) (string, error) {
	san, err := domain.SanitizeDirName(appName)
	if err != nil {
		return "", err
	}
	rd, err := dirs.resolved()
	if err != nil {
		return "", err
	}
	switch kind {
	case "start_menu":
		return filepath.Join(rd.StartMenu, san+".lnk"), nil
	case "desktop":
		return filepath.Join(rd.Desktop, san+".lnk"), nil
	default:
		return "", errors.New("未知的快捷方式类型：" + kind)
	}
}

// SyncShortcuts 按 app.ShortcutStartMenu / ShortcutDesktop 开关同步快捷方式（§10.11）。
// - 仅创建/更新列表中自己管理或本次成功创建的 .lnk；同名已存在但不在 managed_shortcuts 中的不覆盖、写警告；
// - 开关关闭且对应项在 managed_shortcuts 中 → 移入回收站并从列表移除（回收失败保留归属并提示）；
// - 返回应写入 state.installed_managed_shortcuts 的最新路径列表与警告。
func SyncShortcuts(app domain.AppEntry, managedBefore []string, targetExeAbs string, dirs ShortcutDirs, recycle RecycleFunc) (managedAfter []string, warnings []string, err error) {
	rd, err := dirs.resolved()
	if err != nil {
		return nil, nil, domain.NewAppError(domain.ErrPermissionDenied, "shortcut", "解析桌面/开始菜单目录失败："+err.Error(), err)
	}
	if recycle == nil {
		recycle = win32.RecyclePaths
	}

	// 只保留合法 .lnk 后缀的归属记录
	seen := map[string]bool{}
	var kept []string
	for _, m := range managedBefore {
		if strings.TrimSpace(m) == "" || !strings.EqualFold(filepath.Ext(m), ".lnk") {
			continue
		}
		cm := filepath.Clean(m)
		k := strings.ToLower(cm)
		if !seen[k] {
			seen[k] = true
			kept = append(kept, cm)
		}
	}

	buildSpec := func(lnk string) win32.ShortcutSpec {
		return win32.ShortcutSpec{
			LinkPath:     lnk,
			Target:       targetExeAbs,
			WorkingDir:   filepath.Dir(targetExeAbs),
			Description:  "ghstash managed: " + app.Repo,
			IconLocation: targetExeAbs + ",0",
		}
	}

	handleKind := func(kind string, enabled bool, kindDir string) {
		lnk, lerr := ShortcutPath(kind, app.Name, rd)
		if lerr != nil {
			warnings = append(warnings, "快捷方式文件名不合法："+lerr.Error())
			return
		}
		// 已管理的、位于该类目录下的现有快捷方式
		var managedInKind []string
		for _, m := range kept {
			if strings.EqualFold(filepath.Dir(m), kindDir) {
				managedInKind = append(managedInKind, m)
			}
		}

		if enabled {
			if targetExeAbs == "" {
				warnings = append(warnings, "未指定有效主程序路径，跳过快捷方式创建")
				return
			}
			// 若 lnk 已存在且不在归属列表中 → 不覆盖别人的快捷方式
			if fileExistsNonDirLocal(lnk) {
				isManaged := false
				for _, m := range kept {
					if strings.EqualFold(m, lnk) {
						isManaged = true
						break
					}
				}
				if !isManaged {
					warnings = append(warnings, "未创建快捷方式：同名快捷方式已存在（"+lnk+"），为避免覆盖你的现有入口已跳过")
					return
				}
			}
			if err := os.MkdirAll(filepath.Dir(lnk), 0o755); err != nil {
				warnings = append(warnings, "创建快捷方式目录失败："+err.Error())
				return
			}
			if cerr := win32.CreateShortcut(buildSpec(lnk)); cerr != nil {
				warnings = append(warnings, "创建/更新快捷方式失败（"+lnk+"）："+cerr.Error())
				return
			}
			// 记录归属（若 kind 下原本有旧名字归属且路径不同，清理多余记录避免累积；仅保留本次确认的 lnk）
			for _, m := range managedInKind {
				if !strings.EqualFold(m, lnk) {
					removeFromStringSlice(&kept, m)
				}
			}
			addUniqueString(&kept, lnk)
			return
		}

		// 开关关闭：只回收移除在该 managed_shortcuts 归属列表中的项（不碰非归属项）
		for _, m := range managedInKind {
			if !fileExistsNonDirLocal(m) {
				removeFromStringSlice(&kept, m)
				continue
			}
			aborted, rerr := recycle([]string{m})
			if aborted || rerr != nil {
				warnings = append(warnings, "取消勾选后将快捷方式移入回收站未完成，已保留："+m)
				continue
			}
			if !fileExistsNonDirLocal(m) {
				removeFromStringSlice(&kept, m)
			} else {
				warnings = append(warnings, "快捷方式仍存在于磁盘，已保留归属记录："+m)
			}
		}
	}

	handleKind("start_menu", app.ShortcutStartMenu, rd.StartMenu)
	handleKind("desktop", app.ShortcutDesktop, rd.Desktop)
	sort.Strings(kept)
	return kept, warnings, nil
}

// updateManagedShortcutsTarget 在“移动文件夹”迁移成功后批量更新归属快捷方式的 Target 与 WorkingDirectory（§10.8 / §10.11）。
func updateManagedShortcutsTarget(managed []string, oldDir, newDir, mainExeRel string) []string {
	updated := append([]string(nil), managed...)
	for i, lnk := range updated {
		if !strings.EqualFold(filepath.Ext(lnk), ".lnk") || !fileExistsNonDirLocal(lnk) {
			continue
		}
		info, err := win32.ReadShortcut(lnk)
		if err != nil {
			continue
		}
		newTarget := ""
		if mainExeRel != "" {
			cand := filepath.Join(newDir, filepath.FromSlash(mainExeRel))
			if fileExistsNonDirLocal(cand) {
				newTarget = cand
			}
		}
		if newTarget == "" {
			// 根据原 target 相对路径映射到新目录
			rel, rerr := filepath.Rel(oldDir, info.Target)
			if rerr == nil && !strings.HasPrefix(rel, "..") {
				newTarget = filepath.Join(newDir, rel)
			}
		}
		if newTarget == "" || !fileExistsNonDirLocal(newTarget) {
			continue
		}
		_ = win32.CreateShortcut(win32.ShortcutSpec{
			LinkPath:     lnk,
			Target:       newTarget,
			WorkingDir:   filepath.Dir(newTarget),
			Arguments:    info.Arguments,
			Description:  info.Description,
			IconLocation: newTarget + ",0",
		})
		updated[i] = lnk
	}
	return updated
}

func fileExistsNonDirLocal(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func addUniqueString(list *[]string, v string) {
	for _, x := range *list {
		if strings.EqualFold(x, v) {
			return
		}
	}
	*list = append(*list, v)
}

func removeFromStringSlice(list *[]string, target string) {
	out := (*list)[:0]
	for _, x := range *list {
		if !strings.EqualFold(x, target) {
			out = append(out, x)
		}
	}
	*list = out
}
