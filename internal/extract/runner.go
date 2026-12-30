package extract

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/netx"
	"github.com/qingyu910/ghstash/internal/win32"
	"os"
)

const (
	// DefaultExtractTimeout 单层解压默认超时 10 分钟（§9.4）。
	DefaultExtractTimeout = 10 * time.Minute
	// ProbeTimeout 7z l -slt 只读探测超时 15 秒（§9.2 / §9.4）。
	ProbeTimeout = 15 * time.Second
)

// ErrNotInnoArchive 表示 innounp 判定目标不是有效 Inno 包（或解出为空），供路由层决定是否回退 7z（§9.2）。
var ErrNotInnoArchive = errors.New("not an applicable Inno Setup archive")

// RunCmdOptions 是解包流水线的单次外部命令执行参数。
type RunCmdOptions struct {
	Exe        string
	Args       []string
	WorkDir    string
	Timeout    time.Duration
	StdoutLine func(line string)
	StderrLine func(line string)
}

// RunCmdResult 是单次外部命令执行结果（stdout/stderr 尾部各保留 64 KiB 供诊断）。
type RunCmdResult struct {
	ExitCode   int
	StdoutTail string
	StderrTail string
	OutputTail string
	TimedOut   bool
	Canceled   bool
}

// Runner 外部进程执行抽象（生产用 WinRunner 走 win32.RunManagedEx 的 Job Object 隔离；测试可注入假 Runner 校验参数）。
type Runner interface {
	Run(ctx context.Context, opts RunCmdOptions) (RunCmdResult, error)
}

// WinRunner 基于已验证的 win32.RunManagedEx（Job Object KILL_ON_JOB_CLOSE + TerminateJobObject + 快照级联兜底）。
type WinRunner struct{}

func (WinRunner) Run(ctx context.Context, opts RunCmdOptions) (RunCmdResult, error) {
	res, err := win32.RunManagedEx(ctx, win32.ManagedOptions{
		Exe:        opts.Exe,
		Args:       opts.Args,
		WorkDir:    opts.WorkDir,
		Timeout:    opts.Timeout,
		TailCap:    64 * 1024,
		StdoutLine: opts.StdoutLine,
		StderrLine: opts.StderrLine,
	})
	return RunCmdResult{
		ExitCode: res.ExitCode, StdoutTail: res.StdoutTail, StderrTail: res.StderrTail,
		OutputTail: res.OutputTail, TimedOut: res.TimedOut, Canceled: res.Canceled,
	}, err
}

var encryptedIndicators = []string{
	"cannot open encrypted archive",
	"password is required",
	"enter password",
	"wrong password",
	"incorrect password",
	"password protected",
	"encrypted = +",
	"encrypted archive",
	"encrypted files",
}

func looksEncrypted(text string) bool {
	low := strings.ToLower(text)
	for _, kw := range encryptedIndicators {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// classifyExecError 把外部解包器非零退出、超时、取消、文件缺失映射为 §12.2 统一结构化错误（已脱敏）。
// stage 为业务阶段名（如 "extract"）。
func classifyExecError(toolLabel, stage string, res RunCmdResult, runErr error) error {
	if res.Canceled || errors.Is(runErr, context.Canceled) || runErr == context.Canceled {
		return context.Canceled
	}
	tail := res.OutputTail
	if res.StdoutTail != "" || res.StderrTail != "" {
		tail = res.StdoutTail + "\n" + res.StderrTail
	}
	if looksEncrypted(tail) {
		return domain.NewAppError(domain.ErrEncryptedArchive, stage,
			toolLabel+"：安装包或归档受密码/加密保护，本工具不解密加密包", runErr)
	}
	if res.TimedOut || errors.Is(runErr, win32.ErrProcessTimeout) {
		return domain.NewAppError(domain.ErrExtractTimeout, stage,
			toolLabel+"：解包执行超时，已终止解包器进程树", runErr)
	}
	if runErr != nil {
		lr := strings.ToLower(runErr.Error())
		if errors.Is(runErr, os.ErrNotExist) || strings.Contains(lr, "executable file not found") || strings.Contains(lr, "系统找不到指定的文件") ||
			strings.Contains(lr, "找不到指定的文件") || strings.Contains(lr, "cannot find the file") ||
			strings.Contains(lr, "no such file or directory") {
			return domain.NewAppError(domain.ErrExtractorMissing, stage,
				toolLabel+"：未找到可执行文件，请在设置 → 解包工具中检查路径", runErr)
		}
	}
	if res.ExitCode != 0 || runErr != nil {
		detail := lastUsefulOutput(tail, 400)
		msg := toolLabel + " 解包失败（退出码 " + itoaStr(res.ExitCode) + "）"
		if detail != "" {
			msg += "：" + detail
		}
		ae := domain.NewAppError(domain.ErrExtractFailed, stage, netx.DefaultRedact(msg), runErr)
		return ae
	}
	return nil
}

func lastUsefulOutput(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	// 优先保留非进度百分比行（过滤 7z -bsp1 的 " 12%" 之类行）
	var keep []string
	for i := len(lines) - 1; i >= 0 && len(keep) < 12; i-- {
		t := strings.TrimSpace(lines[i])
		if t == "" || isOnlyPercent(t) {
			continue
		}
		keep = append(keep, t)
	}
	// 反转回正序
	for l, r := 0, len(keep)-1; l < r; l, r = l+1, r-1 {
		keep[l], keep[r] = keep[r], keep[l]
	}
	out := strings.Join(keep, " | ")
	r := []rune(out)
	if len(r) > maxRunes {
		return "…" + string(r[len(r)-maxRunes:])
	}
	return out
}

func isOnlyPercent(s string) bool {
	// 形如 "12%" 或 "12% 3/10"
	if !strings.Contains(s, "%") {
		return false
	}
	for _, r := range s {
		if (r >= '0' && r <= '9') || r == '%' || r == ' ' || r == '/' || r == '+' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func itoaStr(n int) string {
	// 简单整数转字符串（避免额外格式化分配）
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string(r[:max])
}
