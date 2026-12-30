package app

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/install"
)

// 纯展示层视图模型（不依赖 Viva ui 包）：由服务层把 domain + install 状态计算为列表/卡片/详情所需字段。

// 条目有效状态键（驱动主按钮与菜单分层）
const (
	VSNotInstalled   = "not_installed"
	VSUpdate         = "update_available"
	VSUpToDate       = "up_to_date"
	VSRunning        = "running"         // 下载中/安装中等执行中任务
	VSQueued         = "queued"          // 排队中
	VSWaitingRoot    = "waiting_root"    // 等待确认根目录
	VSWaitingProcess = "waiting_process" // 等待关闭运行程序（或 dir_conflict 目录处理）
	VSNeedRule       = "need_rule"       // 需选资源规则
	VSCheckFailed    = "check_failed"    // 检查失败
)

// AppViewItem 是软件列表行、网格卡片与底部详情区共用的视图数据。
type AppViewItem struct {
	ID              string
	Name            string
	NameLocked      bool
	RepoOwnerName   string // owner/repo 展示用
	RepoFullURL     string
	CurVersion      string
	LatestVersion   string
	VersionDisplay  string // 如 `14.1.0 → 14.1.1` / `— → v1.70.1`
	StatusKey       string // VS* 常量
	StatusLabel     string // 如 有更新 / 下载中 62% / 等待确认根目录
	StatusTone      string // accent | success | warning | danger | muted
	ProgressPct     int    // 0..100；-1 表示不定进度或无进度
	ShowProgress    bool
	InstallDir      string // 实际或计划安装目录
	DirIsPlanned    bool   // true 时路径旁标注“（计划）”
	DirMismatchNote string // 显示名与目录名不一致（保留旧文件夹）时的提示
	TaskID          string // 活动任务 ID（取消任务时用）

	// 上下文主按钮（列表与网格平铺唯一主按钮）
	PrimaryAction  string // install / launch / cancel / root / go_process / edit_adv / recheck / view_detail
	PrimaryLabel   string
	PrimaryPrimary bool // 是否实心主按钮样式
	PrimaryEnabled bool
	PrimaryTip     string

	// 底部详情辅助字段
	CanLaunch          bool
	LaunchTip          string
	CanOpenDir         bool
	MainExe            string
	VerifyLabel        string // SHA-256 已校验 / 大小已校验（作者未提供摘要）/ 尚未安装
	SelectedAssetInfo  string
	CandidateInfo      string
	OverrideNote       string
	LastCarriedSummary string
	CheckedAtText      string
	ErrorDetail        string
	ErrorCode          string
	CheckErrorCode     string
	ReleaseBodyBytes   int
	HasBackup          bool
	BackupTag          string
	PlannedRootHint    string
	LaunchInferredNote string
	Note               string
	LatestHTMLURL      string
}

// TaskProgressInfo 服务层按任务 ID 保存的实时进度快照（供 UI 重读展示速度/字节数等）。
type TaskProgressInfo struct {
	TaskID     string
	AppID      string
	Percent    int // -1 表示不定进度
	BytesDone  int64
	BytesTotal int64
	SpeedBPS   float64
	Stage      string
	Message    string
	LogTail    string // 该任务最近若干 KB 日志
}

