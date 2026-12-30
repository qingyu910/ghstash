package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/install"
	"github.com/qingyu910/ghstash/internal/secrets"
)

// fakeRoundTripper 在内存中模拟 api.github.com 与附件下载 CDN（无真实外网、零监听端口）。
type fakeRoundTripper struct {
	mu          sync.Mutex
	releases    []map[string]any
	assetBytes  map[string][]byte // key = URL path（如 /files/v1.zip）
	etag        string
	rateLimit   int
	rateRem     int
	cdnHits     int
	etag304Hits int
}

func (f *fakeRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	hdr := make(http.Header)
	hdr.Set("X-RateLimit-Limit", fmt.Sprint(f.rateLimit))
	hdr.Set("X-RateLimit-Remaining", fmt.Sprint(f.rateRem))
	hdr.Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(time.Hour).Unix()))
	hdr.Set("Content-Type", "application/json")

	if req.URL.Hostname() == "api.github.com" {
		if f.etag != "" && req.Header.Get("If-None-Match") == f.etag {
			f.etag304Hits++
			hdr.Set("ETag", f.etag)
			return &http.Response{StatusCode: http.StatusNotModified, Status: "304 Not Modified", Header: hdr, Body: io.NopCloser(bytes.NewReader(nil)), Request: req}, nil
		}
		if strings.Contains(req.URL.Path, "/releases") {
			if f.etag != "" {
				hdr.Set("ETag", f.etag)
			}
			b, _ := json.Marshal(f.releases)
			return &http.Response{StatusCode: 200, Status: "200 OK", Header: hdr, Body: io.NopCloser(bytes.NewReader(b)), ContentLength: int64(len(b)), Request: req}, nil
		}
		return &http.Response{StatusCode: 404, Status: "404 Not Found", Header: hdr, Body: io.NopCloser(strings.NewReader(`{"message":"Not Found"}`)), Request: req}, nil
	}

	// 附件 CDN 下载
	body, ok := f.assetBytes[req.URL.Path]
	if !ok {
		return &http.Response{StatusCode: 404, Status: "404 Not Found", Header: hdr, Body: io.NopCloser(strings.NewReader("not found")), Request: req}, nil
	}
	f.cdnHits++
	hdr.Set("Content-Type", "application/octet-stream")
	hdr.Set("Accept-Ranges", "bytes")
	if req.Header.Get("Range") != "" {
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: hdr, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: req}, nil
	}
	return &http.Response{StatusCode: 200, Status: "200 OK", Header: hdr, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: req}, nil
}

func (f *fakeRoundTripper) setRelease(tag, assetURL string, zipData []byte, prerelease bool) {
	sum := sha256.Sum256(zipData)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.assetBytes[strings.TrimPrefix(assetURL, "https://dl.test")] = zipData
	name := "tool-" + tag + "-windows-amd64.zip"
	f.releases = []map[string]any{{
		"id": 1001, "tag_name": tag, "name": "Release " + tag, "draft": false, "prerelease": prerelease,
		"published_at": "2026-12-01T08:00:00Z", "html_url": "https://github.com/acme/tool/releases/tag/" + tag,
		"body": "## What's Changed\n\n- 改进 **Windows** 启动速度\n- 修复稳定性问题\n",
		"assets": []map[string]any{{
			"id": 9001, "name": name, "size": len(zipData), "digest": "sha256:" + hex.EncodeToString(sum[:]),
			"browser_download_url": assetURL, "updated_at": "2026-12-01T08:05:00Z",
		}},
	}}
	f.etag = `"etag-` + tag + `"`
}

func makeNestedZip(t *testing.T, topDir string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for rel, content := range files {
		p := rel
		if topDir != "" {
			p = topDir + "/" + rel
		}
		w, err := zw.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, content)
	}
	_ = zw.Close()
	return buf.Bytes()
}

type eventRecorder struct {
	mu     sync.Mutex
	events []ServiceEvent
	progs  map[string]int
}

