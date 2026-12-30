package domain

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
)

// NewUUIDv4 生成符合 RFC 4122 的随机 UUIDv4 字符串（用于 AppEntry.ID 稳定主键）。
func NewUUIDv4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("crypto/rand 不可用: %v", err))
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant RFC 4122
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// TempDirPrefix 是 GhStash 同级临时/备份目录的统一前缀（.ghstash-）。
const TempDirPrefix = ".ghstash-"

// ManagedTempDirName 返回受管目录的精确名称，如 ".ghstash-staging-<id8>"。
func ManagedTempDirName(kind, id8 string) string {
	return TempDirPrefix + kind + "-" + id8
}

func AppID8(id string) string {
	s := strings.ToLower(strings.ReplaceAll(id, "-", ""))
	allHex := s != ""
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			allHex = false
			break
		}
	}
	if allHex && len(s) >= 8 {
		return s[:8]
	}
	// 非 hex 或过短的 ID 用 FNV-1a 32 位哈希（8 位稳定小写 hex）
	h := uint32(0x811c9dc5)
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 0x01000193
	}
	return fmt.Sprintf("%08x", h)
}
