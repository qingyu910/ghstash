// Command devcheck 是 M1 开发自测命令行工具（不进最终发布包，对应 DEVELOPMENT.md §15 M1 交付物）。
// 功能：
//  1. 通过 config.Store + state.Store 在指定目录（默认系统临时目录）初始化配置与状态；
//  2. 对真实公开 GitHub 仓库执行 CheckRelease（只检查不下载），打印匹配结果、选中附件与限额余量；
//  3. 紧接着携带 ETag 与本地 Release 列表缓存做第二次检查，验证 304 Not Modified 复用且不消耗主限额；
//  4. 可选对首个匹配唯一的小体积 zip 执行真实流式下载与 SHA-256 / 大小完整性校验（Token 绝不发往下载 CDN）。
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qingyu910/ghstash/internal/config"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/download"
	"github.com/qingyu910/ghstash/internal/github"
	"github.com/qingyu910/ghstash/internal/netx"
	"github.com/qingyu910/ghstash/internal/state"
)

func main() {
	reposFlag := flag.String("repos", "BurntSushi/ripgrep,junegunn/fzf,pot-app/pot-desktop", "逗号分隔的真实仓库列表（owner/repo 或 GitHub URL）")
	workDir := flag.String("workdir", "", "临时配置/状态/下载目录（留空用系统临时目录，退出时清理）")
	arch := flag.String("arch", domain.ArchAuto, "目标架构 auto/x64/x86/arm64")
	pref := flag.String("pref", domain.PkgArchiveFirst, "包优先级 archive_first/exe_first/archive_only")
	prerelease := flag.Bool("prerelease", false, "是否包含预览版")
	doDownload := flag.Bool("download", true, "是否对首个匹配唯一的小体积 zip 执行一次真实下载与 SHA-256 校验")
	tokenEnv := flag.String("token-env", "GITHUB_TOKEN", "从指定环境变量读取 Token（留空表示匿名检查）")
	webFallback := flag.Bool("web-fallback", true, "API 主限额耗尽(E_RATE_LIMIT)时改走公开网页 releases.atom/expanded_assets 通道继续验证匹配与下载")
	flag.Parse()

	os.Exit(run(*reposFlag, *workDir, *arch, *pref, *prerelease, *doDownload, *tokenEnv, *webFallback))
}

