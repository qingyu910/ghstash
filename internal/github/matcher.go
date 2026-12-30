package github

import (
	"regexp"
	"runtime"
	"sort"
	"strings"

	"github.com/qingyu910/ghstash/internal/domain"
)

// Asset 对应 GitHub Release Asset JSON 字段。
type Asset struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	Digest             string `json:"digest"`
	ContentType        string `json:"content_type"`
	UpdatedAt          string `json:"updated_at"` // 保留 API 原始 ISO8601 字符串，便于与 state 直接比对
	BrowserDownloadURL string `json:"browser_download_url"`
	APIURL             string `json:"url"`
}

// Release 对应 GitHub Release JSON 字段（zipball_url / tarball_url 源码压缩包刻意不取，不参与匹配）。
type Release struct {
	ID          int64   `json:"id"`
	TagName     string  `json:"tag_name"`
	Name        string  `json:"name"`
	Draft       bool    `json:"draft"`
	Prerelease  bool    `json:"prerelease"`
	PublishedAt *string `json:"published_at"`
	HTMLURL     string  `json:"html_url"`
	Body        string  `json:"body"`
	Assets      []Asset `json:"assets"`
}

type MatchStatus string

const (
	MatchUnique    MatchStatus = "unique"
	MatchNoAsset   MatchStatus = "no_asset"
	MatchAmbiguous MatchStatus = "ambiguous"
)

type MatchOptions struct {
	Arch                  string // auto / x64 / arm64 / x86
	PackagePreference     string // archive_first / exe_first / archive_only / exe_only（只选单体 EXE 不解包）
	IncludePrerelease     bool
	IncludeKeywords       []string
	ExcludeKeywords       []string // 单软件 exclude_keywords
	GlobalExcludeKeywords []string // config extra_exclude_keywords
	PreviousAssetName     string   // 上次安装成功的资产名（用于骨架相似度加分）
}

type ScoredCandidate struct {
	Asset     Asset
	ArchLabel string
	Tier      int
	Score     int
	Note      string
}

type ExcludedAsset struct {
	Name     string
	Reason   string
	Category string // other_os | arch | web_setup | metadata | checksum_sig | symbols | ext | pkg_pref | include_kw | exclude_kw
	Rule     string // 若因关键词排除，命中的具体规则
}

type MatchResult struct {
	Status        MatchStatus
	SubReason     string // no_asset_for_arch | filtered_by_keywords | archive_only_empty | exe_only_empty | ambiguous
	TargetArch    string
	Selected      *Asset
	TopCandidates []ScoredCandidate // 最高优先级组按评分降序的候选（ambiguous 时同分并列在 TiedCandidates）
	Tied          []ScoredCandidate // ambiguous 时得分相同的候选
	Excluded      []ExcludedAsset
	ExcludedStats map[string]int // category -> 计数
	Warnings      []string
	Notes         []string
}

var nonAlnumRe = regexp.MustCompile(`[^a-z0-9]+`)

// 版本号泛化正则：保留前导分隔符捕获组（RE2 无 lookahead），绝不吞掉后面的 -portable、-x64、.zip 等后缀单词。
var versionTokenRe = regexp.MustCompile(`(^|[-_.\s])v?\d+(?:\.\d+){1,3}(?:-(?:alpha|beta|rc|pre|dev)[0-9.]*)?`)

// ResolveArch 把 app.arch 解析成目标机器架构：auto -> runtime.GOARCH 映射（amd64->x64, arm64->arm64, 386->x86）。
func ResolveArch(appArch string) string {
	switch strings.ToLower(strings.TrimSpace(appArch)) {
	case domain.ArchX64, "amd64":
		return domain.ArchX64
	case domain.ArchArm64, "aarch64":
		return domain.ArchArm64
	case domain.ArchX86, "386", "i386", "ia32":
		return domain.ArchX86
	default: // "auto" 或未知时跟随本机
		switch runtime.GOARCH {
		case "arm64":
			return domain.ArchArm64
		case "386":
			return domain.ArchX86
		default:
			return domain.ArchX64
		}
	}
}

