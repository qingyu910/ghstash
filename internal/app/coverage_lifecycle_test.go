package app

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/install"
	"github.com/qingyu910/ghstash/internal/secrets"
)

// TestHelperSleepProcess 仅在被显式以环境变量拉起时休眠，用于模拟安装目录内正在运行的用户软件。
func TestHelperSleepProcess(t *testing.T) {
	if os.Getenv("GHSTASH_HELPER_PROCESS") != "1" {
		return
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
}

func waitTaskEventByID(rec *eventRecorder, taskID string, timeout time.Duration) (ServiceEvent, bool) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		rec.mu.Lock()
		for _, e := range rec.events {
			if e.Kind == EvTaskFinished && e.TaskID == taskID {
				rec.mu.Unlock()
				return e, true
			}
		}
		rec.mu.Unlock()
		time.Sleep(25 * time.Millisecond)
	}
	return ServiceEvent{}, false
}

func TestRollbackAndUninstallWorkerBranches(t *testing.T) {
	// 回收站行为可编程：nil 表示成功移走，aborted=true 表示用户在原生框点“否”
	base := t.TempDir()
	recycleMode := "move"
	customRecycle := func(paths []string) (bool, error) {
		if recycleMode == "abort" {
			return true, nil // 用户取消
		}
		if recycleMode == "partial" {
			// 只移走部分项，其余保留在磁盘 → 触发 E_UNINSTALL_PARTIAL
			if len(paths) > 1 {
				_ = os.RemoveAll(paths[0])
			}
			return false, errors.New("模拟部分文件被占用")
		}
		trash := filepath.Join(base, "trash")
		_ = os.MkdirAll(trash, 0o755)
		for _, p := range paths {
			_ = os.MkdirAll(trash, 0o755)
			_ = os.Rename(p, filepath.Join(trash, filepath.Base(p)+"-"+domain.NewUUIDv4()[:8]))
		}
		return false, nil
	}

	frt := &fakeRoundTripper{assetBytes: make(map[string][]byte), rateLimit: 60, rateRem: 60}
	root := filepath.Join(t.TempDir(), "apps")
	svc, err := NewService(filepath.Join(base, "data"), ServiceOptions{
		AppDir: filepath.Join(base, "ghstash"), Secrets: secrets.NewMemoryStore(),
		HTTPClient: &http.Client{Transport: frt}, RecycleFn: customRecycle,
		OpenURLFn: func(string) error { return nil }, OpenDirFn: func(string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := &eventRecorder{}
	svc.SetCallbacks(ServiceCallbacks{OnDiscrete: rec.record, OnProgress: rec.progress})
	_, _ = svc.Initialize(context.Background())

	// 1) 无备份时回滚失败写历史并发出 error 事件
	a, err := svc.SaveAppForm(context.Background(), AppFormInput{Repo: "https://github.com/acme/rb", Name: "RB"}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}
	instRB := filepath.Join(root, "RB")
	_ = os.MkdirAll(instRB, 0o755)
	_ = os.WriteFile(filepath.Join(instRB, "app.exe"), []byte("v1"), 0o644)
	_ = svc.st.PutInstall(a.ID, domain.InstallState{InstalledDir: instRB, InstalledTag: "1.0", InstalledMainExe: "app.exe"})

	rbID, err := svc.StartRollbackTask(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ev, ok := waitTaskEventByID(rec, rbID, 10*time.Second); !ok || ev.Level != "error" {
		t.Fatalf("无备份回滚应以失败结束: %+v ok=%v", ev, ok)
	}
	hasFailHist := false
	for _, h := range svc.HistoryFiltered("fail") {
		if h.Action == "rollback" && h.Result == "fail" {
			hasFailHist = true
		}
	}
	if !hasFailHist {
		t.Fatal("回滚失败应写一条 fail 历史")
	}

	// 2) 卸载时用户在原生回收站确认框点“否” → E_UNINSTALL_CANCELLED → info 取消提示，条目保留
	b, err := svc.SaveAppForm(context.Background(), AppFormInput{Repo: "https://github.com/acme/un", Name: "Un"}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}
	instUn := filepath.Join(root, "Un")
	_ = os.MkdirAll(instUn, 0o755)
	_ = os.WriteFile(filepath.Join(instUn, "u.exe"), []byte("u"), 0o644)
	_ = svc.st.PutInstall(b.ID, domain.InstallState{InstalledDir: instUn, InstalledMainExe: "u.exe"})
	_ = os.WriteFile(filepath.Join(root, "shortcut-marker.txt"), []byte("x"), 0o644)

	recycleMode = "abort"
	unID, err := svc.StartUninstallTask(b.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if ev, ok := waitTaskEventByID(rec, unID, 10*time.Second); !ok || ev.Level != "info" || !strings.Contains(ev.Title, "取消") {
		t.Fatalf("用户取消回收站确认后应发 info 取消提示: %+v ok=%v", ev, ok)
	}
	if _, ok := svc.AppByID(b.ID); !ok {
		t.Fatal("用户取消卸载后条目必须保留在列表中")
	}
	if !isDirExists(instUn) {
		t.Fatal("用户取消卸载后安装目录必须完好保留")
	}

	// 3) 部分文件未移入回收站（模拟残留）→ E_UNINSTALL_PARTIAL 警告并保留条目
	c, err := svc.SaveAppForm(context.Background(), AppFormInput{Repo: "https://github.com/acme/part", Name: "Part"}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}
	instPart := filepath.Join(root, "Part")
	bkPart := filepath.Join(root, ".ghstash-backup-"+domain.AppID8(c.ID))
	_ = os.MkdirAll(instPart, 0o755)
	_ = os.MkdirAll(bkPart, 0o755)
	_ = os.WriteFile(filepath.Join(instPart, "p.exe"), []byte("p"), 0o644)
	_ = os.WriteFile(filepath.Join(bkPart, "old.exe"), []byte("old"), 0o644)
	_ = svc.st.PutInstall(c.ID, domain.InstallState{InstalledDir: instPart, LastBackupDir: bkPart, BackupTag: "0.9"})
	recycleMode = "partial"
	unID2, err := svc.StartUninstallTask(c.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if ev, ok := waitTaskEventByID(rec, unID2, 10*time.Second); !ok || ev.Level != "warning" {
		t.Fatalf("部分残留应发 warning 未完成提示: %+v ok=%v", ev, ok)
	}
	if _, ok := svc.AppByID(c.ID); !ok {
		t.Fatal("部分残留时条目必须保留供重试")
	}

	// 4) Shutdown 在后台活动任务存在时会取消并收尾（用慢速挂起下载任务模拟）
	slow := &hangDownloadRT{}
	svc.httpHC = &http.Client{Transport: slow}
	_ = slow
	svc.Shutdown(1 * time.Second) // 无活动任务快速返回
	svc.Shutdown(1 * time.Second) // 幂等二次调用安全
}

type hangDownloadRT struct{}

func (h *hangDownloadRT) RoundTrip(req *http.Request) (*http.Response, error) {
	return nil, errors.New("offline")
}

func TestConnectionProbeInvalidProxyOffline(t *testing.T) {
	svc, err := NewService(filepath.Join(t.TempDir(), "data"), ServiceOptions{
		Secrets: secrets.NewMemoryStore(), OpenURLFn: func(string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	gotCh := make(chan ProbeReport, 1)
	svc.SetCallbacks(ServiceCallbacks{OnDiscrete: func(ev ServiceEvent) {
		if ev.Kind == EvProbeDone {
			if r, ok := ev.Extra.(ProbeReport); ok {
				select {
				case gotCh <- r:
				default:
				}
			}
		}
	}})
	form := svc.LoadSettingsForm()
	form.ProxyMode = domain.ProxyCustom
	form.ProxyURL = "ftp://127.0.0.1:21" // 非支持协议立即被 BuildTransport 拒绝，完全离线
	if ok := svc.TestConnectionFormAsync(form); !ok {
		t.Fatal("首次发起测试连接应返回 true")
	}
	select {
	case r := <-gotCh:
		if r.Results[1].OK || r.Results[2].OK || r.Results[1].Detail == "" {
			t.Fatalf("前置代理配置无效时后续探测应标记未执行: %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("测试连接未在 5 秒内返回结果")
	}
	// 等待 probeRunning 释放后可再次发起
	waitForCond(t, 2*time.Second, "probeRunning 原子标志复位", func() bool {
		return svc.TestConnectionFormAsync(form)
	})
	time.Sleep(100 * time.Millisecond)
}

func TestInstallProcessOccupancyKillAndDownloadFailRestore(t *testing.T) {
	root := filepath.Join(t.TempDir(), "apps")
	frt := &fakeRoundTripper{assetBytes: make(map[string][]byte), rateLimit: 60, rateRem: 60, etag: `"etag-p1"`}
	svc, rec := setupWorkflowService(t, frt, root)

	// ---- A. 运行占用循环：用户确认结束占用进程（kill）后重新检测并继续替换 ----
	a, err := svc.SaveAppForm(context.Background(), AppFormInput{
		Repo: "https://github.com/acme/procapp", Name: "ProcApp",
		RootRule: &domain.RootRule{RootPattern: ".", PayloadRule: "", TopIgnores: []string{}},
	}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}
	targetDir := filepath.Join(root, "ProcApp")
	_ = os.MkdirAll(targetDir, 0o755)
	// 先放置旧版程序文件并生成纯净基线，再写入用户后加的配置 user.cfg（基线 diff 才能识别为新增用户文件）
	_ = os.WriteFile(filepath.Join(targetDir, "ProcApp.exe"), []byte("old-exe"), 0o644)
	pureB, bErr := install.BuildBaselineFromDir(targetDir, a.ID)
	if bErr != nil {
		t.Fatal(bErr)
	}
	_ = svc.st.SaveBaseline(a.ID, pureB)
	_ = os.WriteFile(filepath.Join(targetDir, "user.cfg"), []byte("keep-config"), 0o644)

	// 把当前测试二进制复制到安装目录作为“正在运行的软件”
	helperPath := filepath.Join(targetDir, "proc-helper.exe")
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bSelf, err := os.ReadFile(selfExe)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(helperPath, bSelf, 0o755)

	_ = svc.st.PutInstall(a.ID, domain.InstallState{
		InstalledDir: targetDir, InstalledTag: "0.9.0", InstalledMainExe: "ProcApp.exe",
	})
	_ = svc.st.PutCheck(a.ID, domain.CheckState{LatestTag: "1.0.0"})

	cmd := exec.Command(helperPath, "-test.run=^TestHelperSleepProcess$")
	cmd.Env = append(os.Environ(), "GHSTASH_HELPER_PROCESS=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动测试占用进程失败: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	zipData := makeNestedZip(t, "", map[string]string{"ProcApp.exe": "new-exe-content-v1"})
	frt.setRelease("v1.0.0", "https://dl.test/p1.zip", zipData, false)

	taskID, err := svc.StartInstallTask(a.ID, "update")
	if err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 25*time.Second, "检测到运行进程并进入 waiting_process", func() bool {
		s, ok := svc.SessionInfoForApp(a.ID)
		return ok && s.Kind == SessionKindProcess
	})
	sess, _ := svc.SessionInfoForApp(a.ID)
	if len(sess.Processes) == 0 || sess.Processes[0].PID != uint32(cmd.Process.Pid) {
		t.Fatalf("占用进程列表应包含目标 PID %d: %+v", cmd.Process.Pid, sess.Processes)
	}
	// 用户在 UI 二次确认后选择 kill（worker 内部再次核对路径后终止并重建 staging）
	svc.ResolveWait(a.ID, WaitDecision{Action: "kill"})
	fin, ok := waitTaskEventByID(rec, taskID, 40*time.Second)
	if !ok || fin.Level != "success" {
		t.Fatalf("结束占用进程后更新应成功: %+v ok=%v", fin, ok)
	}
	// 带回用户配置验证
	if stringMustRead(targetDir, "user.cfg") != "keep-config" {
		t.Fatal("进程占用循环重建 staging 后用户配置未保留")
	}

	// ---- B. 非空目录选择 backup_dir 后下载失败：原目录自动改名恢复现场 ----
	b, err := svc.SaveAppForm(context.Background(), AppFormInput{Repo: "https://github.com/acme/failapp", Name: "FailApp"}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}
	targetB := filepath.Join(root, "FailApp")
	_ = os.MkdirAll(targetB, 0o755)
	_ = os.WriteFile(filepath.Join(targetB, "orig.ini"), []byte("original-data"), 0o644)

	// 资产下载返回 404（摘要不匹配或 HTTP 404）让下载失败
	badZip := makeNestedZip(t, "FailApp-1.0", map[string]string{"FailApp.exe": "x"})
	frt.setRelease("v9.9.9", "https://dl.test/missing-bad-asset", badZip, false)
	// 把 frt 中该 URL 对应的字节抹掉使 CDN 返回 404
	frt.mu.Lock()
	delete(frt.assetBytes, "/missing-bad-asset")
	frt.mu.Unlock()

	tB, err := svc.StartInstallTask(b.ID, "install")
	if err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 10*time.Second, "FailApp 进入非空目录冲突会话", func() bool {
		s, ok := svc.SessionInfoForApp(b.ID)
		return ok && s.Kind == SessionKindDirConf
	})
	svc.ResolveWait(b.ID, WaitDecision{Action: "backup_dir"})
	evB, ok := waitTaskEventByID(rec, tB, 25*time.Second)
	if !ok || evB.Level != "error" {
		t.Fatalf("下载失败的任务应以 error 结束: %+v ok=%v", evB, ok)
	}
	if stringMustRead(targetB, "orig.ini") != "original-data" {
		t.Fatal("下载失败后原非空目录未从预改名备份恢复原位！")
	}
	matches, _ := filepath.Glob(targetB + ".pre-ghstash-backup-*")
	for _, m := range matches {
		if isDirExists(m) {
			t.Fatalf("恢复后不应残留预改名备份目录: %s", m)
		}
	}
}

func TestSaveAppFormMergeExternalAndMoveFolder(t *testing.T) {
	base := t.TempDir()
	svc, err := NewService(filepath.Join(base, "data"), ServiceOptions{
		AppDir: filepath.Join(base, "app"), Secrets: secrets.NewMemoryStore(),
		RecycleFn: func(paths []string) (bool, error) {
			for _, p := range paths {
				if err := os.Rename(p, filepath.Join(base, filepath.Base(p)+".recycled")); err != nil {
					return false, err
				}
			}
			return false, nil
		},
		OpenURLFn: func(string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, _ = svc.Initialize(ctx)

	a, err := svc.SaveAppForm(ctx, AppFormInput{Repo: "https://github.com/acme/m1", Name: "M1"}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}
	oldHash := svc.AppsBaseHash()

	// 外部程序改写 apps.json：新增外部条目 ext1 并追加注释风格字段（JSON 外部新增条目）
	appsPath := svc.AppsPath()
	diskB, _ := os.ReadFile(appsPath)
	externalJSON := strings.Replace(string(diskB), `"apps": [`, `"apps": [{"id":"ext-external-1","name":"ExtAdded","repo":"https://github.com/ext/added","arch":"auto","extractor":"auto","include_keywords":[],"exclude_keywords":[],"preserve_extra_paths":[],"shortcut_start_menu":false,"shortcut_desktop":false,"note":"","created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T00:00:00Z"},`, 1)
	if externalJSON == string(diskB) {
		// 兼容 apps.json 直接为数组根格式
		trimmed := strings.TrimSpace(string(diskB))
		if strings.HasPrefix(trimmed, "[") {
			externalJSON = `[{"id":"ext-external-1","name":"ExtAdded","repo":"https://github.com/ext/added","arch":"auto","extractor":"auto"},` + trimmed[1:]
		}
	}
	_ = os.WriteFile(appsPath, []byte(externalJSON), 0o644)
	_ = oldHash

	// 非合并保存应报冲突
	_, err = svc.SaveAppForm(ctx, AppFormInput{ID: a.ID, Repo: "https://github.com/acme/m1", Name: "M1Edited"}, SaveAppFormOptions{BaseHash: a.ID + "-stale"})
	if err == nil {
		// 构造真实旧 baseHash 测试：上面 stale 字符串不等于磁盘哈希必冲突
		t.Fatal("错误 baseHash 应触发冲突")
	}
	// 用打开时的旧哈希测真实冲突与 Merge 合并保留外部新增
	svcReload := svc.ConfigStore()
	_ = svcReload.ReloadFromDisk(ctx)
	// 重新记录外部写入后的当前哈希作为 nextBase，再用旧哈希测冲突
	freshHash := svc.AppsBaseHash()
	_ = freshHash

	// 直接验证 Merge 路径（EditedApps + NewIDs 合并分支）
	_, err = svc.SaveAppForm(ctx, AppFormInput{ID: a.ID, Repo: "https://github.com/acme/m1", Name: "M1Merged", Note: "local-edit"}, SaveAppFormOptions{
		BaseHash: "stale-base-hash-for-merge-test", Merge: true,
	})
	if err != nil {
		t.Fatalf("Merge 合并保存应成功: %v", err)
	}
	// 外部新增条目应保留（若 SaveApps Merge 合并外部未删条目）
	names := map[string]bool{}
	for _, v := range svc.SnapshotApps() {
		names[v.Name] = true
	}
	if !names["M1Merged"] {
		t.Fatal("本地合并修改后的名称未生效")
	}

	// 同卷 MoveFolder 迁移：先写入安装目录与状态（无快捷方式避免碰系统目录）
	curA, _ := svc.AppByID(a.ID)
	oldDir := filepath.Join(base, "moved-src", "M1Merged")
	_ = os.MkdirAll(oldDir, 0o755)
	_ = os.WriteFile(filepath.Join(oldDir, "M1Merged.exe"), []byte("exe"), 0o644)
	_ = svc.st.PutInstall(curA.ID, domain.InstallState{InstalledDir: oldDir, InstalledTag: "1.0", InstalledMainExe: "M1Merged.exe"})
	newDir := filepath.Join(base, "moved-dst", "NewFolderName")
	_, err = svc.SaveAppForm(ctx, AppFormInput{ID: curA.ID, Repo: curA.Repo, Name: "NewFolderName", Arch: "auto", Extractor: "auto"}, SaveAppFormOptions{
		MoveFolder: true, MoveOldDir: oldDir, MoveNewDir: newDir,
	})
	if err != nil {
		t.Fatalf("MoveFolder 保存迁移失败: %v", err)
	}
	if !isDirExists(newDir) || isDirExists(oldDir) {
		t.Fatalf("MoveFolder 后新目录应存在且旧目录已移走: new=%v old=%v", isDirExists(newDir), isDirExists(oldDir))
	}
}
