//go:build !windows

package tools

import "os"

func queryRegistryEnv(name string) (string, bool) { return "", false }

func queryRegistryPaths() []string { return nil }

func expandWindowsEnv(s string) string { return os.ExpandEnv(s) }
