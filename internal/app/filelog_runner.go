package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/qingyu910/ghstash/internal/extract"
)

// loggingRunner 包装 extract.Runner：所有外部解包命令（7z / innounp / dark 及只读探测）都在此记录真实命令行参数、
// 工作目录、退出码、耗时与 stdout/stderr 尾部摘要到 data\state\logs\task-<taskid>.log（经 fileLogger 统一脱敏）。
// 不改动传给底层 Runner 的 opts（保留 7z 百分比进度解析回调）。
type loggingRunner struct {
	base extract.Runner
	log  func(line string)
}

func (r loggingRunner) Run(ctx context.Context, opts extract.RunCmdOptions) (extract.RunCmdResult, error) {
	base := r.base
	if base == nil {
		base = extract.WinRunner{}
	}
	exeName := filepath.Base(opts.Exe)
	logLine := r.log
	if logLine == nil {
		logLine = func(string) {}
	}
	logLine(fmt.Sprintf("外部命令：%s %s（workdir=%s，超时=%s）", opts.Exe, quoteCommandArgs(opts.Args), opts.WorkDir, opts.Timeout))
	start := time.Now()
	res, err := base.Run(ctx, opts)
	dur := time.Since(start)
	status := "ok"
	switch {
	case res.Canceled || ctx.Err() != nil:
		status = "canceled"
	case res.TimedOut:
		status = "timeout"
	case err != nil && res.ExitCode == 0:
		status = "start_error"
	case res.ExitCode != 0:
		status = fmt.Sprintf("exit_%d", res.ExitCode)
	}
	logLine(fmt.Sprintf("外部命令结束：%s rc=%d status=%s 耗时=%s", exeName, res.ExitCode, status, dur.Round(time.Millisecond)))
	if tail := tailNonEmptyLines(res.StdoutTail, 8); tail != "" {
		logLine("外部命令 stdout 尾部：\n" + tail)
	}
	if tail := tailNonEmptyLines(res.StderrTail, 8); tail != "" {
		logLine("外部命令 stderr 尾部：\n" + tail)
	}
	if err != nil {
		logLine("外部命令错误：" + err.Error())
	}
	return res, err
}

func quoteCommandArgs(args []string) string {
	var b strings.Builder
	for i, a := range args {
		if i > 0 {
			b.WriteByte(' ')
		}
		if strings.ContainsAny(a, " \t\"") {
			b.WriteByte('"')
			b.WriteString(strings.ReplaceAll(a, `"`, `\"`))
			b.WriteByte('"')
		} else {
			b.WriteString(a)
		}
	}
	return b.String()
}

func tailNonEmptyLines(s string, n int) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	raw := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	lines := make([]string, 0, len(raw))
	for _, ln := range raw {
		if t := strings.TrimSpace(ln); t != "" {
			lines = append(lines, t)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
