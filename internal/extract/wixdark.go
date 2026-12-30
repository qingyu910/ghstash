package extract

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/qingyu910/ghstash/internal/domain"
)

// WiX BurnManifest XML 结构（Go encoding/xml 按本地名匹配，兼容 2006 / 2008 两种 Burn xmlns）。
type burnPayload struct {
	SourcePath string `xml:"SourcePath,attr"`
	FilePath   string `xml:"FilePath,attr"`
	Packaging  string `xml:"Packaging,attr"`
	Container  string `xml:"Container,attr"`
}
type burnUX struct {
	Payloads []burnPayload `xml:"Payload"`
}
type burnManifest struct {
	XMLName  xml.Name      `xml:"BurnManifest"`
	UX       burnUX        `xml:"UX"`
	Payloads []burnPayload `xml:"Payload"`
}

// NameMapping 记录一次 manifest.xml 匿名载荷名重命名映射。
type NameMapping struct {
	Container  string // "AttachedContainer" 或 "UX"
	SourcePath string
	FilePath   string
}

// DarkExtractResult 是 dark / wix 外层解包与映射结果。
type DarkExtractResult struct {
	OutRoot  string        // dark 输出总根（或 wix 输出目录）
	ScanRoot string        // 含 AttachedContainer / UX 的扫描根 D（dark 分支为 outRoot 或 outRoot\bin）
	WixCLI   bool          // 是否为 wix.exe 分支（跳过了 a0 重命名）
	Renames  []NameMapping // 执行的文件名映射
	Warnings []string
}

// BuildDarkArgs 构造 dark.exe 参数与隔离工作目录（§9.3.3）：
// 返回 (args, workDir=outRoot, wxsFile, extractTo)。-out 显式指定到 outRoot\bundle.wxs，防止 .wxs 写到 CWD 污染目录。
func BuildDarkArgs(bundleExePath, outRoot string) (args []string, workDir string, wxsFile string, extractTo string) {
	cleanRoot := filepath.Clean(outRoot)
	wxsFile = filepath.Join(cleanRoot, "bundle.wxs")
	extractTo = filepath.Join(cleanRoot, "bin")
	args = []string{"-nologo", "-out", wxsFile, "-x", extractTo, bundleExePath}
	return args, cleanRoot, wxsFile, extractTo
}

// BuildWixCLIExtractArgs 构造 wix.exe（WiX v4+ CLI）解包参数（§9.3.3）。
func BuildWixCLIExtractArgs(bundleExePath, outDir string) []string {
	cleanOut := filepath.Clean(outDir)
	return []string{
		"burn", "extract", bundleExePath,
		"-out", cleanOut,
		"-outba", filepath.Join(cleanOut, "UX"),
	}
}

// ExtractDarkWith 调用 dark.exe 或 wix.exe 解包 WiX Burn Bundle 外层，并完成 AttachedContainer 目录归一与 manifest.xml 匿名载荷映射。
// isWixCLI 为 true（或 darkExe 文件名为 wix.exe）时走 wix burn extract 分支。
func ExtractDarkWith(ctx context.Context, r Runner, darkExe, bundleExePath, outRoot string, isWixCLI bool) (*DarkExtractResult, error) {
	if strings.TrimSpace(darkExe) == "" {
		return nil, domain.NewAppError(domain.ErrExtractorMissing, "extract",
			"未找到 WiX 解包工具（dark.exe 或 wix.exe）。请在设置 → 解包工具中指定路径或安装 WiX Toolset", nil)
	}
	if strings.EqualFold(filepath.Base(darkExe), "wix.exe") {
		isWixCLI = true
	}
	cleanRoot := filepath.Clean(outRoot)
	if err := os.MkdirAll(cleanRoot, 0o755); err != nil {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "extract", "无法创建 dark 输出临时目录："+err.Error(), err)
	}
	// 注意：dark 分支的 proc.Dir 故意设为 cleanRoot（outRoot）而非 exeDir（§9.3.3 防 .wxs 写进工具目录或下载目录），
	// Windows 加载器解析 exe 同级 DLL 首先搜索应用程序所在目录，因此 dark.exe 自身依赖库不受影响。
	out := &DarkExtractResult{OutRoot: cleanRoot, WixCLI: isWixCLI}
	if isWixCLI {
		outDir := filepath.Join(cleanRoot, "wix-out")
		args := BuildWixCLIExtractArgs(bundleExePath, outDir)
		res, runErr := r.Run(ctx, RunCmdOptions{Exe: darkExe, Args: args, WorkDir: cleanRoot, Timeout: DefaultExtractTimeout})
		if err := classifyExecError("wix", "extract", res, runErr); err != nil {
			return nil, err
		}
		// wix 输出可能在 outDir 或 outDir\WixAttachedContainer\AttachedContainer，交由调用方扫描
		out.ScanRoot = outDir
		return out, nil
	}

	args, workDir, _, _ := BuildDarkArgs(bundleExePath, cleanRoot)
	res, runErr := r.Run(ctx, RunCmdOptions{Exe: darkExe, Args: args, WorkDir: workDir, Timeout: DefaultExtractTimeout})
	if err := classifyExecError("dark", "extract", res, runErr); err != nil {
		return nil, err
	}

	// 在 outRoot 与 outRoot\bin 两处查找 WixAttachedContainer / AttachedContainer / UX\manifest.xml（§9.3.3）
	candidateRoots := []string{cleanRoot, filepath.Join(cleanRoot, "bin")}
	chosen := ""
	for _, d := range candidateRoots {
		if hasAnyDirOrFile(d, "WixAttachedContainer") || hasAnyDirOrFile(d, "AttachedContainer") ||
			fileExistsNonDir(filepath.Join(d, "UX", "manifest.xml")) {
			chosen = d
			break
		}
	}
	if chosen == "" {
		// 没有典型结构时仍返回 outRoot 由后续载荷候选扫描处理
		chosen = cleanRoot
		out.Warnings = append(out.Warnings, "dark 输出中未找到标准 AttachedContainer / WixAttachedContainer 目录，请在确认窗口手动选择有效载荷")
		out.ScanRoot = chosen
		return out, nil
	}

	renames, warns, mErr := MapWiXPayloadNames(chosen)
	out.Renames = renames
	out.Warnings = append(out.Warnings, warns...)
	if mErr != nil {
		return out, mErr
	}
	out.ScanRoot = chosen
	return out, nil
}

