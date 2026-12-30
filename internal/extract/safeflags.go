package extract

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/win32"
)

// TreeStats 解包产物遍历统计结果（§9.6）。
type TreeStats struct {
	TotalBytes       int64
	FileCount        int
	DirCount         int
	LongPathCount    int // 完整路径长度 >= 240 的文件数（警告项）
	LongPathExamples []string
}

// ValidateRelativePath 检查相对路径是否安全（防 `..` 逃逸、绝对路径、NTFS ADS `:`、控制字符）。
func ValidateRelativePath(rel string) error {
	if strings.TrimSpace(rel) == "" {
		return errors.New("路径为空")
	}
	norm := strings.ReplaceAll(rel, "\\", "/")
	if strings.HasPrefix(norm, "/") || filepath.IsAbs(rel) || filepath.VolumeName(rel) != "" {
		return fmt.Errorf("不允许绝对路径或盘符路径：%q", rel)
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return fmt.Errorf("相对路径包含 '..' 逃逸段：%q", rel)
		}
		if seg == "" {
			return fmt.Errorf("相对路径包含空路径段：%q", rel)
		}
		if strings.Contains(seg, ":") {
			return fmt.Errorf("文件名含 ':'（可能写入 NTFS ADS 备用数据流）：%q", rel)
		}
		for _, r := range seg {
			if r < 0x20 || r == 0x7f {
				return fmt.Errorf("文件名含控制字符：%q", rel)
			}
		}
	}
	return nil
}

// InspectTree 对源目录做独立全量文件系统安全检查（§9.6 解压后、复制前强制执行）：
// - 任何路径逃逸 `..`、NTFS ADS `:`、控制字符、非普通文件/目录特殊节点、重解析点（符号链接/Junction）一律拒绝（E_UNSAFE_ARCHIVE）；
// - 忽略顶层项 ignoreTop 仅在传入非 nil 时跳过（仅 root_pattern == "." 时调用方传入）。
func InspectTree(ctx context.Context, root string, ignoreTop map[string]bool) (TreeStats, error) {
	var st TreeStats
	cleanRoot := filepath.Clean(root)
	info, err := os.Stat(cleanRoot)
	if err != nil || !info.IsDir() {
		return st, domain.NewAppError(domain.ErrExtractFailed, "precheck", "解包产物源目录不存在或不是目录："+cleanRoot, err)
	}

	ignoreSet := normalizeIgnoreMap(ignoreTop)

	walkErr := filepath.WalkDir(cleanRoot, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return domain.NewAppError(domain.ErrPermissionDenied, "precheck", "遍历解包产物失败（文件可能被占用或权限不足）："+werr.Error(), werr)
		}
		if err := ctx.Err(); err != nil {
			return context.Canceled
		}

		rel, rerr := filepath.Rel(cleanRoot, p)
		if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return domain.NewAppError(domain.ErrUnsafeArchive, "precheck", "解包产物路径越界："+p, rerr)
		}

		// 顶层忽略项在读取元数据与安全检查之前直接跳过：它们不会被复制进安装目录，其内部辅助文件/链接不影响安装安全
		if rel != "." && len(ignoreSet) > 0 {
			firstSeg := strings.SplitN(filepath.ToSlash(rel), "/", 2)[0]
			if ignoreSet[strings.ToLower(firstSeg)] {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}

		info, ierr := d.Info()
		if ierr != nil {
			return domain.NewAppError(domain.ErrPermissionDenied, "precheck", "读取解包产物属性失败："+ierr.Error(), ierr)
		}
		if win32.IsReparsePointInfo(info) || d.Type()&os.ModeSymlink != 0 || info.Mode()&os.ModeSymlink != 0 {
			return domain.NewAppError(domain.ErrUnsafeArchive, "precheck",
				"解包产物包含符号链接或目录联接（重解析点），为安全起见不适用纯解包安装："+rel, nil)
		}

		if rel != "." {
			if verr := ValidateRelativePath(rel); verr != nil {
				return domain.NewAppError(domain.ErrUnsafeArchive, "precheck", "解包产物含不安全路径："+verr.Error(), verr)
			}
		}

		if d.IsDir() {
			st.DirCount++
			return nil
		}
		if !info.Mode().IsRegular() {
			return domain.NewAppError(domain.ErrUnsafeArchive, "precheck", "解包产物含非普通文件节点（管道/设备等）："+rel, nil)
		}
		st.FileCount++
		st.TotalBytes += info.Size()
		fullLen := len(win32.LongPathDir(p))
		if fullLen >= 240 {
			st.LongPathCount++
			if len(st.LongPathExamples) < 5 {
				st.LongPathExamples = append(st.LongPathExamples, rel)
			}
		}
		return nil
	})

	if walkErr != nil {
		return st, walkErr
	}
	return st, nil
}

// ignoreSetFromNames 把字符串切片转成小写去重的忽略集合（空返回 nil）。
func ignoreSetFromNames(names []string) map[string]bool {
	if len(names) == 0 {
		return nil
	}
	m := make(map[string]bool, len(names))
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n != "" {
			m[n] = true
		}
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

func normalizeIgnoreMap(in map[string]bool) map[string]bool {
	if len(in) == 0 {
		return nil
	}
	m := make(map[string]bool, len(in))
	for k, v := range in {
		if v && strings.TrimSpace(k) != "" {
			m[strings.ToLower(k)] = true
		}
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

// ComputeDirSize 统计目录内普通文件总字节数（跳过符号链接/重解析点），用于磁盘空间预算。
func ComputeDirSize(root string) int64 {
	var total int64
	_ = filepath.WalkDir(filepath.Clean(root), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d == nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			if win32.IsReparsePointInfo(info) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if info.Mode().IsRegular() {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// VerifyDiskBudget 按 §9.6 规则校验目标盘可用空间 >= S*2 + 旧目录大小 + 256MB（不足报 E_DISK_SPACE）。
// pathOnTargetVolume 为目标安装位置或其尚不存在时向上找到的第一个已存在父目录。
func VerifyDiskBudget(pathOnTargetVolume string, newBytes, oldDirSize int64) error {
	probeDir := filepath.Clean(pathOnTargetVolume)
	for {
		if st, err := os.Stat(probeDir); err == nil && st.IsDir() {
			break
		}
		next := filepath.Dir(probeDir)
		if next == probeDir {
			break
		}
		probeDir = next
	}
	free, err := win32.DiskFreeSpace(probeDir)
	if err != nil {
		// 查询失败（例如非 Windows 平台测试）不伪造空间充足，返回明确错误
		return domain.NewAppError(domain.ErrDiskSpace, "precheck", "无法查询目标盘可用磁盘空间："+err.Error(), err)
	}
	const margin = int64(256 * 1024 * 1024)
	need := newBytes*2 + oldDirSize + margin
	if int64(free) < need || newBytes <= 0 {
		if newBytes <= 0 {
			return domain.NewAppError(domain.ErrExtractFailed, "precheck", "映射后的有效文件为空或体积为 0，拒绝安装空目录", nil)
		}
		msg := fmt.Sprintf("磁盘空间不足：本次安装/备份预计需要 %.2f GB，目标盘可用 %.2f GB",
			float64(need)/(1024*1024*1024), float64(free)/(1024*1024*1024))
		return domain.NewAppError(domain.ErrDiskSpace, "precheck", msg, nil)
	}
	return nil
}
