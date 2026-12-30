package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/install"
	"github.com/qingyu910/ghstash/internal/secrets"
)

func TestComputeAppViewAndMenuFrequencyLayers(t *testing.T) {
	settings := domain.DefaultSettings()
	a := domain.AppEntry{ID: "app1", Name: "Pot", Repo: "pot-app/pot-desktop", Arch: "x64"}
	insInstalled := domain.InstallState{InstalledDir: t.TempDir(), InstalledTag: "3.0.6", InstalledMainExe: "missing.exe", LastBackupDir: `D:\Apps\.ghstash-backup-12345678`, BackupTag: "3.0.5"}
	// 写一个真实存在的可执行文件用于启动可用判定
	_ = os.MkdirAll(insInstalled.InstalledDir, 0o755)
	exeAbs := filepath.Join(insInstalled.InstalledDir, "Pot.exe")
	_ = os.WriteFile(exeAbs, []byte("exe"), 0o644)
	insLaunchable := insInstalled
	insLaunchable.InstalledMainExe = "Pot.exe"

	chkUpd := domain.CheckState{LatestTag: "3.0.7", CheckState: domain.StUpdateAvailable, SelectedAsset: &domain.AssetSummary{Name: "pot_3.0.7_x64-setup.exe", Size: 1024}}

	// 1) 未安装：主按钮「安装」实心；菜单首组安装/检查/编辑/仓库 ｜ 末组移除条目（非卸载）
	vNew := ComputeAppView(a, domain.InstallState{}, domain.CheckState{LatestTag: "1.0"}, settings, nil, nil, true)
	if vNew.PrimaryLabel != "安装" || !vNew.PrimaryPrimary || vNew.PrimaryAction != "install" {
		t.Fatalf("未安装主按钮应为实心安装: %+v", vNew)
	}
	mNew := BuildAppMenuItems(vNew)
	lastM := mNew[len(mNew)-1]
	if lastM.Action != "remove_entry" || !mNew[len(mNew)-2].Sep {
		t.Fatalf("未安装菜单末项应为带分隔线的「移除条目」: %+v", mNew)
	}

	// 2) 有更新：主按钮「更新」实心；菜单有回滚且启用
	vUpd := ComputeAppView(a, insInstalled, chkUpd, settings, nil, nil, true)
	if vUpd.PrimaryLabel != "更新" || !vUpd.PrimaryPrimary || vUpd.VersionDisplay != "3.0.6 → 3.0.7" {
		t.Fatalf("有更新视图不符: %+v", vUpd)
	}
	mUpd := BuildAppMenuItems(vUpd)
	joinedUpd := joinMenuLabels(mUpd)
	if !strings.Contains(joinedUpd, "更新") || !strings.Contains(joinedUpd, "重新安装当前版本") || !strings.Contains(joinedUpd, "卸载…") {
		t.Fatalf("有更新菜单项不全: %s", joinedUpd)
	}
	if !mUpd[len(mUpd)-1].Danger || mUpd[len(mUpd)-1].Action != "uninstall" {
		t.Fatal("卸载… 应为菜单最后一项且标为危险项")
	}

	// 3) 已是最新：主按钮改为「启动」（弱样式，非 Primary），重装收进菜单末组
	vOK := ComputeAppView(a, insLaunchable, domain.CheckState{LatestTag: "3.0.6", CheckState: domain.StUpToDate}, settings, nil, nil, true)
	if vOK.PrimaryLabel != "启动" || vOK.PrimaryPrimary || vOK.PrimaryAction != "launch" || !vOK.PrimaryEnabled {
		t.Fatalf("已是最新主按钮应为非实心「启动」: %+v", vOK)
	}
	mOK := BuildAppMenuItems(vOK)
	if mOK[0].Label != "启动" {
		t.Fatalf("已是最新菜单首项应为启动: %+v", mOK[0])
	}
	// 主程序缺失时启动禁用且 tooltip 说明
	vNoMain := ComputeAppView(a, insInstalled, domain.CheckState{LatestTag: "3.0.6", CheckState: domain.StUpToDate}, settings, nil, nil, true)
	if vNoMain.PrimaryLabel != "启动" || vNoMain.PrimaryEnabled || vNoMain.PrimaryTip == "" {
		t.Fatalf("无启动文件时启动按钮应禁用并带 tooltip: %+v", vNoMain)
	}

	// 4) 下载中 running：平铺「取消」，swap 临界区 CanCancel=false 时禁用
	hTask := install.TaskSnapshot{TaskID: "t1", AppID: "app1", Status: install.TaskStatusRunning, Stage: "download", CanCancel: true}
	prog := &TaskProgressInfo{Percent: 62, Stage: "download"}
	vRun := ComputeAppView(a, insInstalled, chkUpd, settings, &hTask, prog, true)
	if vRun.StatusLabel != "下载中 62%" || vRun.PrimaryLabel != "取消" || !vRun.PrimaryEnabled {
		t.Fatalf("下载中视图不符: %+v", vRun)
	}
	hSwap := hTask
	hSwap.Stage = "swap"
	hSwap.CanCancel = false
	vSwap := ComputeAppView(a, insInstalled, chkUpd, settings, &hSwap, nil, true)
	if vSwap.PrimaryEnabled || vSwap.PrimaryTip == "" {
		t.Fatal("swap 临界区取消按钮必须禁用并带 tooltip")
	}

	// 5) 排队 / 等待根目录 / 等待进程 / 需选规则 / 检查失败（404 不可重试改「查看原因」）
	qSnap := install.TaskSnapshot{TaskID: "q1", Status: install.TaskStatusQueued, CanCancel: true}
	if v := ComputeAppView(a, domain.InstallState{}, chkUpd, settings, &qSnap, nil, true); v.PrimaryLabel != "取消排队" {
		t.Fatalf("排队主按钮不符: %+v", v)
	}
	wRoot := install.TaskSnapshot{TaskID: "w1", Status: install.TaskStatusWaiting, WaitKind: install.WaitKindRoot, CanCancel: true}
	if v := ComputeAppView(a, insInstalled, chkUpd, settings, &wRoot, nil, true); v.PrimaryLabel != "去确认" || v.StatusKey != VSWaitingRoot {
		t.Fatalf("等待根目录视图不符: %+v", v)
	}
	wProc := install.TaskSnapshot{TaskID: "w2", Status: install.TaskStatusWaiting, WaitKind: install.WaitKindProcess, CanCancel: true}
	if v := ComputeAppView(a, insInstalled, chkUpd, settings, &wProc, nil, true); v.PrimaryLabel != "去处理" || v.StatusKey != VSWaitingProcess {
		t.Fatalf("等待进程视图不符: %+v", v)
	}
	if v := ComputeAppView(a, insLaunchable, domain.CheckState{CheckState: domain.StNeedRule}, settings, nil, nil, true); v.PrimaryLabel != "去设置" || v.PrimaryAction != "edit_adv" {
		t.Fatalf("需选规则视图不符: %+v", v)
	}
	vFail404 := ComputeAppView(a, insLaunchable, domain.CheckState{CheckState: domain.StCheckFailed, CheckErrorCode: domain.ErrRepoNotFound}, settings, nil, nil, true)
	if vFail404.PrimaryLabel != "查看原因" || vFail404.PrimaryAction != "view_detail" {
		t.Fatalf("404 不可重试检查失败应显示「查看原因」: %+v", vFail404)
	}
	vFailNet := ComputeAppView(a, insLaunchable, domain.CheckState{CheckState: domain.StCheckFailed, CheckErrorCode: domain.ErrProxyTimeout}, settings, nil, nil, true)
	if vFailNet.PrimaryLabel != "重试" || vFailNet.PrimaryAction != "recheck" {
		t.Fatalf("网络超时检查失败应显示「重试」: %+v", vFailNet)
	}

	// 详情菜单：7 项 + 1 分隔线，重装/回滚禁用规则正确
	dm := DetailMenuItems(vNew)
	nonSep := 0
	for _, e := range dm {
		if !e.Sep {
			nonSep++
		}
	}
	if nonSep != 7 {
		t.Fatalf("详情更多操作应有 7 个可点项，got %d: %+v", nonSep, dm)
	}
	for _, e := range dm {
		if (e.Action == "reinstall" || e.Action == "rollback") && !e.Disabled {
			t.Fatalf("未安装且无备份时 %s 必须禁用", e.Label)
		}
	}
}

