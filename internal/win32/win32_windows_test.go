//go:build windows

package win32

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestRunManagedNormalAndRingBuffer(t *testing.T) {
	// 正常执行并输出超过缓冲容量的文本，验证环形缓冲只保留尾部且 OOM/卡死不发生。
	script := "for /L %i in (1,1,200) do @echo line%i-abcdefghij"
	res, err := RunManaged(context.Background(), "cmd.exe", []string{"/c", script}, t.TempDir(), 10*time.Second, 2048)
	if err != nil {
		t.Fatalf("RunManaged: %v (tail=%s)", err, res.OutputTail)
	}
	if res.ExitCode != 0 {
		t.Fatalf("ExitCode=%d", res.ExitCode)
	}
	if !strings.Contains(res.OutputTail, "line200-") {
		t.Fatalf("环形缓冲应保留最新尾部输出，got: %q", res.OutputTail[len(res.OutputTail)-minInt(60, len(res.OutputTail)):])
	}
	if len(res.OutputTail) > 2048 {
		t.Fatalf("输出尾部超过缓冲容量: %d", len(res.OutputTail))
	}
}

// TestJobTreeHelperProcess 是 RunManaged 杀树测试专用子/孙进程入口：
// 通过环境变量 GHSTASH_WIN32_JOB_HELPER 区分角色，普通测试执行时立即返回。
// 使用当前测试二进制自拉起（不用 PowerShell 避免杀软拦截或 CLR 启动抖动）。
func TestJobTreeHelperProcess(t *testing.T) {
	mode := os.Getenv("GHSTASH_WIN32_JOB_HELPER")
	if mode == "" {
		return
	}
	switch mode {
	case "parent":
		pidFile := os.Getenv("GHSTASH_WIN32_PID_FILE")
		g := exec.Command(os.Args[0], "-test.run=TestJobTreeHelperProcess")
		g.Env = append(os.Environ(), "GHSTASH_WIN32_JOB_HELPER=child")
		g.Stdin = nil // NUL
		g.Stdout = io.Discard
		g.Stderr = io.Discard
		g.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
		if err := g.Start(); err != nil {
			os.Exit(2)
		}
		_ = os.WriteFile(pidFile, []byte(strconv.Itoa(g.Process.Pid)), 0o644)
		// 父进程不退出，长眠等待被杀；释放孙进程句柄由本进程退出自然完成
		time.Sleep(120 * time.Second)
		os.Exit(0)
	case "child":
		time.Sleep(120 * time.Second)
		os.Exit(0)
	}
}

func processStillActive(pid uint32) bool {
	if pid == 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		// 进程对象已被内核销毁（无残留句柄）视为已退出
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == 259 // STILL_ACTIVE
}

func TestRunManagedKillTreeOnTimeoutAndCancel(t *testing.T) {
	// 连跑 3 轮 timeout + cancel（共 6 次），每次都验证：1) 超时/取消标志准确；2) 整体耗时 < 4s；
	// 3) 孙进程 PID 确认已退出（无孤儿泄漏）；4) 纯后台 cmd 普通子进程也一并清理。
	for round := 0; round < 3; round++ {
		for _, mode := range []string{"timeout", "cancel"} {
			name := fmt.Sprintf("%s-r%d", mode, round+1)
			t.Run(name, func(t *testing.T) {
				tmp := t.TempDir()
				pidFile := filepath.Join(tmp, "grandchild.pid")

				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				if mode == "cancel" {
					// 外部 goroutine 等孙进程 PID 文件真实落盘后再触发取消（保证测的是“确实有孙进程在跑”）
					go func() {
						for i := 0; i < 100; i++ {
							if st, err := os.Stat(pidFile); err == nil && st.Size() > 0 {
								time.Sleep(50 * time.Millisecond) // 确保子进程自身也跑起来
								cancel()
								return
							}
							time.Sleep(20 * time.Millisecond)
						}
					}()
				}

				// 用 env 向 helper 传参：RunManaged 的 args 里把环境通过 cmd.Env？RunManaged 不支持自定义 Env，
				// 但 exec.Command 默认继承当前测试进程环境 -> 临时设置进程级 env 后恢复（测试串行执行安全）。
				os.Setenv("GHSTASH_WIN32_JOB_HELPER", "parent")
				os.Setenv("GHSTASH_WIN32_PID_FILE", pidFile)
				defer func() {
					os.Unsetenv("GHSTASH_WIN32_JOB_HELPER")
					os.Unsetenv("GHSTASH_WIN32_PID_FILE")
				}()

				timeout := 5 * time.Second
				if mode == "timeout" {
					timeout = 800 * time.Millisecond
				}
				start := time.Now()
				res, err := RunManaged(ctx, os.Args[0], []string{"-test.run=TestJobTreeHelperProcess"}, tmp, timeout, 4096)
				elapsed := time.Since(start)

				os.Unsetenv("GHSTASH_WIN32_JOB_HELPER")
				os.Unsetenv("GHSTASH_WIN32_PID_FILE")

				if mode == "timeout" && (!res.TimedOut || !errors.Is(err, ErrProcessTimeout)) {
					t.Fatalf("预期 TimedOut=true ErrProcessTimeout，got res=%+v err=%v", res, err)
				}
				if mode == "cancel" && (!res.Canceled || !errors.Is(err, context.Canceled)) {
					t.Fatalf("预期 Canceled=true context.Canceled，got res=%+v err=%v", res, err)
				}
				if elapsed > 4*time.Second {
					t.Fatalf("取消/超时清理耗时过长: %v", elapsed)
				}

				// 轮询最多 1s 确认孙进程退出（TerminateJobObject 同步杀 Job 内进程，通常立即退出）
				data, readErr := os.ReadFile(pidFile)
				if readErr != nil {
					t.Fatalf("父进程未能写出孙进程 PID 文件（测试条件未达成）: %v", readErr)
				}
				pid64, perr := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 32)
				if perr != nil || pid64 == 0 {
					t.Fatalf("孙进程 PID 非法: %q", string(data))
				}
				gpid := uint32(pid64)
				for i := 0; i < 20 && processStillActive(gpid); i++ {
					time.Sleep(50 * time.Millisecond)
				}
				if processStillActive(gpid) {
					t.Fatalf("孙进程 %d 在 RunManaged 杀树返回后仍然存活（孤儿进程泄漏）", gpid)
				}
			})
		}
	}
}

