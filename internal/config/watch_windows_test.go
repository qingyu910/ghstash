//go:build windows

package config

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
)

func TestDirectoryMonitorWithRealVivaWatchAndSelfWriteSuppression(t *testing.T) {
	s, dataDir := newTestStore(t)
	ctx := context.Background()

	var notifyCount atomic.Int32
	events := make(chan MonitorEvent, 16)
	m := NewDirectoryMonitor(dataDir, []string{ConfigFileName, AppsFileName}, 150*time.Millisecond, NewVivaWatchBackend())
	err := m.Start(func(ev MonitorEvent) {
		notifyCount.Add(1)
		// 过滤自写回声（与 UI 层做法一致）
		external := false
		if ev.Resync {
			external = true
		} else {
			for _, n := range ev.Names {
				if s.ShouldProcessExternalFile(n) {
					external = true
				}
			}
		}
		if external {
			events <- ev
		}
	})
	if err != nil {
		t.Fatalf("启动真实 WatchDirectory 失败: %v", err)
	}
	defer m.Stop()
	time.Sleep(100 * time.Millisecond) // 等监听注册就绪

	// 1) 本进程自己 SaveSettings（走 tmp 文件 + 原子改名）——不应触发“外部重载”事件
	next := s.Settings()
	next.MaxParallelInstalls = 3
	if _, err := s.SaveSettings(ctx, next, s.SettingsBaseHash(), SaveSettingsOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-events:
		t.Fatalf("本进程自写不应触发外部重载事件，却收到: %+v", ev)
	case <-time.After(600 * time.Millisecond):
		// 预期内：无外部事件
	}

	// 2) 模拟外部编辑器“写临时文件再改名覆盖 config.toml”（§5.3 核心场景）
	diskPath := filepath.Join(dataDir, ConfigFileName)
	orig, _ := os.ReadFile(diskPath)
	edited := bytes.Replace(orig, []byte("max_parallel_installs = 3"), []byte("max_parallel_installs = 2"), 1)
	if bytes.Equal(edited, orig) {
		t.Fatal("未找到 max_parallel_installs 用于测试替换")
	}
	edited = append(edited, []byte("\n# 用户用记事本新加的注释\n")...)
	tmpInDir := filepath.Join(dataDir, "editor-save-xyz.tmp")
	if err := os.WriteFile(tmpInDir, edited, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpInDir, diskPath); err != nil {
		t.Fatalf("原子改名覆盖 config.toml: %v", err)
	}

	select {
	case <-events:
	case <-time.After(4 * time.Second):
		t.Fatal("外部记事本式改名覆盖未在超时内触发监听通知")
	}
	rep := s.ReloadFromDisk(ctx)
	if rep.SettingsErr != nil || s.Settings().MaxParallelInstalls != 2 {
		t.Fatalf("重载外部修改失败: %+v settings=%+v", rep, s.Settings())
	}

	// 3) 外部写入语法错误 TOML：保留 last-known-good（max_parallel_installs=2 且 proxy 等仍是旧值），横幅非空
	if err := os.WriteFile(diskPath, []byte("max_parallel_installs = \"不是数字\"\n[[[broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case <-events:
	case <-time.After(4 * time.Second):
		t.Fatal("外部损坏写入未触发通知")
	}
	rep = s.ReloadFromDisk(ctx)
	if rep.SettingsErr == nil || rep.SettingsReloaded {
		t.Fatalf("损坏配置不应被接受: %+v", rep)
	}
	if s.Settings().MaxParallelInstalls != 2 || s.LastConfigErrorBanner() == "" {
		t.Fatalf("解析失败时必须保留 last-known-good 并设置横幅: %+v", s.Settings())
	}

	// 4) 外部修复文件：自动恢复且 BannerCleared=true
	_ = os.WriteFile(diskPath, orig, 0o644) // orig 中 max_parallel_installs 为 3
	select {
	case <-events:
	case <-time.After(4 * time.Second):
		t.Fatal("外部修复未触发通知")
	}
	rep = s.ReloadFromDisk(ctx)
	if rep.SettingsErr != nil || !rep.BannerCleared || s.Settings().MaxParallelInstalls != 3 || s.LastConfigErrorBanner() != "" {
		t.Fatalf("修复后未自动恢复与消除横幅: rep=%+v val=%d banner=%q", rep, s.Settings().MaxParallelInstalls, s.LastConfigErrorBanner())
	}

	_ = domain.DefaultSettings
	_ = strings.TrimSpace
}