// ComputeAppView 按 DEVELOPMENT.md §11.1 与原型 primaryAction 规则计算条目的纯展示视图模型。
// task 为该软件当前活跃任务的快照（无活跃任务传 nil），prog 为该任务的实时进度信息（可为 nil）。
func ComputeAppView(
	a domain.AppEntry,
	ins domain.InstallState,
	chk domain.CheckState,
	settings domain.Settings,
	task *install.TaskSnapshot,
	prog *TaskProgressInfo,
	sevenZReady bool,
) AppViewItem {
	v := AppViewItem{
		ID: a.ID, Name: a.Name, NameLocked: a.NameLocked,
		RepoOwnerName: repoOwnerSlashRepo(a.Repo), RepoFullURL: normalizedRepoURL(a.Repo),
		CurVersion:       orDash(firstNonEmptyStr(ins.InstalledTag, "—")),
		LatestVersion:    firstNonEmptyStr(chk.LatestTag, "?"),
		ProgressPct:      -1,
		CanLaunch:        false,
		HasBackup:        ins.LastBackupDir != "" && ins.BackupTag != "",
		BackupTag:        ins.BackupTag,
		ReleaseBodyBytes: chk.BodyCacheBytes,
		ErrorCode:        chk.CheckErrorCode,
		CheckErrorCode:   chk.CheckErrorCode,
		ErrorDetail:      chk.CheckErrorMessage,
		Note:             a.Note,
		LatestHTMLURL:    chk.LatestHTMLURL,
	}
	if chk.LatestTag != "" {
		if ins.InstalledTag != "" {
			v.VersionDisplay = ins.InstalledTag + " → " + chk.LatestTag
		} else {
			v.VersionDisplay = "— → " + chk.LatestTag
		}
	} else {
		v.VersionDisplay = ins.InstalledTag + " → ?"
		if ins.InstalledTag == "" {
			v.VersionDisplay = "—"
		}
	}

	// 实际或计划安装目录
	planDir := plannedInstallDir(a, settings)
	if ins.InstalledDir != "" {
		v.InstallDir = ins.InstalledDir
		v.DirIsPlanned = false
	} else {
		v.InstallDir = planDir
		v.DirIsPlanned = true
	}
	// 保留旧文件夹导致目录名与显示名不同的小提示
	if ins.InstalledDir != "" && filepath.Base(ins.InstalledDir) != domainSafeDirName(a.Name) {
		v.DirMismatchNote = "目录名与当前显示名不同（已按你的选择保留旧文件夹）"
	}

	// 主程序与启动可用性：优先 launch_file 覆盖，其次 state.installed_main_exe
	mainExeRel := a.LaunchFile
	if mainExeRel == "" {
		mainExeRel = ins.InstalledMainExe
	}
	v.MainExe = mainExeRel
	installedOnDisk := ins.InstalledDir != "" && isDirExists(ins.InstalledDir)
	v.CanOpenDir = installedOnDisk
	v.CanLaunch = installedOnDisk && mainExeRel != "" && fileExistsAt(filepath.Join(ins.InstalledDir, filepath.FromSlash(mainExeRel)))
	switch {
	case !installedOnDisk:
		v.LaunchTip = "尚未安装，安装完成后可启动"
	case mainExeRel == "":
		v.LaunchTip = "未确定主程序，请在「编辑软件 → 高级选项」中指定启动文件"
	case !v.CanLaunch:
		v.LaunchTip = "主程序文件不存在（可能已被移动或删除）：" + mainExeRel
	default:
		v.LaunchTip = "启动 " + mainExeRel + "（工作目录为程序所在文件夹）"
	}

	// 校验方式展示（如实反映最近一次下载校验方式，未安装或未知如实说明）
	if ins.InstalledDir == "" {
		v.VerifyLabel = "尚未安装"
	} else if ins.InstalledDigest != "" {
		v.VerifyLabel = "SHA-256 已校验（GitHub 摘要）"
	} else if ins.InstalledSize > 0 {
		v.VerifyLabel = "大小已校验（GitHub 未提供该资源摘要）"
	} else {
		v.VerifyLabel = "按 HTTPS 传输与解包完整性校验"
	}

	// 匹配资源与大小展示
	if chk.SelectedAsset != nil {
		v.SelectedAssetInfo = fmt.Sprintf("%s（%.2f MiB）", chk.SelectedAsset.Name, float64(chk.SelectedAsset.Size)/(1024*1024))
	} else {
		v.SelectedAssetInfo = "—（未匹配到自动可用资源）"
	}
	if len(chk.CandidateAssets) > 0 {
		names := make([]string, 0, len(chk.CandidateAssets))
		for i, ca := range chk.CandidateAssets {
			if i >= 5 {
				break
			}
			names = append(names, ca.Name)
		}
		v.CandidateInfo = strings.Join(names, "、")
	}
	if strings.TrimSpace(a.InstallRootOverride) != "" {
		v.OverrideNote = "本条已设置上级位置覆盖：" + a.InstallRootOverride
	} else {
		v.OverrideNote = "使用全局默认安装位置：" + settings.DefaultInstallRoot
	}
	if a.EffectiveDirectExe() {
		v.OverrideNote += "；单体 EXE 直通：只选 EXE、不解包、安装阶段不运行（原样复制落地）"
	}
	if len(ins.LastCarriedFiles) > 0 {
		sample := ins.LastCarriedFiles
		if len(sample) > 6 {
			sample = sample[:6]
		}
		v.LastCarriedSummary = fmt.Sprintf("%d 个文件：%s%s", len(ins.LastCarriedFiles), strings.Join(sample, "、"), map[bool]string{true: " …", false: ""}[len(ins.LastCarriedFiles) > 6])
	} else {
		v.LastCarriedSummary = "本次未带回用户改动文件"
	}
	v.CheckedAtText = humanTimeLabel(chk.CheckedAt)
	if v.CheckedAtText == "" {
		v.CheckedAtText = "尚未检查"
	}

	// 有任务时优先按任务状态渲染状态列
	if task != nil {
		st := task.Status
		switch st {
		case install.TaskStatusQueued:
			v.StatusKey = VSQueued
			v.StatusLabel = "排队中"
			v.StatusTone = "muted"
			v.ShowProgress = false
			v.TaskID = task.TaskID
			v.PrimaryAction, v.PrimaryLabel = "cancel", "取消排队"
			v.PrimaryEnabled = true
			return v
		case install.TaskStatusWaiting:
			v.TaskID = task.TaskID
			v.PrimaryEnabled = true
			switch task.WaitKind {
			case install.WaitKindRoot:
				v.StatusKey = VSWaitingRoot
				v.StatusLabel = "等待确认根目录"
				v.StatusTone = "warning"
				v.PrimaryAction, v.PrimaryLabel = "root", "去确认"
			case install.WaitKindProcess:
				v.StatusKey = VSWaitingProcess
				v.StatusLabel = "等待关闭运行程序"
				v.StatusTone = "warning"
				v.PrimaryAction, v.PrimaryLabel = "go_process", "去处理"
			case install.WaitKindConflict:
				v.StatusKey = VSWaitingProcess
				v.StatusLabel = "目录冲突待处理"
				v.StatusTone = "warning"
				v.PrimaryAction, v.PrimaryLabel = "dir_conflict", "去处理"
			case SessionKindArm64X64:
				v.StatusKey = VSWaitingProcess
				v.StatusLabel = "等待确认兼容运行"
				v.StatusTone = "warning"
				v.PrimaryAction, v.PrimaryLabel = "payload_choice", "去确认"
			default: // payload 等内层组件选择
				v.StatusKey = VSWaitingProcess
				v.StatusLabel = "等待选择内层组件"
				v.StatusTone = "warning"
				v.PrimaryAction, v.PrimaryLabel = "payload_choice", "去选择"
			}
			v.StatusTone = "warning"
			return v
		case install.TaskStatusRunning:
			v.StatusKey = VSRunning
			pct := -1
			msg := task.Message
			if prog != nil {
				pct = prog.Percent
				if msg == "" {
					msg = prog.Message
				}
			}
			v.TaskID = task.TaskID
			stageLabel := map[string]string{
				"download": "下载中", "verify": "校验中", "extract": "解包中",
				"stage_build": "构建暂存中", "swap": "替换目录中", "verify_install": "安装校验中",
				"precheck": "预检中",
			}[task.Stage]
			if stageLabel == "" {
				stageLabel = "执行中"
			}
			if pct >= 0 && task.Stage == domain.StageDownload {
				v.StatusLabel = fmt.Sprintf("下载中 %d%%", pct)
				v.ProgressPct = pct
				v.ShowProgress = true
			} else {
				v.StatusLabel = stageLabel + (map[bool]string{true: "…", false: ""}[stageLabel[len(stageLabel)-1] != '.'])
			}
			v.StatusTone = "accent"
			if msg != "" {
				v.CandidateInfo = msg
			}
			// swap 临界区时取消按钮禁用并 tooltip 说明
			swapLocked := !task.CanCancel || task.Stage == "swap"
			v.PrimaryAction = "cancel"
			if task.Stage == "queued" {
				v.PrimaryLabel = "取消排队"
			} else {
				v.PrimaryLabel = "取消"
			}
			v.PrimaryEnabled = !swapLocked
			if swapLocked {
				v.PrimaryTip = "正在替换目录，请稍候（此阶段不可取消）"
			}
			return v
		}
	}

	// 无活动任务：按检查/安装状态映射（优先暴露检查异常）
	switch chk.CheckState {
	case domain.StNeedRule:
		v.StatusKey = VSNeedRule
		v.StatusLabel = "需选资源规则"
		v.StatusTone = "warning"
		v.PrimaryAction, v.PrimaryLabel = "edit_adv", "去设置"
		v.PrimaryEnabled = true
		return v
	case domain.StCheckFailed:
		v.StatusKey = VSCheckFailed
		v.StatusLabel = "检查失败"
		v.StatusTone = "danger"
		// 不可重试错误（如 404 私有仓库/地址无效）主按钮改“查看原因”打开详情
		retryable := true
		switch chk.CheckErrorCode {
		case domain.ErrRepoNotFound, domain.ErrRepoURLInvalid, domain.ErrTLSCert, domain.ErrEncryptedArchive:
			retryable = false
		}
		if retryable {
			v.PrimaryAction, v.PrimaryLabel = "recheck", "重试"
		} else {
			v.PrimaryAction, v.PrimaryLabel = "view_detail", "查看原因"
			v.PrimaryTip = "此错误无法直接通过重试解决，点击在下方详情区查看原因与处理建议"
		}
		v.PrimaryEnabled = true
		return v
	case "no_release", "only_prerelease":
		v.StatusKey = VSNeedRule
		if chk.CheckState == "only_prerelease" || chk.CheckErrorCode == domain.ErrOnlyPrerelease {
			v.StatusLabel = "仅有预览版"
		} else {
			v.StatusLabel = "无正式 Release"
		}
		v.StatusTone = "warning"
		v.PrimaryAction, v.PrimaryLabel = "edit_adv", "去设置"
		v.PrimaryEnabled = true
		return v
	}

	// 未安装 / 有更新 / 已是最新
	installed := ins.InstalledDir != "" && isDirExists(ins.InstalledDir)
	extractorReady := sevenZReady || a.Extractor == "innounp" || a.EffectiveDirectExe()
	if !installed {
		v.StatusKey = VSNotInstalled
		v.StatusLabel = "未安装"
		v.StatusTone = "muted"
		v.PrimaryAction, v.PrimaryLabel = "install", "安装"
		v.PrimaryPrimary = true
		v.PrimaryEnabled = extractorReady
		if !v.PrimaryEnabled {
			v.PrimaryTip = "未找到完整 7-Zip，请先在「设置 → 解包工具」中指定 7z.exe"
		}
		return v
	}

	// 已安装：判断是否有更新（以当前 check_state 与 domain.HasUpdate 为准）
	if chk.CheckState == domain.StUpdateAvailable || (chk.SelectedAsset != nil && chk.CheckState != domain.StCheckFailed && domainHasUpdateSafe(ins, chk)) {
		v.StatusKey = VSUpdate
		v.StatusLabel = "有更新"
		v.StatusTone = "accent"
		v.PrimaryAction, v.PrimaryLabel = "install", "更新"
		v.PrimaryPrimary = true
		v.PrimaryEnabled = extractorReady
		if !v.PrimaryEnabled {
			v.PrimaryTip = "未找到完整 7-Zip，请先在设置中指定 7z.exe"
		}
		return v
	}

	// 默认已是最新
	v.StatusKey = VSUpToDate
	v.StatusLabel = "已是最新"
	v.StatusTone = "success"
	v.PrimaryAction, v.PrimaryLabel = "launch", "启动"
	v.PrimaryPrimary = false
	v.PrimaryEnabled = v.CanLaunch
	v.PrimaryTip = v.LaunchTip
	return v
}