func TestKnownFolderPathsAndShortcutRoundTrip(t *testing.T) {
	desk, err := DesktopDir()
	if err != nil || desk == "" {
		t.Fatalf("DesktopDir: %q %v", desk, err)
	}
	sm, err := StartMenuProgramsDir()
	if err != nil || sm == "" {
		t.Fatalf("StartMenuProgramsDir: %q %v", sm, err)
	}
	t.Logf("Desktop=%s Programs=%s", desk, sm)

	tmp := t.TempDir()
	exe := filepath.Join(tmp, "my tool.exe")
	if err := os.WriteFile(exe, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	lnk := filepath.Join(tmp, "My Shortcut.lnk")
	spec := ShortcutSpec{
		LinkPath:    lnk,
		Target:      exe,
		WorkingDir:  tmp,
		Arguments:   "--portable",
		Description: "测试快捷方式",
	}
	if err := CreateShortcut(spec); err != nil {
		t.Fatalf("CreateShortcut: %v", err)
	}
	info, err := ReadShortcut(lnk)
	if err != nil {
		t.Fatalf("ReadShortcut: %v", err)
	}
	if !strings.EqualFold(info.Target, exe) {
		t.Fatalf("Target 不一致: got %q want %q", info.Target, exe)
	}
	if !strings.EqualFold(info.WorkingDir, tmp) {
		t.Fatalf("WorkingDir 不一致: got %q want %q", info.WorkingDir, tmp)
	}
	if info.Arguments != "--portable" {
		t.Fatalf("Arguments: %q", info.Arguments)
	}
	if err := RemoveManagedShortcut(lnk); err != nil {
		t.Fatalf("RemoveManagedShortcut: %v", err)
	}
	if _, err := os.Stat(lnk); !os.IsNotExist(err) {
		t.Fatal("快捷方式删除后仍存在")
	}
}

func TestRecyclePathsMovesTempDirToRecycleBin(t *testing.T) {
	// 按 §14.2 第 5 项：对测试专用临时目录执行回收站移动，验证原路径消失、API 返回未中止。
	tmp := t.TempDir()
	victim := filepath.Join(tmp, "ghstash-recycle-test-target")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "a.txt"), []byte("test"), 0o644); err != nil {
		t.Fatal(err)
	}

	aborted, err := RecyclePaths([]string{victim})
	if err != nil {
		t.Fatalf("RecyclePaths 返回错误: %v", err)
	}
	if aborted {
		t.Fatal("RecyclePaths 报告 aborted=true")
	}
	if _, err := os.Stat(victim); !os.IsNotExist(err) {
		t.Fatalf("目标目录未被移入回收站（仍存在或不可访问状态异常）: %v", err)
	}
	// 注释：Windows 已将 victim 移入系统回收站，可在回收站中还原（符合 §10.9 安全承诺）。
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