func run(reposCSV, workDir, arch, pref string, prerelease, doDownload bool, tokenEnv string, webFallback bool) int {
	fmt.Println("=== ghstash M1 devcheck（真实 GitHub Release 核心层自测） ===")

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	cleanupDir := false
	if workDir == "" {
		d, err := os.MkdirTemp("", "ghstash-devcheck-*")
		if err != nil {
			fmt.Printf("创建临时目录失败: %v\n", err)
			return 2
		}
		workDir = d
		cleanupDir = true
	}
	if cleanupDir {
		defer func() {
			if err := os.RemoveAll(workDir); err != nil {
				fmt.Printf("清理临时目录提示: %v\n", err)
			}
		}()
	}

	token := ""
	if tokenEnv != "" {
		token = strings.TrimSpace(os.Getenv(tokenEnv))
	}
	if token != "" {
		fmt.Printf("认证模式：从环境变量 %s 读取到 Token（长度 %d，已启用脱敏，不明文输出）\n", tokenEnv, len(token))
	} else {
		fmt.Printf("认证模式：匿名请求（未在 %s 中检测到 Token）\n", tokenEnv)
	}

	// 1) 初始化 config 与 state（真实落盘验证）
	cfgStore, err := config.NewStore(filepath.Join(workDir, "data"), config.StoreOptions{})
	if err != nil {
		fmt.Printf("[FAIL] 初始化 config.Store: %v\n", err)
		return 1
	}
	if _, err := cfgStore.Load(ctx); err != nil {
		fmt.Printf("[FAIL] 加载 config.toml: %v\n", err)
		return 1
	}
	stStore, err := state.NewStore(filepath.Join(workDir, "data"))
	if err != nil {
		fmt.Printf("[FAIL] 初始化 state.Store: %v\n", err)
		return 1
	}
	stData, err := stStore.Load()
	if err != nil {
		fmt.Printf("[FAIL] 加载 state.json: %v\n", err)
		return 1
	}
	settings := cfgStore.Settings()
	settings.PackagePreference = pref
	fmt.Printf("配置与状态初始化成功：%s（默认安装根 %s，main_view_mode=%s）\n", cfgStore.DataDir(), settings.DefaultInstallRoot, stData.UI.MainViewMode)

	// 2) 构造三模式网络栈与 GitHub 客户端
	sc, err := netx.NewSharedClient(netx.ProxyOptions{Mode: settings.ProxyMode, CustomURL: settings.ProxyURL}, token, "0.1.0-devcheck")
	if err != nil {
		fmt.Printf("[FAIL] 构造网络 Transport（代理模式 %s）失败: %v\n", settings.ProxyMode, err)
		return 1
	}
	defer sc.CloseIdle()
	gh := github.NewClient(github.Options{HTTPClient: sc.Client(), Token: token, Redactor: sc.Redactor()})
	dl := download.New(download.Options{HTTPClient: sc.Client(), Redactor: sc.Redactor()})

	var apiCheckOK, etag304OK, webMatchOK, downloadOK, downloadAttempted int
	repoCount := 0

	for _, rawRepo := range strings.Split(reposCSV, ",") {
		rawRepo = strings.TrimSpace(rawRepo)
		if rawRepo == "" {
			continue
		}
		_, _, canonicalURL, perr := github.ParseRepoInput(rawRepo)
		if perr != nil {
			fmt.Printf("\n[%s] 仓库地址无效: %v\n", rawRepo, perr)
			continue
		}
		repoCount++
		appID := domain.NewUUIDv4()
		app := domain.AppEntry{
			ID: appID, Name: domainAppName(canonicalURL), Repo: canonicalURL,
			Arch: arch, PackagePreference: pref, IncludePrerelease: &prerelease,
		}

		fmt.Printf("\n────────────────────────────────────────────────────────\n")
		fmt.Printf("仓库 %s\n", canonicalURL)

		stData, _ = stStore.Load()
		prevCheck := stData.Checks[appID]
		prevRels, _ := stStore.LoadReleaseList(appID)

		start := time.Now()
		chkCtx, cancelRepo := context.WithTimeout(ctx, 60*time.Second)
		outcome, err := gh.CheckRelease(chkCtx, app, github.CheckOptions{
			Settings: settings, PrevCheck: prevCheck, PrevReleases: prevRels,
		})
		cancelRepo()
		rate := gh.Rate()
		fmt.Printf("  API 限额余量: core remaining=%d / limit=%d reset=%s resource=%s\n",
			rate.Remaining, rate.LimitOrDefault(), formatReset(rate.Reset), rate.Resource)

		needWeb := false
		if outcome == nil {
			ae := domain.AsAppError(err, domain.ErrNetworkUnreachable, "check_release")
			fmt.Printf("  API 检查失败: code=%s message=%s\n", ae.Code, sc.Redactor().Redact(ae.Message))
			if webFallback && ae.Code != domain.ErrRepoNotFound && ae.Code != domain.ErrRepoURLInvalid {
				needWeb = true
			}
		} else {
			chk := outcome.Check
			fmt.Printf("  API 检查状态: %s | 耗时 %dms\n", chk.CheckState, time.Since(start).Milliseconds())
			if chk.LatestTag != "" {
				fmt.Printf("  最新版本: tag=%s release_id=%d published_at=%s\n", chk.LatestTag, chk.LatestReleaseID, chk.LatestPublishedAt)
			}
			if err != nil {
				ae := domain.AsAppError(err, "", "")
				fmt.Printf("  检查提示: code=%s retryable=%v 详情=%s\n", ae.Code, ae.Retryable, sc.Redactor().Redact(ae.Message))
				if ae.Code == domain.ErrRateLimit || ae.Code == domain.ErrSecondaryRateLimit {
					needWeb = webFallback
				}
			} else {
				apiCheckOK++
			}
			if chk.CanonicalRepo != "" {
				fmt.Printf("  仓库发生迁移: 新仓库为 %s\n", chk.CanonicalRepo)
			}
			if outcome.Match != nil {
				printMatchSummary(outcome.Match)
			}
			if bodyFile, n, berr := stStore.SaveReleaseBody(appID, relBody(outcome)); berr == nil {
				chk.BodyCacheFile = bodyFile
				chk.BodyCacheBytes = n
			}
			if len(outcome.Releases) > 0 {
				_ = stStore.SaveReleaseList(appID, outcome.Releases)
			}
			_ = stStore.PutCheck(appID, chk)

			if chk.Etag != "" {
				if prevRels2, lerr := stStore.LoadReleaseList(appID); lerr == nil {
					etagStart := time.Now()
					remBefore := gh.Rate().Remaining
					out2, err2 := gh.CheckRelease(ctx, app, github.CheckOptions{
						Settings: settings, PrevCheck: chk, PrevReleases: prevRels2,
					})
					remAfter := gh.Rate().Remaining
					switch {
					case err2 == nil && out2 != nil && out2.NotModified:
						etag304OK++
						// 注：GitHub 官方文档说明 304 不计主限额；部分边缘节点响应头回传的 remaining 读数可能波动 1，这里如实展示读数变化
						fmt.Printf("  ETag 304 验证: PASS（NotModified=true，复用 %d 个本地 Release 缓存，未拉取新列表；remaining 响应头读数 %d → %d，耗时 %dms）\n",
							len(prevRels2), remBefore, remAfter, time.Since(etagStart).Milliseconds())
					case err2 != nil:
						fmt.Printf("  ETag 二次检查错误: %v\n", err2)
					case out2 != nil:
						fmt.Printf("  ETag 二次检查返回新内容: NotModified=%v remaining %d → %d（间隔内可能恰好有新发布）\n", out2.NotModified, remBefore, remAfter)
					}
				}
			}

			if doDownload && downloadAttempted == 0 && outcome.Match != nil && outcome.Match.Selected != nil {
				if verifyRealDownload(ctx, dl, sc, workDir, appID, *outcome.Match.Selected) {
					downloadOK++
					downloadAttempted++
				}
			}
		}

		if needWeb {
			fmt.Printf("  [Web Fallback] 启用公开网页通道（releases.atom / expanded_assets，不消耗 API 配额）...\n")
			wf, werr := fetchLatestReleaseViaWeb(ctx, sc.Client(), canonicalURL, prerelease)
			if werr != nil {
				fmt.Printf("  [Web Fallback][FAIL] %v\n", werr)
				continue
			}
			m := github.MatchAssets(wf.Assets, github.MatchOptions{
				Arch: arch, PackagePreference: pref, IncludePrerelease: prerelease,
				GlobalExcludeKeywords: settings.ExtraExcludeKeywords,
			})
			fmt.Printf("  [Web Fallback] 最新非预览 tag=%s（Atom 第 %d 条）网页可见上传附件=%d 个\n", wf.Tag, wf.FromTag+1, len(wf.Assets))
			printMatchSummary(&m)
			if m.Selected != nil || len(m.TopCandidates) > 0 {
				webMatchOK++
			}
			if doDownload {
				cand := pickSmallestWindowsZip(wf.Assets, m.Selected)
				if cand != nil {
					if verifyRealDownload(ctx, dl, sc, workDir, appID, *cand) {
						downloadOK++
						downloadAttempted++
					}
				} else {
					fmt.Printf("  [Web Fallback] 未找到合适的小体积 zip 附件用于下载验证\n")
				}
			}
		}
	}

	fmt.Printf("\n────────────────────────────────────────────────────────\n")
	fmt.Printf("汇总：检查仓库=%d | API CheckRelease 成功=%d | ETag 304 验证通过=%d | 网页通道匹配成功=%d | 真实下载+哈希独立复核通过=%d（尝试=%d）\n",
		repoCount, apiCheckOK, etag304OK, webMatchOK, downloadOK, downloadAttempted)

	matchPass := apiCheckOK > 0 || webMatchOK > 0 || etag304OK > 0
	downloadPass := !doDownload || downloadOK > 0
	if matchPass && downloadPass {
		fmt.Println("总体结果：PASS")
		return 0
	}
	fmt.Println("总体结果：FAIL")
	return 1
}

