package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/win32"
)

// ErrBaselineTooLarge 文件总数超过 20 万上限（§10.4：跳过自动基线对比，仅保留 preserve_extra_paths 功能）。
var ErrBaselineTooLarge = errors.New("基线文件数量超过 200000 上限")

const MaxBaselineFiles = 200000

// carryExcludedBinarySuffixes 二进制/构建产物后缀（§10.3 步骤 6 原表；特意不含 .dat/.json/.yaml/.toml/.ini/.db/.sqlite/.cfg）。
var carryExcludedBinarySuffixes = []string{
	".exe", ".dll", ".node", ".asar", ".pak", ".so", ".dylib", ".ocx", ".sys", ".mui",
	".cpl", ".scr", ".msi", ".msm", ".lib", ".exp", ".pdb", ".ilk", ".map",
}

// carryExcludedDirSegments 缓存/日志/临时目录段（按相对路径的任一**目录段**匹配，不含文件名本身）。
var carryExcludedDirSegments = map[string]bool{
	"cache": true, "code cache": true, "gpucache": true, "dawncache": true,
	"shadercache": true, "crashpad": true, "logs": true, "log": true,
	"temp": true, "tmp": true, "nssdb": true, ".git": true,
}

var carryExcludedFileNamesExact = map[string]bool{
	"lockfile": true, "singletonlock": true, "singletonsocket": true, "singletoncookie": true,
}

// IsCarryBinarySuffix 是否属于自动带回排除的二进制/构建产物后缀。
func IsCarryBinarySuffix(relSlash string) bool {
	low := strings.ToLower(relSlash)
	for _, suf := range carryExcludedBinarySuffixes {
		if strings.HasSuffix(low, suf) {
			return true
		}
	}
	return false
}