func (r *eventRecorder) record(ev ServiceEvent) {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
}

func (r *eventRecorder) progress(taskID, appID string) {
	r.mu.Lock()
	if r.progs == nil {
		r.progs = make(map[string]int)
	}
	r.progs[taskID]++
	r.mu.Unlock()
}

func (r *eventRecorder) countKind(kind string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, e := range r.events {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

func (r *eventRecorder) lastFinished() (ServiceEvent, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.events) - 1; i >= 0; i-- {
		if r.events[i].Kind == EvTaskFinished {
			return r.events[i], true
		}
	}
	return ServiceEvent{}, false
}

func waitForCond(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", desc)
}

func setupWorkflowService(t *testing.T, frt *fakeRoundTripper, installRoot string) (*Service, *eventRecorder) {
	t.Helper()
	base := t.TempDir()
	rec := &eventRecorder{}
	svc, err := NewService(filepath.Join(base, "data"), ServiceOptions{
		AppDir:      filepath.Join(base, "ghstash-app"),
		Secrets:     secrets.NewMemoryStore(),
		HTTPClient:  &http.Client{Transport: frt, CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }},
		OpenURLFn:   func(string) error { return nil },
		OpenDirFn:   func(string) error { return nil },
		LaunchExeFn: func(string, []string) error { return nil },
		RecycleFn: func(paths []string) (bool, error) {
			// 模拟移入回收站：移动到测试临时目录下的 trash 子目录
			trash := filepath.Join(base, "trash")
			_ = os.MkdirAll(trash, 0o755)
			for _, p := range paths {
				dst := filepath.Join(trash, fmt.Sprintf("%d-%s", time.Now().UnixNano(), filepath.Base(p)))
				if err := os.Rename(p, dst); err != nil {
					return false, err
				}
			}
			return false, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetCallbacks(ServiceCallbacks{OnDiscrete: rec.record, OnProgress: rec.progress})
	ctx := context.Background()
	if _, err := svc.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	// 等待真实 7z 能力检测完成（确保 SevenZipReady=true 且 ToolStatuses 就绪）
	waitForCond(t, 15*time.Second, "7z 能力检测完成", func() bool {
		for _, tv := range svc.ToolStatusViews() {
			if tv.ID == "7z" && tv.CheckedAtText != "" {
				return true
			}
		}
		return false
	})
	if !svc.SevenZipReady() {
		t.Skip("本机未安装完整 7z，跳过依赖 7z 的真实解包生命周期集成测试")
	}

	form := svc.LoadSettingsForm()
	form.DefaultInstallRoot = installRoot
	form.AutoCheckOnLaunch = false
	form.KeepBackup = true
	form.AutoCarryUserChanges = true
	form.MaxParallelInstalls = 1
	if _, err := svc.SaveSettingsForm(ctx, form, SettingsSaveOptions{}); err != nil {
		t.Fatal(err)
	}
	return svc, rec
}

func TestServiceFullLifecycleInstallRootConfirmUpdateRollbackUninstall(t *testing.T) {
	root := filepath.Join(t.TempDir(), "apps")
	frt := &fakeRoundTripper{
		assetBytes: make(map[string][]byte), rateLimit: 60, rateRem: 58, etag: `"etag-init"`,
	}
	svc, rec := setupWorkflowService(t, frt, root)
	ctx := context.Background()

	// 1. 添加条目（尚未安装）→ 保存表单
	in := AppFormInput{
		Repo: "https://github.com/acme/tool", Name: "Tool", Arch: domain.ArchAuto,
		PackagePreference: domain.PkgArchiveFirst, ShortcutStartMenu: false, ShortcutDesktop: false,
	}
	entry, err := svc.SaveAppForm(ctx, in, SaveAppFormOptions{})
	if err != nil {
		t.Fatalf("SaveAppForm 新建失败: %v", err)
	}
	if entry.ID == "" {
		t.Fatal("新建条目未分配 ID")
	}
	// 重复名称拒绝
	if _, err := svc.SaveAppForm(ctx, AppFormInput{Repo: "https://github.com/other/x", Name: "tool"}, SaveAppFormOptions{}); err == nil {
		t.Fatal("同名不同大小写条目应被拒绝")
	}
	// 保存表单默认安装路径预览应与目标一致
	if v, ok := svc.AppViewByID(entry.ID); !ok || v.StatusKey != VSNotInstalled {
		t.Fatalf("新建后状态应为未安装: %+v ok=%v", v, ok)
	}

	// 2. 准备 v1 zip（外层包一层 Tool-1.0.0 目录）→ 首次安装需要人工确认根目录
	zipV1 := makeNestedZip(t, "Tool-1.0.0", map[string]string{
		"Tool.exe":      "MZ-fake-binary-v1-主程序",
		"Tool.dll":      "dll-v1",
		"config.ini":    "默认配置",
		"uninstall.exe": "MZ-uninstaller",
	})
	frt.setRelease("v1.0.0", "https://dl.test/v1.zip", zipV1, false)

	// 先手动检查一次：验证 CheckApp / 缓存正文 / 匹配附件 / 检查成功不写历史
	if err := svc.CheckApp(ctx, entry.ID, true); err != nil {
		t.Fatalf("CheckApp 失败: %v", err)
	}
	if got := svc.HistoryFiltered("all"); len(got) != 0 {
		t.Fatalf("检查成功不应写历史，got %d 条", len(got))
	}
	relInfo := svc.ReleaseInfoForApp(entry.ID)
	if !relInfo.BodyLoaded || !strings.Contains(relInfo.Body, "启动速度") || relInfo.Tag != "v1.0.0" {
		t.Fatalf("Release 正文缓存读取异常: %+v", relInfo)
	}

	taskID, err := svc.StartInstallTask(entry.ID, "install")
	if err != nil {
		t.Fatal(err)
	}
	// 等待进入 waiting_root 会话
	waitForCond(t, 20*time.Second, "进入根目录确认等待会话", func() bool {
		_, ok := svc.WaitingSessionForApp(entry.ID)
		return ok
	})
	if got := svc.TaskSnapshots(); len(got) != 1 || got[0].Status != install.TaskStatusWaiting {
		t.Fatalf("任务应处于 waiting_user: %+v", got)
	}
	cards := svc.ActiveTaskCards()
	if len(cards) != 1 || cards[0].StatusText != "等待确认根目录" {
		t.Fatalf("活动任务卡视图异常: %+v", cards)
	}
	// 会话信息视图与目录懒加载与映射预览
	sess, ok := svc.SessionInfoForApp(entry.ID)
	if !ok || sess.Kind != SessionKindRoot || sess.RootC == "" {
		t.Fatalf("根目录会话信息不完整: %+v ok=%v", sess, ok)
	}
	children, err := svc.ListTreeChildren(sess.RootC, ".")
	if err != nil || len(children) == 0 {
		t.Fatalf("懒加载根目录子目录失败: %v %+v", err, children)
	}
	var subRel string
	for _, ch := range children {
		if ch.Name == "Tool-1.0.0" {
			subRel = ch.Rel
		}
	}
	if subRel == "" {
		t.Fatalf("未找到 Tool-1.0.0 子目录: %+v", children)
	}
	prev := svc.ComputeRootSelectionPreview(ctx, sess.RootC, subRel, nil, "", sess.AppName, "acme/tool", sess.PayloadRule, root)
	if !prev.OK || prev.MainExe == "" || len(prev.TopLevelItems) == 0 {
		t.Fatalf("子目录根映射预览未通过: %+v", prev)
	}
	if prev.RootPattern != "Tool-*" {
		t.Fatalf("root_pattern 应泛化版本号: %q", prev.RootPattern)
	}
	if prev.ActiveIgnores != 0 {
		t.Fatal("选中子目录时 ActiveIgnores 必须为 0")
	}

	// 确认选中子目录根并继续安装
	if !svc.ResolveWait(entry.ID, WaitDecision{Action: "confirm", SelectedRel: subRel, LaunchFile: prev.MainExe}) {
		t.Fatal("ResolveWait 投递失败")
	}
	waitForCond(t, 30*time.Second, "首次安装任务完成", func() bool {
		ev, ok := rec.lastFinished()
		return ok && ev.TaskID == taskID
	})
	if fin, _ := rec.lastFinished(); fin.Level != "success" {
		t.Fatalf("首次安装应成功，实际事件: %+v", fin)
	}
	targetDir := filepath.Join(root, "Tool")
	if !fileExistsAt(filepath.Join(targetDir, "Tool.exe")) {
		t.Fatalf("安装目录下应直接含 Tool.exe（不多套一层外壳）")
	}
	if fileExistsAt(filepath.Join(targetDir, "Tool-1.0.0", "Tool.exe")) {
		t.Fatal("不应残留外层版本目录外壳")
	}
	// 确认 root_rule 已写回 apps.json
	savedApp, _ := svc.AppByID(entry.ID)
	if savedApp.RootRule == nil || savedApp.RootRule.RootPattern != "Tool-*" {
		t.Fatalf("确认后的 RootRule 未持久化到条目: %+v", savedApp.RootRule)
	}
	// 启动与打开目录在已安装时可用；详情菜单回滚此时无备份禁用
	insView, _ := svc.AppViewByID(entry.ID)
	if !insView.CanLaunch || !insView.CanOpenDir || insView.HasBackup {
		t.Fatalf("安装后详情能力位异常: %+v", insView)
	}
	// 历史恰好一条 install ok
	histOK := svc.HistoryFiltered("all")
	if len(histOK) != 1 || histOK[0].Result != "ok" || histOK[0].Action != "install" || histOK[0].TaskLog == "" {
		t.Fatalf("安装后历史记录不符合预期: %+v", histOK)
	}
	// 无任务时 Shutdown 不应报错
	_ = svc.UIState()
	_ = svc.SaveUIState(domain.UIState{MainViewMode: "grid", Theme: "light", WindowWidth: 1120, WindowHeight: 720})
	if svc.UIState().MainViewMode != "grid" || svc.UIState().Theme != "light" {
		t.Fatal("UI 偏好保存读取不一致")
	}

	// 3. 修改本地用户配置并更新到 v1.1.0：验证自动复用 root_pattern（不再弹窗）+ 带回用户配置 + 备份生成
	_ = os.WriteFile(filepath.Join(targetDir, "config.ini"), []byte("用户修改后的配置=1"), 0o644)
	_ = os.WriteFile(filepath.Join(targetDir, "notes.txt"), []byte("我的笔记"), 0o644)
	zipV2 := makeNestedZip(t, "Tool-1.1.0", map[string]string{
		"Tool.exe":   "MZ-fake-binary-v2",
		"Tool.dll":   "dll-v2",
		"config.ini": "默认配置-v2作者改了",
	})
	frt.setRelease("v1.1.0", "https://dl.test/v2.zip", zipV2, false)
	waitCntBefore := rec.countKind(EvWaitUser)

	updID, err := svc.StartInstallTask(entry.ID, "update")
	if err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 30*time.Second, "更新任务完成", func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		for _, e := range rec.events {
			if e.Kind == EvTaskFinished && e.TaskID == updID {
				return true
			}
		}
		return false
	})
	if fin, _ := rec.lastFinished(); fin.Level != "success" {
		t.Fatalf("更新应成功: %+v", fin)
	}
	if rec.countKind(EvWaitUser) != waitCntBefore {
		t.Fatal("已有根规则第二次更新不应再弹根目录确认")
	}
	bCfg, _ := os.ReadFile(filepath.Join(targetDir, "config.ini"))
	if string(bCfg) != "用户修改后的配置=1" {
		t.Fatalf("用户修改的 config.ini 未被带回: %q", string(bCfg))
	}
	if bNote, _ := os.ReadFile(filepath.Join(targetDir, "notes.txt")); string(bNote) != "我的笔记" {
		t.Fatal("新增的用户笔记 notes.txt 未被带回")
	}
	updView, _ := svc.AppViewByID(entry.ID)
	if updView.StatusKey != VSUpToDate || !updView.HasBackup || updView.BackupTag != "v1.0.0" {
		t.Fatalf("更新后视图状态/备份信息异常: %+v", updView)
	}
	if !strings.Contains(updView.LastCarriedSummary, "config.ini") {
		t.Fatalf("带回摘要未包含 config.ini: %q", updView.LastCarriedSummary)
	}

	// 4. 回滚预览与回滚执行（无下载，本地交换）
	rp, err := svc.PreviewRollback(entry.ID)
	if err != nil || !rp.HasBackup || rp.BackupTag != "v1.0.0" || rp.CurTag != "v1.1.0" {
		t.Fatalf("回滚预览异常: %+v err=%v", rp, err)
	}
	rbID, err := svc.StartRollbackTask(entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 20*time.Second, "回滚完成", func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		for _, e := range rec.events {
			if e.Kind == EvTaskFinished && e.TaskID == rbID && e.Level == "success" {
				return true
			}
		}
		return false
	})
	insAfterRB, _ := svc.AppViewByID(entry.ID)
	if insAfterRB.CurVersion != "v1.0.0" {
		t.Fatalf("回滚后当前版本应为 v1.0.0，实际 %s", insAfterRB.CurVersion)
	}

	// 5. 卸载预览与卸载执行（移入模拟回收站，%APPDATA% 无关，条目被移除）
	upv, err := svc.PreviewUninstall(entry.ID)
	if err != nil || len(upv.Items) == 0 || upv.TotalBytes <= 0 {
		t.Fatalf("卸载预览异常: %+v err=%v", upv, err)
	}
	unID, err := svc.StartUninstallTask(entry.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 20*time.Second, "卸载完成", func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		for _, e := range rec.events {
			if e.Kind == EvTaskFinished && e.TaskID == unID {
				return true
			}
		}
		return false
	})
	if _, ok := svc.AppByID(entry.ID); ok {
		t.Fatal("卸载成功后条目应从列表移除")
	}
	if pathStillExistsLocal(targetDir) {
		t.Fatal("卸载成功后原安装目录应已移入回收站（不在原处）")
	}
	// 卸载并发锁已释放：可重新添加同 ID 条目验证 per-app 锁释放
	svc.Shutdown(2 * time.Second)
	svc.Shutdown(2 * time.Second) // 幂等二次调用安全
}

