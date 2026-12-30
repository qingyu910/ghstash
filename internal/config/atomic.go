package config

import "github.com/qingyu910/ghstash/internal/filex"

// AtomicWriteFile 原子写入文件并按需生成 .bak（共用 internal/filex 实现，供 state 与本包统一语义）。
func AtomicWriteFile(path string, data []byte, makeBak bool) error {
	return filex.AtomicWriteFile(path, data, makeBak)
}

// SHA256Hex 返回字节切片的 SHA-256 十六进制摘要。
func SHA256Hex(b []byte) string { return filex.SHA256Hex(b) }

// TestDataDirWritable 对 data\ 目录执行一次真实写入预检（§3.2，失败不静默退回 %APPDATA%）。
func TestDataDirWritable(dataDir string) error { return filex.TestDirWritable(dataDir) }
