package secrets

import (
	"context"
	"errors"
	"testing"
)

func TestMemoryStoreIsolationAndNotFound(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryStore()
	if _, err := m.Get(ctx, AccountGitHubToken); !errors.Is(err, ErrNotFound) {
		t.Fatalf("未设置凭据应返回 ErrNotFound，got %v", err)
	}
	val := []byte("ghp_test_token_123456")
	if err := m.Set(ctx, AccountGitHubToken, val); err != nil {
		t.Fatal(err)
	}
	val[0] = 'X' // 外部修改原切片不得影响内部存储（深拷贝）
	got, err := m.Get(ctx, AccountGitHubToken)
	if err != nil || string(got) != "ghp_test_token_123456" {
		t.Fatalf("Get 深拷贝失败: %q %v", got, err)
	}
	got[0] = 'Y' // 修改返回切片也不应影响内部存储
	again, _ := m.Get(ctx, AccountGitHubToken)
	if string(again) != "ghp_test_token_123456" {
		t.Fatal("返回切片未做防御性拷贝")
	}
	if err := m.Delete(ctx, AccountGitHubToken); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get(ctx, AccountGitHubToken); !errors.Is(err, ErrNotFound) {
		t.Fatal("Delete 后应返回 ErrNotFound")
	}
	// 删除不存在的键幂等不报错（与 app.DeleteSecret 语义一致）
	if err := m.Delete(ctx, AccountProxyPass); err != nil {
		t.Fatal(err)
	}
}