// IsCarryCacheDirPath 是否因目录段命中缓存/日志/临时目录而排除（仅看目录段，不看文件名）。
func IsCarryCacheDirPath(relSlash string) bool {
	parts := strings.Split(strings.ToLower(strings.ReplaceAll(relSlash, `\`, "/")), "/")
	if len(parts) <= 1 {
		return false
	}
	for _, seg := range parts[:len(parts)-1] {
		if carryExcludedDirSegments[seg] {
			return true
		}
	}
	return false
}

// IsCarryExcludedFileName 文件名模式排除：*.log / *.tmp / *.dmp / *.lock / lockfile / singleton* / 卸载器前缀 .exe。
func IsCarryExcludedFileName(relSlash string) bool {
	base := strings.ToLower(path.Base(strings.ReplaceAll(relSlash, `\`, "/")))
	if carryExcludedFileNamesExact[base] {
		return true
	}
	for _, suf := range []string{".log", ".tmp", ".dmp", ".lock"} {
		if strings.HasSuffix(base, suf) {
			return true
		}
	}
	// 卸载器前缀（unins 同时覆盖 unins/uninstall/uninst 开头）：unins*.exe
	if strings.HasPrefix(base, "unins") && strings.HasSuffix(base, ".exe") {
		return true
	}
	return false
}

// BuildBaselineFromDir 遍历纯净包目录生成基线快照（只记普通文件、跳过链接/重解析点、文件数上限 20 万）。
func BuildBaselineFromDir(dir, appID string) (domain.Baseline, error) {
	b := domain.Baseline{
		SchemaVersion: domain.SchemaVersion,
		AppID:         appID,
		InstalledDir:  filepath.Clean(dir),
		CreatedAt:     time.Now().Format(time.RFC3339),
		Files:         []domain.BaselineFileInfo{},
	}
	cleanDir := filepath.Clean(dir)
	count := 0
	err := filepath.WalkDir(cleanDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		if win32.IsReparsePointInfo(info) || info.Mode()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, rerr := filepath.Rel(cleanDir, p)
		if rerr != nil {
			return rerr
		}
		count++
		if count > MaxBaselineFiles {
			return ErrBaselineTooLarge
		}
		b.Files = append(b.Files, domain.BaselineFileInfo{
			P: filepath.ToSlash(rel),
			S: info.Size(),
			M: info.ModTime().UnixNano(),
		})
		return nil
	})
	if err != nil {
		return domain.Baseline{}, err
	}
	sort.Slice(b.Files, func(i, j int) bool {
		return strings.ToLower(b.Files[i].P) < strings.ToLower(b.Files[j].P)
	})
	return b, nil
}

// CarryPlan 自动带回与显式保留路径合并后的完整计划。
type CarryPlan struct {
	Selected        []string // 最终应复制回 staging 的文件（相对路径 '/' 分隔，已排序去重）
	AutoAdded       int      // 通过自动对比且未被排除规则过滤的数量
	AutoExcludedOut int      // 自动对比命中但被二进制后缀/缓存目录/日志模式排除掉的数量
	ExtraAdded      int      // 通过 preserve_extra_paths 额外匹配加入的数量（豁免后缀与开关限制）
	Warnings        []string
}

// ComputeCarryPlan 计算本次更新应带回的用户文件集合（§10.3 步骤 6）：
// - effectiveCarry=true 且有可用旧基线时：对比 currentDir 与 oldBaseline（新增或 size 变化或 |mtime 差| > 2s）再过排除过滤器；
// - 旧基线缺失/损坏：不自动带回（绝不把整个旧目录带回，否则旧 DLL 全回来！），只写提示并仍处理 preserve_extra_paths；
// - preserve_extra_paths 始终生效（不受 effectiveCarry 开关影响，豁免二进制后缀与缓存目录排除，但严格拒绝路径逃逸与重解析点）。
func ComputeCarryPlan(currentDir string, oldBaseline *domain.Baseline, effectiveCarry bool, extraPatterns []string) (CarryPlan, error) {
	plan := CarryPlan{Selected: []string{}, Warnings: []string{}}
	cleanCur := filepath.Clean(currentDir)

	// 合并容器：key 为小写 rel，value 为原始大小写 rel
	merged := map[string]string{}

	if effectiveCarry {
		if oldBaseline != nil && len(oldBaseline.Files) > 0 {
			oldMap := make(map[string]domain.BaselineFileInfo, len(oldBaseline.Files))
			for _, f := range oldBaseline.Files {
				oldMap[strings.ToLower(f.P)] = f
			}
			err := filepath.WalkDir(cleanCur, func(p string, d fs.DirEntry, werr error) error {
				if werr != nil {
					return werr
				}
				info, ierr := d.Info()
				if ierr != nil {
					return ierr
				}
				if win32.IsReparsePointInfo(info) || info.Mode()&os.ModeSymlink != 0 {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				if d.IsDir() || !info.Mode().IsRegular() {
					return nil
				}
				rel, rerr := filepath.Rel(cleanCur, p)
				if rerr != nil {
					return nil
				}
				relSlash := filepath.ToSlash(rel)
				k := strings.ToLower(relSlash)

				isNewOrModified := false
				old, existed := oldMap[k]
				if !existed {
					isNewOrModified = true // 安装后新增
				} else {
					diff := info.ModTime().UnixNano() - old.M
					if diff < 0 {
						diff = -diff
					}
					if info.Size() != old.S || diff > int64(2*time.Second) {
						isNewOrModified = true // 被修改（2s 容差吸收文件系统时间精度差异）
					}
				}
				if !isNewOrModified {
					return nil // 未改动不带回
				}

				// 排除过滤：二进制后缀 / 缓存日志目录段 / 文件名模式
				if IsCarryBinarySuffix(relSlash) || IsCarryCacheDirPath(relSlash) || IsCarryExcludedFileName(relSlash) {
					plan.AutoExcludedOut++
					return nil
				}
				merged[k] = relSlash
				plan.AutoAdded++
				return nil
			})
			if err != nil {
				return plan, domain.NewAppError(domain.ErrPermissionDenied, "baseline", "遍历旧安装目录计算带回文件失败："+err.Error(), err)
			}
		} else {
			plan.Warnings = append(plan.Warnings,
				"未找到有效安装基线，本次仅带回 preserve_extra_paths 指定的路径，不会自动猜测其他改动文件")
		}
	}

	// 显式额外保留路径 preserve_extra_paths（始终生效，豁免后缀排除）
	if len(extraPatterns) > 0 {
		extraSet, warns, err := collectPreserveExtraFiles(cleanCur, extraPatterns)
		plan.Warnings = append(plan.Warnings, warns...)
		if err != nil {
			return plan, err
		}
		for k, rel := range extraSet {
			if _, already := merged[k]; !already {
				plan.ExtraAdded++
			}
			merged[k] = rel
		}
	}

	out := make([]string, 0, len(merged))
	for _, rel := range merged {
		out = append(out, rel)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i]) < strings.ToLower(out[j]) })
	plan.Selected = out
	return plan, nil
}

// collectPreserveExtraFiles 解析 preserve_extra_paths 中的相对路径、目录或含 `*` 通配模式，返回命中的所有普通文件（相对 '/' 路径）。
func collectPreserveExtraFiles(targetDir string, patterns []string) (map[string]string, []string, error) {
	found := map[string]string{}
	var warns []string
	cleanRoot := filepath.Clean(targetDir)

	addFile := func(full string) error {
		rel, rerr := filepath.Rel(cleanRoot, full)
		if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return domain.NewAppError(domain.ErrUnsafeArchive, "baseline", "preserve_extra_paths 匹配路径越界："+full, nil)
		}
		info, ierr := os.Lstat(full)
		if ierr != nil {
			return ierr
		}
		if win32.IsReparsePointInfo(info) || info.Mode()&os.ModeSymlink != 0 {
			warns = append(warns, "preserve_extra_paths 跳过符号链接/重解析点："+rel)
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rs := filepath.ToSlash(rel)
		found[strings.ToLower(rs)] = rs
		return nil
	}

	var walkAllFiles func(dir string) error
	walkAllFiles = func(dir string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			full := filepath.Join(dir, e.Name())
			info, ierr := e.Info()
			if ierr == nil && (win32.IsReparsePointInfo(info) || info.Mode()&os.ModeSymlink != 0) {
				if e.IsDir() {
					warns = append(warns, "preserve_extra_paths 目录内跳过链接目录："+full)
					continue
				}
				continue
			}
			if e.IsDir() {
				if err := walkAllFiles(full); err != nil {
					return err
				}
			} else if err := addFile(full); err != nil {
				return err
			}
		}
		return nil
	}

	for _, rawPat := range patterns {
		p := strings.TrimSpace(rawPat)
		if p == "" {
			continue
		}
		pSlash := strings.ReplaceAll(p, `\`, "/")
		if strings.HasPrefix(pSlash, "/") || filepath.IsAbs(p) {
			warns = append(warns, "preserve_extra_paths 忽略非相对路径项："+p)
			continue
		}
		cleanP := path.Clean(pSlash)
		if cleanP == ".." || strings.HasPrefix(cleanP, "../") {
			warns = append(warns, "preserve_extra_paths 拒绝越界路径项（含 ..）："+p)
			continue
		}
		if !strings.Contains(cleanP, "*") {
			full := filepath.Clean(filepath.Join(cleanRoot, filepath.FromSlash(cleanP)))
			if !IsPathInsideOrEqual(full, cleanRoot) {
				warns = append(warns, "preserve_extra_paths 路径不在安装目录内，已跳过："+p)
				continue
			}
			st, err := os.Stat(full)
			if err != nil {
				continue // 不存在的路径直接忽略（下次用户创建后仍生效）
			}
			if st.IsDir() {
				if err := walkAllFiles(full); err != nil {
					return found, warns, domain.NewAppError(domain.ErrPermissionDenied, "baseline", "读取保留目录失败："+err.Error(), err)
				}
			} else if err := addFile(full); err != nil {
				return found, warns, err
			}
			continue
		}

		// 含 * 的受控分段通配（仅 * 通配，其余字符字面量，防 [ 字符组注入）
		matches, err := matchRelativePathsBySegments(cleanRoot, strings.Split(cleanP, "/"), false)
		if err != nil {
			return found, warns, err
		}
		for _, m := range matches {
			st, err := os.Stat(m)
			if err != nil {
				continue
			}
			if st.IsDir() {
				if err := walkAllFiles(m); err != nil {
					return found, warns, err
				}
			} else if err := addFile(m); err != nil {
				return found, warns, err
			}
		}
	}
	return found, warns, nil
}

// matchRelativePathsBySegments 在 root 下按段匹配 `*` 通配（lastIsFileOnly=false 时允许匹配到目录再由上层递归展开）。
func matchRelativePathsBySegments(root string, segs []string, lastIsFileOnly bool) ([]string, error) {
	current := []string{root}
	for idx, seg := range segs {
		last := idx == len(segs)-1
		var next []string
		seen := map[string]bool{}
		for _, dir := range current {
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !matchSingleSegWildcard(seg, e.Name()) {
					continue
				}
				full := filepath.Clean(filepath.Join(dir, e.Name()))
				info, ierr := e.Info()
				if ierr != nil || win32.IsReparsePointInfo(info) || info.Mode()&os.ModeSymlink != 0 {
					continue // 重解析点绝不进入匹配
				}
				if last && lastIsFileOnly && e.IsDir() {
					continue
				}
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
	return current, nil
}

func matchSingleSegWildcard(pat, name string) bool {
	p := strings.ToLower(pat)
	n := strings.ToLower(name)
	if p == "*" {
		return n != ""
	}
	if !strings.Contains(p, "*") {
		return strings.EqualFold(pat, name)
	}
	i, j := 0, 0
	star, mp := -1, 0
	for j < len(n) {
		switch {
		case i < len(p) && p[i] == '*':
			star, mp = i, j
			i++
		case i < len(p) && p[i] == n[j]:
			i++
			j++
		case star != -1:
			i = star + 1
			mp++
			j = mp
		default:
			return false
		}
	}
	for i < len(p) && p[i] == '*' {
		i++
	}
	return i == len(p)
}

// CopyCarriedFilesToStaging 把最终带回集合从旧 target 复制到干净 staging（覆盖写入，保留 mtime，清除只读）。
// 遇到文件被占用或读取失败：重试 2 次（间隔 500ms），仍失败则返回 E_DIR_LOCKED 指明具体哪个文件被锁定，调用方负责安全清理 staging。
func CopyCarriedFilesToStaging(ctx context.Context, currentDir, stagingDir string, files []string) ([]string, error) {
	cleanCur := filepath.Clean(currentDir)
	cleanStg := filepath.Clean(stagingDir)
	copied := make([]string, 0, len(files))

	for _, rel := range files {
		rs := strings.ReplaceAll(rel, `\`, "/")
		if err := validateCarryRelPath(rs); err != nil {
			return nil, domain.NewAppError(domain.ErrUnsafeArchive, "baseline", err.Error(), err)
		}
		src := filepath.Clean(filepath.Join(cleanCur, filepath.FromSlash(rs)))
		dst := filepath.Clean(filepath.Join(cleanStg, filepath.FromSlash(rs)))
		if !IsPathInsideOrEqual(src, cleanCur) || !IsPathInsideOrEqual(dst, cleanStg) {
			return nil, domain.NewAppError(domain.ErrUnsafeArchive, "baseline", "带回文件路径越界："+rel, nil)
		}

		var lastErr error
		succeeded := false
		for attempt := 0; attempt < 3; attempt++ { // 首发 + 重试 2 次（§10.3 步骤 6）
			if err := ctx.Err(); err != nil {
				return nil, context.Canceled
			}
			lastErr = copySingleFilePreservingTime(src, dst)
			if lastErr == nil {
				succeeded = true
				break
			}
			if attempt < 2 {
				if err := sleepCtxCancel(ctx, 500*time.Millisecond); err != nil {
					return nil, context.Canceled
				}
			}
		}
		if !succeeded {
			return nil, domain.NewAppError(domain.ErrDirLocked, "baseline",
				fmt.Sprintf("用户文件在更新带回时被占用或无法读取（已重试仍失败）：%s（%v）。请关闭占用它的程序后重试", rs, lastErr), lastErr)
		}
		copied = append(copied, rs)
	}
	sort.Slice(copied, func(i, j int) bool { return strings.ToLower(copied[i]) < strings.ToLower(copied[j]) })
	return copied, nil
}

func validateCarryRelPath(rs string) error {
	if rs == "" || strings.HasPrefix(rs, "/") || filepath.IsAbs(rs) || filepath.VolumeName(rs) != "" {
		return errors.New("带回文件路径必须是安装目录内的相对路径：" + rs)
	}
	for _, seg := range strings.Split(rs, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.Contains(seg, ":") {
			return errors.New("带回文件路径段非法（空段/. /../ADS ':'）：" + rs)
		}
		for _, r := range seg {
			if r < 0x20 || r == 0x7f {
				return errors.New("带回文件名含控制字符：" + rs)
			}
		}
	}
	return nil
}

func copySingleFilePreservingTime(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil || !info.Mode().IsRegular() {
		if err == nil {
			err = errors.New("不是普通文件")
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, cErr := io.Copy(out, in)
	clErr := out.Close()
	if cErr != nil {
		return cErr
	}
	if clErr != nil {
		return clErr
	}
	_ = os.Chmod(dst, 0o644)
	_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
	return nil
}

func sleepCtxCancel(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
