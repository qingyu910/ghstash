package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/qingyu910/ghstash/internal/win32"
)

// ExecFunc 执行外部工具探测命令的抽象（单元测试注入假执行器；生产用 DefaultExecFunc 走 Job Object）。
type ExecFunc func(ctx context.Context, exe string, args []string, workDir string, timeout time.Duration) (stdout string, stderr string, exitCode int, err error)

// DefaultExecFunc 基于 win32.RunManagedEx（Job Object 隔离 + stdin NUL + 超时杀整棵树）执行探测命令。
// TailCap 给 8 MiB 确保 7z i 的完整 Formats 段不被截断。
func DefaultExecFunc(ctx context.Context, exe string, args []string, workDir string, timeout time.Duration) (string, string, int, error) {
	res, err := win32.RunManagedEx(ctx, win32.ManagedOptions{
		Exe:     exe,
		Args:    args,
		WorkDir: workDir,
		Timeout: timeout,
		TailCap: 8 * 1024 * 1024,
	})
	return res.StdoutTail, res.StderrTail, res.ExitCode, err
}

// DiscoverAndProbe 先执行自动查找再并发执行能力检测，返回顺序固定为 [7z, innounp, dark] 的状态列表。
func DiscoverAndProbe(ctx context.Context, opts DiscoverOptions, execFn ExecFunc) []ToolStatus {
	cands := Discover(opts)
	return ProbeCapabilities(ctx, cands, execFn)
}

// ProbeCapabilities 对候选列表并发做能力验证（各自带超时，互不串行等待），按输入顺序返回结果。
func ProbeCapabilities(ctx context.Context, cands []ToolCandidate, execFn ExecFunc) []ToolStatus {
	if execFn == nil {
		execFn = DefaultExecFunc
	}
	out := make([]ToolStatus, len(cands))
	var wg sync.WaitGroup
	for i := range cands {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			out[i] = ProbeOne(ctx, cands[i], execFn)
		}(i)
	}
	wg.Wait()
	return out
}

// StatusCache 简单的线程安全工具能力缓存（§8.3：启动时后台异步一次，设置页“重新检测”手动刷新）。
type StatusCache struct {
	refreshMu sync.Mutex
	mu        sync.RWMutex
	states    map[string]ToolStatus
}

func NewStatusCache() *StatusCache {
	return &StatusCache{states: make(map[string]ToolStatus)}
}

// Refresh 重新执行发现与探测并整体替换缓存，返回最新快照（串行执行避免并发重复探测外部进程）。
func (c *StatusCache) Refresh(ctx context.Context, opts DiscoverOptions, execFn ExecFunc) []ToolStatus {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	list := DiscoverAndProbe(ctx, opts, execFn)
	m := make(map[string]ToolStatus, len(list))
	for _, s := range list {
		m[s.ID] = s
	}
	c.mu.Lock()
	c.states = m
	c.mu.Unlock()
	return list
}

// Get 读取某工具的缓存状态；尚未检测返回 ok=false。
func (c *StatusCache) Get(id string) (ToolStatus, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s, ok := c.states[id]
	return s, ok
}

// All 按固定顺序 [7z, innounp, dark] 返回当前缓存快照（未检测的返回 ID/Kind 默认占位）。
func (c *StatusCache) All() []ToolStatus {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]ToolStatus, 0, 3)
	for _, id := range []string{ID7z, IDInnoUnp, IDDark} {
		if s, ok := c.states[id]; ok {
			out = append(out, s)
		} else {
			out = append(out, ToolStatus{ID: id, Kind: kindForToolAndFile(id, ""), Problem: "尚未检测"})
		}
	}
	return out
}

// ProbeOne 对单个工具候选执行能力检测（§8.3）。
func ProbeOne(ctx context.Context, c ToolCandidate, execFn ExecFunc) ToolStatus {
	if execFn == nil {
		execFn = DefaultExecFunc
	}
	s := ToolStatus{
		ID: c.ID, ExePath: c.ExePath, Dir: c.Dir, Source: c.Source, ViaShim: c.ViaShim, Kind: c.Kind,
		Found: c.Found, ManualNote: c.ManualNote, ShimWarning: c.ShimWarning, CheckedAt: time.Now(),
	}
	if !c.Found || strings.TrimSpace(c.ExePath) == "" {
		s.Problem = "未找到可执行文件"
		if s.ManualNote != "" {
			s.Problem = s.ManualNote + "；自动检测也未找到"
		}
		return s
	}

	switch c.ID {
	case ID7z:
		return probe7z(ctx, c, execFn, s)
	case IDInnoUnp:
		return probeInnoUnp(ctx, c, execFn, s)
	default:
		return probeDark(ctx, c, execFn, s)
	}
}