func domainHasUpdateSafe(ins domain.InstallState, chk domain.CheckState) bool {
	has, _ := domain.HasUpdate(ins, chk)
	return has
}

func domainSafeDirName(name string) string {
	s, err := domain.SanitizeDirName(name)
	if err != nil {
		return name
	}
	return s
}

func plannedInstallDir(a domain.AppEntry, s domain.Settings) string {
	root := a.InstallRootOverride
	if strings.TrimSpace(root) == "" {
		root = s.DefaultInstallRoot
	}
	root = domain.ExpandEnvString(root)
	name, err := domain.SanitizeDirName(a.Name)
	if err != nil {
		name = "app"
	}
	return filepath.Clean(filepath.Join(root, name))
}

func repoOwnerSlashRepo(repo string) string {
	s := strings.TrimSpace(repo)
	s = strings.TrimSuffix(s, ".git")
	s = strings.TrimSuffix(s, "/")
	if strings.Contains(s, "github.com/") {
		idx := strings.Index(s, "github.com/")
		s = s[idx+len("github.com/"):]
	}
	if i := strings.Index(s, "/releases"); i >= 0 {
		s = s[:i]
	}
	return s
}

func normalizedRepoURL(repo string) string {
	s := strings.TrimSpace(repo)
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return s
	}
	return "https://github.com/" + repoOwnerSlashRepo(repo)
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func humanTimeLabel(iso string) string {
	if strings.TrimSpace(iso) == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		return iso
	}
	return t.Local().Format("15:04")
}

