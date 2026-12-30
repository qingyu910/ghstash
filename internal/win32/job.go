package win32

import (
	"errors"
	"time"
)

// ErrProcessTimeout 表示外部解包器超过超时时间被终止。
var ErrProcessTimeout = errors.New("外部进程执行超时")

// RunResult 记录外部非交互进程执行结果。
type RunResult struct {
	ExitCode   int
	OutputTail string // 合并 stdout/stderr 的尾部文本（自动截断）
	TimedOut   bool
	Canceled   bool
}

// ManagedOptions 是 RunManagedEx 的完整选项（供 extract/runner 逐行解析 7z -slt 与进度百分比）。
type ManagedOptions struct {
	Exe        string
	Args       []string
	WorkDir    string
	Env        []string // nil 表示继承当前进程环境
	Timeout    time.Duration
	TailCap    int // 每路（stdout / stderr 各自独立）保留的尾部字节数，默认 64 KiB
	StdoutLine func(line string)
	StderrLine func(line string)
}

// ManagedResult 是 RunManagedEx 的执行结果。
type ManagedResult struct {
	ExitCode   int
	StdoutTail string
	StderrTail string
	OutputTail string // StdoutTail + StderrTail 拼接的尾部摘要（日志诊断用）
	TimedOut   bool
	Canceled   bool
}
