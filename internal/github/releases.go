package github

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
)

var (
	ownerRepoSegRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

// RepoInfo GET /repos/{owner}/{repo} 元信息。
type RepoInfo struct {
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
	Archived      bool   `json:"archived"`
	HTMLURL       string `json:"html_url"`
}

// ParseRepoInput 解析并规范化用户输入（§4.2 / §12.2）：
// 支持 https://github.com/owner/repo、粘贴 Releases 页面链接、owner/repo、末尾 /、.git 后缀；
// 非 github.com 域名拒绝，返回规范化 https://github.com/<owner>/<repo>。
func ParseRepoInput(input string) (owner, repo, canonicalURL string, err error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return "", "", "", domain.NewAppError(domain.ErrRepoURLInvalid, "validate_repo", "请填写 https://github.com/所有者/仓库名（也可直接粘贴 所有者/仓库名）", nil)
	}

	if !strings.Contains(s, "://") {
		// owner/repo 简写形式：禁止带多余路径段或查询串（Releases 链接须写完整 URL）
		parts := strings.Split(s, "/")
		if len(parts) != 2 {
			return "", "", "", domain.NewAppError(domain.ErrRepoURLInvalid, "validate_repo", "仓库地址格式不正确：请填写 https://github.com/所有者/仓库名（也可直接粘贴 所有者/仓库名）", nil)
		}
		o, r := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		r = strings.TrimSuffix(r, ".git")
		if !validOwnerRepo(o, r) {
			return "", "", "", domain.NewAppError(domain.ErrRepoURLInvalid, "validate_repo", "仓库地址格式不正确：owner/repo 含非法字符", nil)
		}
		return o, r, "https://github.com/" + o + "/" + r, nil
	}

	u, perr := url.Parse(s)
	if perr != nil || u.Hostname() == "" {
		return "", "", "", domain.NewAppError(domain.ErrRepoURLInvalid, "validate_repo", "仓库地址不是合法的 URL", perr)
	}
	// 仅接受 github.com（允许 www.github.com），拒绝第三方域名与 IP 端口陷阱
	host := strings.ToLower(u.Hostname())
	if host != "github.com" && host != "www.github.com" {
		return "", "", "", domain.NewAppError(domain.ErrRepoURLInvalid, "validate_repo", "只支持 github.com 仓库地址（当前仅支持公开 GitHub 仓库）", nil)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", "", "", domain.NewAppError(domain.ErrRepoURLInvalid, "validate_repo", "仓库地址协议只支持 https", nil)
	}
	// 拒绝 userinfo 伪装（https://github.com@evil.com/... 由 Hostname 判定已拦截，双保险）
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(segs) < 2 {
		return "", "", "", domain.NewAppError(domain.ErrRepoURLInvalid, "validate_repo", "仓库链接缺少 owner 或仓库名", nil)
	}
	o, r := segs[0], segs[1]
	r = strings.TrimSuffix(r, ".git")
	if !validOwnerRepo(o, r) {
		return "", "", "", domain.NewAppError(domain.ErrRepoURLInvalid, "validate_repo", "仓库链接中的 owner/repo 含非法字符", nil)
	}
	return o, r, "https://github.com/" + o + "/" + r, nil
}

func validOwnerRepo(owner, repo string) bool {
	if owner == "" || repo == "" || owner == "." || owner == ".." || repo == "." || repo == ".." {
		return false
	}
	if strings.HasPrefix(repo, ".") && len(repo) <= 2 {
		return false
	}
	return ownerRepoSegRe.MatchString(owner) && ownerRepoSegRe.MatchString(repo)
}

