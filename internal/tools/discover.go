package tools

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/qingyu910/ghstash/internal/domain"
)

// orderedToolSpecs 定义 3 个工具的查找顺序与 exe 文件名候选（dark 优先 dark.exe，同目录无 dark.exe 时兼容 wix.exe）。
var orderedToolSpecs = []struct {
	id        string
	manualKey string
	exeNames  []string
}{
	{id: ID7z, manualKey: "seven_zip", exeNames: []string{"7z.exe"}},
	{id: IDInnoUnp, manualKey: "innounp", exeNames: []string{"innounp.exe"}},
	{id: IDDark, manualKey: "dark", exeNames: []string{"dark.exe", "wix.exe"}},
}

// Discover 按 §8.2 五级优先级查找全部 3 个工具，返回顺序固定为 [7z, innounp, dark] 的候选列表。
// 每个工具取“第一个通过存在性验证”的候选；用户手填路径无效时记录 ManualNote 并继续后续自动查找。
func Discover(opts DiscoverOptions) []ToolCandidate {
	manualByKey := map[string]string{
		"seven_zip": opts.Manual.SevenZip,
		"innounp":   opts.Manual.Innounp,
		"dark":      opts.Manual.Dark,
	}
	out := make([]ToolCandidate, 0, len(orderedToolSpecs))
	for _, spec := range orderedToolSpecs {
		c := discoverOne(opts, spec.id, manualByKey[spec.manualKey], spec.exeNames)
		out = append(out, c)
	}
	return out
}

func discoverOne(opts DiscoverOptions, id, manual string, exeNames []string) ToolCandidate {
	c := ToolCandidate{ID: id, Kind: kindForToolAndFile(id, ""), Found: false}

	// ---- 1. manual 手动覆盖 ----
	if m := strings.TrimSpace(manual); m != "" {
		m = domain.ExpandEnvString(m)
		m = strings.Trim(m, `"`)
		candPath := resolveManualPath(m, exeNames)
		if candPath != "" {
			cand := buildCandidateFromExe(candPath, SourceManual, id)
			if cand.Found {
				c = cand
				c.ID = id
				c.Kind = kindForToolAndFile(id, c.ExePath)
				return c
			}
		}
		c.ManualNote = "手动指定的路径不存在或无效（" + m + "），已回退自动检测"
	}

	// ---- 2. 当前进程 PATH ----
	pathEnv := opts.env("PATH")
	for _, dir := range splitPathList(pathEnv) {
		if c2, ok := searchInDir(dir, exeNames, id, SourcePath); ok {
			c2.ManualNote = c.ManualNote
			return c2
		}
	}

	// ---- 3. Scoop 环境变量 SCOOP / SCOOP_GLOBAL（进程环境缺失时补查注册表） ----
	scoopRoots := make([]string, 0, 2)
	for _, key := range []string{"SCOOP", "SCOOP_GLOBAL"} {
		v := strings.TrimSpace(opts.env(key))
		if v == "" {
			if rv, ok := opts.regEnv(key); ok {
				v = strings.TrimSpace(rv)
			}
		}
		if v == "" {
			continue
		}
		v = expandWindowsEnv(v)
		if filepath.IsAbs(v) {
			// 去重
			dup := false
			for _, old := range scoopRoots {
				if strings.EqualFold(old, v) {
					dup = true
					break
				}
			}
			if !dup {
				scoopRoots = append(scoopRoots, v)
			}
		}
	}
	for _, root := range scoopRoots {
		shimDir := filepath.Join(root, "shims")
		if c2, ok := searchInDir(shimDir, exeNames, id, SourceScoopEnv); ok {
			c2.ManualNote = c.ManualNote
			return c2
		}
	}

	// ---- 4. 注册表用户/系统 PATH 补充（新装工具但本进程 PATH 未刷新场景） ----
	for _, rawPathVal := range opts.regPaths() {
		for _, dir := range splitPathList(expandWindowsEnv(rawPathVal)) {
			if c2, ok := searchInDir(dir, exeNames, id, SourceRegistryPath); ok {
				c2.ManualNote = c.ManualNote
				return c2
			}
		}
	}

	// ---- 5. 常见固定安装位置兜底（仅 7z） ----
	if id == ID7z {
		pfDirs := []string{
			strings.TrimSpace(opts.env("ProgramFiles")),
			strings.TrimSpace(opts.env("ProgramFiles(x86)")),
		}
		seen := map[string]bool{}
		for _, pf := range pfDirs {
			if pf == "" || !filepath.IsAbs(pf) || seen[strings.ToLower(pf)] {
				continue
			}
			seen[strings.ToLower(pf)] = true
			p := filepath.Join(pf, "7-Zip", "7z.exe")
			if isRegularFile(p) {
				c2 := buildCandidateFromExe(p, SourceFixed, id)
				c2.ManualNote = c.ManualNote
				return c2
			}
		}
	}

	return c
}