// MenuEntry 菜单项描述（Sep=true 表示分组分隔线 ｜）。列表行 `…`、行右键菜单与详情 `更多操作 ▾` 共用构建函数保证同源。
type MenuEntry struct {
	Action   string
	Label    string
	Sep      bool
	Disabled bool
	Danger   bool
	Tooltip  string
}

// BuildAppMenuItems 按 §11.1 常用程度分层表构建 `…` 与右键菜单项（全角 ｜ 对应 MenuEntry.Sep 分隔线）。
func BuildAppMenuItems(v AppViewItem) []MenuEntry {
	mk := func(action, label string) MenuEntry { return MenuEntry{Action: action, Label: label} }
	dis := func(action, label string, disabled bool, tip string) MenuEntry {
		return MenuEntry{Action: action, Label: label, Disabled: disabled, Tooltip: tip}
	}
	sep := MenuEntry{Sep: true}
	backAvailTip := "没有可回滚的上一版本备份（或备份已不在磁盘上）"
	canRollback := v.HasBackup

	switch v.StatusKey {
	case VSNotInstalled:
		return []MenuEntry{
			mk("install", "安装"),
			mk("recheck", "检查更新"), mk("edit", "编辑…"), mk("github", "打开 GitHub 仓库"),
			sep,
			{Action: "remove_entry", Label: "移除条目", Tooltip: "仅从列表删除此条目（尚未安装，无本地文件需要清理）"},
		}

	case VSUpdate:
		return []MenuEntry{
			mk("install", "更新"), dis("launch", "启动", !v.CanLaunch, v.LaunchTip), dis("folder", "打开安装目录", !v.CanOpenDir, "尚未安装，无本地目录可打开"),
			sep,
			mk("recheck", "检查更新"), mk("edit", "编辑…"), mk("release", "查看 Release 说明"), mk("github", "打开 GitHub 仓库"),
			sep,
			mk("reinstall", "重新安装当前版本"),
			dis("rollback", "回滚到上一版本", !canRollback, backAvailTip),
			{Action: "uninstall", Label: "卸载…", Danger: true},
		}

	case VSUpToDate:
		return []MenuEntry{
			dis("launch", "启动", !v.CanLaunch, v.LaunchTip), dis("folder", "打开安装目录", !v.CanOpenDir, "尚未安装，无本地目录可打开"), mk("recheck", "检查更新"),
			sep,
			mk("edit", "编辑…"), mk("release", "查看 Release 说明"), mk("github", "打开 GitHub 仓库"),
			sep,
			mk("reinstall", "重新安装当前版本"),
			dis("rollback", "回滚到上一版本", !canRollback, backAvailTip),
			{Action: "uninstall", Label: "卸载…", Danger: true},
		}

	case VSRunning, VSQueued:
		cancelLabel := "取消"
		if v.StatusKey == VSQueued {
			cancelLabel = "取消排队"
		}
		out := []MenuEntry{
			dis("cancel", cancelLabel, !v.PrimaryEnabled, v.PrimaryTip),
		}
		if v.StatusKey == VSRunning {
			out = append(out, mk("tasks", "查看任务日志"), sep, dis("edit", "编辑…", true, "任务结束后再编辑软件设置"), mk("github", "打开 GitHub 仓库"))
		} else {
			out = append(out, sep, mk("tasks", "查看任务日志"))
		}
		return out

	case VSWaitingRoot:
		return []MenuEntry{
			mk("root", "去确认根目录"),
			sep,
			mk("github", "打开 GitHub 仓库"),
			{Action: "cancel", Label: "取消任务", Danger: true},
		}

	case VSWaitingProcess:
		label := "去处理运行占用"
		if v.StatusLabel == "目录冲突待处理" {
			label = "处理目录冲突"
		} else if strings.Contains(v.StatusLabel, "内层") {
			label = "选择内层组件"
		} else if strings.Contains(v.StatusLabel, "兼容") {
			label = "确认架构兼容运行"
		}
		return []MenuEntry{
			mk("go_wait", label),
			sep,
			{Action: "cancel", Label: "取消任务", Danger: true},
		}

	case VSNeedRule:
		return []MenuEntry{
			mk("edit_adv", "去设置"), mk("test_match", "测试匹配"), mk("asset_detail", "查看候选资源详情"),
			sep,
			mk("recheck", "检查更新"), mk("edit", "编辑…"), mk("github", "打开 GitHub 仓库"),
			sep,
			{Action: "uninstall", Label: "卸载…", Danger: true},
		}

	default: // VSCheckFailed
		return []MenuEntry{
			mk("recheck", "重试检查"), mk("open_network", "前往网络设置"), mk("view_detail", "查看详情"),
			sep,
			mk("edit", "编辑…"), mk("github", "打开 GitHub 仓库"),
			sep,
			{Action: "uninstall", Label: "卸载…", Danger: true},
		}
	}
}

