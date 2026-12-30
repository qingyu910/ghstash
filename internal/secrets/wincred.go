package secrets

import (
	"context"
	"errors"

	"github.com/vivaui/viva/app"
)

// WinCredStore 通过 Viva app 包的系统凭据封装（Windows 底层为 Credential Manager）存取密钥。
// 密钥以 []byte 传给 app.StoreSecret（已按 app/secret.go 源码核实签名），不写任何 JSON/TOML。
type WinCredStore struct {
	Service string // 默认 "ghstash"（ServiceName）
}

func NewWinCredStore() *WinCredStore {
	return &WinCredStore{Service: ServiceName}
}

func (s *WinCredStore) service() string {
	if s.Service != "" {
		return s.Service
	}
	return ServiceName
}

func (s *WinCredStore) Get(ctx context.Context, key string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 用 LoadSecretIfUnlocked 避免任何系统解锁弹窗在后台静默挂起（Windows 凭据管理器下与 LoadSecret 等价）。
	b, err := app.LoadSecretIfUnlocked(s.service(), key)
	if errors.Is(err, app.ErrSecretNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}

func (s *WinCredStore) Set(ctx context.Context, key string, val []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return app.StoreSecret(s.service(), key, val)
}

func (s *WinCredStore) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return app.DeleteSecret(s.service(), key)
}