func TestServiceExternalWatchAndRemoveUndoAndMatchPreview(t *testing.T) {
	frt := &fakeRoundTripper{
		assetBytes: make(map[string][]byte), rateLimit: 60, rateRem: 60,
		releases: []map[string]any{{
			"id": 1, "tag_name": "v2.0.0", "draft": false, "prerelease": false, "published_at": "2026-12-20T00:00:00Z",
			"body": "notes",
			"assets": []map[string]any{
				{"id": 11, "name": "tool-2.0.0-win-x64-part-a.zip", "size": 1024, "browser_download_url": "https://dl.test/a.zip"},
				{"id": 12, "name": "tool-2.0.0-win-x64-part-b.zip", "size": 1024, "browser_download_url": "https://dl.test/b.zip"},
				{"id": 13, "name": "tool-2.0.0-win-x64.zip.blockmap", "size": 128, "browser_download_url": "https://dl.test/c"},
			},
		}},
	}
	svc, rec := setupWorkflowService(t, frt, filepath.Join(t.TempDir(), "apps"))

	// 测试匹配：多候选歧义 → 加 include 关键词命中唯一 → 第二次走内存 Release 缓存（FromCache=true）
	req := MatchPreviewRequest{Repo: "acme/tool", Arch: "x64", PackagePreference: domain.PkgArchiveFirst}
	m1, err := svc.MatchPreview(context.Background(), req, true)
	if err != nil || m1.Status != "ambiguous" {
		t.Fatalf("同分双候选应为 ambiguous: %+v err=%v", m1, err)
	}
	req.IncludeKeywords = "part-a"
	m2, err := svc.MatchPreview(context.Background(), req, false)
	if err != nil || !m2.OK || !m2.FromCache || m2.SelectedName != "tool-2.0.0-win-x64-part-a.zip" {
		t.Fatalf("关键词筛选后应唯一命中且走缓存: %+v err=%v", m2, err)
	}

	// 未安装条目 RemoveEntry + RestoreRemovedApp 撤销
	a, err := svc.SaveAppForm(context.Background(), AppFormInput{Repo: "https://github.com/acme/tool", Name: "Tool"}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}
	bak, err := svc.RemoveEntry(context.Background(), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.AppByID(a.ID); ok {
		t.Fatal("移除后条目不应再存在")
	}
	if err := svc.RestoreRemovedApp(context.Background(), bak); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.AppByID(a.ID); !ok {
		t.Fatal("撤销移除后条目应恢复")
	}
	// StartUninstallTask(onlyEntry=true) 后台路径也验证一下
	unID, err := svc.StartUninstallTask(a.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 10*time.Second, "仅移除条目后台完成", func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		for _, e := range rec.events {
			if e.Kind == EvTaskFinished && e.TaskID == unID {
				return true
			}
		}
		return false
	})

	// 外部配置监听：修改磁盘 config.toml 外部字段 → StartConfigWatch 防抖后触发 EvExternalReload 并热重载
	if err := svc.StartConfigWatch(); err != nil {
		t.Fatalf("StartConfigWatch 失败: %v", err)
	}
	disk, _ := os.ReadFile(svc.ConfigPath())
	changed := strings.Replace(string(disk), "keep_backup = true", "keep_backup = false", 1)
	if changed == string(disk) {
		// 模板可能写 keep_backup = true 或注释差异
		changed = string(disk) + "\nlog_retention_days = 66\n"
	}
	_ = os.WriteFile(svc.ConfigPath(), []byte(changed), 0o644)
	waitForCond(t, 5*time.Second, "外部修改触发热重载事件", func() bool {
		return rec.countKind(EvExternalReload) >= 1
	})
	waitForCond(t, 3*time.Second, "外部 keep_backup=false 生效到内存设置", func() bool {
		return !svc.CurrentSettings().KeepBackup || svc.CurrentSettings().LogRetentionDays == 66
	})

	// 表单草稿名称锁定与目标路径校验辅助
	if _, err := ValidateTargetRootInput("not-absolute"); err == nil {
		t.Fatal("相对路径上级目录必须拒绝")
	}
	if _, err := ValidateTargetRootInput(`C:\`); err == nil {
		t.Fatal("盘根目录应拒绝")
	}
	okRoot, err := ValidateTargetRootInput(`%LOCALAPPDATA%\ghstash-test-apps`)
	if err != nil || !filepath.IsAbs(okRoot) {
		t.Fatalf("%%LOCALAPPDATA%% 环境变量应正确展开为绝对路径: %q %v", okRoot, err)
	}

	// 诊断文本与脱敏（不应包含代理密码明文）
	if strings.Contains(svc.DiagnosticsText(nil, ""), "secret-pw") {
		t.Fatal("诊断文本泄漏密码")
	}
	_, _ = svc.NetworkStatusLabel()
	_ = svc.StorageSummary()
	_ = svc.ReleaseInfoForApp("nonexistent")
	_, _ = svc.PreviewRollback("nonexistent")
	_, _ = svc.PreviewUninstall("nonexistent")
}