// resolveManualPath 处理用户手动指定的路径：可以是 exe 文件本身、所在目录、Scoop shim 目录或 .shim 文件本身。
func resolveManualPath(m string, exeNames []string) string {
	m = filepath.Clean(m)
	low := strings.ToLower(m)
	if strings.HasSuffix(low, ".shim") {
		// 用户直接选了 .shim：对应同目录同名 .exe 作为入口再经 shim 解析
		exePath := strings.TrimSuffix(m, filepath.Ext(m)) + ".exe"
		if isRegularFile(exePath) {
			return exePath
		}
		return m // 由 buildCandidateFromExe 再尝试处理（找不到 exe 则 Found=false）
	}
	if st, err := os.Stat(m); err == nil && st.IsDir() {
		for _, n := range exeNames {
			p := filepath.Join(m, n)
			if isRegularFile(p) {
				return p
			}
		}
		return ""
	}
	// m 看起来像目录（末尾带分隔符但目录暂不可访问）或就是文件路径
	for _, n := range exeNames {
		p := filepath.Join(m, n)
		if isRegularFile(p) {
			return p
		}
	}
	if isRegularFile(m) {
		return m
	}
	return ""
}

// searchInDir 在目录 dir 中按 exeNames 顺序查找可执行文件；同名 .shim 存在时优先解析真实 exe。
func searchInDir(dir string, exeNames []string, id, source string) (ToolCandidate, bool) {
	dir = strings.TrimSpace(dir)
	if dir == "" || strings.HasPrefix(dir, `\\`) && dir == `\` {
		return ToolCandidate{}, false
	}
	for _, name := range exeNames {
		exePath := filepath.Join(dir, name)
		if !isRegularFile(exePath) {
			continue
		}
		c := buildCandidateFromExe(exePath, source, id)
		if c.Found {
			return c, true
		}
	}
	return ToolCandidate{}, false
}

// buildCandidateFromExe 构造候选：若同名 `.shim` 存在则解析真实 exe，失败时回退 shim 本体并记录 ShimWarning（§8.2）。
func buildCandidateFromExe(exePath, source, id string) ToolCandidate {
	exePath = filepath.Clean(exePath)
	c := ToolCandidate{
		ID:      id,
		ExePath: exePath,
		Dir:     exeDirOf(exePath),
		Source:  source,
		Kind:    kindForToolAndFile(id, exePath),
		Found:   isRegularFile(exePath),
	}
	if !c.Found {
		return c
	}

	// 若传入的是 .shim 文件本身则直接解析；否则看旁边有无同名 .shim
	shimPath := ""
	if strings.EqualFold(filepath.Ext(exePath), ".shim") {
		shimPath = exePath
	} else {
		ext := filepath.Ext(exePath)
		candidateShim := strings.TrimSuffix(exePath, ext) + ".shim"
		if isRegularFile(candidateShim) {
			shimPath = candidateShim
		}
	}

	if shimPath != "" {
		if realExe, err := ResolveShim(shimPath); err == nil && isRegularFile(realExe) {
			c.ExePath = realExe
			c.Dir = exeDirOf(realExe)
			c.ViaShim = true
			c.ShimPath = shimPath
			c.Kind = kindForToolAndFile(id, realExe)
		} else if err != nil {
			if strings.EqualFold(filepath.Ext(exePath), ".shim") {
				// 用户手动直接给了 .shim 文件且解析失败：不能把文本 .shim 当可执行文件返回
				c.Found = false
				c.ExePath = ""
				c.ShimWarning = ".shim 解析失败：" + err.Error()
			} else {
				c.ShimWarning = ".shim 解析失败，已回退使用 shim 本体：" + err.Error()
			}
		}
	}
	return c
}

func kindForToolAndFile(id, exePath string) string {
	if id == IDDark && exePath != "" && strings.EqualFold(filepath.Base(exePath), "wix.exe") {
		return KindWixCLI
	}
	switch id {
	case ID7z:
		return Kind7z
	case IDInnoUnp:
		return KindInnoUnp
	default:
		return KindDark
	}
}

func isRegularFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Mode().IsRegular()
}

// splitPathList 按 Windows PATH 分号拆分目录，逐项 TrimSpace 并去掉包裹双引号（§8.2），跳过空段防 cwd 劫持。
func splitPathList(s string) []string {
	parts := strings.Split(s, ";")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		p = strings.Trim(p, `"`)
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		out = append(out, filepath.Clean(p))
	}
	return out
}