// ParseKeywordRules 解析 §7.3 关键词语法：
// 元素内英文逗号或字符串切片元素分隔为多条条件（多条之间 AND），每条内 `|` 分隔 OR 分支；忽略空白项。
func ParseKeywordRules(list []string) [][]string {
	var out [][]string
	for _, item := range list {
		for _, commaPart := range strings.Split(item, ",") {
			var branches []string
			for _, orPart := range strings.Split(commaPart, "|") {
				w := strings.ToLower(strings.TrimSpace(orPart))
				if w != "" {
					branches = append(branches, w)
				}
			}
			if len(branches) > 0 {
				out = append(out, branches)
			}
		}
	}
	return out
}

func ruleMatches(nameLower string, rule []string) bool {
	for _, branch := range rule {
		if strings.Contains(nameLower, branch) {
			return true
		}
	}
	return false
}

func allIncludeRulesMatch(nameLower string, rules [][]string) bool {
	for _, r := range rules {
		if !ruleMatches(nameLower, r) {
			return false
		}
	}
	return true
}

func assetExtLower(name string) string {
	lower := strings.ToLower(name)
	// 分卷 .7z.001 首版不支持：ext 为 .001 自然不满足
	for _, ext := range []string{".zip", ".7z", ".exe", ".msi"} {
		if strings.HasSuffix(lower, ext) {
			return ext
		}
	}
	return ""
}

func tokensOf(s string) map[string]bool {
	parts := nonAlnumRe.Split(strings.ToLower(s), -1)
	m := make(map[string]bool, len(parts))
	for _, p := range parts {
		if p != "" {
			m[p] = true
		}
	}
	return m
}

// assetArchLabel 计算附件架构标签：x64 / arm64 / x86 / universal / unknown。
// 关键：先把 x86_64 / x86-64 归一成 x64 再切 token，避免把 x86_64 拆出独立 token "x86" 误判为 32 位；win32 不单独作 x86 证据。
func assetArchLabel(name string) string {
	norm := strings.ToLower(name)
	norm = strings.ReplaceAll(norm, "x86_64", "x64")
	norm = strings.ReplaceAll(norm, "x86-64", "x64")
	norm = strings.ReplaceAll(norm, "x86 64", "x64")
	tok := tokensOf(norm)

	hasX64 := false
	for _, k := range []string{"x64", "amd64", "win64", "64bit"} {
		if tok[k] {
			hasX64 = true
		}
	}
	if strings.Contains(norm, "64-bit") {
		hasX64 = true
	}
	hasArm64 := false
	for _, k := range []string{"arm64", "aarch64", "arm64v8"} {
		if tok[k] {
			hasArm64 = true
		}
	}
	hasX86 := false
	for _, k := range []string{"x86", "i386", "i686", "ia32", "x32"} {
		if tok[k] {
			hasX86 = true
		}
	}

	switch {
	case hasArm64 && (hasX64 || hasX86):
		return "universal"
	case hasX64 && hasX86:
		return "universal"
	case hasArm64:
		return "arm64"
	case hasX64:
		return "x64"
	case hasX86:
		return "x86"
	default:
		return "unknown"
	}
}

func hasWindowsToken(tok map[string]bool) bool {
	for _, k := range []string{"win", "windows", "win32", "win64"} {
		if tok[k] {
			return true
		}
	}
	return false
}

