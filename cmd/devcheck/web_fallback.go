package main

import (
	"context"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/github"
)

// webFallbackResult 从 GitHub 公开网页通道（releases.atom + expanded_assets，不消耗 api.github.com 主限额）
// 发现的最新 Release 及其真实附件列表。
type webFallbackResult struct {
	Tag       string
	Name      string
	HTMLURL   string
	UpdatedAt string
	Notes     string
	Assets    []github.Asset
	FromTag   int // 第几个 Atom 条目被采用（0 为最新）
}

type atomLink struct {
	Rel  string `xml:"rel,attr"`
	Href string `xml:"href,attr"`
}

type atomEntry struct {
	Title   string     `xml:"title"`
	Updated string     `xml:"updated"`
	Links   []atomLink `xml:"link"`
	Content string     `xml:"content"`
}

type atomFeed struct {
	Entries []atomEntry `xml:"entry"`
}

var (
	assetHrefRe    = regexp.MustCompile(`href="(/[^"]+/releases/download/[^"]+)"`)
	releaseTagSeg  = "/releases/tag/"
	htmlTagStripRe = regexp.MustCompile(`<[^>]+>`)
	prereleaseHint = regexp.MustCompile(`(?i)(alpha|beta|rc[0-9.-]|pre[-_.]?\d|preview)`)
)

// fetchLatestReleaseViaWeb 通过公开网页 Atom 与 expanded_assets 获取真实 Release 与附件列表（不触发 API 配额）。
func fetchLatestReleaseViaWeb(ctx context.Context, hc *http.Client, canonicalRepoURL string, includePrerelease bool) (*webFallbackResult, error) {
	atomURL := strings.TrimRight(canonicalRepoURL, "/") + "/releases.atom"
	feedBody, err := getWebText(ctx, hc, atomURL, "application/atom+xml")
	if err != nil {
		return nil, fmt.Errorf("获取 releases.atom 失败: %w", err)
	}
	var feed atomFeed
	if err := xml.Unmarshal([]byte(feedBody), &feed); err != nil {
		return nil, fmt.Errorf("解析 Atom XML 失败: %w", err)
	}
	if len(feed.Entries) == 0 {
		return nil, errorsNewNoRelease("Atom 列表为空：该仓库没有任何已发布的 Release")
	}

	type tagCandidate struct {
		tag     string
		entry   atomEntry
		hrefTag string
		index   int
	}
	var candidates []tagCandidate
	for i, e := range feed.Entries {
		tag := ""
		for _, l := range e.Links {
			if l.Href == "" {
				continue
			}
			if idx := strings.Index(l.Href, releaseTagSeg); idx >= 0 {
				rawTag := l.Href[idx+len(releaseTagSeg):]
				rawTag = strings.SplitN(rawTag, "?", 2)[0]
				rawTag = strings.SplitN(rawTag, "#", 2)[0]
				if unesc, uerr := url.PathUnescape(rawTag); uerr == nil {
					tag = unesc
				} else {
					tag = rawTag
				}
				break
			}
		}
		if tag == "" {
			continue
		}
		if !includePrerelease && prereleaseHint.MatchString(tag+" "+e.Title) {
			continue
		}
		candidates = append(candidates, tagCandidate{tag: tag, entry: e, index: i})
		if len(candidates) >= 5 {
			break // 最多看前 5 个非预览候选
		}
	}
	if len(candidates) == 0 {
		return nil, errorsNewOnlyPrerelease("Atom 中未找到非预览版 Release")
	}

	var lastErr error
	for _, c := range candidates {
		assetsURL := strings.TrimRight(canonicalRepoURL, "/") + "/releases/expanded_assets/" + url.PathEscape(c.tag)
		frag, err := getWebText(ctx, hc, assetsURL, "text/html")
		if err != nil {
			lastErr = err
			continue
		}
		assets := parseExpandedAssets(frag, canonicalRepoURL)
		if len(assets) == 0 {
			// 源码-only 或空 assets 的 Release，尝试下一个
			lastErr = errorsNewNoAssets("expanded_assets 中无上传附件")
			continue
		}
		title := strings.TrimSpace(c.entry.Title)
		if title == "" {
			title = c.tag
		}
		notes := htmlTagStripRe.ReplaceAllString(html.UnescapeString(c.entry.Content), "")
		notes = strings.Join(strings.Fields(notes), " ")
		if len(notes) > 600 {
			notes = notes[:600] + "…"
		}
		return &webFallbackResult{
			Tag: c.tag, Name: title, HTMLURL: strings.TrimRight(canonicalRepoURL, "/") + "/releases/tag/" + url.PathEscape(c.tag),
			UpdatedAt: c.entry.Updated, Notes: notes, Assets: assets, FromTag: c.index,
		}, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("未找到带上传附件的 Release")
	}
	return nil, lastErr
}

func getWebText(ctx context.Context, hc *http.Client, targetURL string, accept string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "ghstash/0.1.0 (M1 devcheck)")
	req.Header.Set("Accept", accept)
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d (%s)", resp.StatusCode, targetURL)
	}
	return string(b), nil
}

func parseExpandedAssets(fragment, canonicalRepoURL string) []github.Asset {
	seen := make(map[string]bool)
	var out []github.Asset
	base, _ := url.Parse(canonicalRepoURL)
	for _, m := range assetHrefRe.FindAllStringSubmatch(fragment, -1) {
		rel := html.UnescapeString(m[1])
		u, err := url.Parse(rel)
		if err != nil {
			continue
		}
		full := base.ResolveReference(u)
		// 必须是 GitHub 域名下的 release asset 下载链接
		if !strings.EqualFold(full.Hostname(), "github.com") {
			continue
		}
		p := full.Path
		if !strings.Contains(p, "/releases/download/") {
			continue
		}
		nameEsc := path.Base(p)
		name, uerr := url.PathUnescape(nameEsc)
		if uerr != nil || name == "" || name == "." || name == "/" {
			continue
		}
		key := strings.ToLower(full.Path)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, github.Asset{
			ID:                 int64(len(out) + 1),
			Name:               name,
			Size:               0, // 网页片段不含精确字节数（仅显示 MB 四舍五入），传给下载器时走流长度校验 + 独立哈希复核
			ContentType:        "application/octet-stream",
			BrowserDownloadURL: full.String(),
		})
	}
	return out
}

// 返回结构化 AppError 而不是 fmt.Errorf 明文，便于上层走 domain.AsAppError 统一展示
func errorsNewNoRelease(msg string) error {
	return domain.NewAppError(domain.ErrNoRelease, "web_fallback", msg, nil)
}
func errorsNewOnlyPrerelease(msg string) error {
	return domain.NewAppError(domain.ErrOnlyPrerelease, "web_fallback", msg, nil)
}
func errorsNewNoAssets(msg string) error {
	return domain.NewAppError(domain.ErrNoAsset, "web_fallback", msg, nil)
}