func joinMenuLabels(m []MenuEntry) string {
	var parts []string
	for _, e := range m {
		if e.Sep {
			parts = append(parts, "|")
		} else {
			parts = append(parts, e.Label)
		}
	}
	return strings.Join(parts, ",")
}

func TestNormalizeRepoNameLockFlow(t *testing.T) {
	// §14.3 必测场景：输入 URL → 名称自动变 repo → 手改 MyTool → 再改 URL 名称保持 MyTool → 恢复项目名 → 回到新仓库名且解锁
	_, _, name1, locked1, err := NormalizeRepoAndName("https://github.com/BurntSushi/ripgrep", "", false)
	if err != nil || name1 != "ripgrep" || locked1 {
		t.Fatalf("首次 URL 自动名称错误: %q %v %v", name1, locked1, err)
	}
	// 模拟用户手动输入 MyTool -> UI 置 nameLocked=true
	manualName, manualLocked := "MyTool", true
	_, _, name2, locked2, err := NormalizeRepoAndName("https://github.com/junegunn/fzf", manualName, manualLocked)
	if err != nil || name2 != "MyTool" || !locked2 {
		t.Fatalf("名称锁定后改 URL 不应覆盖手动名称: %q", name2)
	}
	// 点「恢复项目名」→ 解锁并回到新仓库名
	_, _, name3, locked3, _ := NormalizeRepoAndName("https://github.com/junegunn/fzf.git", name2, false)
	if name3 != "fzf" || locked3 {
		t.Fatalf("恢复项目名应解锁并取新仓库名（去 .git）: %q locked=%v", name3, locked3)
	}
}