func probe7z(ctx context.Context, c ToolCandidate, execFn ExecFunc, s ToolStatus) ToolStatus {
	s.Kind = Kind7z
	dllPath := filepath.Join(c.Dir, "7z.dll")
	st, err := os.Stat(dllPath)
	s.HasDLL = err == nil && !st.IsDir()

	// workDir 必须设为 7z.exe 所在目录确保 7z.dll 能被加载（§9.3.1）
	stdout, stderr, code, runErr := execFn(ctx, c.ExePath, []string{"i"}, c.Dir, 10*time.Second)
	combined := stdout
	if stderr != "" {
		combined += "\n" + stderr
	}
	s.Version = parse7zVersion(combined)
	s.Formats = parse7zFormats(combined)

	has7z := s.HasFormat("7z")
	hasZip := s.HasFormat("zip")
	hasNsis := s.HasFormat("Nsis")

	if s.HasDLL && has7z && hasZip && hasNsis {
		// 只要 7z.dll 存在且格式表包含 7z/zip/Nsis 即视为完整可用（部分便携版 7z i 退出码非 0 也能正常解压）
		s.Ready = true
	}
	if s.Ready {
		extra := ""
		if s.HasFormat("Compound") {
			extra = "、Compound(MSI)"
		}
		s.CapSummary = fmt.Sprintf("7-Zip %s · 支持 zip、7z、Nsis%s", emptyDashVersion(s.Version), extra)
		return s
	}

	switch {
	case !s.HasDLL:
		s.Problem = "缺少同级 7z.dll（精简版 7za 或不完整目录不支持完整 NSIS 解包），请指定完整 7-Zip"
	case !hasNsis || !hasZip || !has7z:
		s.Problem = "7z 能力探测未确认支持 zip/7z/Nsis（可能是精简版或 7z.dll 版本不匹配）"
	case runErr != nil && !hasNsis:
		s.Problem = "运行 7z i 失败：" + runErr.Error()
	default:
		s.Problem = fmt.Sprintf("7z 检测未就绪（退出码 %d，错误 %v）", code, runErr)
	}
	return s
}

func probeInnoUnp(ctx context.Context, c ToolCandidate, execFn ExecFunc, s ToolStatus) ToolStatus {
	s.Kind = KindInnoUnp
	// §8.3 / §9.3.2 铁律：innounp 不带 -h（-h 是不显示版本头），不带参数才输出帮助与版本
	stdout, stderr, code, runErr := execFn(ctx, c.ExePath, nil, c.Dir, 10*time.Second)
	combined := stdout
	if stderr != "" {
		combined += "\n" + stderr
	}
	s.Version = parseInnoUnpVersion(combined)

	// 只要识别出 innounp 横幅（version 2.x.x）即认为工具可用；某些版本无参退出码可能非 0
	isInnoBanner := strings.Contains(strings.ToLower(combined), "inno setup unpacker")
	if isInnoBanner && s.Version != "" {
		s.Ready = true
		s.CapSummary = "innounp " + s.Version + " · 支持 Inno Setup 安装器"
		return s
	}
	if runErr != nil {
		s.Problem = "innounp 探测失败：" + runErr.Error()
	} else {
		s.Problem = fmt.Sprintf("未识别出 innounp 版本横幅（退出码 %d）", code)
	}
	return s
}

func probeDark(ctx context.Context, c ToolCandidate, execFn ExecFunc, s ToolStatus) ToolStatus {
	if c.Kind == KindWixCLI || strings.EqualFold(filepath.Base(c.ExePath), "wix.exe") {
		s.Kind = KindWixCLI
		stdout, stderr, code, runErr := execFn(ctx, c.ExePath, []string{"--version"}, c.Dir, 10*time.Second)
		combined := strings.TrimSpace(stdout + "\n" + stderr)
		if runErr == nil && code == 0 {
			s.Ready = true
			ver := strings.Fields(combined)
			if len(ver) > 0 {
				s.Version = ver[len(ver)-1]
			}
			s.CapSummary = "WiX CLI (wix.exe) " + s.Version + " · 支持 Burn Bundle 解包"
			return s
		}
		s.Problem = fmt.Sprintf("wix.exe 探测失败（退出码 %d）", code)
		return s
	}

	s.Kind = KindDark
	stdout, stderr, code, runErr := execFn(ctx, c.ExePath, []string{"-?"}, c.Dir, 10*time.Second)
	combined := stdout
	if stderr != "" {
		combined += "\n" + stderr
	}
	s.Version = parseDarkVersion(combined)
	if strings.Contains(strings.ToLower(combined), "windows installer xml toolset") && s.Version != "" {
		s.Ready = true
		s.CapSummary = "dark " + s.Version + " · 支持 WiX Burn Bundle 外层解包"
		return s
	}
	if runErr != nil {
		s.Problem = "dark 探测失败：" + runErr.Error()
	} else {
		s.Problem = fmt.Sprintf("未识别出 dark 版本横幅（退出码 %d）", code)
	}
	return s
}

