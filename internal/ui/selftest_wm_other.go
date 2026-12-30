//go:build !windows

package ui

import "errors"

func postWindowCloseByTitle(title string) error {
	return errors.New("postWindowCloseByTitle 仅支持 Windows")
}