// DetailMenuItems 底部详情区 `更多操作 ▾` 菜单顺序（§11.1 明确顺序）。
func DetailMenuItems(v AppViewItem) []MenuEntry {
	installed := v.StatusKey != VSNotInstalled
	return []MenuEntry{
		{Action: "release", Label: "Release 说明"},
		{Action: "recheck", Label: "检查更新"},
		{Action: "edit", Label: "编辑…"},
		{Action: "github", Label: "打开 GitHub 仓库"},
		{Sep: true},
		{Action: "copyPath", Label: "复制路径"},
		{Action: "reinstall", Label: "重新安装当前版本", Disabled: !installed, Tooltip: disabledTip(!installed, "软件尚未安装")},
		{Action: "rollback", Label: "回滚到上一版本", Disabled: !v.HasBackup, Tooltip: disabledTip(!v.HasBackup, "没有可回滚的上一版本备份")},
	}
}

func disabledTip(cond bool, tip string) string {
	if cond {
		return tip
	}
	return ""
}

// NormalizeRepoAndName 供添加/编辑表单使用：
// - 解析规范化仓库输入（本地 ParseRepoInput，不发请求）得到仓库段名；
// - nameLocked=false 且（当前名称为空或等于上次自动名称 autoName）时，名称跟随新仓库名；手动改过名称后 nameLocked=true 保持不变。
func NormalizeRepoAndName(repoInput, curName string, nameLocked bool) (canonicalURL, repoName, nextName string, nextLocked bool, err error) {
	_, r, canonical, perr := parseRepoInputSafe(repoInput)
	if perr != nil {
		return "", "", curName, nameLocked, perr
	}
	if nameLocked && strings.TrimSpace(curName) != "" {
		// 已锁定名称：仓库地址变化不覆盖用户手动改的名字
		return canonical, r, curName, true, nil
	}
	// 未锁定（含刚点击「恢复项目名」）：名称始终自动跟随仓库项目名
	return canonical, r, r, false, nil
}
