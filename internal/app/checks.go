package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/qingyu910/ghstash/internal/config"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/github"
	"github.com/qingyu910/ghstash/internal/install"
)

// CheckAllSnapshot 批量检查进度快照。
type CheckAllSnapshot struct {
	Running bool
	Done    int
	Total   int
}

func (s *Service) CheckAllStatus() CheckAllSnapshot {
	s.chkMu.Lock()
	defer s.chkMu.Unlock()
	return CheckAllSnapshot{Running: s.chkRunning, Done: s.chkDone, Total: s.chkTotal}
}

// CheckApp 同步检查单个软件更新（只检查不下载；调用方在后台 worker goroutine 执行，检查并发池用它包层）。
func (s *Service) CheckApp(ctx context.Context, appID string, manual bool) error {
	apps := s.cfg.Apps()
	var app *domain.AppEntry
	for i := range apps {
		if apps[i].ID == appID {
			app = &apps[i]
			break
		}
	}
	if app == nil {
		return domain.NewAppError(domain.ErrRepoNotFound, "check_release", "软件条目不存在", nil)
	}

	stData, _ := s.st.Get()
	prevChk := stData.Checks[appID]
	ins, hasIns := stData.Installs[appID]
	prevRels, _ := s.st.LoadReleaseList(appID)

	gh := s.ghClient()
	if gh == nil {
		return domain.NewAppError(domain.ErrNetworkUnreachable, "check_release", "网络客户端尚未就绪，请稍后重试", nil)
	}
	out, err := gh.CheckRelease(ctx, *app, github.CheckOptions{
		Settings:          s.CurrentSettings(),
		PrevCheck:         prevChk,
		PrevReleases:      prevRels,
		PrevInstall:       map[bool]*domain.InstallState{true: &ins, false: nil}[hasIns],
		PreviousAssetName: ins.InstalledAssetName,
	})
	if ctx.Err() != nil {
		return context.Canceled
	}

	if out != nil {
		chk := out.Check
		if body, _, berr := s.st.SaveReleaseBody(appID, releaseBodyOf(out)); berr == nil {
			chk.BodyCacheFile = body
			chk.BodyCacheBytes = len(releaseBodyOf(out))
		}
		if len(out.Releases) > 0 {
			_ = s.st.SaveReleaseList(appID, out.Releases)
		}
		// 若安装记录存在，状态已在 CheckRelease 内按 HasUpdate 计算好；这里再兜底重算一次防旧 check_state 残留
		if out.Match != nil && out.Match.Selected != nil && (hasIns && ins.InstalledDir != "" && isDirExists(ins.InstalledDir)) {
			if hasU, _ := domain.HasUpdate(ins, chk); hasU {
				chk.CheckState = domain.StUpdateAvailable
			} else {
				chk.CheckState = domain.StUpToDate
			}
		}
		_ = s.st.PutCheck(appID, chk)
	}

	if err != nil {
		ae := domain.AsAppError(err, domain.ErrNetworkUnreachable, "check_release")
		// 手动检查失败写一条历史（自动检查失败只更新列表徽章，保持历史页干净，§11.1 页面 2 规则）
		if manual {
			_ = s.st.AddHistory(domain.HistoryEntry{
				AppID: appID, AppName: app.Name, Action: "check", Result: "fail",
				Message: ae.Message, ErrorCode: ae.Code, Stage: ae.Stage,
				Time: time.Now().Format(time.RFC3339),
			})
		}
		s.emit(ServiceEvent{Kind: EvCheckOneDone, AppID: appID, Level: map[bool]string{true: "info", false: "warning"}[manual], Message: ae.Message})
		return err
	}

	s.emit(ServiceEvent{Kind: EvCheckOneDone, AppID: appID, Level: "success", Message: "检查完成"})
	return nil
}

func releaseBodyOf(out *github.CheckOutcome) string {
	if out == nil || out.TargetRel == nil {
		return ""
	}
	return out.TargetRel.Body
}