// GetRepo 获取仓库元信息；若仓库被重命名/迁移（CanonicalFullName 与请求不一致）在 CanonicalFullName 字段给出。
func (c *Client) GetRepo(ctx context.Context, owner, repo string) (*RepoInfo, string, error) {
	if !validOwnerRepo(owner, repo) {
		return nil, "", domain.NewAppError(domain.ErrRepoURLInvalid, "check_repo", "owner/repo 不合法", nil)
	}
	resp, err := c.doGET(ctx, "check_repo", func() (*http.Request, error) {
		return c.NewAPIRequest(ctx, http.MethodGet, c.baseURL+"/repos/"+owner+"/"+repo, nil)
	})
	if err != nil {
		return nil, "", err
	}
	var info RepoInfo
	if err := readJSONBody(resp, &info); err != nil {
		return nil, "", domain.NewAppError(domain.ErrNetworkUnreachable, "check_repo", "解析仓库信息失败："+err.Error(), err)
	}
	if info.Private {
		return nil, "", domain.NewAppError(domain.ErrRepoNotFound, "check_repo", "该仓库是私有仓库，当前仅支持公开仓库 Releases", nil)
	}
	canonical := ""
	if info.FullName != "" && !strings.EqualFold(info.FullName, owner+"/"+repo) {
		canonical = info.FullName
	}
	return &info, canonical, nil
}

// ReleasesResult 是一次 Release 列表拉取的结果（ETag 条件请求）。
type ReleasesResult struct {
	Releases      []Release
	ETag          string
	NotModified   bool   // 304：Releases 直接沿用调用方传入缓存
	CanonicalRepo string // 301 永久重定向后路径中的新 owner/repo（若与请求不同）
	Rate          RateSnapshot
}

// ListReleases 固定 URL `GET /repos/{owner}/{repo}/releases?per_page=10&page=1`（URL 稳定提高 304 命中率，§6.3）。
func (c *Client) ListReleases(ctx context.Context, owner, repo, etag string) (*ReleasesResult, error) {
	if !validOwnerRepo(owner, repo) {
		return nil, domain.NewAppError(domain.ErrRepoURLInvalid, "check_release", "owner/repo 不合法", nil)
	}
	if etag != "" {
		if err := c.checkRateCircuit("core"); err != nil {
			return nil, err
		}
	}
	reqPath := c.baseURL + "/repos/" + owner + "/" + repo + "/releases?per_page=10&page=1"

	resp, err := c.doGET(ctx, "check_release", func() (*http.Request, error) {
		req, e := c.NewAPIRequest(ctx, http.MethodGet, reqPath, nil)
		if e != nil {
			return nil, e
		}
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		return req, nil
	})
	if err != nil {
		return nil, err
	}

	out := &ReleasesResult{Rate: c.Rate(), ETag: resp.Header.Get("ETag")}
	// 判断 301 仓库迁移后的最终路径（resp.Request 是 http.Client 跟随重定向后的最后一个请求）
	if resp.Request != nil && resp.Request.URL != nil {
		segs := strings.Split(strings.Trim(resp.Request.URL.Path, "/"), "/")
		if len(segs) >= 4 && strings.EqualFold(segs[0], "repos") && strings.EqualFold(segs[3], "releases") {
			cand := segs[1] + "/" + segs[2]
			if validOwnerRepo(segs[1], segs[2]) && !strings.EqualFold(cand, owner+"/"+repo) {
				out.CanonicalRepo = cand
			}
		}
	}

	if resp.StatusCode == http.StatusNotModified {
		_ = drainAndClose(resp.Body, 1024)
		out.NotModified = true
		out.ETag = etag // 304 时沿用原 ETag（若响应没带新 ETag）
		if out.ETag == "" {
			out.ETag = etag
		}
		return out, nil
	}
	out.ETag = resp.Header.Get("ETag")
	var rels []Release
	if err := readJSONBody(resp, &rels); err != nil {
		return nil, domain.NewAppError(domain.ErrNetworkUnreachable, "check_release", "解析 Release 列表失败："+err.Error(), err)
	}
	out.Releases = rels
	return out, nil
}

// CheckOptions 一次仓库检查的可选上下文。
type CheckOptions struct {
	Settings          domain.Settings
	PrevCheck         domain.CheckState
	PrevReleases      []Release            // 本地缓存的上次 Release 列表（ETag 304 时复用）
	PrevInstall       *domain.InstallState // 已安装状态（nil 表示从未安装），用于“有更新”指纹判定
	PreviousAssetName string
}

// CheckOutcome 一次仓库检查的完整产出（由上层持久化到 state.json 与 releases/<appid>.json、release-notes/<appid>.md）。
type CheckOutcome struct {
	Check         domain.CheckState
	Releases      []Release // 最新 Release 列表（304 时等于 PrevReleases），供写磁盘列表缓存
	TargetRel     *Release  // 选中的目标 Release（可能 nil）
	Match         *MatchResult
	CanonicalRepo string
	NotModified   bool // 本次请求命中 ETag 304：Releases 直接复用了本地缓存且不消耗 GitHub 主限额
}

