//go:build windows

package win32

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// RunManaged 是 RunManagedEx 的简化包装（合并 stdout/stderr 尾部缓冲，保持 Stage 0 签名与语义不变）。
func RunManaged(ctx context.Context, exe string, args []string, workDir string, timeout time.Duration, tailCap int) (RunResult, error) {
	res, err := RunManagedEx(ctx, ManagedOptions{
		Exe: exe, Args: args, WorkDir: workDir, Timeout: timeout, TailCap: tailCap,
	})
	out := RunResult{ExitCode: res.ExitCode, OutputTail: res.OutputTail, TimedOut: res.TimedOut, Canceled: res.Canceled}
	if err != nil && errors.Is(err, context.Canceled) {
		return out, context.Canceled
	}
	return out, err
}

// RunManagedEx 以非交互方式运行外部进程并绑定到带 KILL_ON_JOB_CLOSE 的 Job Object：
//   - stdin 连接 NUL，CREATE_NO_WINDOW 不弹控制台黑窗；
//   - 进程放入 Job Object，取消（ctx.Done）、超时或主进程结束关闭 Job 句柄时，
//     整棵进程树（含派生的孙进程）一并终止，不留孤儿后台进程；
//   - stdout/stderr 各自写入独立限长环形缓冲（默认各 64 KiB），可选逐行回调用于流式解析进度/列表。
//
// 实现要点（按 Go 1.27 os/exec.go 源码核实）：
//   - 必须使用 exec.CommandContext(runCtx, ...)：裸 exec.Command 的 c.ctxResult 为 nil，
//     导致 cmd.Wait() 里 timer 永远为 nil，cmd.WaitDelay 完全失效（管道被外部句柄持有时会无限挂起）。
//   - cmd.Cancel 中先 TerminateJobObject 杀掉 Job 内整棵树，再用 Toolhelp32 快照按“子先父后”
//     级联终止任何在入 Job 微秒窗口内逃逸的孙进程，最后 Kill 主进程。
//   - 设置 cmd.WaitDelay = 1s：即使管道写端被 Job 外进程意外继承，最多 1s 强制关闭读端让 Wait 返回。
//
// 本函数设计在 worker goroutine 中同步调用（绝不阻塞 UI 线程）。
func RunManagedEx(ctx context.Context, opts ManagedOptions) (ManagedResult, error) {
	if ctx.Err() != nil {
		return ManagedResult{ExitCode: -1, Canceled: true}, context.Canceled
	}
	timeout := opts.Timeout
	if timeout < 0 {
		timeout = 0
	}

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return ManagedResult{}, fmt.Errorf("创建 Job Object 失败: %w", err)
	}
	closeOnce := sync.Once{}
	closeJob := func() {
		closeOnce.Do(func() { _ = windows.CloseHandle(job) })
	}
	defer closeJob()

	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return ManagedResult{}, fmt.Errorf("配置 Job Object KILL_ON_JOB_CLOSE 失败: %w", err)
	}

	devNull, err := os.OpenFile(os.DevNull, os.O_RDONLY, 0)
	if err != nil {
		return ManagedResult{}, fmt.Errorf("打开 NUL 失败: %w", err)
	}
	defer devNull.Close()

	tailCap := opts.TailCap
	if tailCap <= 0 {
		tailCap = 64 * 1024
	}
	outRing := newTailRing(tailCap)
	errRing := newTailRing(tailCap)
	outWriter := newLineWriter(outRing, opts.StdoutLine)
	errWriter := newLineWriter(errRing, opts.StderrLine)

	runCtx := ctx
	var cancelTimeout context.CancelFunc
	if timeout > 0 {
		runCtx, cancelTimeout = context.WithTimeout(ctx, timeout)
		defer cancelTimeout()
	}

	cmd := exec.CommandContext(runCtx, opts.Exe, opts.Args...)
	cmd.Dir = opts.WorkDir
	cmd.Stdin = devNull
	cmd.Stdout = outWriter
	cmd.Stderr = errWriter
	if opts.Env != nil {
		cmd.Env = opts.Env
	}
	cmd.WaitDelay = time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}

	killTreeNow := func() {
		_ = windows.TerminateJobObject(job, 1)
		if cmd.Process != nil {
			pid := uint32(cmd.Process.Pid)
			killDescendantsSnapshot(pid)
			_ = cmd.Process.Kill()
		}
	}
	cmd.Cancel = func() error {
		killTreeNow()
		return nil
	}

	if err := cmd.Start(); err != nil {
		if runCtx.Err() != nil {
			if ctx.Err() != nil {
				return ManagedResult{ExitCode: -1, Canceled: true}, context.Canceled
			}
			return ManagedResult{ExitCode: -1, TimedOut: true}, ErrProcessTimeout
		}
		return ManagedResult{}, fmt.Errorf("启动外部工具失败: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	assigned := false
	ph, openErr := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if openErr == nil {
		assigned = windows.AssignProcessToJobObject(job, ph) == nil
		_ = windows.CloseHandle(ph)
	}

	errRun := <-done
	// cmd.Wait 返回时若因 WaitDelay 超时强关管道，内部 copy goroutine 已退出或即将退出；
	// 刷出缓冲的最后一行不完整输出前不依赖它（回调仅做解析，少量尾行不影响）。
	outWriter.FlushLine()
	errWriter.FlushLine()

	if !assigned {
		killTreeNow()
		closeJob()
		return ManagedResult{ExitCode: -1, OutputTail: buildCombinedTail(outRing.String(), errRing.String())},
			errors.New("将外部进程纳入 Job Object 失败，已终止进程")
	}

	closeJob()

	res := ManagedResult{
		ExitCode:   -1,
		StdoutTail: outRing.String(),
		StderrTail: errRing.String(),
	}
	res.OutputTail = buildCombinedTail(res.StdoutTail, res.StderrTail)
	if cmd.ProcessState != nil {
		res.ExitCode = cmd.ProcessState.ExitCode()
	}

	if runCtx.Err() != nil || ctx.Err() != nil {
		killTreeNow()
		if ctx.Err() != nil {
			res.ExitCode = -1
			res.Canceled = true
			return res, context.Canceled
		}
		res.ExitCode = -1
		res.TimedOut = true
		return res, ErrProcessTimeout
	}

	if errRun != nil {
		var exitErr *exec.ExitError
		if errors.As(errRun, &exitErr) {
			return res, fmt.Errorf("外部工具退出码 %d: %w", res.ExitCode, errRun)
		}
		return res, errRun
	}
	return res, nil
}

func buildCombinedTail(out, errOut string) string {
	if errOut == "" {
		return out
	}
	if out == "" {
		return errOut
	}
	return out + "\n" + errOut
}

// lineWriter 把写入的字节同时写入环形缓冲，并按 \n 切分调用 onLine（单行上限 256 KiB 防爆内存）。
type lineWriter struct {
	mu     sync.Mutex
	ring   *tailRing
	onLine func(string)
	pend   []byte
}

func newLineWriter(ring *tailRing, onLine func(string)) *lineWriter {
	return &lineWriter{ring: ring, onLine: onLine}
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = w.ring.Write(p)
	if w.onLine == nil {
		return len(p), nil
	}
	w.pend = append(w.pend, p...)
	for {
		idx := bytes.IndexByte(w.pend, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimRight(string(w.pend[:idx]), "\r")
		w.pend = append([]byte(nil), w.pend[idx+1:]...)
		w.onLine(line)
	}
	// 防止单行无换行无限增长撑爆内存（超过 256 KiB 且未回调时截断保留尾部）
	const maxLineBuf = 256 * 1024
	if len(w.pend) > maxLineBuf {
		line := strings.TrimRight(string(w.pend[:maxLineBuf]), "\r")
		w.pend = w.pend[len(w.pend)-4096:]
		w.onLine(line)
	}
	return len(p), nil
}

func (w *lineWriter) FlushLine() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.onLine != nil && len(w.pend) > 0 {
		w.onLine(strings.TrimRight(string(w.pend), "\r"))
	}
	w.pend = nil
}

// killDescendantsSnapshot 用 Toolhelp32 进程快照从 rootPid 向下收集全部子孙进程（不含 rootPid 本身），
// 按“后序遍历（先孙后子）”顺序调用 TerminateProcess，防止父进程被杀时继续派生新进程或相互重挂。
func killDescendantsSnapshot(rootPid uint32) {
	if rootPid == 0 {
		return
	}
	selfPid := uint32(os.Getpid())
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return
	}
	defer windows.CloseHandle(snap)

	children := make(map[uint32][]uint32, 64)
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := windows.Process32First(snap, &pe); err == nil {
		for {
			children[pe.ParentProcessID] = append(children[pe.ParentProcessID], pe.ProcessID)
			if err := windows.Process32Next(snap, &pe); err != nil {
				break
			}
		}
	}

	visited := map[uint32]bool{rootPid: true, selfPid: true, 0: true, 4: true}
	order := make([]uint32, 0, 16)
	var collect func(uint32)
	collect = func(ppid uint32) {
		for _, cpid := range children[ppid] {
			if visited[cpid] {
				continue
			}
			visited[cpid] = true
			collect(cpid)
			order = append(order, cpid)
		}
	}
	collect(rootPid)

	for _, pid := range order {
		h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid)
		if err != nil {
			continue
		}
		_ = windows.TerminateProcess(h, 1)
		_ = windows.CloseHandle(h)
	}
}