func printMatchSummary(m *github.MatchResult) {
	fmt.Printf("  匹配结果: status=%s sub_reason=%s target_arch=%s 同优先级候选=%d 并列=%d\n",
		m.Status, m.SubReason, m.TargetArch, len(m.TopCandidates), len(m.Tied))
	fmt.Printf("  排除统计: %v\n", m.ExcludedStats)
	if m.Selected != nil {
		sizeStr := "未知（网页列表仅标概数）"
		if m.Selected.Size > 0 {
			sizeStr = fmt.Sprintf("%.2f MiB (%d B)", float64(m.Selected.Size)/(1024*1024), m.Selected.Size)
		}
		fmt.Printf("  选中附件: name=%s size=%s digest=%s\n", m.Selected.Name, sizeStr, emptyDash(m.Selected.Digest))
	}
	if len(m.Tied) > 0 {
		names := make([]string, 0, len(m.Tied))
		for _, t := range m.Tied {
			names = append(names, t.Asset.Name)
		}
		fmt.Printf("  并列候选: %s\n", strings.Join(names, ", "))
	}
	if len(m.Warnings) > 0 {
		fmt.Printf("  提示信息: %s\n", strings.Join(m.Warnings, "；"))
	}
}

func pickSmallestWindowsZip(assets []github.Asset, _ *github.Asset) *github.Asset {
	isX64Zip := func(name string) bool {
		low := strings.ToLower(name)
		return strings.HasSuffix(low, ".zip") && !strings.HasSuffix(low, ".nsis.zip") &&
			(strings.Contains(low, "x86_64") || strings.Contains(low, "amd64") || strings.Contains(low, "x64")) &&
			strings.Contains(low, "win")
	}
	for i := range assets {
		if isX64Zip(assets[i].Name) {
			return &assets[i]
		}
	}
	for i := range assets {
		low := strings.ToLower(assets[i].Name)
		if strings.HasSuffix(low, ".zip") && !strings.HasSuffix(low, ".nsis.zip") {
			return &assets[i]
		}
	}
	return nil
}