// hardExclude 返回排除原因与统计类别（空 reason 表示通过硬排除）。先于任何偏好排序执行。
func hardExclude(name string, targetArch string) (reason, category string) {
	lower := strings.ToLower(name)
	tok := tokensOf(lower)

	// 1. 非 Windows 明确标识（词边界 token，不误伤 machine）
	if strings.Contains(lower, "darwin") {
		return "文件名声明 Darwin/macOS 平台", "other_os"
	}
	for _, k := range []string{"macos", "mac", "osx", "apple", "dmg"} {
		if tok[k] {
			return "文件名声明 macOS 平台（token: " + k + "）", "other_os"
		}
	}
	if tok["linux"] || tok["ubuntu"] || tok["debian"] || tok["fedora"] || tok["appimage"] {
		if !hasWindowsToken(tok) {
			return "文件名声明 Linux 平台且未声明 Windows", "other_os"
		}
	}
	if tok["android"] || tok["apk"] || strings.HasSuffix(lower, ".apk") {
		return "文件名声明 Android 平台", "other_os"
	}
	for _, pkgExt := range []string{".deb", ".rpm", ".dmg", ".appimage", ".snap", ".flatpak", ".pkg.tar.zst", ".msixbundle", ".appx"} {
		if strings.HasSuffix(lower, pkgExt) {
			return "包管理器专用格式（不适合纯解包）：" + pkgExt, "other_os"
		}
	}

	// 2. 具名非安装包文件（先于通用扩展名归类，保证 UI 排除统计中的 Web Setup / blockmap 分类准确）
	for _, kw := range []string{"web-setup", "websetup", "web setup"} {
		if strings.Contains(lower, kw) {
			return "联网下载器 Web Setup（安装包内无应用本体，硬排除）", "web_setup"
		}
	}
	if strings.HasSuffix(lower, ".blockmap") || strings.Contains(lower, ".blockmap") ||
		strings.Contains(lower, "latest.yml") || strings.Contains(lower, "app-update.yml") || strings.Contains(lower, "update-info.json") {
		return "差分更新元数据或索引文件（非程序包）", "metadata"
	}
	// Tauri 更新器专用中间包（*.nsis.zip / *.msi.zip，例如 pot-desktop 的 pot_3.0.7_x64-setup.nsis.zip）：
	// 内部是供 Tauri 更新器执行的 NSIS 脚本/临时结构而非干净程序目录，且文件名带 "-setup" 极易被误当普通 zip 选中。
	if strings.HasSuffix(lower, ".nsis.zip") || strings.HasSuffix(lower, ".msi.zip") {
		return "Tauri 更新器专用压缩包（.nsis.zip / .msi.zip 内部为更新脚本而非程序本体，非直接安装包）", "metadata"
	}
	for _, kw := range []string{"checksum", "sha1sums", "shasums", "sha256", "sha512", "md5"} {
		if strings.Contains(lower, kw) {
			return "哈希校验或签名清单文件（含 " + kw + "）", "checksum_sig"
		}
	}
	for _, suf := range []string{".sig", ".asc", ".pem", ".cer", ".txt"} {
		if strings.HasSuffix(lower, suf) {
			return "签名或说明文本文件（后缀 " + suf + "）", "checksum_sig"
		}
	}
	for _, kw := range []string{"symbols", "debug-symbols", "pdb.zip", "dsym"} {
		if strings.Contains(lower, kw) {
			return "符号表或调试符号包（" + kw + "）", "symbols"
		}
	}

	// 3. 通用扩展名白名单兜底（仅支持 .zip/.7z/.exe/.msi；.tar.gz 与 .7z.001 分卷不支持）
	if !strings.HasSuffix(lower, ".zip") && !strings.HasSuffix(lower, ".7z") && !strings.HasSuffix(lower, ".exe") && !strings.HasSuffix(lower, ".msi") {
		return "扩展名不在支持集合（仅支持 .zip/.7z/.exe/.msi，不支持 tar.gz 或分卷包）", "ext"
	}

	// 7. 非目标架构过滤
	archLabel := assetArchLabel(name)
	switch targetArch {
	case domain.ArchX64:
		if archLabel == "arm64" {
			return "ARM64 架构附件（当前目标架构为 x64）", "arch"
		}
		if archLabel == "x86" {
			return "32 位 x86 架构附件（当前目标架构为 x64）", "arch"
		}
	case domain.ArchX86:
		if archLabel != "x86" && archLabel != "unknown" {
			return "非 x86 架构附件（当前目标架构为 x86）", "arch"
		}
	case domain.ArchArm64:
		// arm64 的 x64 回退在候选分级阶段处理：先不排除 x64，把降级标记放进评分与警告
		if archLabel == "x86" {
			return "32 位 x86 架构附件（目标为 arm64）", "arch"
		}
	}
	return "", ""
}

