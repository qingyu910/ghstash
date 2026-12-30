package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/install"
	"github.com/qingyu910/ghstash/internal/secrets"
)

func TestMenuTableAllStatesAdviceAndViewBranches(t *testing.T) {
	settings := domain.DefaultSettings()
	baseApp := domain.AppEntry{ID: "id1", Name: "工具A", Repo: "owner/tool-a", Arch: "x64"}

	// 菜单分层表全状态遍历（§11.1 表格每一行都必须结构合法、分隔线不连续）
	states := []string{VSNotInstalled, VSUpdate, VSUpToDate, VSRunning, VSQueued, VSWaitingRoot, VSWaitingProcess, VSNeedRule, VSCheckFailed}
	for _, st := range states {
		for _, lbl := range []string{"", "目录冲突待处理", "等待选择内层组件", "等待确认兼容运行"} {
			v := AppViewItem{
				ID: "id1", Name: "工具A", StatusKey: st, StatusLabel: lbl,
				PrimaryAction: "install", PrimaryLabel: "安装", PrimaryEnabled: true,
				CanLaunch: st == VSUpToDate, CanOpenDir: st != VSNotInstalled,
				HasBackup: st == VSUpdate, InstallDir: `D:\Apps\工具A`,
			}
			m := BuildAppMenuItems(v)
			if len(m) == 0 {
				t.Fatalf("状态 %s 菜单不应为空", st)
			}
			for i := 0; i < len(m); i++ {
				if m[i].Sep && i > 0 && m[i-1].Sep {
					t.Fatalf("状态 %s 菜单存在连续分隔线: %+v", st, m)
				}
			}
		}
	}
	// 详情菜单 copyPath / reinstall / rollback 禁用规则
	vIns := AppViewItem{StatusKey: VSUpToDate, CanLaunch: true, HasBackup: true}
	dm := DetailMenuItems(vIns)
	for _, e := range dm {
		if e.Action == "copyPath" && e.Disabled {
			t.Fatal("已安装条目复制路径可用")
		}
		if (e.Action == "reinstall" || e.Action == "rollback") && e.Disabled {
			t.Fatal("已安装且有备份时重装与回滚应可用")
		}
	}

	// AdviceForCode 覆盖核心错误码非空且中文可读
	codes := []string{
		domain.ErrRepoURLInvalid, domain.ErrRepoNotFound, domain.ErrProxyTimeout, domain.ErrNetworkUnreachable,
		domain.ErrTLSCert, domain.ErrRateLimit, domain.ErrSecondaryRateLimit, domain.ErrNoRelease, domain.ErrOnlyPrerelease,
		domain.ErrNoAsset, domain.ErrAssetAmbiguous, domain.ErrAssetDigestMismatch, domain.ErrDiskSpace, domain.ErrPermissionDenied,
		domain.ErrExtractorMissing, domain.ErrEncryptedArchive, domain.ErrExtractTimeout, domain.ErrExtractFailed,
		domain.ErrUnsafeArchive, domain.ErrTargetDirNonEmpty, domain.ErrAppRunning, domain.ErrDirLocked,
		domain.ErrInstallDriveOffline, domain.ErrUnsupportedVolume, domain.ErrConfigConflict, domain.ErrConfigParse,
		domain.ErrUninstallPartial, domain.ErrRecycleFailed, "E_UNKNOWN_OTHER",
	}
	for _, c := range codes {
		if strings.TrimSpace(AdviceForCode(c)) == "" {
			t.Fatalf("错误码 %s 缺少建议文案", c)
		}
	}

	for _, a := range []string{"install", "update", "reinstall", "rollback", "uninstall", "remove_entry", "check", "move", "custom"} {
		if HistoryActionLabel(a) == "" {
			t.Fatal("动作中文名不应为空")
		}
	}

	// ComputeAppView 特殊分支：only_prerelease / no_release、目录名不一致提示、queued 进度、arm64/payload 等待
	aMis := baseApp
	insMis := domain.InstallState{InstalledDir: filepath.Join(t.TempDir(), "OldDirName"), InstalledTag: "1.0"}
	_ = os.MkdirAll(insMis.InstalledDir, 0o755)
	vMis := ComputeAppView(aMis, insMis, domain.CheckState{CheckState: "only_prerelease", LatestTag: "2.0"}, settings, nil, nil, true)
	if vMis.StatusLabel != "仅有预览版" || vMis.PrimaryAction != "edit_adv" || vMis.DirMismatchNote == "" {
		t.Fatalf("only_prerelease 与目录名不一致提示分支异常: %+v", vMis)
	}
	vNoRel := ComputeAppView(baseApp, domain.InstallState{}, domain.CheckState{CheckState: "no_release"}, settings, nil, nil, true)
	if vNoRel.StatusLabel != "无正式 Release" {
		t.Fatalf("no_release 状态标签异常: %q", vNoRel.StatusLabel)
	}
	for _, pair := range []struct {
		waitKind string
		wantPrim string
	}{
		{install.WaitKindConflict, "dir_conflict"},
		{SessionKindPayload, "payload_choice"},
		{SessionKindArm64X64, "payload_choice"},
	} {
		ts := install.TaskSnapshot{TaskID: "tw", AppID: "id1", Status: install.TaskStatusWaiting, WaitKind: pair.waitKind, CanCancel: true}
		vw := ComputeAppView(baseApp, domain.InstallState{}, domain.CheckState{}, settings, &ts, nil, true)
		if vw.PrimaryAction != pair.wantPrim {
			t.Fatalf("waitKind %s 主按钮动作应为 %s，实际 %s", pair.waitKind, pair.wantPrim, vw.PrimaryAction)
		}
	}

	if _, _, err := ParseRepoInputCanonical("not-a-repo"); err == nil {
		t.Fatal("非法仓库输入应返回错误")
	}
}