// MapWiXPayloadNames 按 Scoop Expand-DarkArchive 规则执行目录归一与匿名载荷重命名（§9.3.3 步骤 1–3）：
//  1. WixAttachedContainer -> AttachedContainer（目标已存在时合并非冲突项，不覆盖）；
//  2. 读取 <rootDir>\UX\manifest.xml，把 BurnManifest.Payload（主列表）映射 AttachedContainer\<SourcePath> -> <FilePath>，
//     把 BurnManifest.UX.Payload 映射 UX\<SourcePath> -> <FilePath>；
//  3. SourcePath / FilePath 仅允许纯文件名（无 \ / :，非 . / ..），目标已存在跳过记警告，源不存在跳过。
func MapWiXPayloadNames(rootDir string) ([]NameMapping, []string, error) {
	rootDir = filepath.Clean(rootDir)
	var renames []NameMapping
	var warnings []string

	wixDir := filepath.Join(rootDir, "WixAttachedContainer")
	acDir := filepath.Join(rootDir, "AttachedContainer")

	if isDir(wixDir) {
		if !isDir(acDir) {
			if err := os.Rename(wixDir, acDir); err != nil {
				return renames, warnings, domain.NewAppError(domain.ErrExtractFailed, "extract",
					"重命名 WixAttachedContainer 为 AttachedContainer 失败："+err.Error(), err)
			}
		} else {
			// 两边都已存在：逐项合并非冲突内容，不覆盖同名文件
			merged, mWarns, err := mergeDirContentsNonDestructive(wixDir, acDir)
			_ = merged
			warnings = append(warnings, mWarns...)
			if err != nil {
				return renames, warnings, err
			}
		}
	}

	manifestPath := filepath.Join(rootDir, "UX", "manifest.xml")
	if !fileExistsNonDir(manifestPath) {
		// 没有 UX\manifest.xml 时不报错（可能非匿名布局或 wix 已命名），交由候选扫描处理
		return renames, warnings, nil
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return renames, warnings, domain.NewAppError(domain.ErrExtractFailed, "extract", "读取 WiX manifest.xml 失败："+err.Error(), err)
	}
	var mf burnManifest
	if err := xml.Unmarshal(data, &mf); err != nil {
		return renames, warnings, domain.NewAppError(domain.ErrExtractFailed, "extract", "解析 WiX UX\\manifest.xml 失败："+err.Error(), err)
	}

	uxDir := filepath.Join(rootDir, "UX")

	// containerBaseDir 根据 Payload.Container 属性决定相对基准目录（WixAttachedContainer 已在上方归一合并到 AttachedContainer）。
	containerBaseDir := func(cAttr string, defaultDir string) string {
		c := strings.TrimSpace(cAttr)
		switch {
		case c == "", strings.EqualFold(c, "AttachedContainer"), strings.EqualFold(c, "WixAttachedContainer"):
			return defaultDir
		case strings.EqualFold(c, "UX"):
			return uxDir
		default:
			return filepath.Clean(filepath.Join(rootDir, c))
		}
	}

	type mappingJob struct {
		label      string
		defaultDir string
		items      []burnPayload
	}
	jobs := []mappingJob{
		{"AttachedContainer", acDir, mf.Payloads},
		{"UX", uxDir, mf.UX.Payloads},
	}

	for _, job := range jobs {
		for _, item := range job.items {
			// Packaging="external" 是安装时从 URL 联网下载的外部依赖（如 .NET redist），本来就不嵌入包内，静默跳过
			if strings.EqualFold(strings.TrimSpace(item.Packaging), "external") {
				continue
			}
			src := strings.TrimSpace(item.SourcePath)
			dst := strings.TrimSpace(item.FilePath)
			if src == "" || dst == "" || strings.EqualFold(src, dst) {
				continue
			}

			// 安全规则（真机 wix314.exe manifest.xml 中 FilePath 常为 "data\core.msi" 这种容器内相对子路径）：
			// 允许非绝对、无 '..' 段、无盘符/ADS ':'、无控制字符的相对路径，并强制落在容器目录内。
			if err := validateContainerRelPath(src); err != nil || validateContainerRelPath(dst) != nil {
				warnings = append(warnings, fmt.Sprintf("manifest.xml 中存在非法路径逃逸/非法字符，已跳过：SourcePath=%q FilePath=%q", src, dst))
				continue
			}
			baseDir := containerBaseDir(item.Container, job.defaultDir)
			// 保证基准目录本身也在 rootDir 内
			if !domain.IsPathWithinOrEqual(baseDir, rootDir) {
				warnings = append(warnings, fmt.Sprintf("Payload 的 Container 目录越界，已跳过：Container=%q", item.Container))
				continue
			}

			srcFull := filepath.Clean(filepath.Join(baseDir, filepath.FromSlash(strings.ReplaceAll(src, "\\", "/"))))
			dstFull := filepath.Clean(filepath.Join(baseDir, filepath.FromSlash(strings.ReplaceAll(dst, "\\", "/"))))
			if !domain.IsPathWithinOrEqual(srcFull, baseDir) || !domain.IsPathWithinOrEqual(dstFull, baseDir) {
				warnings = append(warnings, fmt.Sprintf("manifest.xml 路径解析后越出容器目录，已跳过：%q -> %q", src, dst))
				continue
			}
			if strings.EqualFold(srcFull, dstFull) {
				continue
			}
			if !fileExistsNonDir(srcFull) {
				// 源文件不存在（dark 新版已自行映射完成，或 external 载荷不在本地）→ 幂等跳过
				continue
			}
			if fileExistsNonDir(dstFull) || isDir(dstFull) {
				warnings = append(warnings, fmt.Sprintf("映射目标已存在，跳过不覆盖：%s -> %s", src, dst))
				continue
			}
			if err := os.MkdirAll(filepath.Dir(dstFull), 0o755); err != nil {
				warnings = append(warnings, fmt.Sprintf("创建目标子目录失败 %s：%v", filepath.Dir(dstFull), err))
				continue
			}
			if err := os.Rename(srcFull, dstFull); err != nil {
				warnings = append(warnings, fmt.Sprintf("重命名失败 %s -> %s：%v", src, dst, err))
				continue
			}
			renames = append(renames, NameMapping{Container: job.label, SourcePath: src, FilePath: dst})
		}
	}
	return renames, warnings, nil
}