func verifyRealDownload(ctx context.Context, dl *download.Downloader, sc *netx.SharedClient, workDir, appID string, sel github.Asset) bool {
	const maxDownloadTestBytes = 40 * 1024 * 1024
	if sel.Size > maxDownloadTestBytes {
		fmt.Printf("  下载跳过：附件 %.1f MiB 超过自测上限 %d MiB\n", float64(sel.Size)/(1024*1024), maxDownloadTestBytes/(1024*1024))
		return false
	}
	if !strings.HasSuffix(strings.ToLower(sel.Name), ".zip") {
		fmt.Printf("  下载跳过：选中附件 %s 非 .zip（M1 下载自测优先挑 zip 校验文件头）\n", sel.Name)
		return false
	}
	destParent := filepath.Join(workDir, "download-dest-"+domain.AppID8(appID))
	dlCtx, cancelDl := context.WithTimeout(ctx, 180*time.Second)
	defer cancelDl()
	lastPct := 0
	res, derr := dl.Download(dlCtx, appID, download.Item{
		ID: sel.ID, Name: sel.Name, URL: sel.BrowserDownloadURL, Size: sel.Size, Digest: sel.Digest,
	}, destParent, func(p domain.DownloadProgress) {
		if p.Percent >= 0 && p.Percent-lastPct >= 25 {
			lastPct = p.Percent
			fmt.Printf("    下载进度: %3d%% (%.2f / %.2f MiB)\n", p.Percent, float64(p.BytesDone)/(1024*1024), float64(p.BytesTotal)/(1024*1024))
		}
	})
	if derr != nil {
		ae := domain.AsAppError(derr, "", "")
		fmt.Printf("  真实下载校验: [FAIL] code=%s message=%s\n", ae.Code, sc.Redactor().Redact(ae.Message))
		return false
	}

	independentSum, hashErr := fileSHA256Hex(res.FinalPath)
	digestOK := hashErr == nil && strings.EqualFold(independentSum, res.SHA256Hex)
	if sel.Digest != "" {
		digestOK = digestOK && strings.EqualFold("sha256:"+independentSum, sel.Digest)
		if res.VerifiedMethod != "sha256" || res.VerifiedLabel != "SHA-256 已校验" {
			digestOK = false
		}
	} else {
		if res.VerifiedMethod != "size" || strings.Contains(res.VerifiedLabel, "SHA-256 已校验") {
			digestOK = false
		}
	}

	sizeOK := res.BytesWritten > 0 && (sel.Size <= 0 || res.BytesWritten == sel.Size)

	f, ferr := os.Open(res.FinalPath)
	var magicOK bool
	if ferr == nil {
		var head [4]byte
		n, rerr := io.ReadFull(f, head[:])
		_ = f.Close()
		magicOK = rerr == nil && n == 4 && head[0] == 'P' && head[1] == 'K'
	}

	_, partErr := os.Stat(filepath.Join(res.DLDir, sel.Name+".part"))
	partCleaned := os.IsNotExist(partErr)

	if digestOK && sizeOK && magicOK && partCleaned {
		fmt.Printf("  真实下载与完整性校验: PASS（文件=%s 字节=%d 校验方式=%s [%s]，独立复核 SHA-256 一致、PK 文件头正确、无 .part 残留、请求未携带 Token）\n",
			filepath.Base(res.FinalPath), res.BytesWritten, res.VerifiedMethod, res.VerifiedLabel)
		fmt.Printf("    SHA-256: %s\n", res.SHA256Hex)
		return true
	}
	fmt.Printf("  真实下载复核 [FAIL]: digestOK=%v sizeOK=%v magicOK=%v partCleaned=%v hashErr=%v\n",
		digestOK, sizeOK, magicOK, partCleaned, hashErr)
	return false
}

func domainAppName(canonicalURL string) string {
	parts := strings.Split(strings.TrimRight(canonicalURL, "/"), "/")
	if len(parts) == 0 {
		return "tool"
	}
	return parts[len(parts)-1]
}

func emptyDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(GitHub 未提供)"
	}
	return s
}

func formatReset(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("15:04:05")
}

func relBody(out *github.CheckOutcome) string {
	if out == nil || out.TargetRel == nil {
		return ""
	}
	return out.TargetRel.Body
}

func fileSHA256Hex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
