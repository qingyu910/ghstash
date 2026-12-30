package app

// 本文件集中提供 Viva UI（internal/ui）所需的只读视图包装与用例编排方法。
// 目标：internal/ui 只需 import internal/app 与 internal/domain（外加 Viva ui/gfx 包），
// 绝不直接调用 exec.Command、绝不直接写 config.toml / apps.json（§3.1）。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/qingyu910/ghstash/internal/config"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/extract"
	"github.com/qingyu910/ghstash/internal/install"
	"github.com/qingyu910/ghstash/internal/tools"
)

// ReloadReport 是外部配置重载报告别名，供 UI 层无需 import config 包即可接收类型。
type ReloadReport = config.ReloadReport

// ---- 界面偏好（持久化在 state.json 的 ui 段） ----

func (s *Service) UIState() domain.UIState {
	st, err := s.st.Get()
	if err != nil {
		return domain.UIState{MainViewMode: "list", Theme: "dark"}
	}
	return st.UI
}

func (s *Service) SaveUIState(st domain.UIState) error {
	return s.st.SetUI(st)
}

// ---- 外部配置文件监听与退出收尾 ----

// StartConfigWatch 启动对 data 目录下 config.toml / apps.json 的外部修改监听（防抖合并后自动热重载）。
// 自写回声与外部语法错误由 config.Store 内部处理（last-known-good 与横幅由 ReloadFromDisk 维护）。
func (s *Service) StartConfigWatch() error {
	s.mu.Lock()
	if s.monitor != nil {
		s.mu.Unlock()
		return nil
	}
	m := config.NewDirectoryMonitor(s.dataDir, []string{config.ConfigFileName, config.AppsFileName}, 300*time.Millisecond, config.NewVivaWatchBackend())
	s.monitor = m
	s.mu.Unlock()

	err := m.Start(func(ev config.MonitorEvent) {
		// 过滤纯自写回声（避免自己保存后又触发一次表单刷新提示）
		realHit := ev.Resync
		for _, n := range ev.Names {
			if s.cfg.ShouldProcessExternalFile(n) {
				realHit = true
				break
			}
		}
		if !realHit {
			return
		}
		_ = s.ReloadExternalConfig() // 内部会发出 EvExternalReload 离散事件
	})
	if err != nil {
		s.mu.Lock()
		if s.monitor == m {
			s.monitor = nil
		}
		s.mu.Unlock()
		s.watchNote = "外部配置监听不可用，可在保存或重启时手动重载：" + err.Error()
		return err
	}
	return nil
}

// WatchNote 返回外部监听降级说明（为空表示正常）。
func (s *Service) WatchNote() string { return s.watchNote }

