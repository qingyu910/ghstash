//go:build !windows

package install

import "github.com/qingyu910/ghstash/internal/win32"

func FindProcessesInDir(targetDir string) ([]ProcessInfo, error) { return nil, nil }

func TerminateVerifiedProcesses(pids []uint32, targetDir string) ([]uint32, error) {
	return nil, win32.ErrUnsupported
}
