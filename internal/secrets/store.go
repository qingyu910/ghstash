package secrets

import (
	"context"
	"errors"
	"sync"
)

// Key 常量与 §4.4 对齐（凭据 service 统一为 "ghstash"）。
const (
	ServiceName        = "ghstash"
	AccountGitHubToken = "github-token"
	AccountProxyPass   = "proxy-password"
)

// ErrNotFound 表示凭据不存在。
var ErrNotFound = errors.New("secrets: 凭据不存在")

// SecretStore 凭据存取接口（§4.4），密钥绝不写进 JSON/TOML。
type SecretStore interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Set(ctx context.Context, key string, val []byte) error
	Delete(ctx context.Context, key string) error
}

// MemoryStore 是供单元测试与非持久测试场景使用的内存实现（线程安全）。
type MemoryStore struct {
	mu    sync.RWMutex
	items map[string][]byte
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{items: make(map[string][]byte)}
}

func (m *MemoryStore) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	b, ok := m.items[key]
	if !ok {
		return nil, ErrNotFound
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out, nil
}

func (m *MemoryStore) Set(_ context.Context, key string, val []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(val))
	copy(cp, val)
	m.items[key] = cp
	return nil
}

func (m *MemoryStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, key)
	return nil
}
