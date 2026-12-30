package extract

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/qingyu910/ghstash/internal/domain"
)

// ArchiveProbe 是 `7z l -slt` 只读探测结果（绝不运行安装包本身）。
type ArchiveProbe struct {
	Type       string            // 归档头部 Type 字段原样值（如 zip、7z、Nsis、Compound、PE）
	Fields     map[string]string // 归档头部所有 Key = Value（分隔线之前的块）
	Files      []string          // 分隔线之后的 Path = ... 列表（统一 '/' 分隔符）
	FileCount  int
	OpenFailed bool // 7z 无法按归档打开（如纯 Inno PE、加壳 exe 或损坏文件）
	Encrypted  bool // 输出包含加密归档标识
	ExitCode   int
	RawTail    string // 诊断尾部摘要
}

// HasPathContaining 判断探测文件列表中是否存在包含指定子串的路径（不区分大小写，分隔符归一为 '/'）。
func (p ArchiveProbe) HasPathContaining(substr string) bool {
	needle := strings.ToLower(strings.ReplaceAll(substr, "\\", "/"))
	for _, f := range p.Files {
		if strings.Contains(strings.ToLower(f), needle) {
			return true
		}
	}
	return false
}

// Build7zListArgs 构造 7z l -slt 参数（铁律：不加 -ba，否则丢失 Type = Nsis/Compound 头部信息）。
func Build7zListArgs(archivePath string) []string {
	return []string{"l", "-slt", archivePath}
}

// Build7zNSISListArgs 强制以 NSIS 格式做只读列表探测（处理带签名尾部/新外壳导致默认探测误报 Type=PE 的现代 NSIS 3 安装器）。
func Build7zNSISListArgs(archivePath string) []string {
	return []string{"l", "-slt", "-tNsis", archivePath}
}

// Build7zNSISExtractArgs 构造强制按 NSIS 格式解压的 7z x 参数（避免按 PE 容器拆出 $_23_ 等原始块垃圾文件）。
func Build7zNSISExtractArgs(archivePath, outDir string) []string {
	cleanOut := filepath.Clean(outDir)
	return []string{
		"x", "-tNsis", archivePath,
		"-o" + cleanOut,
		"-y", "-aoa",
		"-xr!*.nsis",
		"-bso0", "-bsp1",
	}
}

// Build7zExtractArgs 构造 7z x 解压参数（§9.3.1 逐参数对齐）：
// 保留目录 x、禁止 -e、-o 紧跟清理后的目录无空格、-y、-aoa、-xr!*.nsis 排除 [NSIS].nsis 脚本、-bso0 -bsp1 输出进度。
func Build7zExtractArgs(archivePath, outDir string) []string {
	cleanOut := filepath.Clean(outDir)
	return []string{
		"x", archivePath,
		"-o" + cleanOut,
		"-y", "-aoa",
		"-xr!*.nsis",
		"-bso0", "-bsp1",
	}
}

var percentLineRe = regexp.MustCompile(`(\d+)%`)

// sltStreamParser 在流式 stdout 逐行回调中实时解析，避免超大文件列表撑爆尾部缓冲而丢失头部 Type 与文件项。
type sltStreamParser struct {
	headerLocked bool // 第一行纯横线（≥2 个 '-'）后锁定头部 Type/Fields（防止 PE 内嵌子 CAB 的 "Type = Cab" 覆盖外层 "Type = PE"）
	fileList     bool // 遇到 ----------（≥10 个 '-'）后进入文件列表区，只在此区收集 Path
	p            ArchiveProbe
}

func newSLTStreamParser() *sltStreamParser {
	return &sltStreamParser{p: ArchiveProbe{Fields: make(map[string]string), Files: []string{}}}
}

func isDashOnlyLine(t string, minLen int) bool {
	if len(t) < minLen {
		return false
	}
	for i := 0; i < len(t); i++ {
		if t[i] != '-' {
			return false
		}
	}
	return true
}