func TestServiceSettingsSaveSecretsAndConflictMerge(t *testing.T) {
	base := t.TempDir()
	memSec := secrets.NewMemoryStore()
	svc, err := NewService(filepath.Join(base, "data"), ServiceOptions{
		AppDir: filepath.Join(base, "app"), Secrets: memSec,
		OpenURLFn: func(string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, _ = svc.Initialize(ctx)

	form := svc.LoadSettingsForm()
	oldBaseHash := form.BaseHash
	form.ProxyMode = domain.ProxyCustom
	form.ProxyURL = "http://alice@127.0.0.1:7890"
	form.ProxyPasswordInput = "proxyPass-Secret-99"
	form.TokenInput = "ghp_ServiceToken_abcdef123456"
	form.MaxParallelInstalls = 3

	out, err := svc.SaveSettingsForm(ctx, form, SettingsSaveOptions{})
	if err != nil {
		t.Fatalf("SaveSettingsForm 失败: %v", err)
	}
	if !out.TokenUpdated || !out.ProxyPasswordUpdated || !svc.HasToken() {
		t.Fatalf("Token 应已存入凭据库: %+v", out)
	}
	bTok, _ := memSec.Get(ctx, secrets.AccountGitHubToken)
	bPw, _ := memSec.Get(ctx, secrets.AccountProxyPass)
	if string(bTok) != form.TokenInput || string(bPw) != "proxyPass-Secret-99" {
		t.Fatal("凭据管理器中密钥内容不匹配")
	}
	diskCfg, _ := os.ReadFile(svc.ConfigPath())
	if bytes.Contains(diskCfg, []byte("ghp_ServiceToken")) || bytes.Contains(diskCfg, []byte("proxyPass-Secret-99")) {
		t.Fatal("密钥明文泄漏到了 config.toml 文件中！")
	}
	if svc.CurrentSettings().MaxParallelInstalls != 3 {
		t.Fatal("并发数设置未生效")
	}

	// 外部修改 config.toml 后：非合并保存报冲突，合并保存保留外部无关改动
	diskBytes, _ := os.ReadFile(svc.ConfigPath())
	externalChanged := strings.Replace(string(diskBytes), "max_parallel_installs = 3", "max_parallel_installs = 2", 1) + "\n# 外部手工追加注释\n"
	_ = os.WriteFile(svc.ConfigPath(), []byte(externalChanged), 0o644)

	form2 := svc.LoadSettingsForm()
	form2.BaseHash = oldBaseHash // 旧 baseHash（form 最初加载时的哈希）
	form2.LogRetentionDays = 45
	_, err = svc.SaveSettingsForm(ctx, form2, SettingsSaveOptions{})
	if ae := domain.AsAppError(err, "", ""); ae == nil || ae.Code != domain.ErrConfigConflict {
		t.Fatalf("外部改过 config.toml 后非合并保存必须返回 E_CONFIG_CONFLICT，got %v", err)
	}
	// 合并保存：保留外部改的 max_parallel_installs=2 与外部新加注释，同时写入表单改的 LogRetentionDays=45
	_, err = svc.SaveSettingsForm(ctx, form2, SettingsSaveOptions{Merge: true})
	if err != nil {
		t.Fatalf("合并保存设置失败: %v", err)
	}
	mergedDisk, _ := os.ReadFile(svc.ConfigPath())
	ms := string(mergedDisk)
	if !strings.Contains(ms, "max_parallel_installs = 2") || !strings.Contains(ms, "log_retention_days = 45") || !strings.Contains(ms, "# 外部手工追加注释") {
		t.Fatalf("合并保存未正确合并外部与本地改动:\n%s", ms)
	}

	// 清除 Token 后内存与凭据库同步清除
	if err := svc.ClearGitHubToken(ctx); err != nil || svc.HasToken() {
		t.Fatalf("ClearGitHubToken 失败: %v", err)
	}
}

// TestServiceBeforeInitializeReadsAreSafe 回归测试：Initialize 尚未执行时窗口首帧并发读取各快照绝不 nil panic。
func TestServiceBeforeInitializeReadsAreSafe(t *testing.T) {
	base := t.TempDir()
	svc, err := NewService(filepath.Join(base, "data"), ServiceOptions{
		AppDir: base, Secrets: secrets.NewMemoryStore(), OpenURLFn: func(string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	// 未调用 Initialize：直接模拟窗口首帧绘制调用的只读方法

	_, _ = svc.NetworkStatusLabel()
	_ = svc.SnapshotApps()
	_ = svc.ActiveTaskCards()
	_ = svc.ToolStatusViews()
	_ = svc.StorageSummary()
	_, _ = svc.ExternalConfigBanners()
	_ = svc.CurrentSettings()
	_ = svc.UIState()

	// 与后台 Initialize 并发执行时不发生指针竞态 panic
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 50; i++ {
			_, _ = svc.NetworkStatusLabel()
			_ = svc.SnapshotApps()
			_ = svc.ToolStatusViews()
		}
	}()
	_, _ = svc.Initialize(context.Background())
	<-done
}
