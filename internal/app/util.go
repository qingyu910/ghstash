package app

import (
	"os"

	"github.com/qingyu910/ghstash/internal/github"
)

func isDirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func fileExistsAt(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func parseRepoInputSafe(s string) (string, string, string, error) {
	return github.ParseRepoInput(s)
}

// ParseRepoInputCanonical 解析仓库输入（完整 URL 或 owner/repo），返回规范 URL 与仓库段名（纯本地不联网）。
func ParseRepoInputCanonical(s string) (canonicalURL, repoName string, err error) {
	_, r, canonical, perr := github.ParseRepoInput(s)
	if perr != nil {
		return "", "", perr
	}
	return canonical, r, nil
}