// MatchAssets 对目标 Release 的附件执行完整匹配（硬排除 → 补充关键词 → 包优先级分组 → 组内评分 → 唯一/并列判定）。
func MatchAssets(assets []Asset, opts MatchOptions) MatchResult {
	res := MatchResult{
		TargetArch:    ResolveArch(opts.Arch),
		ExcludedStats: make(map[string]int),
	}
	pref := opts.PackagePreference
	if pref == "" {
		pref = domain.PkgArchiveFirst
	}

	incRules := ParseKeywordRules(opts.IncludeKeywords)
	excRules := ParseKeywordRules(append(append([]string{}, opts.ExcludeKeywords...), opts.GlobalExcludeKeywords...))

	type filteredCand struct {
		asset     Asset
		archLabel string
	}
	var afterHard []filteredCand
	var afterKw []filteredCand
	excludedByInclude := 0
	excludedByExclude := 0

	for _, a := range assets {
		if a.Name == "" {
			continue
		}
		if reason, cat := hardExclude(a.Name, res.TargetArch); reason != "" {
			res.Excluded = append(res.Excluded, ExcludedAsset{Name: a.Name, Reason: reason, Category: cat})
			res.ExcludedStats[cat]++
			continue
		}
		afterHard = append(afterHard, filteredCand{asset: a, archLabel: assetArchLabel(a.Name)})
	}

	for _, c := range afterHard {
		lower := strings.ToLower(c.asset.Name)
		// 排除关键词：命中任意一条规则（任一 OR 分支）即排除
		excluded := false
		for _, r := range excRules {
			if ruleMatches(lower, r) {
				matchedBranch := ""
				for _, b := range r {
					if strings.Contains(lower, b) {
						matchedBranch = b
						break
					}
				}
				res.Excluded = append(res.Excluded, ExcludedAsset{
					Name: c.asset.Name, Reason: "命中排除关键词「" + matchedBranch + "」", Category: "exclude_kw", Rule: strings.Join(r, "|"),
				})
				res.ExcludedStats["exclude_kw"]++
				excludedByExclude++
				excluded = true
				break
			}
		}
		if excluded {
			continue
		}
		// 包含关键词：必须每条规则都至少命中一个 OR 分支
		if !allIncludeRulesMatch(lower, incRules) {
			res.Excluded = append(res.Excluded, ExcludedAsset{
				Name: c.asset.Name, Reason: "未满足全部附加包含关键词", Category: "include_kw",
			})
			res.ExcludedStats["include_kw"]++
			excludedByInclude++
			continue
		}
		afterKw = append(afterKw, c)
	}

	if len(afterKw) == 0 {
		res.Status = MatchNoAsset
		switch {
		case len(afterHard) == 0:
			res.SubReason = "no_asset_for_arch"
		case excludedByInclude > 0 && excludedByExclude > 0:
			res.SubReason = "filtered_by_keywords"
		case excludedByInclude > 0:
			res.SubReason = "filtered_by_keywords"
		default:
			res.SubReason = "filtered_by_keywords"
		}
		return res
	}

	// 按包优先级分组：tier 数字越小优先级越高
	tierOf := func(a Asset) (tier int, ok bool) {
		switch assetExtLower(a.Name) {
		case ".zip", ".7z":
			switch pref {
			case domain.PkgExeFirst:
				return 1, true
			default:
				return 0, true
			}
		case ".exe":
			switch pref {
			case domain.PkgExeFirst, domain.PkgExeOnly:
				return 0, true
			default:
				return 1, true
			}
		case ".msi":
			return 2, true
		}
		return 3, false
	}

	type tierCand struct {
		ScoredCandidate
	}
	groups := make(map[int][]tierCand)
	for _, c := range afterKw {
		tier, ok := tierOf(c.asset)
		if !ok {
			continue
		}
		if pref == domain.PkgArchiveOnly && assetExtLower(c.asset.Name) != ".zip" && assetExtLower(c.asset.Name) != ".7z" {
			// archive_only 不选 EXE 和 MSI
			res.Excluded = append(res.Excluded, ExcludedAsset{
				Name: c.asset.Name, Reason: "当前为只用压缩包模式（archive_only），排除 EXE/MSI", Category: "pkg_pref",
			})
			res.ExcludedStats["pkg_pref"]++
			continue
		}
		if pref == domain.PkgExeOnly && assetExtLower(c.asset.Name) != ".exe" {
			// exe_only（单体 EXE 直通）只收裸 EXE，绝不选 ZIP/7z/MSI
			res.Excluded = append(res.Excluded, ExcludedAsset{
				Name: c.asset.Name, Reason: "当前为只选单体 EXE 模式（exe_only），排除 ZIP/7z/MSI（不解包）", Category: "pkg_pref",
			})
			res.ExcludedStats["pkg_pref"]++
			continue
		}
		sc, _, _ := scoreCandidate(c.asset, c.archLabel, res.TargetArch, pref, tier, opts.PreviousAssetName)
		groups[tier] = append(groups[tier], tierCand{ScoredCandidate: sc})
	}

	// 最高优先级非空组
	bestTier := -1
	for t := range groups {
		if len(groups[t]) > 0 && (bestTier < 0 || t < bestTier) {
			bestTier = t
		}
	}
	if bestTier < 0 {
		res.Status = MatchNoAsset
		switch pref {
		case domain.PkgExeOnly:
			res.SubReason = "exe_only_empty"
		case domain.PkgArchiveOnly:
			res.SubReason = "archive_only_empty"
		default:
			res.SubReason = "no_asset_for_arch"
		}
		return res
	}

	topGroup := groups[bestTier]
	sort.SliceStable(topGroup, func(i, j int) bool {
		return topGroup[i].Score > topGroup[j].Score
	})
	res.TopCandidates = make([]ScoredCandidate, len(topGroup))
	for i, tc := range topGroup {
		res.TopCandidates[i] = tc.ScoredCandidate
	}

	topScore := topGroup[0].Score
	var tied []ScoredCandidate
	for _, tc := range topGroup {
		if tc.Score == topScore {
			tied = append(tied, tc.ScoredCandidate)
		}
	}

	if len(tied) > 1 {
		res.Status = MatchAmbiguous
		res.SubReason = "ambiguous"
		res.Tied = tied
		for _, tc := range tied {
			_, w, n := scoreCandidate(tc.Asset, tc.ArchLabel, res.TargetArch, pref, tc.Tier, opts.PreviousAssetName)
			res.Warnings = appendUniqueStr(res.Warnings, w...)
			res.Notes = appendUniqueStr(res.Notes, n...)
		}
		return res
	}

	res.Status = MatchUnique
	sel := topGroup[0].Asset
	res.Selected = &sel
	_, w, n := scoreCandidate(topGroup[0].Asset, topGroup[0].ArchLabel, res.TargetArch, pref, topGroup[0].Tier, opts.PreviousAssetName)
	res.Warnings = appendUniqueStr(res.Warnings, w...)
	res.Notes = appendUniqueStr(res.Notes, n...)
	return res
}

