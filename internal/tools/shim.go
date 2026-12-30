package tools

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/qingyu910/ghstash/internal/domain"
)

// ParseShimText 解析 Scoop `.shim` 文件的纯文本内容，返回 `path = ...` 指定的目标路径文本（未做相对路径拼接与存在性检查）。
// 规则（§8.2）：逐行找以 `path` 开头（不区分大小写）后接 `=` 的行；去 TrimSpace；去包裹的 `"` 或 `'` 引号（真机 Scoop 实测带双引号）。
func ParseShimText(data []byte) (string, error) {
	// UTF-8 BOM 去除；非 UTF-8（例如 GBK/ANSI）走系统 ANSI 解码
	if bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}) {
		data = data[3:]
	}
	var text string
	if utf8.Valid(data) {
		text = string(data)
	} else {
		text = decodeANSI(data)
	}

	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		low := strings.ToLower(line)
		if !strings.HasPrefix(low, "path") {
			continue
		}
		rest := strings.TrimSpace(line[len("path"):])
		if !strings.HasPrefix(rest, "=") {
			continue
		}
		val := strings.TrimSpace(rest[1:])
		if len(val) >= 2 {
			if (val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'') {
				val = val[1 : len(val)-1]
			}
		}
		val = strings.TrimSpace(val)
		if val != "" {
			return val, nil
		}
	}
	return "", errors.New(".shim 文件中未找到有效的 path = ... 配置")
}

// ResolveShim 解析 `.shim` 文件并定位真实目标 exe：
// - 相对路径相对于 `.shim` 所在目录解析为绝对路径；
// - 校验目标文件存在且非目录，否则返回错误（调用方按 §8.2 回退直接执行 shim 本体）。
func ResolveShim(shimPath string) (targetExe string, err error) {
	data, err := os.ReadFile(shimPath)
	if err != nil {
		return "", err
	}
	rawTarget, err := ParseShimText(data)
	if err != nil {
		return "", err
	}
	expanded := domain.ExpandEnvString(rawTarget)
	cleaned := expanded
	if !filepath.IsAbs(expanded) {
		cleaned = filepath.Join(filepath.Dir(shimPath), expanded)
	}
	cleaned = filepath.Clean(cleaned)
	st, serr := os.Stat(cleaned)
	if serr != nil {
		return "", fmt.Errorf(".shim 指向的目标不存在：%s（%w）", cleaned, serr)
	}
	if st.IsDir() {
		return "", fmt.Errorf(".shim 指向的路径是目录而非可执行文件：%s", cleaned)
	}
	return cleaned, nil
}
