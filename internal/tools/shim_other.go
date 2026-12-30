//go:build !windows

package tools

import "os"

func defaultLookupEnv(key string) string { return os.Getenv(key) }

func decodeANSI(b []byte) string { return string(b) }