// CheckRelease 执行“检查更新（只检查不下载）”核心流程（§6.3 + §7 + §4.3）：
// 不触发任何下载；错误统一写入 CheckState.CheckError* 并同时返回结构化 error（上层根据是否手动触发决定是否写历史）。
func (c *Client) CheckRelease(ctx context.Context, app domain.AppEntry, opts CheckOptions) (*CheckOutcome, error) {
	now := c.nowFunc().Format(time.RFC3339)
	owner, repo, _, perr := ParseRepoInput(app.Repo)
	if perr != nil {
		ae := domain.AsAppError(perr, domain.ErrRepoURLInvalid, "check_release")
		chk := domain.CheckState{
			CheckedAt: now, CheckState: domain.StCheckFailed, CheckErrorCode: ae.Code, CheckErrorMessage: ae.Message,
		}
		return &CheckOutcome{Check: chk}, ae
	}
	// 若上次已知仓库迁移并已被确认写入 PrevCheck.CanonicalRepo，优先用新仓库
	if opts.PrevCheck.CanonicalRepo != "" {
		if co, cr, ok := strings.Cut(opts.PrevCheck.CanonicalRepo, "/"); ok && validOwnerRepo(co, cr) {
			owner, repo = co, cr
		}
	}

	etag := opts.PrevCheck.Etag
	// 如果带了 ETag 但本地没有可用列表缓存，304 也无数据可复用 -> 不带条件重新拉
	if etag != "" && len(opts.PrevReleases) == 0 {
		etag = ""
	}

	lr, err := c.ListReleases(ctx, owner, repo, etag)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil {
			return nil, err // 用户取消不伪造检查失败
		}
		ae := domain.AsAppError(err, domain.ErrNetworkUnreachable, "check_release")
		chk := domain.CheckState{
			Etag:      opts.PrevCheck.Etag, // 失败时保留旧 ETag
			CheckedAt: now, CheckState: domain.StCheckFailed,
			CheckErrorCode: ae.Code, CheckErrorMessage: ae.Message,
			RateRemaining: c.Rate().Remaining, RateResetAt: formatTimeISO(c.Rate().Reset),
		}
		return &CheckOutcome{Check: chk}, ae
	}

	rels := lr.Releases
	if lr.NotModified {
		rels = opts.PrevReleases
	} else if lr.ETag == "" {
		// 服务端未返回 ETag 时清空旧 ETag，下次重新全量拉
		lr.ETag = ""
	}
	out := &CheckOutcome{Releases: rels, NotModified: lr.NotModified}
	out.CanonicalRepo = lr.CanonicalRepo

	includePre := app.EffectiveIncludePrerelease(opts.Settings.IncludePrerelease)
	rel, selErrCode, selMsg := SelectTargetRelease(rels, includePre)

	rateRem := lr.Rate.Remaining
	rateReset := formatTimeISO(lr.Rate.Reset)

	chk := domain.CheckState{
		Etag:            lr.ETag,
		CheckedAt:       now,
		RateRemaining:   rateRem,
		RateResetAt:     rateReset,
		CandidateAssets: []domain.AssetSummary{},
	}
	if out.CanonicalRepo != "" {
		chk.CanonicalRepo = out.CanonicalRepo
	}

	if selErrCode != "" {
		chk.CheckState = selErrCodeToState(selErrCode)
		chk.CheckErrorCode = selErrCode
		chk.CheckErrorMessage = selMsg
		out.Check = chk
		return out, domain.NewAppError(selErrCode, "select_release", selMsg, nil)
	}

	out.TargetRel = rel
	chk.LatestTag = rel.TagName
	chk.LatestReleaseID = rel.ID
	chk.LatestName = rel.Name
	chk.LatestHTMLURL = rel.HTMLURL
	if rel.PublishedAt != nil {
		chk.LatestPublishedAt = *rel.PublishedAt
	}
	chk.BodyCacheBytes = len(rel.Body)

	m := MatchAssets(rel.Assets, MatchOptions{
		Arch:                  app.Arch,
		PackagePreference:     app.EffectivePackagePreference(opts.Settings.PackagePreference),
		IncludePrerelease:     includePre,
		IncludeKeywords:       app.IncludeKeywords,
		ExcludeKeywords:       app.ExcludeKeywords,
		GlobalExcludeKeywords: opts.Settings.ExtraExcludeKeywords,
		PreviousAssetName:     opts.PreviousAssetName,
	})
	out.Match = &m

	// 候选摘要列表：优先给并列或最高分前几位候选供详情展示
	for _, sc := range m.TopCandidates {
		chk.CandidateAssets = append(chk.CandidateAssets, toAssetSummary(sc.Asset))
	}

	switch m.Status {
	case MatchUnique:
		chk.SelectedAsset = ptrSummary(toAssetSummary(*m.Selected))
		if opts.PrevInstall == nil || opts.PrevInstall.InstalledDir == "" {
			chk.CheckState = domain.StNotInstalled
		} else {
			has, why := domain.HasUpdate(*opts.PrevInstall, chk)
			if has {
				chk.CheckState = domain.StUpdateAvailable
				chk.CheckErrorMessage = why // 复用为更新原因简述（非错误）
			} else {
				chk.CheckState = domain.StUpToDate
			}
		}
		out.Check = chk
		return out, nil

	case MatchAmbiguous:
		chk.CheckState = domain.StNeedRule
		chk.CheckErrorCode = domain.ErrAssetAmbiguous
		chk.CheckErrorMessage = "有多个候选附件无法自动确定，请补充关键词或在测试匹配中选择"
		out.Check = chk
		return out, domain.NewAppError(domain.ErrAssetAmbiguous, "match_asset", chk.CheckErrorMessage, nil)

	default: // MatchNoAsset
		chk.CheckState = domain.StNeedRule
		switch m.SubReason {
		case "archive_only_empty":
			chk.CheckErrorCode = domain.ErrNoAsset
			chk.CheckErrorMessage = "当前为只用压缩包模式，Release 中无匹配压缩包，可在高级选项修改包优先级"
		case "exe_only_empty":
			chk.CheckErrorCode = domain.ErrNoAsset
			chk.CheckErrorMessage = "当前为单体 EXE 直通模式，Release 中无匹配的 EXE 附件（ZIP/7z/MSI 已排除），可在高级选项修改包类型优先级"
		case "filtered_by_keywords":
			chk.CheckErrorCode = domain.ErrNoAsset
			chk.CheckErrorMessage = "通过硬排除的附件被附加包含/排除关键词全部过滤，请调整高级选项中的关键词"
		default:
			chk.CheckErrorCode = domain.ErrNoAsset
			chk.CheckErrorMessage = "未找到适合当前架构和包偏好设置的绿色安装包附件（" + excludedStatsSummary(m) + "）"
		}
		out.Check = chk
		return out, domain.NewAppError(chk.CheckErrorCode, "match_asset", chk.CheckErrorMessage, nil)
	}
}

