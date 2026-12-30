package extract

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/win32"
)

// SelectionValidation 是根目录确认窗口所需的选择校验与预览结果（§9.7.2）。
type SelectionValidation struct {
	SrcDir         string   // 选中的实际源目录绝对路径（C 或 C 下的子目录）
	SelectedRel    string   // 用户选择的相对路径（归一化 '/' 分隔，总根为 "."）
	OK             bool     // 是否允许点击「确认根目录并安装」
	MainExe        string   // 推断出的启动主程序相对路径（'/' 分隔；无法唯一确定时为空串）
	ValidExeCount  int      // 排除卸载与运行库后映射预览中有效 .exe 数量
	CandidateExes  []string // 映射预览中有效 .exe 的相对路径列表（最多保留前 50 个供展示）
	TopLevelItems  []string // 映射落地后目标安装目录下的顶层项名称预览（已排除 top_ignores）
	IgnoresApplied bool     // 本次是否应用了 top_ignores（仅当 selectedRel == "." 为 true）
	Warnings       []string
}

// ValidateMappedSelection 对用户在确认树中选中的目录（selectedRel 相对逻辑根 rootC）做映射前校验与落地预览。
// 规则（§9.7.2）：
// - root_pattern 对应 selectedRel == "." 时，top_ignores 仅跳过 C 下精确匹配的顶层项；
// - selectedRel != "."（选中子目录）时忽略 top_ignores，子目录内全部文件原样完整映射。
func ValidateMappedSelection(ctx context.Context, rootC, selectedRel string, topIgnores []string, launchFile, appName, repoName string) (SelectionValidation, error) {
	out := SelectionValidation{CandidateExes: []string{}, TopLevelItems: []string{}, Warnings: []string{}}
	srcDir, normRel, err := resolveSelectedSubdir(rootC, selectedRel)
	if err != nil {
		return out, err
	}
	out.SrcDir = srcDir
	out.SelectedRel = normRel

	applyIgnores := normRel == "."
	var ignoreSet map[string]bool
	if applyIgnores {
		ignoreSet = ignoreSetFromNames(topIgnores)
		out.IgnoresApplied = true
	}

	// 安全检查（复用 InspectTree，包含重解析点 / ADS / 控制字符 / 逃逸拦截；仅总根应用 top_ignores）
	st, err := InspectTree(ctx, srcDir, ignoreSet)
	if err != nil {
		return out, err
	}
	if st.LongPathCount > 0 {
		out.Warnings = append(out.Warnings, fmt.Sprintf("有 %d 个文件完整路径长度超过 240 字符，部分旧组件可能无法访问", st.LongPathCount))
	}

	// 计算顶层落地预览（总根排除忽略项；子目录完整保留）
	out.TopLevelItems, err = previewTopLevel(srcDir, ignoreSet)
	if err != nil {
		return out, err
	}

	// 收集有效 .exe（跳过被忽略的顶层子树）
	var validExes []string
	walkErr := filepath.WalkDir(srcDir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil || d == nil {
			return werr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p != srcDir && ignoreSet != nil {
			rel, rerr := filepath.Rel(srcDir, p)
			if rerr == nil {
				first := strings.SplitN(filepath.ToSlash(rel), "/", 2)[0]
				if ignoreSet[strings.ToLower(first)] {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
			}
		}
		if !d.IsDir() && strings.HasSuffix(strings.ToLower(d.Name()), ".exe") && isMainCandidateExe(d.Name()) {
			rel, rerr := filepath.Rel(srcDir, p)
			if rerr == nil {
				validExes = append(validExes, filepath.ToSlash(rel))
			}
		}
		return nil
	})
	if walkErr != nil {
		return out, domain.NewAppError(domain.ErrPermissionDenied, "precheck", "扫描主程序候选失败："+walkErr.Error(), walkErr)
	}
	sort.Strings(validExes)
	out.ValidExeCount = len(validExes)
	for i, v := range validExes {
		if i >= 50 {
			break
		}
		out.CandidateExes = append(out.CandidateExes, v)
	}

	// launch_file 显式指定时优先且必须存在（用户显式指定优先于默认启发式，§9.7.2）
	launchClean := normalizeRelSlash(launchFile)
	if launchClean != "" {
		launchPresent := false
		for _, v := range validExes {
			if strings.EqualFold(v, launchClean) {
				launchPresent = true
				break
			}
		}
		if launchPresent {
			out.OK = true
			out.MainExe = launchClean
			return out, nil
		}
		out.OK = false
		out.Warnings = append(out.Warnings, "指定的启动文件 "+launchClean+" 在映射结果中不存在")
		return out, nil
	}

	if st.FileCount == 0 || out.ValidExeCount == 0 {
		out.OK = false
		if out.ValidExeCount == 0 {
			out.Warnings = append(out.Warnings, "未在此目录找到可用主程序 .exe（已排除卸载程序与运行库安装器）")
		} else {
			out.Warnings = append(out.Warnings, "所选目录映射后为空目录")
		}
		return out, nil
	}
	// 至少 1 个合法 .exe 即可通过根目录确认（§9.7.2），主程序是否唯一只影响“启动”按钮推断
	out.OK = true
	mainExe, warns := InferMainExe(validExes, appName, repoName, "")
	out.MainExe = mainExe
	out.Warnings = append(out.Warnings, warns...)
	return out, nil
}

// InferMainExe 按 §9.7.2 优先级推断 installed_main_exe（纯函数，便于单测）：
// 1) launch_file 非空且在 relExes 中存在 → 用它；
// 2) 根目录第一层只有一个非卸载/非运行库且非 setup.exe 的主程序候选 → 用它；
// 3) 多候选时优先匹配 appName 或仓库名（含仓库首段词）规范名相等的第一层候选，再唯一精确匹配子目录候选；
// 4) 无法唯一确定返回 "" 并给出原因警告（启动按钮置灰，绝不瞎启动卸载/安装器）。
func InferMainExe(relExes []string, appName, repoName, launchFile string) (string, []string) {
	cleanList := make([]string, 0, len(relExes))
	seen := map[string]bool{}
	for _, r := range relExes {
		c := normalizeRelSlash(r)
		if c == "" || strings.HasPrefix(c, "../") || c == ".." {
			continue
		}
		low := strings.ToLower(c)
		if !seen[low] {
			seen[low] = true
			cleanList = append(cleanList, c)
		}
	}

	if lf := normalizeRelSlash(launchFile); lf != "" {
		for _, c := range cleanList {
			if strings.EqualFold(c, lf) {
				return c, nil
			}
		}
		return "", []string{"指定的启动文件 " + lf + " 在映射结果中不存在"}
	}

	var valid []string
	for _, c := range cleanList {
		if isMainCandidateExe(path.Base(c)) {
			valid = append(valid, c)
		}
	}
	if len(valid) == 0 {
		return "", []string{"未找到可用主程序 .exe（已排除卸载程序与运行库安装器）"}
	}

	// 非 setup.exe 优先作为主程序候选；setup.exe 仅允许在显式 launch_file 指定或根目录校验警告下人工确认，不自动设为启动项
	var nonSetup []string
	for _, c := range valid {
		if !strings.EqualFold(path.Base(c), "setup.exe") {
			nonSetup = append(nonSetup, c)
		}
	}

	var topNonSetup []string
	for _, c := range nonSetup {
		if !strings.Contains(c, "/") {
			topNonSetup = append(topNonSetup, c)
		}
	}
	if len(topNonSetup) == 1 {
		return topNonSetup[0], nil
	}

	// 名称匹配候选目标集合
	targets := targetNameTokens(appName, repoName)
	matchPool := func(pool []string) []string {
		var hits []string
		for _, c := range pool {
			stem := strings.TrimSuffix(strings.ToLower(path.Base(c)), ".exe")
			if targets[stem] {
				hits = append(hits, c)
			}
		}
		return hits
	}
	if len(topNonSetup) > 1 {
		if hits := matchPool(topNonSetup); len(hits) == 1 {
			return hits[0], []string{"多个顶层候选中按软件名匹配识别为主程序：" + hits[0]}
		}
	}
	// 子目录候选：精确名称匹配且唯一
	if hits := matchPool(nonSetup); len(hits) == 1 {
		return hits[0], []string{"在子目录中按软件名唯一匹配识别为主程序：" + hits[0]}
	}

	if len(nonSetup) == 0 {
		return "", []string{"目录中的 .exe 仅为 setup.exe（可能是安装器而非主程序），已保留根目录但需手动指定启动文件（launch_file）"}
	}
	return "", []string{"存在多个可能的主程序 .exe，未能唯一确定启动项；请在编辑软件 → 高级选项中指定启动文件相对路径"}
}

func targetNameTokens(appName, repoName string) map[string]bool {
	m := make(map[string]bool)
	add := func(s string) {
		norm := normalizeNameToken(s)
		if len(norm) >= 2 {
			m[norm] = true
		}
	}
	add(appName)
	// 仓库可能传 "owner/repo" 或 "pot-desktop"
	r := strings.TrimRight(strings.TrimSpace(repoName), "/")
	if idx := strings.LastIndexByte(r, '/'); idx >= 0 {
		r = r[idx+1:]
	}
	r = strings.TrimSuffix(r, ".git")
	add(r)
	// 按 '-' '_' '.' 切分取各段与首段（如 pot-desktop 的首段 pot 对应 Pot.exe）
	for _, seg := range strings.FieldsFunc(r, func(c rune) bool { return c == '-' || c == '_' || c == '.' }) {
		add(seg)
	}
	return m
}

func normalizeNameToken(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func normalizeRelSlash(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, `\`, "/"))
	if s == "" || s == "." {
		return s
	}
	return strings.TrimPrefix(path.Clean(s), "./")
}

func resolveSelectedSubdir(rootC, selectedRel string) (full string, normRel string, err error) {
	cleanRoot := filepath.Clean(rootC)
	normRel = strings.ReplaceAll(strings.TrimSpace(selectedRel), `\`, "/")
	if normRel == "" || normRel == "." || normRel == "./" {
		return cleanRoot, ".", nil
	}
	c := path.Clean(normRel)
	if strings.HasPrefix(c, "/") || c == ".." || strings.HasPrefix(c, "../") {
		return "", "", domain.NewAppError(domain.ErrUnsafeArchive, "root_rule", "选择的根目录路径不合法（越界）", nil)
	}
	full = filepath.Clean(filepath.Join(cleanRoot, filepath.FromSlash(c)))
	if !domain.IsPathWithinOrEqual(full, cleanRoot) {
		return "", "", domain.NewAppError(domain.ErrUnsafeArchive, "root_rule", "选择的根目录不在解包输出总根内", nil)
	}
	if !isDir(full) {
		return "", "", domain.NewAppError(domain.ErrWaitingRootRule, "root_rule", "选择的根目录在解包结果中不存在或不是目录："+c, nil)
	}
	return full, c, nil
}

func previewTopLevel(srcDir string, ignoreSet map[string]bool) ([]string, error) {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if ignoreSet != nil && ignoreSet[strings.ToLower(e.Name())] {
			continue
		}
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out, nil
}

// MapResult 是映射复制到暂存目录的结果。
type MapResult struct {
	StagingDir  string
	FilesCopied int
	BytesCopied int64
	TopLevel    []string // 映射完成后暂存目录中的顶层项列表
}

// MapRootToStaging 把确认后的源根映射到暂存目录 stagingDir（§9.7.2 / §10.3 步骤 5）：
// - selectedRel == "." 时跳过 top_ignores 命中的顶层项；selectedRel != "." 时复制子目录内全部内容（不应用 top_ignores）；
// - 复制前先做全量安全检查（重解析点/ADS/路径逃逸拒绝，E_UNSAFE_ARCHIVE），失败清理本次 staging 不留下半成品；
// - 清除只读属性（文件 0644），支持 ctx 取消并保留 mtime（供基线 mtime 比对更稳定）。
func MapRootToStaging(ctx context.Context, rootC, selectedRel string, topIgnores []string, stagingDir string) (MapResult, error) {
	out := MapResult{StagingDir: filepath.Clean(stagingDir), TopLevel: []string{}}
	srcDir, normRel, err := resolveSelectedSubdir(rootC, selectedRel)
	if err != nil {
		return out, err
	}

	// staging 与源目录不能相互包含（防自复制无限递归）
	if domain.IsPathWithinOrEqual(out.StagingDir, srcDir) || domain.IsPathWithinOrEqual(srcDir, out.StagingDir) {
		return out, domain.NewAppError(domain.ErrTargetDirNonEmpty, "staging", "暂存目录不能与解包源目录重叠", nil)
	}

	var ignoreSet map[string]bool
	if normRel == "." {
		ignoreSet = ignoreSetFromNames(topIgnores)
	}

	// 复制前全量安全检查
	st, err := InspectTree(ctx, srcDir, ignoreSet)
	if err != nil {
		return out, err
	}
	if st.FileCount == 0 {
		return out, domain.NewAppError(domain.ErrWaitingRootRule, "staging", "所选根目录映射后没有任何可复制的文件", nil)
	}

	_, statErr := os.Stat(out.StagingDir)
	weCreatedStaging := os.IsNotExist(statErr)

	cleanupOnFail := true
	defer func() {
		if cleanupOnFail {
			_ = removeManagedStaging(out.StagingDir, weCreatedStaging)
		}
	}()

	if err := os.MkdirAll(out.StagingDir, 0o755); err != nil {
		return out, domain.NewAppError(domain.ErrPermissionDenied, "staging", "创建暂存目录失败："+err.Error(), err)
	}

	res, err := copyDirContents(ctx, srcDir, out.StagingDir, ignoreSet)
	if err != nil {
		return out, err
	}
	res.StagingDir = out.StagingDir
	res.TopLevel, err = previewTopLevel(out.StagingDir, nil)
	if err != nil {
		return out, err
	}
	cleanupOnFail = false
	return res, nil
}

func removeManagedStaging(stagingDir string, weCreated bool) error {
	// 护栏：只删“本次函数刚新建的空目录”或名称以 .ghstash-staging- 开头的受管暂存目录，绝不误删外部预存目录（§10.10）
	base := filepath.Base(filepath.Clean(stagingDir))
	if !weCreated && !strings.HasPrefix(strings.ToLower(base), domain.TempDirPrefix+"staging-") {
		return domain.NewAppError(domain.ErrUnsafeArchive, "staging", "拒绝清理非受管暂存目录："+stagingDir, nil)
	}
	return os.RemoveAll(stagingDir)
}

func copyDirContents(ctx context.Context, src, dst string, topIgnore map[string]bool) (MapResult, error) {
	res := MapResult{}
	entries, err := os.ReadDir(src)
	if err != nil {
		return res, err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return res, context.Canceled
		}
		if topIgnore != nil && topIgnore[strings.ToLower(e.Name())] {
			continue
		}
		sPath := filepath.Join(src, e.Name())
		dPath := filepath.Join(dst, e.Name())
		n, b, err := copyOneEntry(ctx, sPath, dPath, true)
		if err != nil {
			return res, err
		}
		res.FilesCopied += n
		res.BytesCopied += b
	}
	return res, nil
}

func copyOneEntry(ctx context.Context, src, dst string, isTop bool) (int, int64, error) {
	_ = isTop
	info, err := os.Lstat(src)
	if err != nil {
		return 0, 0, err
	}
	if win32.IsReparsePointInfo(info) || info.Mode()&os.ModeSymlink != 0 {
		return 0, 0, domain.NewAppError(domain.ErrUnsafeArchive, "staging", "复制时发现重解析点/链接已拒绝："+src, nil)
	}
	if info.IsDir() {
		if err := os.MkdirAll(win32.LongPathDir(dst), 0o755); err != nil {
			return 0, 0, domain.NewAppError(domain.ErrPermissionDenied, "staging", "创建子目录失败："+err.Error(), err)
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return 0, 0, err
		}
		files, bytesTotal := 0, int64(0)
		for _, e := range entries {
			if err := ctx.Err(); err != nil {
				return files, bytesTotal, context.Canceled
			}
			n, b, err := copyOneEntry(ctx, filepath.Join(src, e.Name()), filepath.Join(dst, e.Name()), false)
			if err != nil {
				return files, bytesTotal, err
			}
			files += n
			bytesTotal += b
		}
		return files, bytesTotal, nil
	}
	if !info.Mode().IsRegular() {
		return 0, 0, domain.NewAppError(domain.ErrUnsafeArchive, "staging", "拒绝复制非普通文件："+src, nil)
	}
	if err := ValidateRelativePath(filepath.Base(src)); err != nil {
		return 0, 0, domain.NewAppError(domain.ErrUnsafeArchive, "staging", err.Error(), err)
	}

	srcL := win32.LongPathDir(src)
	dstL := win32.LongPathDir(dst)
	in, err := os.Open(srcL)
	if err != nil {
		return 0, 0, domain.NewAppError(domain.ErrPermissionDenied, "staging", "读取源文件失败："+src+"（"+err.Error()+"）", err)
	}
	defer in.Close()

	out, err := os.OpenFile(dstL, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, 0, domain.NewAppError(domain.ErrPermissionDenied, "staging", "写入暂存文件失败："+dst+"（"+err.Error()+"）", err)
	}
	written, copyErr := copyBufferCtx(ctx, out, in)
	closeErr := out.Close()
	if copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		return 0, 0, domain.NewAppError(domain.ErrDiskSpace, "staging", "复制到暂存目录失败（磁盘可能已满）："+errMsgOr(copyErr), copyErr)
	}
	// 去掉只读属性（0644）并保留 mtime 供基线对比
	_ = os.Chmod(dstL, 0o644)
	_ = os.Chtimes(dstL, info.ModTime(), info.ModTime())
	return 1, written, nil
}

func copyBufferCtx(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 256*1024)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			wn, werr := dst.Write(buf[:n])
			total += int64(wn)
			if werr != nil {
				return total, werr
			}
			if wn != n {
				return total, io.ErrShortWrite
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				return total, nil
			}
			return total, rerr
		}
	}
}

func errMsgOr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// DirNodeSummary 返回目录树节点懒加载展示所需的统计（直接条目数、直接子目录数、直接 .exe 数）。
type DirNodeSummary struct {
	Name         string
	FullPath     string
	DirectItems  int
	SubDirs      int
	ExeCount     int
	MainExeCount int
}

// ListSubDirs 列出指定目录下的直接子目录节点（排除重解析点，按名称排序），供根目录确认窗口懒加载目录树。
func ListSubDirs(dir string) ([]DirNodeSummary, error) {
	entries, err := os.ReadDir(filepath.Clean(dir))
	if err != nil {
		return nil, err
	}
	out := make([]DirNodeSummary, 0)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		info, ierr := e.Info()
		if ierr == nil && win32.IsReparsePointInfo(info) {
			continue
		}
		sub := summarizeSingleDir(p)
		out = append(out, sub)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func summarizeSingleDir(p string) DirNodeSummary {
	s := DirNodeSummary{Name: filepath.Base(p), FullPath: p}
	entries, err := os.ReadDir(p)
	if err != nil {
		return s
	}
	s.DirectItems = len(entries)
	for _, e := range entries {
		if e.IsDir() {
			s.SubDirs++
		} else if strings.HasSuffix(strings.ToLower(e.Name()), ".exe") {
			s.ExeCount++
			if isMainCandidateExe(e.Name()) {
				s.MainExeCount++
			}
		}
	}
	return s
}

// FindBestSuggestedRel 为首次确认窗口推荐一个预选中目录的相对路径（仅作为 UI 预高亮提示，仍需用户亲手确认）：
// - Inno 风格含顶层 `{app}` 目录 → `{app}`；
// - 总根本身就含唯一或明确主程序 → `.`；
// - 否则在子目录中找主程序候选数最多（同数取层级更浅）且非 $PLUGINSDIR/纯运行库目录的目录。
func FindBestSuggestedRel(rootC string) string {
	rootC = filepath.Clean(rootC)
	if isDir(filepath.Join(rootC, "{app}")) && dirContainsMainExeCandidate(filepath.Join(rootC, "{app}")) {
		return "{app}"
	}
	bestRel := "."
	bestScore := scoreCandidateDir(rootC)
	bestDepth := 0

	_ = filepath.WalkDir(rootC, func(p string, d os.DirEntry, err error) error {
		if err != nil || d == nil || !d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(rootC, p)
		if rerr != nil || rel == "." {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		depth := strings.Count(relSlash, "/") + 1
		lowRel := strings.ToLower(relSlash)
		// 跳过深层目录扫描（最多向下 4 层）以及已知非本体目录
		if depth > 4 {
			return filepath.SkipDir
		}
		firstSeg := strings.Split(lowRel, "/")[0]
		if firstSeg == "$pluginsdir" || firstSeg == ".git" {
			return filepath.SkipDir
		}
		if info, ierr := d.Info(); ierr == nil && win32.IsReparsePointInfo(info) {
			return filepath.SkipDir
		}
		sc := scoreCandidateDir(p)
		if sc > bestScore || (sc == bestScore && sc > 0 && depth < bestDepth) {
			bestScore = sc
			bestRel = relSlash
			bestDepth = depth
		}
		return nil
	})
	if bestScore <= 0 {
		return "."
	}
	return bestRel
}

func scoreCandidateDir(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	score := 0
	for _, e := range entries {
		if e.IsDir() {
			low := strings.ToLower(e.Name())
			if low == "resources" || low == "bin" || low == "locales" {
				score += 2
			}
			continue
		}
		if isMainCandidateExe(e.Name()) {
			if strings.EqualFold(e.Name(), "setup.exe") {
				score += 1
			} else {
				score += 5
			}
		}
	}
	return score
}