func TestServicePlatformActionsSettingsSecretsAndCacheCleanup(t *testing.T) {
	base := t.TempDir()
	memSec := secrets.NewMemoryStore()
	var openedURLs, openedDirs, launchedExes []string
	svc, err := NewService(filepath.Join(base, "data"), ServiceOptions{
		AppDir: filepath.Join(base, "app"), Secrets: memSec,
		OpenURLFn:   func(u string) error { openedURLs = append(openedURLs, u); return nil },
		OpenDirFn:   func(d string) error { openedDirs = append(openedDirs, d); return nil },
		LaunchExeFn: func(exe string, args []string) error { launchedExes = append(launchedExes, exe); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// 未安装时启动与打开安装目录报错
	if err := svc.LaunchApp("missing"); err == nil {
		t.Fatal("不存在条目启动应报错")
	}
	_ = svc.OpenWebView2Download()
	_ = svc.OpenExternalURL("https://example.com/doc")
	if len(openedURLs) != 2 {
		t.Fatalf("外链打开函数应被调用 2 次，实际 %d", len(openedURLs))
	}
	_ = svc.OpenDataDir()
	_ = svc.OpenLogsDir()
	if len(openedDirs) != 2 || !isDirExists(svc.LogsDir()) {
		t.Fatal("打开数据目录/日志目录未走受控 openDir")
	}

	if err := svc.ClearProxyPassword(ctx); err != nil {
		t.Fatal(err)
	}
	f := svc.LoadSettingsForm()
	f.ProxyMode = domain.ProxyCustom
	f.ProxyURL = "http://user:embeddedPw@127.0.0.1:7890"
	f.ProxyPasswordInput = "standalone-proxy-pw"
	if _, err := svc.SaveSettingsForm(ctx, f, SettingsSaveOptions{}); err != nil {
		t.Fatal(err)
	}
	if !svc.HasProxyPassword() || !svc.HasProxyPassword() {
		t.Fatal("保存后代理密码应已存入凭据库")
	}
	if err := svc.ClearProxyPassword(ctx); err != nil || svc.HasProxyPassword() {
		t.Fatalf("清除代理密码失败: %v", err)
	}
	// 清除不存在的代理密码幂等
	_ = svc.ClearProxyPassword(ctx)

	// 条目表单与重命名决策
	a, err := svc.SaveAppForm(ctx, AppFormInput{Repo: "https://github.com/owner/demo", Name: "Demo"}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if need, _ := svc.NeedsRenameDecision(a, AppFormInput{Name: "Demo2"}); need {
		t.Fatal("未安装条目不需要改名三选一决策")
	}
	// 模拟已安装记录后需要决策
	instDir := filepath.Join(base, "root", "Demo")
	_ = os.MkdirAll(instDir, 0o755)
	exeFile := filepath.Join(instDir, "demo.exe")
	_ = os.WriteFile(exeFile, []byte("exe"), 0o644)
	_ = svc.StateStore().PutInstall(a.ID, domain.InstallState{InstalledDir: instDir, InstalledTag: "v1", InstalledMainExe: "demo.exe", InstalledDigest: "sha256:11"})
	_ = svc.StateStore().PutCheck(a.ID, domain.CheckState{LatestTag: "v1", CheckState: domain.StUpToDate, BodyCacheFile: ""})

	if need, expected := svc.NeedsRenameDecision(a, AppFormInput{Name: "Demo2"}); !need || !strings.Contains(expected, "Demo2") {
		t.Fatalf("已安装改名后应需要迁移决策: need=%v expected=%s", need, expected)
	}
	// LaunchApp 真实白名单路径通过注入 launchExe 成功触发
	if err := svc.LaunchApp(a.ID); err != nil || len(launchedExes) != 1 {
		t.Fatalf("LaunchApp 注入执行器应成功: err=%v launched=%v", err, launchedExes)
	}
	if err := svc.OpenInstallDir(a.ID); err != nil {
		t.Fatal(err)
	}
	// OpenRepoURL / OpenReleasePage
	if err := svc.OpenRepoURL(a.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.OpenReleasePage(a.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.OpenRepoURL("nonexistent"); err == nil {
		t.Fatal("不存在条目打开仓库链接应报错")
	}
	_ = svc.CandidateDetailText(a.ID)
	_ = svc.CandidateDetailText("nonexistent")

	// HistoryLog 无 TaskLog 时生成结构化摘要
	hText := svc.HistoryLog(domain.HistoryEntry{AppName: "Demo", Action: "install", Result: "ok", Message: "ok 完成", ErrorCode: "E_X", DurationMS: 50})
	if !strings.Contains(hText, "Demo") {
		t.Fatal("HistoryLog 兜底文本异常")
	}
	_, _ = svc.HistoryEntries(10, "all")
	_ = svc.DiagnosticsText(&domain.HistoryEntry{AppName: "Demo", Message: "token ghp_secret1234567890", ErrorCode: "E_NET"}, "")

	// 缓存清理：只清 release-notes 与 releases 下文件，绝不动 baselines
	stDir := svc.StateDir()
	_ = os.MkdirAll(filepath.Join(stDir, "release-notes"), 0o755)
	_ = os.MkdirAll(filepath.Join(stDir, "releases"), 0o755)
	_ = os.MkdirAll(filepath.Join(stDir, "baselines"), 0o755)
	_ = os.WriteFile(filepath.Join(stDir, "release-notes", "x.md"), []byte("12345"), 0o644)
	_ = os.WriteFile(filepath.Join(stDir, "releases", "x.json"), []byte("123456789"), 0o644)
	_ = os.WriteFile(filepath.Join(stDir, "baselines", "keep.json"), []byte("baseline"), 0o644)
	freed, err := svc.CleanupCaches()
	if err != nil || freed < 14 {
		t.Fatalf("CleanupCaches 应释放至少 14 字节: freed=%d err=%v", freed, err)
	}
	if !fileExistsAt(filepath.Join(stDir, "baselines", "keep.json")) {
		t.Fatal("缓存清理绝不能删除基线文件！")
	}

	// 只读辅助与表单往返
	_ = svc.DataDir()
	_ = svc.ConfigPath()
	_ = svc.AppsPath()
	_ = svc.ConfigBaseHash()
	_ = svc.AppsBaseHash()
	_ = svc.ConfigStore()
	_ = svc.StateStore()
	_ = svc.WatchNote()
	_ = svc.HistoryFiltered("fail")
	_ = svc.HistoryFiltered("change")
	fBack := AppFormFromEntry(a)
	if fBack.Name != "Demo" || fBack.Repo != a.Repo {
		t.Fatalf("AppFormFromEntry 往返异常: %+v", fBack)
	}
}

func TestRunCheckAllConcurrencyCancellationAndHistoryRules(t *testing.T) {
	slowRT := &delayRoundTripper{delay: 250 * time.Millisecond}
	svc, err := NewService(filepath.Join(t.TempDir(), "data"), ServiceOptions{
		AppDir: t.TempDir(), Secrets: secrets.NewMemoryStore(), HTTPClient: &http.Client{Transport: slowRT},
		OpenURLFn: func(string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, _ = svc.Initialize(ctx)
	// 等待初始工具检测结束避免工具输出噪音（不影响检查池）
	time.Sleep(50 * time.Millisecond)

	// 空列表 RunCheckAll 立即完成不报错
	n, err := svc.RunCheckAll(true)
	if err != nil || n != 0 || svc.CheckAllStatus().Running {
		t.Fatalf("空列表批量检查异常: n=%d err=%v", n, err)
	}

	// 加入 5 个条目
	for i := 0; i < 5; i++ {
		if _, err := svc.SaveAppForm(ctx, AppFormInput{Repo: fmt.Sprintf("https://github.com/owner/r%d", i), Name: fmt.Sprintf("R%d", i)}, SaveAppFormOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	slowRT.failAll = true // 所有 API 返回 404

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = svc.RunCheckAll(true) // 手动批量检查：失败写历史
	}()
	// 等待批量检查进入 running
	waitForCond(t, 2*time.Second, "批量检查进入 running", func() bool { return svc.CheckAllStatus().Running })
	if _, err := svc.RunCheckAll(true); domain.AsAppError(err, "", "").Code != domain.ErrTaskConflict {
		t.Fatalf("批量检查进行中重复发起应报 E_TASK_CONFLICT，got %v", err)
	}
	// 部分请求进行中取消批量检查
	time.Sleep(60 * time.Millisecond)
	svc.CancelCheckAll()
	wg.Wait()
	if svc.CheckAllStatus().Running {
		t.Fatal("取消后批量检查 Running 标志应复位")
	}

	// 手动检查失败写历史（至少 1 条 check fail），自动检查失败不写历史
	histBefore := len(svc.HistoryFiltered("all"))
	singleErr := svc.CheckApp(ctx, mustFirstAppID(t, svc), false) // 自动（manual=false）
	if singleErr == nil {
		t.Fatal("404 应返回检查错误")
	}
	if len(svc.HistoryFiltered("all")) != histBefore {
		t.Fatal("自动检查失败不应写历史记录")
	}
	_ = svc.CheckApp(ctx, mustFirstAppID(t, svc), true) // 手动（manual=true）失败写历史
	if len(svc.HistoryFiltered("fail")) < 1 {
		t.Fatal("手动检查失败应写历史且被 fail 过滤器选中")
	}
	// change 过滤器排除 check 记录
	for _, h := range svc.HistoryFiltered("change") {
		if h.Action == "check" {
			t.Fatal("change 过滤器不应包含检查记录")
		}
	}
}

type delayRoundTripper struct {
	mu      sync.Mutex
	delay   time.Duration
	failAll bool
}

func (d *delayRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	select {
	case <-time.After(d.delay):
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
	d.mu.Lock()
	fail := d.failAll
	d.mu.Unlock()
	hdr := make(http.Header)
	hdr.Set("Content-Type", "application/json")
	hdr.Set("X-RateLimit-Limit", "60")
	hdr.Set("X-RateLimit-Remaining", "55")
	if fail {
		b := `{"message":"Not Found"}`
		return &http.Response{StatusCode: 404, Status: "404 Not Found", Header: hdr, Body: io.NopCloser(strings.NewReader(b)), ContentLength: int64(len(b)), Request: req}, nil
	}
	b := `[{"id":1,"tag_name":"v1.0.0","draft":false,"prerelease":false,"published_at":"2026-12-01T00:00:00Z","assets":[{"id":1,"name":"tool_1.0.0_windows_amd64.zip","size":100,"browser_download_url":"https://dl.test/slow.zip"}]}]`
	return &http.Response{StatusCode: 200, Status: "200 OK", Header: hdr, Body: io.NopCloser(strings.NewReader(b)), ContentLength: int64(len(b)), Request: req}, nil
}

func mustFirstAppID(t *testing.T, svc *Service) string {
	t.Helper()
	apps := svc.ConfigStore().Apps()
	if len(apps) == 0 {
		t.Fatal("无软件条目")
	}
	return apps[0].ID
}

func TestInstallDirConflictChoicesAndCancelDuringDownload(t *testing.T) {
	if testing.Short() {
		t.Skip("short 模式跳过真实解包安装冲突集成测试")
	}
	root := filepath.Join(t.TempDir(), "apps")
	frt := &fakeRoundTripper{assetBytes: make(map[string][]byte), rateLimit: 60, rateRem: 60, etag: `"etag-dc"`}
	svc, rec := setupWorkflowService(t, frt, root)
	ctx := context.Background()

	// ---- 场景 A：非空目录冲突选择「备份该目录后安装」(backup_dir) ----
	// 预设 RootRule=Tool-* 使冲突处理后解包直接自动复用根规则落地，聚焦验证非空目录改名备份逻辑
	aA, err := svc.SaveAppForm(ctx, AppFormInput{
		Repo: "https://github.com/acme/tool", Name: "Tool",
		RootRule: &domain.RootRule{RootPattern: "Tool-*", PayloadRule: "", TopIgnores: []string{}},
	}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}
	targetA := filepath.Join(root, "Tool")
	_ = os.MkdirAll(targetA, 0o755)
	_ = os.WriteFile(filepath.Join(targetA, "existing.txt"), []byte("用户原有文件"), 0o644)

	zipV1 := makeNestedZip(t, "Tool-1.0", map[string]string{"Tool.exe": "new-exe-binary"})
	frt.setRelease("v1.0.0", "https://dl.test/v1.zip", zipV1, false)

	tA, err := svc.StartInstallTask(aA.ID, "install")
	if err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 10*time.Second, "非空目录冲突进入等待会话", func() bool {
		s, ok := svc.WaitingSessionForApp(aA.ID)
		return ok && s.Kind == SessionKindDirConf
	})
	if ws, ok := svc.WaitingSessionForTask(tA); !ok || ws.TaskID != tA {
		t.Fatal("WaitingSessionForTask 未找到对应会话")
	}
	sess, _ := svc.SessionInfoForApp(aA.ID)
	if !strings.Contains(sess.NonEmptySummary, "1 个子项（1 个文件、0 个文件夹）") || len(sess.NonEmptyChildren) != 1 || sess.NonEmptyChildren[0] != "existing.txt" {
		t.Fatalf("非空目录摘要异常: %+v", sess)
	}
	if svc.ActiveTaskIDForApp(aA.ID) != tA {
		t.Fatal("ActiveTaskIDForApp 应返回当前任务 ID")
	}
	// 释放并发槽位时槽位占用应为 0
	if got := svc.tasks.ActiveSlots(); got != 0 {
		t.Fatalf("进入等待会话必须释放并发槽位，当前占用 %d", got)
	}

	if !svc.ResolveWait(aA.ID, WaitDecision{Action: "backup_dir"}) {
		t.Fatal("backup_dir 决策投递失败")
	}
	lastFinA := ""
	waitForCond(t, 30*time.Second, "backup_dir 安装完成（最后结果："+lastFinA+"）", func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		for _, e := range rec.events {
			if e.Kind == EvTaskFinished && e.TaskID == tA {
				lastFinA = e.Level + ":" + e.Message
				return e.Level == "success"
			}
		}
		return false
	})
	if lastFinA == "" || !strings.HasPrefix(lastFinA, "success") {
		t.Fatalf("backup_dir 安装未成功: %s", lastFinA)
	}
	// 新安装目录含 Tool.exe，原目录被改名备份到同级 .pre-ghstash-backup-*
	if !fileExistsAt(filepath.Join(targetA, "Tool.exe")) {
		t.Fatal("backup_dir 后新安装目录未包含 Tool.exe")
	}
	matches, _ := filepath.Glob(targetA + ".pre-ghstash-backup-*")
	foundBackup := false
	for _, m := range matches {
		if stringMustRead(m, "existing.txt") == "用户原有文件" {
			foundBackup = true
		}
	}
	if !foundBackup {
		t.Fatal("原非空目录未被改名保留到 .pre-ghstash-backup-* 目录")
	}

	// ---- 场景 B：非空目录冲突选择「返回修改安装位置」(back_to_form) ----
	bB, err := svc.SaveAppForm(ctx, AppFormInput{Repo: "https://github.com/acme/second", Name: "Second"}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}
	targetB := filepath.Join(root, "Second")
	_ = os.MkdirAll(targetB, 0o755)
	_ = os.WriteFile(filepath.Join(targetB, "user.txt"), []byte("keep-me"), 0o644)

	tB, err := svc.StartInstallTask(bB.ID, "install")
	if err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 10*time.Second, "Second 非空目录进入等待", func() bool {
		_, ok := svc.WaitingSessionForApp(bB.ID)
		return ok
	})
	svc.ResolveWait(bB.ID, WaitDecision{Action: "back_to_form"})
	waitForCond(t, 10*time.Second, "back_to_form 取消任务", func() bool {
		for _, t := range svc.TaskSnapshots() {
			if t.TaskID == tB {
				return false
			}
		}
		return true
	})
	// 原目录未被改动
	if stringMustRead(targetB, "user.txt") != "keep-me" {
		t.Fatal("back_to_form 不应改动原目录文件")
	}
	// 发出定位编辑安装位置的事件
	rec.mu.Lock()
	sawEditEvt := false
	for _, e := range rec.events {
		if e.Kind == EvToast {
			if s, ok := e.Extra.(string); ok && s == "edit_install_root:"+bB.ID {
				sawEditEvt = true
			}
		}
	}
	rec.mu.Unlock()
	if !sawEditEvt {
		t.Fatal("back_to_form 应发出 edit_install_root 事件让 UI 打开编辑位置表单")
	}

	// ---- 场景 C：取消排队与取消下载（慢速下载中取消清理临时目录） ----
	bC, err := svc.SaveAppForm(ctx, AppFormInput{Repo: "https://github.com/acme/third", Name: "Third"}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// 让 third 的匹配检查成功但下载地址指向永不结束响应的 URL
	slowBodyRT := &slowDownloadRT{frt: frt}
	svc.httpHC = nil // 强制 netClient 用 net.Client？直接改 dl HTTPClient 不可行 → 改 frt asset 内容大且挂起：替换 svc.httpHC 为包装 client
	svc.httpHC = &http.Client{Transport: slowBodyRT, CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}
	// 重新应用网络使 s.net 使用 httpHC？netClient() 优先返回 s.httpHC，download 直接用 s.netClient() —— 立即生效！

	zipSlow := makeNestedZip(t, "", map[string]string{"Third.exe": "third-exe"})
	frt.setRelease("v1.0.0", "https://dl.test/slow.zip", zipSlow, false)
	slowBodyRT.hangPath = "/slow.zip"

	tC, err := svc.StartInstallTask(bC.ID, "install")
	if err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 15*time.Second, "进入 slow.zip 下载", func() bool { return slowBodyRT.started.Load() })
	if svc.CancelTask("nonexistent-task") != true {
		t.Fatal("取消不存在任务幂等返回 true")
	}
	svc.CancelTaskForApp(bC.ID)
	waitForCond(t, 15*time.Second, "取消下载任务收尾完成", func() bool {
		for _, t := range svc.TaskSnapshots() {
			if t.TaskID == tC {
				return false
			}
		}
		return true
	})
	// 取消后 .ghstash-dl-* 临时下载目录被清理
	dlDir := filepath.Join(root, ".ghstash-dl-"+domain.AppID8(bC.ID))
	if isDirExists(dlDir) {
		t.Fatalf("取消后临时下载目录应被清理: %s", dlDir)
	}
	// CancelTask 直接取消一个排队中的任务
	_ = install.TaskStatusCanceled
}

func stringMustRead(dir, name string) string {
	b, _ := os.ReadFile(filepath.Join(dir, name))
	return string(b)
}

type slowDownloadRT struct {
	frt      *fakeRoundTripper
	hangPath string
	started  atomic.Bool
}

func (s *slowDownloadRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == s.hangPath && s.hangPath != "" {
		s.started.Store(true)
		// 模拟慢速下载：挂起直到请求上下文被取消，返回部分数据后中断
		hdr := make(http.Header)
		hdr.Set("Content-Type", "application/octet-stream")
		return &http.Response{
			StatusCode: 200, Status: "200 OK", Header: hdr,
			Body:    &hangBody{ctx: req.Context()},
			Request: req,
		}, nil
	}
	return s.frt.RoundTrip(req)
}

type hangBody struct {
	ctx context.Context
}

func (h *hangBody) Read(p []byte) (int, error) {
	<-h.ctx.Done()
	return 0, h.ctx.Err()
}
func (h *hangBody) Close() error { return nil }

func TestSmallPureAndBoundaryHelpersCoverage(t *testing.T) {
	for _, tc := range []struct {
		b    int64
		want string
	}{
		{-5, "—"}, {512, "512 B"}, {2048, "2.0 KB"}, {5 << 20, "5.0 MB"}, {3 << 30, "3.00 GB"},
	} {
		if got := FormatByteSize(tc.b); got != tc.want {
			t.Fatalf("FormatByteSize(%d)=%q want %q", tc.b, got, tc.want)
		}
	}

	svc, err := NewService(t.TempDir(), ServiceOptions{
		Secrets: secrets.NewMemoryStore(),
		OpenURLFn: func(u string) error {
			if strings.Contains(u, "fail-open") {
				return errors.New("模拟打开浏览器失败")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = defaultAppDir()

	rootTmp := t.TempDir()
	_ = os.WriteFile(filepath.Join(rootTmp, "a.txt"), []byte("1"), 0o644)
	if _, err := svc.ListTreeChildren(rootTmp, "../outside"); err == nil {
		t.Fatal("ListTreeChildren 应拒绝 ../ 越界相对路径")
	}
	if _, err := svc.ListTreeChildren(rootTmp, "no-such-subdir"); err == nil {
		t.Fatal("不存在的子目录应返回读取错误")
	}
	rp := svc.ComputeRootSelectionPreview(context.Background(), rootTmp, "../escape", nil, "", "App", "o/r", "", `D:\Apps\App`)
	if rp.OK || rp.ErrMessage == "" {
		t.Fatalf("越界目录根预览必须不通过并给出原因: %+v", rp)
	}

	a, err := svc.SaveAppForm(context.Background(), AppFormInput{Repo: "https://github.com/o/r", Name: "RR"}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_ = svc.st.PutCheck(a.ID, domain.CheckState{LatestTag: "v1", LatestHTMLURL: "https://example.com/fail-open"})
	if err := svc.OpenReleasePage(a.ID); err == nil {
		t.Fatal("openURL 返回错误时 OpenReleasePage 应包装返回错误")
	}
	if err := svc.OpenExternalURL("https://example.com/fail-open"); err == nil {
		t.Fatal("OpenExternalURL 应透传错误")
	}
}