func toAssetSummary(a Asset) domain.AssetSummary {
	return domain.AssetSummary{
		ID: a.ID, Name: a.Name, Size: a.Size, Digest: a.Digest,
		UpdatedAt: a.UpdatedAt, BrowserDownloadURL: a.BrowserDownloadURL,
	}
}

func ptrSummary(s domain.AssetSummary) *domain.AssetSummary { return &s }

func formatTimeISO(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func selErrCodeToState(code string) string {
	switch code {
	case domain.ErrNoRelease:
		return "no_release"
	case domain.ErrOnlyPrerelease:
		return "only_prerelease"
	default:
		return domain.StCheckFailed
	}
}

func excludedStatsSummary(m MatchResult) string {
	parts := []string{}
	for _, item := range []struct{ key, label string }{
		{"other_os", "其他系统或平台格式"}, {"arch", "其他架构"}, {"web_setup", "Web Setup"}, {"metadata", "blockmap/更新索引"},
		{"checksum_sig", "校验签名文件"}, {"symbols", "调试符号包"}, {"ext", "其他格式"},
	} {
		if n := m.ExcludedStats[item.key]; n > 0 {
			parts = append(parts, item.label+" "+strconv.Itoa(n)+" 个")
		}
	}
	if len(parts) == 0 {
		return "无附件通过包类型筛选"
	}
	return strings.Join(parts, "、")
}
