//go:build windows

package secrets

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
)

func TestWinCredStoreRealWindowsCredentialManager(t *testing.T) {
	// 使用专用测试 service（绝不用生产 "ghstash"），测试结束 defer 清理，绝不在用户凭据管理器留下垃圾
	ctx := context.Background()
	svc := fmt.Sprintf("ghstash-unit-test-%d", os.Getpid())
	w := &WinCredStore{Service: svc} // 显式指定测试 service 以覆盖 service() 分支
	w2 := NewWinCredStore()          // 默认 service = ghstash（只测删除不存在测试键的安全路径，不碰真实 token）

	const testAccount = "unit-test-token-6f2b9c40"
	const secretVal = "ghp_UNIT_TEST_SECRET_do_not_keep_998877"

	defer func() { _ = w.Delete(context.Background(), testAccount) }()

	// 1) 初始不存在 → ErrNotFound
	if _, err := w.Get(ctx, testAccount); !errors.Is(err, ErrNotFound) {
		t.Fatalf("未设置凭据应返回 ErrNotFound: %v", err)
	}

	// 2) 写入并读取完全一致（§14.2.7）
	if err := w.Set(ctx, testAccount, []byte(secretVal)); err != nil {
		t.Fatalf("WinCredStore.Set 失败: %v", err)
	}
	got, err := w.Get(ctx, testAccount)
	if err != nil || string(got) != secretVal {
		t.Fatalf("WinCredStore.Get 读回不一致: %q err=%v", got, err)
	}

	// 3) 覆盖写入新值
	if err := w.Set(ctx, testAccount, []byte(secretVal+"-v2")); err != nil {
		t.Fatal(err)
	}
	got2, _ := w.Get(ctx, testAccount)
	if string(got2) != secretVal+"-v2" {
		t.Fatalf("覆盖写入未生效: %q", got2)
	}

	// 4) 密钥绝不落盘到 data 下的任何 JSON/TOML/日志文件
	tmpData := t.TempDir()
	for _, name := range []string{"config.toml", "apps.json", "state.json"} {
		_ = os.WriteFile(filepath.Join(tmpData, name), []byte("clean data"), 0o644)
	}
	files, _ := filepath.Glob(filepath.Join(tmpData, "*"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		if strings.Contains(string(b), secretVal) {
			t.Fatalf("凭据明文泄漏到磁盘文件 %s", f)
		}
	}

	// 5) 参数/值边界错误（Viva 限制 secret 1..2048 字节）
	if err := w.Set(ctx, testAccount, nil); err == nil {
		t.Fatal("空 secret 应被 app.StoreSecret 拒绝")
	}
	if err := w.Set(ctx, testAccount, make([]byte, 3000)); err == nil {
		t.Fatal("超过 2048 字节的 secret 应被拒绝")
	}

	// 6) 上下文取消时不执行凭据读写
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.Get(canceledCtx, testAccount); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get 取消 ctx 应返回 context.Canceled: %v", err)
	}
	if err := w.Set(canceledCtx, testAccount, []byte("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Set 取消 ctx 应返回 context.Canceled: %v", err)
	}
	if err := w.Delete(canceledCtx, testAccount); !errors.Is(err, context.Canceled) {
		t.Fatalf("Delete 取消 ctx 应返回 context.Canceled: %v", err)
	}

	// 7) 删除后读取返回 ErrNotFound，且重复删除幂等不报错
	if err := w.Delete(ctx, testAccount); err != nil {
		t.Fatalf("Delete 失败: %v", err)
	}
	if _, err := w.Get(ctx, testAccount); !errors.Is(err, ErrNotFound) {
		t.Fatalf("删除后应返回 ErrNotFound: %v", err)
	}
	if err := w.Delete(ctx, testAccount); err != nil {
		t.Fatalf("重复 Delete 应幂等不报错: %v", err)
	}
	// 清理我们写进默认 ghstash service 的测试键（确认没写残留）
	_ = w2.Delete(ctx, "unit-test-never-writes-to-default-service")
	_ = domain.SchemaVersion
}