func scoreCandidate(a Asset, archLabel, targetArch, pref string, tier int, prevName string) (ScoredCandidate, []string, []string) {
	sc := ScoredCandidate{Asset: a, ArchLabel: archLabel, Tier: tier}
	var warnings, notes []string

	// 架构匹配分（精确 > unknown / universal > arm64 降级 x64）
	switch targetArch {
	case domain.ArchArm64:
		switch archLabel {
		case "arm64":
			sc.Score += 300
		case "unknown":
			sc.Score += 180
		case "x64":
			sc.Score += 60
		default:
			sc.Score += 60
		}
	case domain.ArchX86:
		if archLabel == "x86" {
			sc.Score += 300
		} else {
			sc.Score += 180 // unknown 降权
		}
	default: // x64
		switch archLabel {
		case "x64":
			sc.Score += 300
		case "unknown":
			sc.Score += 200
		case "universal":
			sc.Score += 170
		}
	}

	lower := strings.ToLower(a.Name)
	isArchive := assetExtLower(a.Name) == ".zip" || assetExtLower(a.Name) == ".7z"
	if strings.Contains(lower, "portable") {
		if isArchive {
			sc.Score += 40
		} else if pref == domain.PkgExeOnly {
			// 单体直通下 portable EXE 通常正是免安装单文件本体，加大权重
			sc.Score += 40
		} else {
			sc.Score += 5
		}
	}
	if pref == domain.PkgExeOnly {
		tok := tokensOf(lower)
		if tok["setup"] || tok["installer"] || tok["install"] {
			sc.Score -= 40
			warnings = append(warnings, "该 EXE 文件名含 setup/installer，可能是安装程序而非免安装单体文件；直通模式只复制不运行，若运行后出现安装向导请改用普通解包模式")
		}
	}

	// Windows 原生 MSVC 构建优先于 MinGW/GNU 交叉构建（如 ripgrep 的 x86_64-pc-windows-msvc.zip 与 -gnu.zip 同分歧义问题）；
	// 用户确需 GNU 版可通过 include_keywords 显式写 "gnu" 选中。
	if strings.Contains(lower, "msvc") {
		sc.Score += 20
		notes = append(notes, "Windows 原生 MSVC 构建（优先于 GNU/MinGW 交叉构建）")
	}
	// 特殊运行时捆绑/修复变体降权（如 pot-desktop 的 *_fix_webview2_runtime-setup.exe，仅给 WebView2 损坏系统兜底）：
	// 保证标准版优先自动命中，特殊变体仍可通过关键词显式选用。
	if strings.Contains(lower, "webview2") {
		sc.Score -= 30
		notes = append(notes, "捆绑/修复 WebView2 运行时的特殊变体（优先标准版，仅在普通版运行异常时选用）")
	}

	// 上次成功安装的资产名骨架相似度加分（去版本号后一致则优先沿用同形态包）
	if prevName != "" {
		if assetSkeleton(a.Name) == assetSkeleton(prevName) {
			sc.Score += 50
		}
	}

	if archLabel == "universal" {
		notes = append(notes, "未区分架构的通用包，请确认")
	}
	if assetExtLower(a.Name) == ".msi" {
		notes = append(notes, "MSI 解包文件名可能需人工确认")
	}
	if targetArch == domain.ArchArm64 && archLabel == "x64" {
		warnings = append(warnings, "该附件为 x64 包，将以 x64 兼容模式运行（性能与兼容性可能受限）")
	}
	return sc, warnings, notes
}

