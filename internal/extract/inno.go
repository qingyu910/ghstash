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
)

// BuildInnoExtractArgs 构造 innounp 精确参数（§9.3.2 本机 2.72.0 核对）：
// - -x 保留目录解压（绝不加 -e 摊平）；
// - -b 非交互批处理（遇密码/换盘不挂起）；
// - -y 全部 Yes；-o 关闭 ANSI 颜色（注意 -o 不是输出目录！）；-u UTF-8 输出；-q 精简输出；
// - -d<dir> 紧跟清理后的路径无空格；
// - 绝不加 -h（-h 是去掉版本头，不是 help）；不加 -c{app}（让 {app} 完整呈现给根目录确认层）。
func BuildInnoExtractArgs(archivePath, outDir string) []string {
	cleanOut := filepath.Clean(outDir)
	return []string{
		"-x", "-b", "-y", "-o", "-u", "-q",
		"-d" + cleanOut,
		archivePath,
	}
}

// ExtractInnoWith 用 innounp 原样完整解出（含 {app} 目录结构）到 outDir。
// 非零退出若属加密返回 E_ENCRYPTED_ARCHIVE；其他非零退出或解出为空返回包装 ErrNotInnoArchive 的错误，
// 供上层在策略允许时回退 7z 再试（锁死 innounp 时上层不兜底、直接报错）。
func ExtractInnoWith(ctx context.Context, r Runner, innounpExe, archivePath, outDir string) error {
	if strings.TrimSpace(innounpExe) == "" {
		return domain.NewAppError(domain.ErrExtractorMissing, "extract", "未安装 innounp，无法解包 Inno Setup 安装器", nil)
	}
	cleanOut := filepath.Clean(outDir)
	if err := os.MkdirAll(cleanOut, 0o755); err != nil {
		return domain.NewAppError(domain.ErrPermissionDenied, "extract", "无法创建 Inno 解包临时目录："+err.Error(), err)
	}

	res, runErr := r.Run(ctx, RunCmdOptions{
		Exe:     innounpExe,
		Args:    BuildInnoExtractArgs(archivePath, cleanOut),
		WorkDir: cleanOut, // 子进程工作目录限制在专用临时目录内
		Timeout: DefaultExtractTimeout,
	})
	if res.Canceled || ctx.Err() != nil || errors.Is(runErr, context.Canceled) {
		return context.Canceled
	}

	combined := res.StdoutTail + "\n" + res.StderrTail
	if looksEncrypted(combined) || strings.Contains(strings.ToLower(combined), "password") && res.ExitCode != 0 {
		return domain.NewAppError(domain.ErrEncryptedArchive, "extract",
			"该 Inno 安装器受密码保护，非交互模式下无法解包（本工具不处理加密包）", runErr)
	}
	if res.TimedOut {
		return classifyExecError("innounp", "extract", res, runErr)
	}

	if res.ExitCode != 0 || runErr != nil {
		detail := lastUsefulOutput(combined, 300)
		msg := fmt.Sprintf("innounp 无法解包该安装器（退出码 %d）", res.ExitCode)
		if detail != "" {
			msg += "：" + detail
		}
		return fmt.Errorf("%w: %s", ErrNotInnoArchive, netxRedactString(msg))
	}

	// 检查是否解出了非空内容（目录里至少有一个普通文件）
	nonEmpty := dirHasRegularFile(cleanOut)
	if !nonEmpty {
		return fmt.Errorf("%w: innounp 退出码为 0 但解出目录为空", ErrNotInnoArchive)
	}
	return nil
}

func dirHasRegularFile(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return filepath.SkipDir
		}
		if d != nil && !d.IsDir() {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func netxRedactString(s string) string {
	// 统一走 netx.DefaultRedact 抹掉 URL 凭证与 Authorization
	return redactText(s)
}