// validateContainerRelPath 校验容器内相对路径（允许子目录如 data\core.msi，严禁 .. 逃逸、绝对路径、盘符/ADS ':' 与控制字符）。
func validateContainerRelPath(rel string) error {
	norm := strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/")
	if strings.HasPrefix(norm, "/") || strings.HasSuffix(norm, "/") {
		return errors.New("非法绝对路径或目录尾斜杠")
	}
	return ValidateRelativePath(norm)
}

func mergeDirContentsNonDestructive(src, dst string) (int, []string, error) {
	entries, err := os.ReadDir(src)
	if err != nil {
		return 0, nil, err
	}
	moved := 0
	var warns []string
	for _, e := range entries {
		sPath := filepath.Join(src, e.Name())
		dPath := filepath.Join(dst, e.Name())
		if _, err := os.Stat(dPath); err == nil {
			warns = append(warns, "合并 AttachedContainer 时跳过同名已存在项："+e.Name())
			continue
		}
		if err := os.Rename(sPath, dPath); err != nil {
			return moved, warns, err
		}
		moved++
	}
	_ = os.Remove(src) // 空目录才删得掉，非空（有跳过的冲突项）保留
	return moved, warns, nil
}

func hasAnyDirOrFile(dir, name string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if strings.EqualFold(e.Name(), name) {
			return true
		}
	}
	return false
}

func fileExistsNonDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}
