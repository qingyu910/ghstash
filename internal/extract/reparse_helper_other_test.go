//go:build !windows

package extract

import "os"

func reparseCreationLikelyAllowed() bool { return true }

func tryCreateSymlinkOrJunction(link, target string) error {
	return os.Symlink(target, link)
}
