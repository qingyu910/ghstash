//go:build windows

package install

import (
	"os"
	"path/filepath"
	"sort"
	"unsafe"

	"golang.org/x/sys/windows"
)

// FindProcessesInDir 用 Toolhelp32 快照 + QueryFullProcessImageName 找出所有可执行文件位于 targetDir 内的进程。
// 不用窗口标题或主程序名匹配（Electron 多进程、crashpad_handler.exe 等都能被完整找到）。权限不足的系统进程直接跳过。
func FindProcessesInDir(targetDir string) ([]ProcessInfo, error) {
	if targetDir == "" {
		return nil, nil
	}
	targetAbs, err := filepath.Abs(targetDir)
	if err != nil {
		return nil, err
	}
	targetResolved := resolveSymlinksBestEffort(targetAbs)

	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)

	selfPid := uint32(os.Getpid())
	var out []ProcessInfo
	seen := map[uint32]bool{}

	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := windows.Process32First(snap, &pe); err != nil {
		return nil, err
	}
	for {
		pid := pe.ProcessID
		if pid > 4 && pid != selfPid && !seen[pid] {
			if pInfo, ok := queryProcessIfInside(pid, targetResolved); ok {
				seen[pid] = true
				out = append(out, pInfo)
			}
		}
		if err := windows.Process32Next(snap, &pe); err != nil {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out, nil
}

func queryProcessIfInside(pid uint32, targetResolved string) (ProcessInfo, bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ProcessInfo{}, false
	}
	defer windows.CloseHandle(h)

	exe, err := queryProcessImagePath(h)
	if err != nil || exe == "" {
		return ProcessInfo{}, false
	}
	if !IsExePathInsideDir(exe, targetResolved) && !IsExePathInsideDir(resolveSymlinksBestEffort(exe), targetResolved) {
		return ProcessInfo{}, false
	}
	return ProcessInfo{
		PID:     pid,
		Name:    filepath.Base(exe),
		ExePath: exe,
	}, true
}

// TerminateVerifiedProcesses 在终止每个 PID 前重新查询其当前 exe 路径并核对仍在 targetDir 内（防 PID 复用杀错进程！）。
func TerminateVerifiedProcesses(pids []uint32, targetDir string) ([]uint32, error) {
	targetAbs, err := filepath.Abs(targetDir)
	if err != nil {
		return nil, err
	}
	targetResolved := resolveSymlinksBestEffort(targetAbs)

	var killed []uint32
	for _, pid := range pids {
		if pid <= 4 || pid == uint32(os.Getpid()) {
			continue
		}
		h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			continue // 已退出或权限不足：跳过
		}
		exe, qerr := queryProcessImagePath(h)
		if qerr != nil || (!IsExePathInsideDir(exe, targetResolved) && !IsExePathInsideDir(resolveSymlinksBestEffort(exe), targetResolved)) {
			_ = windows.CloseHandle(h)
			continue // 路径复核不符（PID 复用或移出目录）：绝不杀！
		}
		if terr := windows.TerminateProcess(h, 1); terr == nil {
			killed = append(killed, pid)
		}
		_ = windows.CloseHandle(h)
	}
	sort.Slice(killed, func(i, j int) bool { return killed[i] < killed[j] })
	return killed, nil
}

func queryProcessImagePath(h windows.Handle) (string, error) {
	buf := make([]uint16, 32768)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:size]), nil
}

func resolveSymlinksBestEffort(p string) string {
	r, err := filepath.EvalSymlinks(p)
	if err == nil && r != "" {
		return r
	}
	return p
}