var (
	ver7zRe   = regexp.MustCompile(`(?i)7-Zip\s+([0-9]+\.[0-9.]+)`)
	verInnoRe = regexp.MustCompile(`(?i)version\s+([0-9]+\.[0-9.]+)`)
	verDarkRe = regexp.MustCompile(`(?i)Decompiler\s+version\s+([0-9]+\.[0-9.]+)`)
)

func parse7zVersion(out string) string {
	m := ver7zRe.FindStringSubmatch(out)
	if len(m) >= 2 {
		return m[1]
	}
	return ""
}

func parseInnoUnpVersion(out string) string {
	m := verInnoRe.FindStringSubmatch(out)
	if len(m) >= 2 {
		return m[1]
	}
	return ""
}

func parseDarkVersion(out string) string {
	m := verDarkRe.FindStringSubmatch(out)
	if len(m) >= 2 {
		return m[1]
	}
	// 某些构建输出为 "Windows Installer XML Toolset Decompiler version x.y"
	m = regexp.MustCompile(`(?i)version\s+([0-9]+\.[0-9.]+)`).FindStringSubmatch(out)
	if len(m) >= 2 {
		return m[1]
	}
	return ""
}

// parse7zFormats 解析 `7z i` 的 Formats: 与 Codecs: 之间的格式名列。
// 真机 26.03 实测行结构（已核对全部 58 行）：
//   - 首 token：索引数字（Hash 行无索引，首 token 直接是 flags）；
//   - flags1：22~23 字符的字母/点/加号掩码（含 '.' 且长度 >= 20）；
//   - 可选 flags2：5 字符且含 '.' 的掩码（如 `w...0`、`.u..1`、`wu.n1`、`wud.0`）；
//   - 下一个 token 即格式名（7z、zip、Nsis、Compound...）；后续 token 是扩展名与签名偏移，不取。
func parse7zFormats(out string) []string {
	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	inFormats := false
	seen := make(map[string]bool)
	var names []string

	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(strings.ToLower(trimmed), "formats:") {
			inFormats = true
			continue
		}
		if !inFormats {
			continue
		}
		if strings.HasPrefix(strings.ToLower(trimmed), "codecs:") || strings.HasPrefix(trimmed, "----------") {
			break
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "-") {
			continue
		}

		tokens := strings.Fields(trimmed)
		if len(tokens) == 0 {
			continue
		}
		i := 0
		// 可选索引数字（纯数字且短）
		if isAllDigits(tokens[i]) {
			i++
		}
		if i >= len(tokens) {
			continue
		}
		// flags1：长度 >= 20 且含 '.' 的掩码 token（跳过 flags1 自身）
		if len(tokens[i]) >= 20 && strings.Contains(tokens[i], ".") {
			i++
		}
		// 可选 flags2：5 字符掩码（`w...0` 等，正则含字母与 '.' 混合）
		if i < len(tokens) && len(tokens[i]) == 5 && strings.Contains(tokens[i], ".") && looksLikeFlags2(tokens[i]) {
			i++
		}
		if i >= len(tokens) {
			continue
		}
		name := tokens[i]
		// 排除误把扩展名或 offset=... 当格式名
		if name == "" || strings.Contains(name, "=") || strings.HasPrefix(name, ".") {
			continue
		}
		key := strings.ToLower(name)
		if !seen[key] {
			seen[key] = true
			names = append(names, name)
		}
	}
	return names
}

func looksLikeFlags2(tok string) bool {
	// 形如 w...0 / .u..1 / wu.n1 / wud.0：前 4 位是字母或点，末位是数字（或点）
	for i := 0; i < 4; i++ {
		c := tok[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '.') {
			return false
		}
	}
	last := tok[4]
	return (last >= '0' && last <= '9') || last == '.'
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func emptyDashVersion(v string) string {
	if v == "" {
		return "(未知版本)"
	}
	return v
}
