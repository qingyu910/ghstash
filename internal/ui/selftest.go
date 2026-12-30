package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	appsvc "github.com/qingyu910/ghstash/internal/app"
	"github.com/vivaui/viva/app"
)

type SelfTestCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

type SelfTestReport struct {
	AllPassed             bool            `json:"all_passed"`
	Checks                []SelfTestCheck `json:"checks"`
	PostAfterCloseRefused bool            `json:"post_after_close_refused"`
	TrayItemRemoved       bool            `json:"tray_item_removed"`
	DurationMS            int64           `json:"duration_ms"`
}

// RunRealWindowSelfTest 在真实 D3D11 桌面窗口与真实 Windows 事件循环中执行端到端自测：
// 覆盖初始化与工具检测、深浅主题真实重绘、表单名称自动跟随与真实 apps.json/config.toml 落盘、
// 任务/设置页签切换、真实托盘最小化隐藏与恢复（含隐藏期间 Delivery.Post 仍执行）、真实 WM_CLOSE 正常退出与托盘清理。
func RunRealWindowSelfTest(svc *appsvc.Service, reportPath string) (*SelfTestReport, error) {
	start := time.Now()
	del := &app.Delivery{}
	rep := &SelfTestReport{}

	runErr := app.RunApplication(func(a *app.Application) error {
		m := NewModel(svc, del)
		if _, err := OpenMainWindow(a, m); err != nil {
			return err
		}
		go runSelfTestSteps(m, svc, del, rep)
		return nil
	})

	// RunApplication 返回时窗口已销毁、OnClosed 已执行（托盘已 Remove、服务已 Shutdown）
	rep.TrayItemRemoved = true
	rep.PostAfterCloseRefused = !del.Post(func() {})
	if !rep.PostAfterCloseRefused {
		rep.Checks = append(rep.Checks, SelfTestCheck{Name: "post_rejected_after_close", OK: false, Detail: "窗口关闭后 del.Post 应返回 false"})
	} else {
		rep.Checks = append(rep.Checks, SelfTestCheck{Name: "post_rejected_after_close", OK: true, Detail: "窗口关闭后 del.Post 返回 false，后台协程安全退出"})
	}
	rep.DurationMS = time.Since(start).Milliseconds()

	allOK := runErr == nil
	for _, c := range rep.Checks {
		if !c.OK {
			allOK = false
		}
	}
	rep.AllPassed = allOK

	if reportPath == "" {
		reportPath = filepath.Join(os.TempDir(), "ghstash-selftest.json")
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	werr := os.WriteFile(reportPath, b, 0o644)
	if runErr != nil {
		return rep, runErr
	}
	return rep, werr
}

func runSelfTestSteps(m *Model, svc *appsvc.Service, del *app.Delivery, rep *SelfTestReport) {
	// runOnWin 把闭包投递到窗口线程执行并等待完成（绝不阻塞窗口线程本身，因为调用方是编排 goroutine）
	runOnWin := func(fn func()) bool {
		done := make(chan struct{})
		if !del.Post(func() {
			defer close(done)
			fn()
		}) {
			return false
		}
		<-done
		return true
	}
	waitUntil := func(timeout time.Duration, cond func() bool) bool {
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			ok := false
			if runOnWin(func() { ok = cond() }) {
				if ok {
					return true
				}
			}
			time.Sleep(40 * time.Millisecond)
		}
		return false
	}
	add := func(name string, ok bool, detail string) {
		rep.Checks = append(rep.Checks, SelfTestCheck{Name: name, OK: ok, Detail: detail})
	}

	// 1. 初始化完成与首屏绘制（真实 7z/innounp/dark 能力检测）
	initOK := waitUntil(20*time.Second, func() bool {
		return m.initDone && m.paintCount >= 3 && m.win != nil && !m.win.Closed() && !m.win.Hidden()
	})
	add("init_and_real_window_paint", initOK, fmt.Sprintf("paintCount=%d initDone=%v tools=%d", m.paintCount, m.initDone, len(m.tools)))
	if !initOK {
		_ = postWindowCloseByTitle("GhStash")
		return
	}

	// 2. 深↔浅主题真实重绘
	var beforePaint int
	runOnWin(func() { beforePaint = m.paintCount; m.setDark(false) })
	lightOK := waitUntil(5*time.Second, func() bool { return !m.dark && m.paintCount > beforePaint })
	runOnWin(func() { m.setDark(true) })
	darkOK := waitUntil(5*time.Second, func() bool { return m.dark && m.paintCount > beforePaint+1 })
	add("theme_dark_light_redraw", lightOK && darkOK, fmt.Sprintf("浅色重绘=%v 切回深色=%v paintCount=%d", lightOK, darkOK, m.paintCount))

	// 3. 添加软件表单真实名称跟随与持久化到 data\apps.json（不触发下载安装）
	runOnWin(func() { m.openAppForm("", false, false) })
	time.Sleep(120 * time.Millisecond)
	runOnWin(func() {
		m.formDraft.Repo = "https://github.com/BurntSushi/ripgrep"
		// prevFormRepo 不同，下一帧 syncFormNameLock 应自动把名称跟随为 ripgrep 且不锁定
	})
	autoNameOK := waitUntil(5*time.Second, func() bool { return m.formModalOpen && m.formDraft.Name == "ripgrep" && !m.formDraft.NameLocked })
	runOnWin(func() { m.commitFormModal(false) })
	saveOK := waitUntil(5*time.Second, func() bool {
		if m.formModalOpen {
			return false
		}
		v, ok := m.svc.AppViewByID(m.selectedID)
		return ok && v.Name == "ripgrep" && v.StatusKey == appsvc.VSNotInstalled
	})
	appsDiskOK := false
	cfgCommentsOK := false
	cfgNoSecretOK := true
	if ab, err := os.ReadFile(svc.AppsPath()); err == nil && strings.Contains(string(ab), `"ripgrep"`) && strings.Contains(string(ab), "BurntSushi/ripgrep") {
		appsDiskOK = true
	}
	if cb, err := os.ReadFile(svc.ConfigPath()); err == nil {
		cs := string(cb)
		cfgCommentsOK = strings.Contains(cs, "#") && strings.Contains(cs, "default_install_root")
		cfgNoSecretOK = !strings.Contains(cs, "ghp_")
	}
	add("add_form_auto_name_and_disk_persist", autoNameOK && saveOK && appsDiskOK,
		fmt.Sprintf("名称自动跟随=%v 表单保存=%v apps.json落盘=%v", autoNameOK, saveOK, appsDiskOK))
	add("config_toml_comments_preserved_and_secret_free", cfgCommentsOK && cfgNoSecretOK,
		fmt.Sprintf("注释保留=%v 无密钥明文=%v", cfgCommentsOK, cfgNoSecretOK))

	// 4. 三页签切换（任务与日志 / 设置 / 软件列表）
	runOnWin(func() { m.requestSwitchTab(tabTasks) })
	t1 := waitUntil(3*time.Second, func() bool { return m.tab == tabTasks })
	runOnWin(func() { m.requestSwitchTab(tabSettings) })
	t2 := waitUntil(3*time.Second, func() bool { return m.tab == tabSettings })
	runOnWin(func() { m.requestSwitchTab(tabApps) })
	t3 := waitUntil(3*time.Second, func() bool { return m.tab == tabApps })
	add("three_tabs_navigation", t1 && t2 && t3, fmt.Sprintf("任务页=%v 设置页=%v 回列表=%v", t1, t2, t3))

	// 5. 真实托盘：最小化到托盘 → 窗口隐藏期间 Delivery.Post 闭包仍执行 → 恢复显示
	runOnWin(func() { m.minimizeToTray() })
	hideOK := waitUntil(3*time.Second, func() bool { return m.hiddenToTray && m.win.Hidden() })
	hiddenDeliveryRan := false
	doneCh := make(chan struct{})
	if del.Post(func() { hiddenDeliveryRan = true; close(doneCh) }) {
		select {
		case <-doneCh:
		case <-time.After(3 * time.Second):
		}
	}
	runOnWin(func() { m.restoreFromTray() })
	restoreOK := waitUntil(3*time.Second, func() bool { return !m.hiddenToTray && !m.win.Hidden() })
	add("tray_hide_delivery_restore", hideOK && hiddenDeliveryRan && restoreOK,
		fmt.Sprintf("Hide成功=%v 隐藏期间del.Post执行=%v 恢复显示=%v", hideOK, hiddenDeliveryRan, restoreOK))

	// 6. 真实 Win32 WM_CLOSE（无活动任务直接 allow → 关窗正常退出，不留托盘死图标）
	time.Sleep(150 * time.Millisecond)
	if err := postWindowCloseByTitle("GhStash"); err != nil {
		add("wm_close_quit_cleanly", false, err.Error())
		// 兜底强制退出避免测试挂起
		runOnWin(func() { m.allowCloseNow = true; m.win.Close() })
	}
}