// RunCheckAll 使用独立固定 3 并发检查池批量检查（不占用安装信号量），支持 CancelCheckAll 取消。
// 检查成功不写历史，手动触发（manual=true）时的失败写历史。
func (s *Service) RunCheckAll(manual bool) (int, error) {
	s.chkMu.Lock()
	if s.chkRunning {
		s.chkMu.Unlock()
		return 0, domain.NewAppError(domain.ErrTaskConflict, "check_all", "正在批量检查更新中，请稍候", nil)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.chkCancel = cancel
	apps := s.cfg.Apps()
	s.chkRunning = true
	s.chkDone = 0
	s.chkTotal = len(apps)
	s.chkMu.Unlock()

	s.emit(ServiceEvent{Kind: EvCheckAllStart, Extra: CheckAllSnapshot{Running: true, Total: len(apps)}})

	if len(apps) == 0 {
		s.finishCheckAll()
		return 0, nil
	}

	sem := make(chan struct{}, 3) // 独立检查池固定 3 并发（§10.1）
	var wg sync.WaitGroup
	for _, a := range apps {
		if ctx.Err() != nil {
			break
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			break
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(app domain.AppEntry) {
			defer wg.Done()
			defer func() { <-sem }()
			_ = s.CheckApp(ctx, app.ID, manual)
			s.chkMu.Lock()
			s.chkDone++
			done, total := s.chkDone, s.chkTotal
			s.chkMu.Unlock()
			s.emit(ServiceEvent{Kind: EvCheckAllProg, Extra: CheckAllSnapshot{Running: true, Done: done, Total: total}})
		}(a)
	}
	wg.Wait()

	canceled := ctx.Err() != nil
	s.finishCheckAll()
	s.chkMu.Lock()
	doneN, totalN := s.chkDone, s.chkTotal
	s.chkMu.Unlock()
	if s.flog != nil {
		lvl := map[bool]string{true: "WARN", false: "INFO"}[canceled]
		s.flog.LogApp(lvl, fmt.Sprintf("批量检查结束：完成 %d/%d 个条目，manual=%v，canceled=%v（只检查未下载）", doneN, totalN, manual, canceled))
	}
	if canceled {
		s.toast("info", "已取消批量检查", "已停止剩余仓库的更新检查")
	} else {
		s.toast("info", "批量检查完成", "已完成全部软件更新检查（只检查未下载）")
	}
	s.emit(ServiceEvent{Kind: EvCheckAllDone})
	return 0, nil
}

func (s *Service) finishCheckAll() {
	s.chkMu.Lock()
	s.chkRunning = false
	if s.chkCancel != nil {
		s.chkCancel()
		s.chkCancel = nil
	}
	s.chkMu.Unlock()
}

// CancelCheckAll 取消正在进行的批量检查。
func (s *Service) CancelCheckAll() {
	s.chkMu.Lock()
	cancel := s.chkCancel
	s.chkMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// CheckRateSummary 供顶栏网络状态胶囊显示配额与代理模式摘要。
func (s *Service) NetworkStatusLabel() (string, string) {
	st := s.CurrentSettings()
	proxyLabel := map[string]string{domain.ProxySystem: "跟随系统代理", domain.ProxyDirect: "直连", domain.ProxyCustom: "自定义代理"}[st.ProxyMode]
	if proxyLabel == "" {
		proxyLabel = st.ProxyMode
	}
	gh := s.ghClient()
	if gh == nil {
		return proxyLabel + " · 正在初始化网络…", "muted"
	}
	rate := gh.Rate()
	if rate.Limit <= 0 {
		return proxyLabel + " · 尚未检查 GitHub", "muted"
	}
	if rate.Remaining <= 0 {
		hhmm := "稍后"
		if !rate.Reset.IsZero() {
			hhmm = rate.Reset.Local().Format("15:04")
		}
		return fmt.Sprintf("API 限额已满 · %s 重置", hhmm), "warning"
	}
	return fmt.Sprintf("%s · GitHub 可用 · 额度 %d/%d", proxyLabel, rate.Remaining, rate.LimitOrDefault()), "success"
}

// ---- 添加 / 编辑软件表单 ----

// AppFormInput 添加/编辑软件对话框的可编辑输入。
type AppFormInput struct {
	ID                     string // 空表示新建
	Repo                   string
	Name                   string
	NameLocked             bool
	InstallRootOverride    string
	Arch                   string
	PackagePreference      string // "" 表示跟随全局
	IncludePrerelease      *bool  // nil 跟随全局
	CarryUserChanges       *bool  // nil 跟随全局
	Extractor              string
	IncludeKeywordsText    string
	ExcludeKeywordsText    string
	PreserveExtraPathsText string
	LaunchFile             string
	InjectPortableEnv      bool
	ShortcutStartMenu      bool
	ShortcutDesktop        bool
	Note                   string
	RootRule               *domain.RootRule // 编辑时保留已有规则（避免改关键词把根规则冲掉）
}

func AppFormFromEntry(a domain.AppEntry) AppFormInput {
	return AppFormInput{
		ID: a.ID, Repo: a.Repo, Name: a.Name, NameLocked: a.NameLocked,
		InstallRootOverride: a.InstallRootOverride, Arch: a.Arch,
		PackagePreference: a.PackagePreference, IncludePrerelease: a.IncludePrerelease,
		CarryUserChanges: a.CarryUserChanges, Extractor: a.Extractor,
		IncludeKeywordsText:    strings.Join(a.IncludeKeywords, ", "),
		ExcludeKeywordsText:    strings.Join(a.ExcludeKeywords, ", "),
		PreserveExtraPathsText: strings.Join(a.PreserveExtraPaths, ", "),
		LaunchFile:             a.LaunchFile, InjectPortableEnv: a.InjectPortableEnv, ShortcutStartMenu: a.ShortcutStartMenu, ShortcutDesktop: a.ShortcutDesktop,
		Note: a.Note, RootRule: a.RootRule,
	}
}

// BuildAppEntryFromForm 纯函数校验并构造 AppEntry（不写磁盘）：
// 检查 URL 规范化、目录名清理与保留字拒绝、arch/package_pref/extractor 合法值。
func BuildAppEntryFromForm(in AppFormInput, existing *domain.AppEntry) (domain.AppEntry, error) {
	_, _, canonical, err := github.ParseRepoInput(in.Repo)
	if err != nil {
		return domain.AppEntry{}, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		// 默认取仓库段名
		parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(canonical, "https://github.com/"), "/"), "/")
		name = parts[len(parts)-1]
	}
	if _, err := domain.SanitizeDirName(name); err != nil {
		return domain.AppEntry{}, err
	}

	now := time.Now().Format(time.RFC3339)
	out := domain.AppEntry{
		ID: in.ID, Name: name, NameLocked: in.NameLocked, Repo: canonical,
		InstallRootOverride: strings.TrimSpace(in.InstallRootOverride),
		Arch:                strings.TrimSpace(in.Arch), PackagePreference: strings.TrimSpace(in.PackagePreference),
		IncludePrerelease: in.IncludePrerelease, CarryUserChanges: in.CarryUserChanges,
		Extractor:          strings.TrimSpace(in.Extractor),
		IncludeKeywords:    splitCommaRules(in.IncludeKeywordsText),
		ExcludeKeywords:    splitCommaRules(in.ExcludeKeywordsText),
		PreserveExtraPaths: splitCommaRules(in.PreserveExtraPathsText),
		RootRule:           in.RootRule, LaunchFile: strings.TrimSpace(in.LaunchFile),
		InjectPortableEnv: in.InjectPortableEnv,
		ShortcutStartMenu: in.ShortcutStartMenu, ShortcutDesktop: in.ShortcutDesktop,
		Note: in.Note, UpdatedAt: now,
	}
	if out.Arch == "" {
		out.Arch = domain.ArchAuto
	}
	if out.Extractor == "" {
		out.Extractor = domain.ExtractorAuto
	}
	out = domain.NormalizeAppEntry(out)
	if out.EffectiveDirectExe() {
		// 单体 EXE 直通不解包，无需也不使用根目录规则
		out.RootRule = nil
		if _, lerr := directExeLaunchRel(out); lerr != nil {
			return domain.AppEntry{}, lerr
		}
	}
	if existing != nil {
		out.ID = existing.ID
		out.CreatedAt = existing.CreatedAt
		if in.RootRule == nil {
			out.RootRule = existing.RootRule // 普通模式之间编辑时保留已有根规则不被覆盖（切直通已在上方清空）
		}
	} else {
		out.ID = domain.NewUUIDv4()
		out.CreatedAt = now
	}
	if out.RootRule != nil {
		out.RootRule = cloneRootRule(out.RootRule)
	}
	return out, nil
}

func cloneRootRule(r *domain.RootRule) *domain.RootRule {
	if r == nil {
		return nil
	}
	cp := *r
	cp.TopIgnores = append([]string(nil), r.TopIgnores...)
	return &cp
}

// SaveAppFormOptions 保存条目冲突与移动设置。
type SaveAppFormOptions struct {
	BaseHash string // 表单打开时 apps.json 的 baseHash
	Merge    bool   // 外部冲突时用户选「合并并保存」
	// 若用户在改名三选一中选了「移动文件夹」，由服务先执行磁盘移动成功后才写 apps.json：
	MoveFolder bool
	MoveOldDir string
	MoveNewDir string
}

// SaveAppForm 保存添加或编辑的软件条目（写 apps.json 走原子写 + 冲突检测 + 按 id 合并）。
func (s *Service) SaveAppForm(ctx context.Context, in AppFormInput, opts SaveAppFormOptions) (domain.AppEntry, error) {
	existing, hasExisting := s.AppByID(in.ID)
	var exPtr *domain.AppEntry
	if hasExisting {
		exPtr = &existing
	}
	entry, err := BuildAppEntryFromForm(in, exPtr)
	if err != nil {
		return domain.AppEntry{}, err
	}

	current := s.cfg.Apps()
	for _, other := range current {
		if other.ID != entry.ID && strings.EqualFold(other.Name, entry.Name) {
			return domain.AppEntry{}, domain.NewAppError(domain.ErrRepoURLInvalid, "save_app",
				fmt.Sprintf("已存在同名软件「%s」，请换一个名称避免目录冲突。", other.Name), nil)
		}
	}
	next := make([]domain.AppEntry, len(current))
	copy(next, current)
	replaced := false
	for i := range next {
		if next[i].ID == entry.ID {
			next[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		next = append(next, entry)
	}
	if err := config.ValidateApps(next, s.CurrentSettings().DefaultInstallRoot); err != nil {
		return domain.AppEntry{}, err
	}

	// 若用户选了「移动文件夹」：先执行磁盘移动（成功后 MoveInstalledDirectory 已更新 state.installed_dir），失败则不保存名称修改
	if opts.MoveFolder && opts.MoveOldDir != "" && opts.MoveNewDir != "" {
		_, mErr := install.MoveInstalledDirectory(ctx, s.installEnv(), entry, install.MoveDirRequest{
			AppID: entry.ID, AppName: entry.Name, OldDir: opts.MoveOldDir, NewDir: opts.MoveNewDir,
			RepoApps: current,
		})
		if mErr != nil {
			return domain.AppEntry{}, mErr
		}
	}

	saveOpts := config.SaveAppsOptions{}
	if opts.Merge {
		saveOpts.Merge = true
		saveOpts.EditedApps = []domain.AppEntry{entry}
		if !replaced || !hasExisting {
			saveOpts.NewIDs = []string{entry.ID}
		}
		saveOpts.RestoreDeleted = hasExisting // 编辑现有条目被外部删除时恢复此条目（用户已在表单里确认保存）
	}

	baseHash := opts.BaseHash
	if baseHash == "" {
		baseHash = s.cfg.AppsBaseHash()
	}
	if _, err := s.cfg.SaveApps(ctx, next, baseHash, saveOpts); err != nil {
		return domain.AppEntry{}, err
	}

	// 同步已安装快捷方式开关（若该条目已安装且快捷方式勾选变化：后台轻量执行）
	stData, _ := s.st.Get()
	if ins, ok := stData.Installs[entry.ID]; ok && ins.InstalledDir != "" {
		mainExeRel := firstNonEmptyLocal(entry.LaunchFile, ins.InstalledMainExe)
		if mainExeRel != "" {
			exeAbs := filepath.Join(ins.InstalledDir, filepath.FromSlash(mainExeRel))
			if fileExistsAt(exeAbs) {
				go func(a domain.AppEntry, inst domain.InstallState, targetExe string) {
					newManaged, warns, _ := install.SyncShortcuts(a, inst.ManagedShortcuts, targetExe, install.ShortcutDirs{}, nil)
					inst.ManagedShortcuts = newManaged
					_ = s.st.PutInstall(a.ID, inst)
					if len(warns) > 0 {
						s.toast("warning", "快捷方式提示", strings.Join(warns, "；"))
					}
				}(entry, ins, exeAbs)
			}
		}
	}

	s.toast("success", "已保存", "软件条目「"+entry.Name+"」已保存")
	return entry, nil
}

func firstNonEmptyLocal(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// NeedsRenameDecision 判断已安装软件编辑后是否引起实际期望路径变化、需要弹改名三选一。
func (s *Service) NeedsRenameDecision(before domain.AppEntry, afterInput AppFormInput) (bool, string) {
	stData, _ := s.st.Get()
	ins, has := stData.Installs[before.ID]
	if !has || ins.InstalledDir == "" || !isDirExists(ins.InstalledDir) {
		return false, ""
	}
	root := strings.TrimSpace(afterInput.InstallRootOverride)
	if root == "" {
		root = s.CurrentSettings().DefaultInstallRoot
	}
	root = domain.ExpandEnvString(root)
	dirName, err := domain.SanitizeDirName(afterInput.Name)
	if err != nil {
		return false, ""
	}
	expected := filepath.Clean(filepath.Join(root, dirName))
	if strings.EqualFold(expected, filepath.Clean(ins.InstalledDir)) {
		return false, ""
	}
	return true, expected
}

// ---- 测试匹配（支持内存中 Release 缓存重算关键词而不重复请求 API，§7.4） ----

type matchCacheEntry struct {
	releases []github.Release
	fetched  time.Time
}

var matchCacheGlobal = struct {
	sync.Mutex
	m map[string]matchCacheEntry
}{m: make(map[string]matchCacheEntry)}

// MatchPreviewRequest 测试匹配输入。
type MatchPreviewRequest struct {
	Repo              string
	Arch              string
	PackagePreference string
	IncludePrerelease bool
	IncludeKeywords   string
	ExcludeKeywords   string
}

type PreviewCandidate struct {
	Name      string
	Size      int64
	HasDigest bool
	Score     int
}

type MatchPreviewResult struct {
	OK              bool
	Tag             string
	Prerelease      bool
	Status          string
	SubReason       string
	SelectedName    string
	SelectedSize    int64
	HasDigest       bool
	Candidates      []PreviewCandidate
	ExcludedSummary string
	Warnings        []string // 匹配命中的非阻断提示（如直通模式下文件名含 setup/installer 的风险提醒）
	FromCache       bool     // 本次是否复用了内存 Release 列表未重新发请求
	Message         string
}

// MatchPreview 对给定参数执行匹配预览（forceFetch=false 且同 URL 已拉过时本地即时重算，不刷 API）。
func (s *Service) MatchPreview(ctx context.Context, req MatchPreviewRequest, forceFetch bool) (MatchPreviewResult, error) {
	_, _, canonical, err := github.ParseRepoInput(req.Repo)
	if err != nil {
		return MatchPreviewResult{Message: err.Error()}, err
	}
	ownerRepo := strings.TrimPrefix(canonical, "https://github.com/")
	segs := strings.Split(ownerRepo, "/")

	matchCacheGlobal.Lock()
	cached, hasCached := matchCacheGlobal.m[canonical]
	matchCacheGlobal.Unlock()

	var rels []github.Release
	fromCache := false
	if hasCached && !forceFetch && len(cached.releases) > 0 {
		rels = cached.releases
		fromCache = true
	} else {
		// 后台拉 Release 列表（只读 API，不占安装任务）
		gh := s.ghClient()
		if gh == nil {
			return MatchPreviewResult{Message: "网络客户端尚未就绪"}, domain.NewAppError(domain.ErrNetworkUnreachable, "test_match", "网络客户端尚未就绪，请稍后重试", nil)
		}
		lr, lerr := gh.ListReleases(ctx, segs[0], segs[1], "")
		if lerr != nil {
			ae := domain.AsAppError(lerr, domain.ErrNetworkUnreachable, "test_match")
			return MatchPreviewResult{Message: ae.Message}, lerr
		}
		rels = lr.Releases
		matchCacheGlobal.Lock()
		matchCacheGlobal.m[canonical] = matchCacheEntry{releases: rels, fetched: time.Now()}
		matchCacheGlobal.Unlock()
	}

	pref := req.PackagePreference
	if pref == "" {
		pref = s.CurrentSettings().PackagePreference
	}
	arch := req.Arch
	if arch == "" {
		arch = domain.ArchAuto
	}

	rel, code, msg := github.SelectTargetRelease(rels, req.IncludePrerelease)
	if rel == nil {
		return MatchPreviewResult{Message: msg, Status: "no_release", SubReason: code, FromCache: fromCache}, domain.NewAppError(code, "test_match", msg, nil)
	}
	m := github.MatchAssets(rel.Assets, github.MatchOptions{
		Arch:                  arch,
		PackagePreference:     pref,
		IncludePrerelease:     req.IncludePrerelease,
		IncludeKeywords:       splitCommaRules(req.IncludeKeywords),
		ExcludeKeywords:       splitCommaRules(req.ExcludeKeywords),
		GlobalExcludeKeywords: s.CurrentSettings().ExtraExcludeKeywords,
	})

	out := MatchPreviewResult{
		OK: m.Status == github.MatchUnique, Tag: rel.TagName, Prerelease: rel.Prerelease,
		Status: string(m.Status), SubReason: m.SubReason,
		ExcludedSummary: excludedStatsLabel(m.ExcludedStats), FromCache: fromCache,
		Warnings: append([]string(nil), m.Warnings...),
		Message:  "",
	}
	if m.Selected != nil {
		out.SelectedName = m.Selected.Name
		out.SelectedSize = m.Selected.Size
		out.HasDigest = strings.TrimSpace(m.Selected.Digest) != ""
		out.Message = "唯一命中该资源"
		if pref == domain.PkgExeOnly {
			out.Message = "唯一命中该 EXE（单体直通：下载校验后不解包、不运行，直接复制为程序文件）"
		}
	} else if m.Status == github.MatchAmbiguous {
		out.Message = "有多个候选附件同分并列，请补充关键词后再次测试"
	} else if m.SubReason == "archive_only_empty" || (pref == domain.PkgArchiveOnly && m.Status == github.MatchNoAsset) {
		out.Message = "当前为只用压缩包模式（archive_only）：未找到匹配的 ZIP / 7z 资源，已排除 EXE/MSI 附件（不会下载 EXE 安装包）。"
	} else if m.SubReason == "exe_only_empty" || (pref == domain.PkgExeOnly && m.Status == github.MatchNoAsset) {
		out.Message = "当前为单体 EXE 直通模式（exe_only）：未找到匹配的 .exe 附件，已排除 ZIP/7z/MSI（不解包，不会下载压缩包）。"
	}
	for _, c := range m.TopCandidates {
		if len(out.Candidates) >= 10 {
			break
		}
		out.Candidates = append(out.Candidates, PreviewCandidate{
			Name: c.Asset.Name, Size: c.Asset.Size, HasDigest: strings.TrimSpace(c.Asset.Digest) != "", Score: c.Score,
		})
	}
	return out, nil
}

func excludedStatsLabel(stats map[string]int) string {
	if len(stats) == 0 {
		return "无"
	}
	labels := map[string]string{
		"other_os": "其他平台/包管理格式", "arch": "其他架构", "web_setup": "Web Setup",
		"metadata": "更新元数据", "checksum_sig": "校验/签名", "symbols": "符号表", "ext": "不支持格式",
		"pkg_pref": "包优先级不符", "include_kw": "包含关键词过滤", "exclude_kw": "排除关键词过滤",
	}
	var parts []string
	for k, label := range labels {
		if stats[k] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d 个", label, stats[k]))
		}
	}
	if len(parts) == 0 {
		return "无"
	}
	return strings.Join(parts, "、")
}