func (s *sltStreamParser) feedLine(line string) {
	t := strings.TrimSpace(line)
	if !s.fileList && isDashOnlyLine(t, 10) {
		s.fileList = true
		s.headerLocked = true
		return
	}
	if !s.headerLocked {
		if isDashOnlyLine(t, 2) {
			// 7z 横幅在 Listing archive 后会先打一条 "--"（2 横线），此时外层 Type 尚未出现不能锁；
			// 遇到 "----"（≥4 横线子块分隔）或已读到 Type 后的任意纯横线，才锁定外层头部（防内嵌 Type=Cab 覆盖 Type=PE）。
			if len(t) >= 4 || s.p.Type != "" {
				s.headerLocked = true
				return
			}
			return // 纯分隔线本身不作为 Key = Value 处理
		}
		if eq := strings.IndexByte(line, '='); eq > 0 {
			key := strings.TrimSpace(line[:eq])
			val := strings.TrimSpace(line[eq+1:])
			if key != "" {
				s.p.Fields[key] = val
				if strings.EqualFold(key, "Type") {
					s.p.Type = val
				}
			}
		}
	} else if s.fileList {
		// 文件列表区每个条目块的 Path = ...（统一 '/' 分隔符）
		if strings.HasPrefix(t, "Path =") || strings.HasPrefix(t, "Path=") {
			eq := strings.IndexByte(t, '=')
			if eq >= 0 {
				p := strings.TrimSpace(t[eq+1:])
				if p != "" && len(s.p.Files) < 200000 { // 上限保护 20 万条
					s.p.Files = append(s.p.Files, strings.ReplaceAll(p, "\\", "/"))
				}
			}
		}
	}

	low := strings.ToLower(line)
	if strings.Contains(low, "cannot open the file as archive") || strings.Contains(low, "cannot open the file as [") {
		s.p.OpenFailed = true
	}
	if looksEncrypted(line) {
		s.p.Encrypted = true
	}
}

// Parse7zSLT 一次性解析完整的 7z l -slt 文本输出（供单测与纯文本输入直接调用）。
func Parse7zSLT(output string) ArchiveProbe {
	sp := newSLTStreamParser()
	norm := strings.ReplaceAll(output, "\r\n", "\n")
	for _, ln := range strings.Split(norm, "\n") {
		sp.feedLine(ln)
	}
	sp.p.FileCount = len(sp.p.Files)
	return sp.p
}

func (p *ArchiveProbe) normalizeOpenStatus() {
	p.FileCount = len(p.Files)
	// 7z l 退出码约定：rc=0 无警告，rc=1 警告（如 Authenticode 签名尾部数据 Tail Size），rc=2 致命错误。
	// 因此只要解析到了有效 Type 且没有 cannot open 类报错，rc=1 不应判为 OpenFailed。
	if p.ExitCode == 1 && p.Type != "" && !p.OpenFailed {
		return
	}
	if p.ExitCode >= 2 {
		p.OpenFailed = true
	}
}

func runSLTOnce(ctx context.Context, r Runner, sevenZipExe string, args []string, archivePath string) (ArchiveProbe, RunCmdResult, error) {
	sp := newSLTStreamParser()
	exeDir := filepath.Dir(sevenZipExe)
	res, runErr := r.Run(ctx, RunCmdOptions{
		Exe:        sevenZipExe,
		Args:       args,
		WorkDir:    exeDir,
		Timeout:    ProbeTimeout,
		StdoutLine: sp.feedLine,
		StderrLine: func(line string) {
			if looksEncrypted(line) {
				sp.p.Encrypted = true
			}
			if strings.Contains(strings.ToLower(line), "cannot open the file as") {
				sp.p.OpenFailed = true
			}
		},
	})
	p := sp.p
	p.ExitCode = res.ExitCode
	p.RawTail = res.OutputTail
	p.normalizeOpenStatus()
	_ = archivePath
	return p, res, runErr
}

