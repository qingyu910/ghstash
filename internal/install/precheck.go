package install

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/filex"
	"github.com/qingyu910/ghstash/internal/win32"
)

// SafetyContext 安全禁区上下文（工具自身安装目录与 data 目录绝不能被安装、覆盖或卸载）。
type SafetyContext struct {
	AppDir  string // 工具自身 exe 所在目录（通过 os.Executable + EvalSymlinks 解析）
	DataDir string // 默认 <AppDir>\data；可显式指定
}

func (s SafetyContext) effectiveDataDir() string {
	if strings.TrimSpace(s.DataDir) != "" {
		return filepath.Clean(s.DataDir)
	}
	if s.AppDir != "" {
		return filepath.Join(s.AppDir, "data")
	}
	return ""
}

// PathOverlapsAny 判断 target 与 protected 是否“相等、位于其内部、或为其父目录”三种关系之一（§3.2 硬要求）。
func PathOverlapsAny(target, protected string) bool {
	if strings.TrimSpace(protected) == "" || strings.TrimSpace(target) == "" {
		return false
	}
	return IsPathInsideOrEqual(target, protected) || IsPathInsideOrEqual(protected, target)
}

// ValidateTargetPath 对最终安装目录 target 做通用路径合法性检查（§10.2 步骤 3），返回非阻断提示 warnings 与阻断 error。
func ValidateTargetPath(target string, sc SafetyContext) (warnings []string, err error) {
	if strings.TrimSpace(target) == "" {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "precheck", "安装目标目录不能为空", nil)
	}
	clean := filepath.Clean(target)
	warnings = []string{}

	// 拒绝 UNC 与网络映射盘（DRIVE_REMOTE），卷类型检查
	if strings.HasPrefix(clean, `\\`) || filepath.VolumeName(clean) == "" || !filepath.IsAbs(clean) {
		return nil, domain.NewAppError(domain.ErrUnsupportedVolume, "precheck",
			"安装位置必须是本地磁盘盘符路径（如 D:\\Apps\\Tool），不支持 UNC 网络路径", nil)
	}
	dt := getDriveType(clean)
	switch dt {
	case winDriveRemote:
		return nil, domain.NewAppError(domain.ErrUnsupportedVolume, "precheck",
			"不支持安装到网络映射盘（网络文件锁与权限语义复杂），请选择本地磁盘目录", nil)
	case winDriveRemovable:
		warnings = append(warnings, "安装在可移动介质上，盘符变化或拔出会导致路径失效")
	}

	// 盘符根目录在线检查（防移动硬盘未插时把 E:\Apps 误建到别处——实际 Windows 盘符不存在时 os.Stat 盘根直接失败）
	vroot := volumeRootOf(clean)
	if vroot != "" {
		if _, serr := os.Stat(vroot); serr != nil {
			return nil, domain.NewAppError(domain.ErrInstallDriveOffline, "precheck",
				"安装位置所在磁盘不可用（"+strings.TrimSuffix(vroot, `\`)+"），请连接磁盘或在编辑中修改安装位置", serr)
		}
	}

	// 拒绝盘符根目录本身作为 target
	trimmed := strings.TrimRight(clean, `\`)
	if trimmed == "" || strings.EqualFold(clean, vroot) || filepath.Dir(clean) == clean {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "precheck",
			"安装目录不能是盘符根目录本身（如 D:\\），请使用带子目录的路径（如 D:\\Apps\\软件名）", nil)
	}

	// 拒绝 %WINDIR% 及其子目录（以及其父目录关系，避免 target 覆盖系统目录上级？规则明确禁止 WINDIR 内，且 target==盘根已禁）
	winDir := os.Getenv("WINDIR")
	if winDir == "" {
		winDir = os.Getenv("SystemRoot")
	}
	if winDir != "" {
		if PathOverlapsAny(clean, winDir) {
			return nil, domain.NewAppError(domain.ErrPermissionDenied, "precheck",
				"安装目录不能位于 Windows 系统目录内或与系统目录重叠（"+winDir+"）", nil)
		}
	}

	// 拒绝与工具自身 <AppDir> 或 <dataDir> 重叠（等于/位于内部/为其父目录三种关系全禁）
	if PathOverlapsAny(clean, sc.AppDir) {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "precheck",
			"安装目录不能与工具自身所在目录（"+sc.AppDir+"）重叠", nil)
	}
	if dd := sc.effectiveDataDir(); dd != "" && PathOverlapsAny(clean, dd) {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "precheck",
			"安装目录不能与工具数据目录（"+dd+"）重叠", nil)
	}

	// 真实写权限预检：父目录不存在时在确认盘符在线后创建；ProgramFiles 下不可写则明确提示替代目录且不弹 UAC
	parent := filepath.Dir(clean)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "precheck",
			"无法创建安装上级目录（"+parent+"）："+err.Error(), err)
	}
	if err := filex.TestDirWritable(parent); err != nil {
		pfHint := ""
		if inProgramFiles(clean) {
			pfHint = "。Program Files 目录通常需要管理员权限，本工具不弹 UAC；请改用 %LOCALAPPDATA%\\Programs 或 D:\\Apps 等普通可写目录"
		}
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "precheck",
			"安装上级目录无写入权限（"+parent+"）"+pfHint, err)
	}
	return warnings, nil
}

func inProgramFiles(p string) bool {
	for _, k := range []string{"ProgramFiles", "ProgramFiles(x86)"} {
		pf := os.Getenv(k)
		if pf != "" && IsPathInsideOrEqual(p, pf) {
			return true
		}
	}
	return false
}

// ResolveTargetDir 按 §10.2 步骤 1–2 计算目标安装目录：
// 若已有记录 installed_dir，更新永远写回该路径（改名选“保留旧文件夹”后绝不另装一套）；
// 从未安装时取 effectiveRoot（install_root_override 或全局默认）+ SanitizeDirName(name)。
func ResolveTargetDir(app domain.AppEntry, settings domain.Settings, st domain.InstallState) (string, error) {
	if strings.TrimSpace(st.InstalledDir) != "" {
		clean := filepath.Clean(st.InstalledDir)
		// 若盘符离线则明确报 E_INSTALL_DRIVE_OFFLINE（不另建路径）
		vroot := volumeRootOf(clean)
		if vroot != "" {
			if _, err := os.Stat(vroot); err != nil {
				return "", domain.NewAppError(domain.ErrInstallDriveOffline, "precheck",
					"已安装位置所在磁盘当前不可用（"+strings.TrimSuffix(vroot, `\`)+"），请连接磁盘后再更新，或在编辑中修改安装位置", err)
			}
		}
		return clean, nil
	}
	root := strings.TrimSpace(app.InstallRootOverride)
	if root == "" {
		root = settings.DefaultInstallRoot
	}
	root = domain.ExpandEnvString(root)
	dirName, err := domain.SanitizeDirName(app.Name)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(root) == "" {
		return "", domain.NewAppError(domain.ErrPermissionDenied, "precheck", "未配置默认安装上级目录", nil)
	}
	return filepath.Clean(filepath.Join(root, dirName)), nil
}

// NonEmptyInfo 非空目录冲突预览信息（§10.2 步骤 3 非空目录冲突对话框）。
type NonEmptyInfo struct {
	Dir         string
	Exists      bool
	IsEmpty     bool
	FileCount   int
	DirCount    int
	SizeBytes   int64
	TopChildren []string // 最多前 20 个直接子项名称
	Truncated   bool     // 遍历超时（>5s）或条目过多时标记“大量文件”
}

// InspectNonEmptyDir 检查目标目录存在性与非空内容（5 秒限时统计，防巨型目录卡死 UI）。
func InspectNonEmptyDir(dir string) NonEmptyInfo {
	info := NonEmptyInfo{Dir: filepath.Clean(dir)}
	entries, err := os.ReadDir(info.Dir)
	if err != nil {
		return info // Exists=false（被并发删掉时不视为非空）
	}
	info.Exists = true
	info.IsEmpty = len(entries) == 0
	for i, e := range entries {
		if i < 20 {
			info.TopChildren = append(info.TopChildren, e.Name())
		}
	}
	sort.Strings(info.TopChildren)

	deadline := time.Now().Add(5 * time.Second)
	const maxScan = 50000
	_ = filepath.WalkDir(info.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d == nil {
			return nil
		}
		if time.Now().After(deadline) || info.FileCount+info.DirCount > maxScan {
			info.Truncated = true
			return filepath.SkipAll
		}
		if p == info.Dir {
			return nil // 根目录本身不计入子项数量，但仍递归统计其下子项
		}
		if d.IsDir() {
			info.DirCount++
			return nil
		}
		if fi, ferr := d.Info(); ferr == nil && fi.Mode().IsRegular() {
			info.FileCount++
			info.SizeBytes += fi.Size()
		}
		return nil
	})
	return info
}

// TempKind 受管临时目录类型（§10.10 唯一物理删除函数的白名单枚举）。
type TempKind string

const (
	TempStaging   TempKind = "staging"
	TempDL        TempKind = "dl"
	TempOldBackup TempKind = "oldbackup"
	TempBackup    TempKind = "backup" // 仅用于 §10.6.3 步骤 D 在 keep_backup=false 时清除纯目录备份与故障恢复
)

// VerifyManagedTempPath 校验 path 是否为 expectedParent 下精确命名的本工具临时/备份目录（无任何通配）。
func VerifyManagedTempPath(path, expectedParent, appID string, kind TempKind) error {
	clean := filepath.Clean(path)
	parent := filepath.Clean(expectedParent)
	if filepath.Dir(clean) != parent {
		return fmt.Errorf("路径父目录校验失败：%s 不在 %s 下", clean, parent)
	}
	id8 := domain.AppID8(appID)
	var kindStr string
	switch kind {
	case TempStaging:
		kindStr = "staging"
	case TempDL:
		kindStr = "dl"
	case TempOldBackup:
		kindStr = "oldbackup"
	case TempBackup:
		kindStr = "backup"
	default:
		return fmt.Errorf("未知的临时目录类型：%q", kind)
	}
	wantName := domain.ManagedTempDirName(kindStr, id8)
	if filepath.Base(clean) != wantName {
		return fmt.Errorf("目录名不符（期望 %s，实际 %s），拒绝操作", wantName, filepath.Base(clean))
	}
	return nil
}

// removeOwnTempDir 是安装/回滚/卸载失败后**唯一**允许物理删除临时目录的函数（§10.10 代码级硬护栏）。
// 校验失败返回错误绝不执行删除；若目标是符号链接/重解析点只删除链接本身绝不 RemoveAll 穿透。
func removeOwnTempDir(path, expectedParent, appID string, kind TempKind) error {
	if err := VerifyManagedTempPath(path, expectedParent, appID, kind); err != nil {
		return err
	}
	clean := filepath.Clean(path)
	fi, err := os.Lstat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || win32.IsReparsePointInfo(fi) {
		return os.Remove(clean) // 只删链接本身
	}
	if !fi.IsDir() {
		return os.Remove(clean)
	}
	return os.RemoveAll(clean)
}

// CleanupManagedTemp 是 removeOwnTempDir 的导出安全包装（供应用服务层在取消/完成收尾时清理已登记的临时目录）。
func CleanupManagedTemp(path, expectedParent, appID string, kind TempKind) error {
	return removeOwnTempDir(path, expectedParent, appID, kind)
}

// verifyBackupDirForTarget 校验备份目录路径与 installed_dir 同级且精确命名为 .ghstash-backup-<id8>（§10.7 / §10.9.1）。
func verifyBackupDirForTarget(backupDir, targetDir, appID string) error {
	if strings.TrimSpace(backupDir) == "" || strings.TrimSpace(targetDir) == "" {
		return errors.New("备份目录或安装目录为空")
	}
	return VerifyManagedTempPath(backupDir, filepath.Dir(filepath.Clean(targetDir)), appID, TempBackup)
}

// resolveOtherInstalledDirs 收集除自身以外仍保留在列表中的其他软件安装目录（用于防卸载误删共享父目录）。
func resolveOtherInstalledDirs(repoApps []domain.AppEntry, stInstalls map[string]domain.InstallState, selfAppID string) []string {
	var out []string
	for _, a := range repoApps {
		if a.ID == selfAppID {
			continue
		}
		if ins, ok := stInstalls[a.ID]; ok && strings.TrimSpace(ins.InstalledDir) != "" {
			out = append(out, ins.InstalledDir)
		}
	}
	return out
}