func assetSkeleton(name string) string {
	s := strings.ToLower(name)
	s = versionTokenRe.ReplaceAllString(s, "${1}<ver>")
	return s
}

func appendUniqueStr(dst []string, items ...string) []string {
	for _, it := range items {
		if it == "" {
			continue
		}
		dup := false
		for _, d := range dst {
			if d == it {
				dup = true
				break
			}
		}
		if !dup {
			dst = append(dst, it)
		}
	}
	return dst
}

// SuggestKeywords 在用户从并列候选中点选某一个时，自动提取能把候选收敛到唯一命中的建议包含关键词（§7.4）。
// 只返回能使当前候选池唯一命中的关键词列表；找不到时返回 nil。
func SuggestKeywords(assets []Asset, chosenName string, opts MatchOptions) []string {
	// 先提取目标文件名中有区分度的 token（排除纯数字、版本号与通用架构词）
	generic := map[string]bool{
		"x64": true, "amd64": true, "win64": true, "win": true, "windows": true,
		"x86": true, "win32": true, "64": true, "32": true, "64bit": true,
		"zip": true, "7z": true, "exe": true, "msi": true, "setup": true, "installer": true,
		"v": true, "latest": true, "release": true,
	}
	nameTokens := nonAlnumRe.Split(strings.ToLower(chosenName), -1)
	var featureTokens []string
	seen := map[string]bool{}
	for _, tk := range nameTokens {
		if len(tk) < 2 || generic[tk] || seen[tk] || regexp.MustCompile(`^\d+(\.\d+)*$`).MatchString(tk) {
			continue
		}
		// 跳过纯版本片段
		if strings.HasPrefix(tk, "v") && len(tk) > 1 && tk[1] >= '0' && tk[1] <= '9' {
			continue
		}
		seen[tk] = true
		featureTokens = append(featureTokens, tk)
	}

	// 逐个测试单独关键词，能直接收敛唯一命中的最短/最直观关键词优先
	for _, tk := range featureTokens {
		testOpts := opts
		testOpts.IncludeKeywords = append(append([]string{}, opts.IncludeKeywords...), tk)
		r := MatchAssets(assets, testOpts)
		if r.Status == MatchUnique && r.Selected != nil && strings.EqualFold(r.Selected.Name, chosenName) {
			return []string{tk}
		}
	}
	// 单个不够时尝试两两组合（最多两个新增关键词，保持规则可读）
	for i := 0; i < len(featureTokens); i++ {
		for j := i + 1; j < len(featureTokens); j++ {
			testOpts := opts
			testOpts.IncludeKeywords = append(append([]string{}, opts.IncludeKeywords...), featureTokens[i], featureTokens[j])
			r := MatchAssets(assets, testOpts)
			if r.Status == MatchUnique && r.Selected != nil && strings.EqualFold(r.Selected.Name, chosenName) {
				return []string{featureTokens[i], featureTokens[j]}
			}
		}
	}
	return nil
}

