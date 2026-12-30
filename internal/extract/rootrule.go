package extract

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/win32"
)

// 版本号保守泛化正则（§9.7.3）：
// 整段版本号 `1.2.3` / `v1.2` / `2.0.0-rc.1` -> `*`；
// 段尾分隔符+版本号 `pot-3.0.7` -> `pot-*`、`MyApp 1.2.0` -> `MyApp *`（`app-64` 无 `.` 绝不匹配！）。
var (
	wholeSegVerRe = regexp.MustCompile(`^v?\d+\.\d+(\.\d+)?([-._][0-9A-Za-z]+)*$`)
	tailSegVerRe  = regexp.MustCompile(`^(.*?)([-_\s])v?\d+\.\d+(\.\d+)?([-._][0-9A-Za-z]+)*$`)
)

// ToRootPattern 把用户选中的解包根下相对目录（如 `pot-3.0.7\bin`、`{app}`、`.`）泛化为可跨版本复用的 root_pattern。
// 输出分隔符统一为 Windows 反斜杠 `\`（与文档 `root_pattern` JSON 示例 `"pot-*\\bin"` 一致）。
func ToRootPattern(rel string) string {
	r := strings.ReplaceAll(strings.TrimSpace(rel), `\`, `/`)
	if r == "" || r == "." || r == "./" {
		return "."
	}
	r = path.Clean(r)
	if r == "." || r == "/" {
		return "."
	}
	parts := strings.Split(strings.Trim(r, "/"), "/")
	out := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		out = append(out, generalizeSegment(seg))
	}
	if len(out) == 0 {
		return "."
	}
	return strings.Join(out, `\`)
}

func generalizeSegment(seg string) string {
	if wholeSegVerRe.MatchString(seg) {
		return "*"
	}
	if m := tailSegVerRe.FindStringSubmatch(seg); m != nil && m[1] != "" {
		// m[1] 前缀 + m[2] 分隔符 + "*"（保留原分隔符 `-` / `_` / 空格）
		return m[1] + m[2] + "*"
	}
	return seg
}

// MatchSegment 自定义目录段匹配（§9.7.3）：
// 支持段内 `*` 通配（ToRootPattern 的 `pot-3.0.7` -> `pot-*` 正依赖于此）；"*" 单独作为整段时匹配任意非空段名；
// 除 `*` 外所有其他字符（含 `[`、`?` 等）一律按字面量比较，绝不走 filepath.Match 把 `[` 当字符组语法。
func MatchSegment(patternSeg, name string) bool {
	return matchGlobSegment(patternSeg, name)
}

// ResolveRootPattern 按 root_pattern 从解包逻辑根 rootC 逐级匹配真实子目录（§9.7.3）。
// 返回全部匹配到的目录绝对路径（长度 0 表示未匹配；>1 表示歧义；恰好 1 由上层再做 .exe 校验）。
func ResolveRootPattern(rootC, pattern string) ([]string, error) {
	cleanRoot := filepath.Clean(rootC)
	p := strings.TrimSpace(pattern)
	if p == "" || p == "." || strings.ReplaceAll(p, `\`, "/") == "." {
		if !isDir(cleanRoot) {
			return nil, nil
		}
		return []string{cleanRoot}, nil
	}
	norm := strings.ReplaceAll(p, `\`, "/")
	segs := strings.Split(strings.Trim(norm, "/"), "/")
	cleanSegs := make([]string, 0, len(segs))
	for _, s := range segs {
		if s == "" || s == "." {
			continue
		}
		if s == ".." {
			return nil, domain.NewAppError(domain.ErrUnsafeArchive, "root_rule", "root_pattern 包含 '..' 路径逃逸段，拒绝执行", nil)
		}
		cleanSegs = append(cleanSegs, s)
	}
	if len(cleanSegs) == 0 {
		return []string{cleanRoot}, nil
	}

	current := []string{cleanRoot}
	for _, segPat := range cleanSegs {
		next := make([]string, 0)
		seen := make(map[string]bool)
		for _, dir := range current {
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				// 排除目录联接/符号链接进入匹配
				if info, ierr := e.Info(); ierr == nil && win32.IsReparsePointInfo(info) {
					continue
				}
				if !MatchSegment(segPat, e.Name()) {
					continue
				}
				full := filepath.Clean(filepath.Join(dir, e.Name()))
				key := strings.ToLower(full)
				if !seen[key] {
					seen[key] = true
					next = append(next, full)
				}
			}
		}
		current = next
		if len(current) == 0 {
			return nil, nil
		}
	}
	sort.Strings(current)
	return current, nil
}

// GeneralizePayloadPattern 把用户选中的内层载荷相对路径（如 `$PLUGINSDIR/app-3.0.7.msi` 或 `AttachedContainer/setup-1.2.exe`）
// 泛化为 payload_rule（保留目录段结构并泛化文件名与目录段中的版本号，如 `pot-*-*.msi` 不会过度吞扩展名）。
func GeneralizePayloadPattern(rel string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(rel), `\`, `/`)
	norm = path.Clean(norm)
	parts := strings.Split(norm, "/")
	for i, seg := range parts {
		parts[i] = generalizePayloadSegment(seg)
	}
	return strings.Join(parts, "/")
}

func generalizePayloadSegment(seg string) string {
	ext := filepath.Ext(seg)
	if ext == "" {
		return generalizeSegment(seg)
	}
	lowExt := strings.ToLower(ext)
	// 复合扩展名保持完整（如 .tar.gz 不会进内层，但 .nsis.zip 保持完整）
	if strings.HasSuffix(strings.ToLower(seg), ".nsis.zip") {
		ext = seg[len(seg)-len(".nsis.zip"):]
		lowExt = ".nsis.zip"
		_ = lowExt
	}
	stem := seg[:len(seg)-len(ext)]
	if wholeSegVerRe.MatchString(stem) {
		return "*" + ext
	}
	if m := tailSegVerRe.FindStringSubmatch(stem); m != nil && m[1] != "" {
		return m[1] + m[2] + "*" + ext
	}
	return seg
}

// matchGlobSegment 仅支持 `*` 通配的段名匹配（大小写不敏感，其他字符含 `[` 一律字面量匹配）。
func matchGlobSegment(patternSeg, name string) bool {
	p := strings.ToLower(patternSeg)
	n := strings.ToLower(name)
	if p == "*" {
		return n != ""
	}
	if !strings.Contains(p, "*") {
		return strings.EqualFold(patternSeg, name)
	}
	// 双指针贪心回溯（只支持 '*'，语义直观且无正则注入）：外循环推进文本 n，末尾 '*' 负责吞掉剩余文本。
	i, j := 0, 0
	starPos := -1
	matchPos := 0
	for j < len(n) {
		switch {
		case i < len(p) && p[i] == '*':
			starPos = i
			matchPos = j
			i++
		case i < len(p) && p[i] == n[j]:
			i++
			j++
		case starPos != -1:
			i = starPos + 1
			matchPos++
			j = matchPos
		default:
			return false
		}
	}
	for i < len(p) && p[i] == '*' {
		i++
	}
	return i == len(p)
}

// ResolvePayloadPattern 在解包目录 L1（或 dark ScanRoot）中按 payload_rule 匹配内层载荷文件。
// pattern 支持 `*` 匹配单段目录或文件名通配（分隔符兼容 `\` 与 `/`）。返回去重排序后的绝对文件路径。
func ResolvePayloadPattern(baseDir, pattern string) ([]string, error) {
	baseDir = filepath.Clean(baseDir)
	p := strings.ReplaceAll(strings.TrimSpace(pattern), `\`, "/")
	if p == "" || p == "." {
		return nil, nil
	}
	rawSegs := strings.Split(p, "/")
	segs := make([]string, 0, len(rawSegs))
	for _, s := range rawSegs {
		if s == "" || s == "." {
			continue
		}
		if s == ".." {
			return nil, domain.NewAppError(domain.ErrUnsafeArchive, "payload_rule", "payload_rule 不允许包含 '..' 逃逸段", nil)
		}
		segs = append(segs, s)
	}
	current := []string{baseDir}
	for idx, segPat := range segs {
		last := idx == len(segs)-1
		next := make([]string, 0)
		for _, dir := range current {
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !matchGlobSegment(segPat, e.Name()) {
					continue
				}
				full := filepath.Clean(filepath.Join(dir, e.Name()))
				if last {
					if e.IsDir() {
						continue // payload_rule 指向文件载荷而非目录
					}
					if info, ierr := e.Info(); ierr == nil && !win32.IsReparsePointInfo(info) {
						next = append(next, full)
					}
				} else if e.IsDir() {
					if info, ierr := e.Info(); ierr == nil && !win32.IsReparsePointInfo(info) {
						next = append(next, full)
					}
				}
			}
		}
		current = next
		if len(current) == 0 {
			return nil, nil
		}
	}
	sort.Strings(current)
	return current, nil
}

// ---- 文件名分类启发式（§9.7.2 / §9.5.2） ----

// IsUninstallerName 判断是否为卸载器可执行文件名（前缀 unins / uninstall / uninst 或“卸载”的 .exe）。
func IsUninstallerName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if !strings.HasSuffix(low, ".exe") {
		return false
	}
	return strings.HasPrefix(low, "unins") || strings.HasPrefix(low, "uninstall") ||
		strings.HasPrefix(low, "uninst") || strings.HasPrefix(low, "卸载")
}

// IsRuntimeInstallerName 判断是否为运行库/引导安装器（微软 Edge WebView2、VC++ Redist、DXSetup、.NET ndp 安装器）。
func IsRuntimeInstallerName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if !strings.HasSuffix(low, ".exe") {
		return false
	}
	for _, prefix := range []string{"microsoftedge", "webview2", "vc_redist", "vcredist", "dxsetup", "ndp"} {
		if strings.HasPrefix(low, prefix) {
			return true
		}
	}
	return false
}

// isMainCandidateExe 排除卸载器与运行库安装器后的有效主程序候选（setup.exe 保留但单独标注）。
func isMainCandidateExe(name string) bool {
	if !strings.HasSuffix(strings.ToLower(name), ".exe") {
		return false
	}
	return !IsUninstallerName(name) && !IsRuntimeInstallerName(name)
}

// SuggestedTopIgnores 扫描逻辑根 C 的顶层条目，按 §9.7.2 规则生成默认建议忽略的顶层名称列表与说明。
// - $PLUGINSDIR 固定建议忽略；
// - $TEMP 仅当其内部不含主程序候选（只含运行库安装包或空）时才建议忽略；若含主程序（如 useZip 便携包）则不建议并写提示；
// - 顶层卸载器 .exe、install.log、$R0 建议忽略。
func SuggestedTopIgnores(rootC string) (suggested []string, notes []string, err error) {
	entries, err := os.ReadDir(rootC)
	if err != nil {
		return nil, nil, err
	}
	suggested = []string{}
	for _, e := range entries {
		name := e.Name()
		low := strings.ToLower(name)
		switch {
		case low == "$pluginsdir":
			suggested = append(suggested, name)
		case low == "$temp":
			if e.IsDir() {
				if !dirContainsMainExeCandidate(filepath.Join(rootC, name)) {
					suggested = append(suggested, name)
					notes = append(notes, "$TEMP 内未检测到软件主程序（仅安装器辅助文件或运行库安装包），建议忽略")
				} else {
					notes = append(notes, "$TEMP 内检测到主程序候选（可能是便携包），未默认勾选忽略；建议选择 $TEMP 下具体子目录作为程序根")
				}
			}
		case IsUninstallerName(name):
			suggested = append(suggested, name)
		case low == "install.log" || low == "$r0":
			suggested = append(suggested, name)
		}
	}
	sort.Strings(suggested)
	return suggested, notes, nil
}

func dirContainsMainExeCandidate(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d == nil {
			return nil
		}
		if d.IsDir() {
			// 不深入超过 5 层，避免大目录耗时
			rel, _ := filepath.Rel(dir, p)
			if rel != "." && strings.Count(rel, string(filepath.Separator)) >= 4 {
				return filepath.SkipDir
			}
			return nil
		}
		if isMainCandidateExe(d.Name()) && !strings.EqualFold(d.Name(), "setup.exe") {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}
