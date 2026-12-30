//go:build !windows

package install

import "os"

func isExistingDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func getDriveType(dir string) uint32 { return winDriveFixed }

const (
	winDriveFixed     = 3
	winDriveRemovable = 2
	winDriveRemote    = 4
)