// SelectTargetRelease 按 §6.3 规则从 /releases?per_page=10 列表挑选目标 Release（不按语义版本跨 tag 猜最新，保留 GitHub 返回顺序）。
// 返回：目标 Release（可能 nil）、错误码（空表示成功）、用户可读说明。
func SelectTargetRelease(releases []Release, includePrerelease bool) (*Release, string, string) {
	var nonDraftPublished []Release
	var nonDraftPrereleaseCount int
	for _, r := range releases {
		if r.Draft {
			continue
		}
		nonDraftPrereleaseCountAll := r.Prerelease
		if nonDraftPrereleaseCountAll {
			nonDraftPrereleaseCount++
		}
		if r.PublishedAt == nil || strings.TrimSpace(*r.PublishedAt) == "" {
			continue // 未发布的 draft 外草稿态项跳过
		}
		if !includePrerelease && r.Prerelease {
			continue
		}
		nonDraftPublished = append(nonDraftPublished, r)
	}

	if len(nonDraftPublished) > 0 {
		r := nonDraftPublished[0]
		return &r, "", "选中正式版/预览版第一条已发布 Release: " + r.TagName
	}
	if len(releases) == 0 {
		return nil, domain.ErrNoRelease, "该仓库尚未发布任何 Release"
	}
	// 有原始非空记录但被全部过滤：区分“全是预览版”和“全是 draft”
	if nonDraftPrereleaseCount > 0 && !includePrerelease {
		return nil, domain.ErrOnlyPrerelease, "该仓库目前只有预览版（预发布）Release，可在「高级选项」开启“包含预览版”"
	}
	return nil, domain.ErrNoRelease, "该仓库尚未发布任何已发布的正式 Release"
}