// Shutdown 退出前收尾：停止批量检查、请求取消全部可取消任务并限时等待（普通 8s，swap 不可取消阶段额外 5s）、
// 关闭目录监听与 HTTP 空闲连接、清理未被占用的遗留解包临时目录。
func (s *Service) Shutdown(timeout time.Duration) {
	s.closeOnce.Do(func() {
		s.CancelCheckAll()

		// 收集当前任务并发送取消信号
		s.taskMu.Lock()
		handles := make([]*install.TaskHandle, 0, len(s.taskByID))
		for _, ref := range s.taskByID {
			if ref != nil && ref.handle != nil {
				handles = append(handles, ref.handle)
			}
		}
		s.taskMu.Unlock()
		for _, h := range handles {
			_ = h.Cancel() // swap 临界区 h.Cancel 内部会拒绝，保证安全
		}

		deadline := time.Now().Add(timeout)
		if timeout <= 0 {
			deadline = time.Now().Add(8 * time.Second)
		}
		for time.Now().Before(deadline) {
			left := s.TaskSnapshots()
			if len(left) == 0 {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		// 若还有 swap 临界区任务，最多额外等待 5 秒让它完成或回滚
		swapDeadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(swapDeadline) {
			left := s.TaskSnapshots()
			if len(left) == 0 {
				break
			}
			anySwap := false
			for _, t := range left {
				if t.Stage == domain.StageSwap || !t.CanCancel {
					anySwap = true
				}
			}
			if !anySwap {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}

		s.mu.Lock()
		mon := s.monitor
		s.monitor = nil
		s.mu.Unlock()
		if mon != nil {
			mon.Stop()
		}
		s.netMu.RLock()
		sc := s.net
		s.netMu.RUnlock()
		if sc != nil {
			sc.CloseIdle()
		}
		// 清理带归属标记的 %TEMP%\ghstash-extract-* 残留（正在使用的目录因被占用或句柄打开不会被误删）
		_, _ = extract.CleanupStaleExtractDirs()
		if s.flog != nil {
			s.flog.LogApp("INFO", "GhStash 正常退出：完成关窗清理与临时目录检查")
			s.flog.Close()
		}
	})
}

// ---- 任务卡片视图包装 ----

type TaskCardInfo struct {
	TaskID     string
	AppID      string
	AppName    string
	Kind       string
	KindLabel  string
	Status     string // install.TaskStatus* 原值字符串（queued / running / waiting_user）
	WaitKind   string // root / process / dir_conflict / payload / arm64_fallback
	Stage      string
	StageIndex int // 0 下载 1 校验 2 解包 3 确认/替换
	CanCancel  bool
	Percent    int // -1 表示不定进度
	BytesDone  int64
	BytesTotal int64
	SpeedBPS   float64
	Message    string
	Title      string // <软件名> · 更新 1.2.0 → 1.2.1
	StatusText string // 执行中 / 排队中 / 等待确认根目录 / 等待关闭程序 ...
	TargetDir  string
	LogText    string
}

func (s *Service) ActiveTaskCards() []TaskCardInfo {
	snaps := s.TaskSnapshots()
	views := s.SnapshotApps()
	byID := make(map[string]AppViewItem, len(views))
	for _, v := range views {
		byID[v.ID] = v
	}
	out := make([]TaskCardInfo, 0, len(snaps))
	for _, t := range snaps {
		v := byID[t.AppID]
		c := TaskCardInfo{
			TaskID: t.TaskID, AppID: t.AppID, AppName: v.Name, Kind: t.Kind,
			Status: t.Status, WaitKind: t.WaitKind, Stage: t.Stage, CanCancel: t.CanCancel,
			Percent: -1, BytesDone: 0, BytesTotal: 0, SpeedBPS: 0, Message: t.Message,
			TargetDir: v.InstallDir, LogText: s.TaskLogTail(t.TaskID),
		}
		c.KindLabel = actionLabelCN(t.Kind)
		switch t.Kind {
		case "install":
			c.Title = fmt.Sprintf("%s · 安装 %s", v.Name, orDash(v.LatestVersion))
		case "update":
			c.Title = fmt.Sprintf("%s · 更新 %s → %s", v.Name, v.CurVersion, orDash(v.LatestVersion))
		default:
			c.Title = fmt.Sprintf("%s · %s", v.Name, c.KindLabel)
		}
		switch t.Status {
		case install.TaskStatusQueued:
			c.StatusText = "排队中"
			c.Percent = -1
			c.Message = "等待空闲安装并发名额…"
		case install.TaskStatusWaiting:
			switch t.WaitKind {
			case install.WaitKindRoot:
				c.StatusText = "等待确认根目录"
			case install.WaitKindProcess:
				c.StatusText = "等待关闭程序"
			case install.WaitKindConflict:
				c.StatusText = "等待处理目录冲突"
			default:
				c.StatusText = "等待确认组件"
			}
		default:
			c.StatusText = "执行中"
		}

		if p, ok := s.ProgressForTask(t.TaskID); ok {
			c.BytesDone = p.BytesDone
			c.BytesTotal = p.BytesTotal
			c.SpeedBPS = p.SpeedBPS
			if p.Message != "" {
				c.Message = p.Message
			}
		}
		switch t.Stage {
		case domain.StagePrecheck, domain.StageDownload, "queued":
			c.StageIndex = 0
			if t.Stage == domain.StageDownload {
				if p, ok := s.ProgressForTask(t.TaskID); ok && p.Percent >= 0 && p.BytesTotal > 0 {
					c.Percent = p.Percent
				} else if t.Percent > 0 {
					c.Percent = t.Percent
				}
			}
		case "verify", "verify_install":
			c.StageIndex = 1
		case domain.StageExtract:
			c.StageIndex = 2
		default: // stage_build / resolve_root / swap
			c.StageIndex = 3
		}
		if t.Status == install.TaskStatusWaiting {
			c.Percent = -1 // 等待态由 UI 画整条黄色静态进度条
		} else if t.Stage != domain.StageDownload || c.BytesTotal <= 0 {
			if t.Stage != domain.StageDownload {
				c.Percent = -1 // 解压/替换阶段不伪造百分比（显示不定进度条）
			}
		}
		out = append(out, c)
	}
	return out
}

func actionLabelCN(action string) string {
	switch action {
	case "install":
		return "安装"
	case "update":
		return "更新"
	case "reinstall":
		return "重新安装"
	case "rollback":
		return "回滚"
	case "uninstall":
		return "卸载"
	case "remove_entry":
		return "移除条目"
	case "check":
		return "检查更新"
	case "move":
		return "迁移目录"
	default:
		return action
	}
}

func HistoryActionLabel(action string) string { return actionLabelCN(action) }

// HistoryFiltered 读取历史记录并按 UI 下拉筛选：all（全部）、fail（仅失败与取消）、change（仅安装更新等变更，排除 check）。
func (s *Service) HistoryFiltered(kind string) []domain.HistoryEntry {
	all, err := s.st.RecentHistory(200, "")
	if err != nil {
		return nil
	}
	out := make([]domain.HistoryEntry, 0, len(all))
	for _, h := range all {
		switch kind {
		case "fail":
			if h.Result == "ok" {
				continue
			}
		case "change":
			if h.Action == "check" {
				continue
			}
		}
		out = append(out, h)
	}
	return out
}

// ---- 解包工具视图包装 ----

type ToolStatusView struct {
	ID             string // 7z / innounp / dark
	Name           string
	RequiredLabel  string
	Role           string
	Ready          bool
	Found          bool
	ExePath        string
	SourceLabel    string
	ManualOverride string // 当前 config.toml 中的手动覆盖值
	Version        string
	CapSummary     string
	FormatsText    string
	Problem        string
	CheckedAtText  string
}

func (s *Service) ToolStatusViews() []ToolStatusView {
	list := s.tools.All()
	byID := make(map[string]tools.ToolStatus, len(list))
	for _, t := range list {
		byID[t.ID] = t
	}
	tcfg := s.CurrentSettings().Tools
	defs := []struct {
		id, name, req, role, manual string
	}{
		{tools.ID7z, "7z（7-Zip）", "核心必需", "zip / 7z / NSIS / MSI 解包与格式识别", tcfg.SevenZip},
		{tools.IDInnoUnp, "innounp", "Inno 包需要", "Inno Setup 安装包解包（不运行安装器）", tcfg.Innounp},
		{tools.IDDark, "dark（WiX）", "WiX 包需要", "WiX Burn Bundle 解包（可选补充）", tcfg.Dark},
	}
	out := make([]ToolStatusView, 0, len(defs))
	for _, d := range defs {
		t := byID[d.id]
		v := ToolStatusView{
			ID: d.id, Name: d.name, RequiredLabel: d.req, Role: d.role,
			Ready: t.Ready, Found: t.Found, ExePath: t.ExePath, ManualOverride: d.manual,
			SourceLabel: t.SourceLabel(), Version: t.Version, CapSummary: t.CapSummary,
			FormatsText: strings.Join(t.Formats, " / "), Problem: t.Problem,
		}
		if v.SourceLabel == "" && !t.Found {
			v.SourceLabel = "未找到（自动搜索未命中）"
		}
		if !t.CheckedAt.IsZero() {
			v.CheckedAtText = t.CheckedAt.Local().Format("15:04:05")
		}
		out = append(out, v)
	}
	return out
}

// ---- 存储信息 ----

type StorageInfo struct {
	DataDir       string
	ConfigSize    int64
	AppsSize      int64
	StateSize     int64
	BaselineCount int
	BaselineBytes int64
	CacheBytes    int64
	ConfigPath    string
	AppsPath      string
}

func fileSizeOf(p string) int64 {
	if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
		return fi.Size()
	}
	return 0
}

func dirFilesSize(dir string) (n int, sz int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if fi, ierr := e.Info(); ierr == nil {
			n++
			sz += fi.Size()
		}
	}
	return n, sz
}

func (s *Service) StorageSummary() StorageInfo {
	info := StorageInfo{
		DataDir: s.dataDir, ConfigPath: s.cfg.ConfigPath(), AppsPath: s.cfg.AppsPath(),
		ConfigSize: fileSizeOf(s.cfg.ConfigPath()),
		AppsSize:   fileSizeOf(s.cfg.AppsPath()),
		StateSize:  fileSizeOf(filepath.Join(s.st.StateDir(), "state.json")),
	}
	stDir := s.st.StateDir()
	info.BaselineCount, info.BaselineBytes = dirFilesSize(filepath.Join(stDir, "baselines"))
	_, r1 := dirFilesSize(filepath.Join(stDir, "releases"))
	_, r2 := dirFilesSize(filepath.Join(stDir, "release-notes"))
	info.CacheBytes = r1 + r2
	return info
}

// ---- 卸载 / 回滚预览 ----

type UninstallItemView struct {
	Kind  string
	Label string
	Path  string
	Size  string
	Bytes int64
}

type UninstallPreview struct {
	AppID              string
	AppName            string
	Items              []UninstallItemView
	TotalBytes         int64
	TotalLabel         string
	LargeVolumeWarning string
	Warnings           []string
}

func (s *Service) PreviewUninstall(appID string) (UninstallPreview, error) {
	a, ok := s.AppByID(appID)
	if !ok {
		return UninstallPreview{}, errors.New("软件条目不存在")
	}
	stData, _ := s.st.Get()
	ins := stData.Installs[appID]
	p := install.BuildUninstallPlan(a, ins, install.ShortcutDirs{})
	out := UninstallPreview{
		AppID: appID, AppName: a.Name, TotalBytes: p.TotalBytes, TotalLabel: FormatByteSize(p.TotalBytes),
		LargeVolumeWarning: p.LargeVolumeWarning, Warnings: append([]string(nil), p.Warnings...),
	}
	for _, it := range p.Items {
		label := map[string]string{"install_dir": "安装目录", "backup": "同级隐藏备份", "shortcut": "快捷方式（本工具创建）"}[it.Kind]
		if it.Kind == "shortcut" {
			low := strings.ToLower(it.Path)
			if strings.Contains(low, `\start menu\`) || strings.Contains(low, `/start menu/`) {
				label = "开始菜单快捷方式（本工具创建）"
			} else {
				label = "桌面快捷方式（本工具创建）"
			}
		}
		out.Items = append(out.Items, UninstallItemView{Kind: it.Kind, Label: label, Path: it.Path, Size: FormatByteSize(it.SizeBytes), Bytes: it.SizeBytes})
	}
	return out, nil
}

type RollbackPreview struct {
	AppID       string
	AppName     string
	CurTag      string
	BackupTag   string
	BackupDir   string
	BackupSize  string
	HasBackup   bool
	Unavailable string
}

func (s *Service) PreviewRollback(appID string) (RollbackPreview, error) {
	a, ok := s.AppByID(appID)
	if !ok {
		return RollbackPreview{}, errors.New("软件条目不存在")
	}
	stData, _ := s.st.Get()
	ins := stData.Installs[appID]
	out := RollbackPreview{
		AppID: appID, AppName: a.Name, CurTag: firstNonEmptyStr(ins.InstalledTag, "—"),
		BackupTag: firstNonEmptyStr(ins.BackupTag, "上一版"), BackupDir: ins.LastBackupDir,
	}
	if strings.TrimSpace(ins.LastBackupDir) == "" || strings.TrimSpace(ins.BackupTag) == "" {
		out.Unavailable = "当前没有可回滚的上一版本备份记录。"
	} else if !isDirExists(ins.LastBackupDir) {
		out.Unavailable = "上一版本备份目录已不在磁盘上（可能已被清理）：" + ins.LastBackupDir
	} else {
		out.HasBackup = true
		out.BackupSize = FormatByteSize(dirSizeLocal(ins.LastBackupDir))
	}
	return out, nil
}

// ---- 错误建议文案（§12.2） ----

func AdviceForCode(code string) string {
	switch code {
	case domain.ErrRepoURLInvalid:
		return "检查仓库地址是否为 github.com 的公开仓库（支持完整链接或 owner/repo）。"
	case domain.ErrRepoNotFound:
		return "确认仓库是否存在且为公开仓库；若是私有仓库，本工具只支持公开仓库。"
	case domain.ErrProxyTimeout, domain.ErrNetworkUnreachable:
		return "检查代理客户端是否在运行，或到「设置 → 网络与 GitHub」点击「测试连接」。"
	case domain.ErrTLSCert:
		return "系统时间或代理证书拦截导致 HTTPS 证书校验失败，请检查系统时间；如公司网关做 SSL 审查，请配置根证书或改用直连测试。"
	case domain.ErrRateLimit, domain.ErrSecondaryRateLimit:
		return "匿名 API 额度已用尽或触发二级限流，请稍后再试，或在「设置 → 网络与 GitHub」配置 GitHub Token（额度提升至 5000 次/小时）。"
	case domain.ErrNoRelease:
		return "该仓库尚未发布正式 Release；如果作者只发预览版，可在「编辑软件 → 高级选项」开启「包含预览版」。"
	case domain.ErrOnlyPrerelease:
		return "该仓库目前只有预览版（预发布）Release，可在「编辑软件 → 高级选项」开启「包含预览版」。"
	case domain.ErrNoAsset, domain.ErrAssetAmbiguous:
		return "到「编辑软件 → 高级选项」调整包类型优先级或附加包含/排除关键词，先点「测试匹配」预览确认唯一命中。"
	case domain.ErrAssetDigestMismatch:
		return "下载文件与 GitHub 摘要校验不符（可能网络传输损坏或文件被作者替换），请直接重试；旧版本未被改动。"
	case domain.ErrDiskSpace:
		return "安装目标所在磁盘可用空间不足，请清理磁盘空间或在「编辑软件」中更换上级位置。"
	case domain.ErrPermissionDenied:
		return "目标目录或文件无写入权限（或正被资源管理器、杀毒软件占用），请更换到有权限的目录。"
	case domain.ErrExtractorMissing:
		return "在「设置 → 解包工具」中指定 7z.exe（需同目录含 7z.dll 且支持 Nsis），或自行安装 7-Zip 后点击「重新检测」。"
	case domain.ErrEncryptedArchive:
		return "安装包带密码加密，工具不会尝试破解或交互输入密码，无法自动安装。"
	case domain.ErrExtractTimeout, domain.ErrExtractFailed:
		return "外部解包器执行失败或超时，可展开下方日志查看具体错误，或换用其他解包器后重试。"
	case domain.ErrUnsafeArchive:
		return "解包产物包含路径逃逸、重解析点链接或超长路径等风险项，已中止写入，保护现有安装目录未改动。"
	case domain.ErrTargetDirNonEmpty:
		return "目标文件夹非空且不属于本工具管理，请在弹窗中选择「备份该目录后安装」或更换安装位置。"
	case domain.ErrAppRunning, domain.ErrDirLocked:
		return "安装目录内有程序正在运行或文件被占用，请正常退出软件后点击「重新检测并继续」。"
	case domain.ErrInstallDriveOffline:
		return "安装目录所在盘符当前不可访问（如移动硬盘未连接），请连接磁盘后重试。"
	case domain.ErrUnsupportedVolume:
		return "不支持网络共享盘（UNC）作为安装位置，请选择本地 NTFS/ReFS 磁盘目录。"
	case domain.ErrConfigConflict:
		return "磁盘上的配置文件在你编辑期间被外部修改过。可选择「合并并保存」保留外部无关改动，或「重新加载外部版本」。"
	case domain.ErrConfigParse:
		return "配置文件格式有语法错误，当前仍使用内存中最后一次有效配置运行。请修正文件保存后会自动重载。"
	case domain.ErrUninstallPartial:
		return "部分文件未能移入回收站（可能被占用），列表条目已保留，可关闭占用程序后重试卸载。"
	case domain.ErrRecycleFailed:
		return "调用 Windows 回收站失败，本地文件未被强行删除；可检查磁盘状态后重试。"
	default:
		return "可点击「复制诊断信息（已脱敏）」保留现场信息，或查看下方日志尾部了解详细原因。"
	}
}

func FormatByteSize(b int64) string {
	if b < 0 {
		return "—"
	}
	const kb = 1024.0
	switch {
	case b < 1024:
		return fmt.Sprintf("%d B", b)
	case float64(b) < kb*kb:
		return fmt.Sprintf("%.1f KB", float64(b)/kb)
	case float64(b) < kb*kb*kb:
		return fmt.Sprintf("%.1f MB", float64(b)/(kb*kb))
	default:
		return fmt.Sprintf("%.2f GB", float64(b)/(kb*kb*kb))
	}
}

// ---- Release 说明弹窗数据 ----

type ReleaseInfoView struct {
	AppID       string
	AppName     string
	RepoLabel   string
	Tag         string
	PublishedAt string
	Prerelease  bool
	Body        string
	BodyLoaded  bool
	LatestURL   string
	HasUpdate   bool
	Error       string
}

func (s *Service) ReleaseInfoForApp(appID string) ReleaseInfoView {
	v, ok := s.AppViewByID(appID)
	out := ReleaseInfoView{AppID: appID, AppName: v.Name, RepoLabel: v.RepoOwnerName, Tag: firstNonEmptyStr(v.LatestVersion, "—"), HasUpdate: v.StatusKey == VSUpdate}
	if !ok {
		out.Error = "未找到该软件条目"
		return out
	}
	stData, _ := s.st.Get()
	chk := stData.Checks[appID]
	out.LatestURL = chk.LatestHTMLURL
	if out.LatestURL == "" {
		out.LatestURL = v.RepoFullURL + "/releases"
	}
	if rels, err := s.st.LoadReleaseList(appID); err == nil {
		for _, r := range rels {
			if r.TagName == chk.LatestTag {
				out.Prerelease = r.Prerelease
				if r.PublishedAt != nil {
					out.PublishedAt = *r.PublishedAt
				}
				if r.HTMLURL != "" {
					out.LatestURL = r.HTMLURL
				}
				break
			}
		}
	}
	if body, err := s.ReleaseNotesForApp(appID); err == nil && strings.TrimSpace(body) != "" {
		out.Body = body
		out.BodyLoaded = true
	} else {
		out.Body = "（尚未缓存该版本的 Release 说明正文。点击「检查更新」获取最新 Release 信息后会自动缓存正文。）"
	}
	return out
}

// OpenExternalURL 在系统浏览器中打开 http/https 外链（Markdown 链接点击，app.OpenURL 内部已限制协议白名单）。
func (s *Service) OpenExternalURL(u string) error {
	return s.openURL(u)
}

func (s *Service) OpenReleasePage(appID string) error {
	info := s.ReleaseInfoForApp(appID)
	if strings.TrimSpace(info.LatestURL) == "" {
		return s.OpenRepoURL(appID)
	}
	if err := s.openURL(info.LatestURL); err != nil {
		return domain.NewAppError(domain.ErrNetworkUnreachable, "open_url", "打开浏览器失败："+err.Error(), err)
	}
	return nil
}

// ---- 一键检查异步包装 ----

func (s *Service) CheckAppAsync(appID string, manual bool) {
	go func() { _ = s.CheckApp(context.Background(), appID, manual) }()
}

func (s *Service) RunCheckAllAsync(manual bool) {
	go func() { _, _ = s.RunCheckAll(manual) }()
}

// ---- 候选资源详情文本（供 `查看候选资源详情` 弹窗展示） ----

func (s *Service) CandidateDetailText(appID string) string {
	stData, _ := s.st.Get()
	chk := stData.Checks[appID]
	var lines []string
	lines = append(lines, "当前状态："+chk.CheckState)
	if chk.CheckErrorCode != "" {
		lines = append(lines, "错误码："+chk.CheckErrorCode)
	}
	if chk.CheckErrorMessage != "" {
		lines = append(lines, "错误详情："+chk.CheckErrorMessage)
	}
	if chk.SelectedAsset != nil {
		lines = append(lines, fmt.Sprintf("已选中附件：%s（%s）", chk.SelectedAsset.Name, FormatByteSize(chk.SelectedAsset.Size)))
	}
	if len(chk.CandidateAssets) > 0 {
		lines = append(lines, "", "候选附件列表：")
		for i, c := range chk.CandidateAssets {
			if i >= 20 {
				break
			}
			digestMark := "仅大小校验"
			if strings.TrimSpace(c.Digest) != "" {
				digestMark = "带 SHA-256 摘要"
			}
			lines = append(lines, fmt.Sprintf("  • %s（%s，%s）", c.Name, FormatByteSize(c.Size), digestMark))
		}
	} else {
		lines = append(lines, "", "暂无缓存的候选附件列表，可点「检查更新」或「测试匹配」拉取。")
	}
	return strings.Join(lines, "\n")
}

// ---- 等待会话视图包装（供根目录树、运行占用、非空目录、内层载荷弹窗使用） ----

type ProcessItemView struct {
	Name string
	PID  uint32
	Path string
}

type PayloadOptionView struct {
	RelPath        string
	Name           string
	SizeText       string
	IsRuntimeSetup bool
}

type TopEntryView struct {
	Name  string
	IsDir bool
}

type SessionInfoView struct {
	AppID     string
	AppName   string
	RepoLabel string
	TaskID    string
	Kind      string // root / process / dir_conflict / payload / arm64_fallback
	Message   string
	TargetDir string

	// root
	RootC            string // 逻辑根绝对路径（树懒加载的根目录）
	PkgTitle         string
	NeedRootReason   string
	SuggestedRel     string
	SuggestedIgnores []string
	IgnoreNotes      []string
	PayloadRule      string
	LaunchFile       string
	TopEntries       []TopEntryView // 预读的 L1/逻辑根顶层项（供顶层忽略勾选列表）

	// process
	Processes []ProcessItemView

	// payload / arm64
	Candidates     []PayloadOptionView
	PayloadReason  string
	Arm64X64Detail string

	// dir_conflict
	NonEmptyDir      string
	NonEmptySummary  string
	NonEmptyChildren []string
}

func (s *Service) SessionInfoForApp(appID string) (SessionInfoView, bool) {
	ws, ok := s.WaitingSessionForApp(appID)
	if !ok {
		return SessionInfoView{}, false
	}
	v, _ := s.AppViewByID(appID)
	out := SessionInfoView{
		AppID: ws.AppID, AppName: v.Name, RepoLabel: v.RepoOwnerName, TaskID: ws.TaskID, Kind: ws.Kind, Message: ws.Message,
		TargetDir: v.InstallDir,
	}
	switch ws.Kind {
	case SessionKindRoot:
		if ws.RootResult != nil {
			r := ws.RootResult
			out.RootC = r.LogicalRoot
			out.PkgTitle = r.BannerTitle
			out.NeedRootReason = r.NeedRootReason
			rel := r.SuggestedRel
			if strings.TrimSpace(rel) == "" || rel == "." {
				rel = "."
			}
			out.SuggestedRel = rel
			out.SuggestedIgnores = append([]string(nil), r.SuggestedIgnores...)
			out.IgnoreNotes = append([]string(nil), r.IgnoreNotes...)
			out.PayloadRule = r.PayloadRuleSuggested
			out.LaunchFile = r.LaunchFile
			out.TopEntries = listTopEntriesOf(r.LogicalRoot)
		}
	case SessionKindProcess:
		for _, p := range ws.Processes {
			nm := p.Name
			if nm == "" {
				nm = filepath.Base(p.ExePath)
			}
			out.Processes = append(out.Processes, ProcessItemView{Name: nm, PID: p.PID, Path: p.ExePath})
		}
	case SessionKindPayload, SessionKindArm64X64:
		out.PayloadReason = ws.Message
		for _, c := range ws.Candidates {
			out.Candidates = append(out.Candidates, PayloadOptionView{
				RelPath: c.RelPath, Name: c.Name, SizeText: FormatByteSize(c.Size), IsRuntimeSetup: c.IsRuntimeSetup,
			})
		}
		if ws.Kind == SessionKindArm64X64 {
			out.Arm64X64Detail = ws.Message
			if out.Arm64X64Detail == "" {
				out.Arm64X64Detail = "未找到精确匹配当前架构的内层包，找到 x64 版本。Windows on ARM 可通过内置兼容层运行大部分 x64 桌面软件；是否使用 x64 载荷继续安装？"
			}
		}
	case SessionKindDirConf:
		ne := ws.NonEmpty
		out.NonEmptyDir = ne.Dir
		out.NonEmptySummary = fmt.Sprintf("共 %d 个子项（%d 个文件、%d 个文件夹）", ne.FileCount+ne.DirCount, ne.FileCount, ne.DirCount)
		if ne.Truncated {
			out.NonEmptySummary += "（统计已限时截断）"
		}
		out.NonEmptyChildren = append([]string(nil), ne.TopChildren...)
	}
	return out, true
}

func listTopEntriesOf(rootDir string) []TopEntryView {
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return nil
	}
	var out []TopEntryView
	for _, e := range entries {
		out = append(out, TopEntryView{Name: e.Name(), IsDir: e.IsDir()})
	}
	return out
}

// ---- 根目录确认树懒加载与映射预览（纯只读，绝不写目标目录） ----

type TreeChildInfo struct {
	Name       string
	Rel        string // 相对 LogicalRoot 的 '/' 路径；总根为 "."
	HasSubdirs bool
	ItemCount  int // 直接文件数（非子目录项数，供行尾 "N 项" 展示文件量）
	ExeCount   int // 直接有效主程序候选 .exe 数
}

func (s *Service) ListTreeChildren(rootC, rel string) ([]TreeChildInfo, error) {
	cleanRel := normalizeRelInput(rel)
	absDir := rootC
	if cleanRel != "." {
		absDir = filepath.Join(rootC, filepath.FromSlash(cleanRel))
	}
	if !domain.IsPathWithinOrEqual(absDir, rootC) {
		return nil, errors.New("目录路径越出解包逻辑根")
	}
	entries, err := os.ReadDir(absDir) // os.ReadDir 已按文件名排序
	if err != nil {
		return nil, err
	}
	out := make([]TreeChildInfo, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		childAbs := filepath.Join(absDir, e.Name())
		childRel := e.Name()
		if cleanRel != "." {
			childRel = cleanRel + "/" + e.Name()
		}
		// 只读一层统计子目录与直接文件量（忽略访问被拒的深层目录）
		subEntries, rerr := os.ReadDir(childAbs)
		hasSub, itemCnt, exeCnt := false, 0, 0
		if rerr == nil {
			for _, se := range subEntries {
				if se.IsDir() {
					hasSub = true
				} else {
					itemCnt++
					low := strings.ToLower(se.Name())
					if strings.HasSuffix(low, ".exe") && !extract.IsUninstallerName(se.Name()) && !extract.IsRuntimeInstallerName(se.Name()) {
						exeCnt++
					}
				}
			}
		}
		out = append(out, TreeChildInfo{Name: e.Name(), Rel: filepath.ToSlash(childRel), HasSubdirs: hasSub, ItemCount: itemCnt, ExeCount: exeCnt})
	}
	return out, nil
}

type RootFileInfo struct {
	Name     string
	SizeText string
	Size     int64
	Kind     string // main / uninstall / webview2 / dll / data
	KindText string
}

type RootPreview struct {
	SelectedRel   string // 归一化后的 '/' 相对路径，总根为 "."
	OK            bool
	MainExe       string
	ValidExeCount int
	TopLevelItems []string // 映射落地后的顶层项（目录带 \ 后缀）
	Files         []RootFileInfo
	TotalMB       float64
	RootPattern   string
	ActiveIgnores int
	PayloadRule   string
	TargetDir     string
	Warnings      []string
	ErrMessage    string
}

func normalizeRelInput(rel string) string {
	s := strings.TrimSpace(strings.ReplaceAll(rel, `\`, "/"))
	s = strings.Trim(s, "/")
	if s == "" || s == "." {
		return "."
	}
	return s
}

func (s *Service) ComputeRootSelectionPreview(ctx context.Context, rootC, selectedRel string, topIgnores []string, launchFile, appName, repoName, payloadRule, targetDir string) RootPreview {
	normRel := normalizeRelInput(selectedRel)
	v, err := extract.ValidateMappedSelection(ctx, rootC, normRel, topIgnores, launchFile, appName, repoName)
	out := RootPreview{
		SelectedRel: normRel, OK: v.OK, MainExe: v.MainExe, ValidExeCount: v.ValidExeCount,
		TopLevelItems: append([]string(nil), v.TopLevelItems...),
		RootPattern:   extract.ToRootPattern(normRel),
		PayloadRule:   payloadRule, TargetDir: targetDir, Warnings: append([]string(nil), v.Warnings...),
	}
	if normRel != "." {
		out.ActiveIgnores = 0
	} else {
		for _, ig := range topIgnores {
			if strings.TrimSpace(ig) != "" {
				out.ActiveIgnores++
			}
		}
	}
	if err != nil {
		out.ErrMessage = domain.AsAppError(err, domain.ErrPermissionDenied, "preview").Message
		out.OK = false
		return out
	}

	// 读取选中目录的直接文件列表用于右侧文件预览（一层，非递归）
	srcDir := v.SrcDir
	entries, rerr := os.ReadDir(srcDir)
	if rerr == nil {
		var total int64
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			fi, ierr := e.Info()
			var sz int64
			if ierr == nil {
				sz = fi.Size()
			}
			f := RootFileInfo{Name: e.Name(), Size: sz, SizeText: FormatByteSize(sz), Kind: "data", KindText: "文件"}
			low := strings.ToLower(e.Name())
			switch {
			case extract.IsUninstallerName(e.Name()):
				f.Kind, f.KindText = "uninstall", "卸载程序"
			case extract.IsRuntimeInstallerName(e.Name()) || strings.Contains(low, "webview2"):
				f.Kind, f.KindText = "webview2", "运行库安装器"
			case strings.HasSuffix(low, ".dll"):
				f.Kind, f.KindText = "dll", "动态库"
			case strings.HasSuffix(low, ".exe"):
				f.Kind, f.KindText = "main", "主程序候选"
			}
			out.Files = append(out.Files, f)
			total += sz
		}
		// 主程序候选排前面，其余按名称排（保持稳定易读）
		sort.SliceStable(out.Files, func(i, j int) bool {
			rank := func(k string) int {
				switch k {
				case "main":
					return 0
				case "dll":
					return 1
				case "uninstall":
					return 3
				case "webview2":
					return 4
				default:
					return 2
				}
			}
			ri, rj := rank(out.Files[i].Kind), rank(out.Files[j].Kind)
			if ri != rj {
				return ri < rj
			}
			return strings.ToLower(out.Files[i].Name) < strings.ToLower(out.Files[j].Name)
		})
		out.TotalMB = float64(total) / (1024.0 * 1024.0)
	}
	// 若顶层有多个主程序候选但 MainExe 为空，ValidateMappedSelection 的 MainExe 逻辑已给推断结果；
	// 若 launchFile 覆盖导致文件不在当前目录但有效，以 v.MainExe 为准。
	return out
}

// ---- 目录选择对话框辅助（UI 通过 app.OpenDirectory 得到目录后仅回填表单，由服务统一校验） ----

// ValidateTargetRootInput 校验表单中的上级目录输入（本地盘符绝对路径，不能是盘根）。
func ValidateTargetRootInput(raw string) (string, error) {
	root := strings.TrimSpace(domain.ExpandEnvString(raw))
	if root == "" {
		return "", errors.New("上级位置不能为空")
	}
	if !filepath.IsAbs(root) {
		return "", errors.New("上级位置必须是盘符绝对路径（例如 D:\\Apps）。")
	}
	vol := filepath.VolumeName(root)
	clean := filepath.Clean(root)
	if strings.EqualFold(clean, vol+`\`) || strings.EqualFold(clean, vol+`/`) {
		return "", errors.New("为避免误装到盘根目录，请选择具体的上级文件夹（例如 D:\\Apps）。")
	}
	return root, nil
}