// ProbeArchiveWith7z 执行只读探测 `7z l -slt`，对 `.exe` 外层识别为 PE 等非 Nsis 的包追加一次 `-tNsis` 二次确认探测。
// 真机背景（draw.io 33.0.9、Notepad++ 8.9.9.1 实测）：现代带签名 NSIS 3 安装器在默认 `7z l -slt` 下显示 `Type = PE`
// （内嵌 `[0]` 子块才是 `Type = Nsis`），直接用普通 `7z x` 会拆出 `$_23_` 原始块垃圾；加 `-tNsis` 后可准确列出 NSIS 内容。
// 非加密且非超时的失败不判死刑，返回 OpenFailed=true 供上层进入 Inno / 7z 兜底；加密与超时直接返回 AppError。
func ProbeArchiveWith7z(ctx context.Context, r Runner, sevenZipExe, archivePath string) (ArchiveProbe, error) {
	if strings.TrimSpace(sevenZipExe) == "" {
		return ArchiveProbe{}, domain.NewAppError(domain.ErrExtractorMissing, "probe", "未配置可用的 7z 解包器，无法探测归档格式", nil)
	}
	p, res, runErr := runSLTOnce(ctx, r, sevenZipExe, Build7zListArgs(archivePath), archivePath)

	if res.Canceled || ctx.Err() != nil {
		return p, context.Canceled
	}
	if res.TimedOut {
		return p, domain.NewAppError(domain.ErrExtractTimeout, "probe", "归档格式探测超时（15 秒），文件可能异常庞大或已损坏", runErr)
	}
	if p.Encrypted || looksEncrypted(res.OutputTail) {
		return p, domain.NewAppError(domain.ErrEncryptedArchive, "probe", "归档已加密或需要密码，本工具不解密加密包", runErr)
	}

	// .exe 非 NSIS 时追加一次 -tNsis 只读探测（识别带签名/新外壳被默认当作 PE 的现代 NSIS 安装器）
	if strings.EqualFold(filepath.Ext(archivePath), ".exe") && !strings.EqualFold(p.Type, "Nsis") {
		p2, res2, _ := runSLTOnce(ctx, r, sevenZipExe, Build7zNSISListArgs(archivePath), archivePath)
		if !res2.Canceled && !res2.TimedOut && !p2.Encrypted {
			isNSIS2 := strings.EqualFold(p2.Type, "Nsis") || strings.Contains(strings.ToLower(p2.Fields["SubType"]), "nsis")
			// 非致命退出（0 或 1 警告）且确认是 NSIS 格式才采纳二次结果
			if isNSIS2 && res2.ExitCode >= 0 && res2.ExitCode <= 1 && (p2.Type != "" || len(p2.Files) > 0) {
				p2.Type = "Nsis"
				p2.OpenFailed = false
				return p2, nil
			}
		}
	}

	if runErr != nil && p.OpenFailed {
		lowTail := strings.ToLower(p.RawTail)
		if strings.Contains(lowTail, "cannot find") || strings.Contains(p.RawTail, "找不到") || strings.Contains(lowTail, "系统找不到指定的文件") {
			return p, domain.NewAppError(domain.ErrNetworkUnreachable, "probe", "找不到待探测的安装包文件（文件可能已被移动或清理）", runErr)
		}
	}
	return p, nil
}

func extract7zArgsWith(ctx context.Context, r Runner, sevenZipExe string, args []string, outDir string, onPercent func(int)) error {
	cleanOut := filepath.Clean(outDir)
	if err := os.MkdirAll(cleanOut, 0o755); err != nil {
		return domain.NewAppError(domain.ErrPermissionDenied, "extract", "无法创建解包临时目录："+err.Error(), err)
	}
	exeDir := filepath.Dir(sevenZipExe)
	lastPct := -1
	res, runErr := r.Run(ctx, RunCmdOptions{
		Exe:     sevenZipExe,
		Args:    args,
		WorkDir: exeDir,
		Timeout: DefaultExtractTimeout,
		StdoutLine: func(line string) {
			if onPercent == nil || line == "" {
				return
			}
			m := percentLineRe.FindStringSubmatch(line)
			if len(m) >= 2 {
				n := 0
				_, _ = fmt.Sscanf(m[1], "%d", &n)
				if n >= 0 && n <= 100 && n != lastPct {
					lastPct = n
					onPercent(n)
				}
			}
		},
	})
	return classifyExecError("7-Zip", "extract", res, runErr)
}

// Extract7zWith 用 7z x 解压到独立空目录 outDir（自动排除 [NSIS].nsis，流式回调整数百分比）。
func Extract7zWith(ctx context.Context, r Runner, sevenZipExe, archivePath, outDir string, onPercent func(int)) error {
	if strings.TrimSpace(sevenZipExe) == "" {
		return domain.NewAppError(domain.ErrExtractorMissing, "extract", "未找到完整 7-Zip，无法执行解压", nil)
	}
	return extract7zArgsWith(ctx, r, sevenZipExe, Build7zExtractArgs(archivePath, outDir), outDir, onPercent)
}

// Extract7zNSISWith 强制按 NSIS 格式解压（用于 NSIS 外层包，杜绝按 PE 拆出原始块垃圾）。
func Extract7zNSISWith(ctx context.Context, r Runner, sevenZipExe, archivePath, outDir string, onPercent func(int)) error {
	if strings.TrimSpace(sevenZipExe) == "" {
		return domain.NewAppError(domain.ErrExtractorMissing, "extract", "未找到完整 7-Zip，无法执行 NSIS 解压", nil)
	}
	return extract7zArgsWith(ctx, r, sevenZipExe, Build7zNSISExtractArgs(archivePath, outDir), outDir, onPercent)
}
