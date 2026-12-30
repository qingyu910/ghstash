package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/extract"
	"github.com/qingyu910/ghstash/internal/secrets"
)

func TestFileLoggerDailyRotationRedactAndLineLimit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	fl := newFileLogger(dir, 30)
	defer fl.Close()
	curTime := time.Date(2026, 12, 30, 23, 59, 0, 0, time.Local)
	fl.nowFn = func() time.Time { return curTime }

	token := "ghp_supersecret123456"
	proxyPw := "ProxyP@ssw0rd99"
	fl.setSecrets(token, proxyPw)

	fl.LogApp("info", "启动 token="+token+" pw="+proxyPw+" proxy=http://alice:"+proxyPw+"@127.0.0.1:7890/?token=abc123&X-Amz-Signature=deadbeef")
	// 超长中文 + 换行测试：必须压成单行且 ≤ 2048 字节，UTF-8 完整
	longLine := strings.Repeat("中文日志内容含换行\n第二行 token="+token+" ", 200)
	fl.LogApp("error", longLine)

	// 跨天切换：推进到第二天，自动打开新的 app-2026-12-31.log
	curTime = curTime.Add(2 * time.Minute)
	fl.LogApp("warn", "新的一天")

	day1, err := os.ReadFile(filepath.Join(dir, "app-2026-12-30.log"))
	if err != nil {
		t.Fatal(err)
	}
	s1 := string(day1)
	if strings.Contains(s1, token) || strings.Contains(s1, proxyPw) || strings.Contains(s1, "abc123") || strings.Contains(s1, "deadbeef") {
		t.Fatalf("日志中残留明文密钥或签名参数:\n%s", s1)
	}
	if !strings.Contains(s1, "***TOKEN***") || !strings.Contains(s1, "***PASSWORD***") || !strings.Contains(s1, "token=***") || !strings.Contains(s1, "X-Amz-Signature=...") {
		t.Fatalf("脱敏替换标记缺失:\n%s", s1[:min(400, len(s1))])
	}
	lines := strings.Split(strings.TrimSpace(s1), "\n")
	if len(lines) != 2 {
		t.Fatalf("app 日志第 1 天应为 2 行（长文本含换行已压成一行），实际 %d 行", len(lines))
	}
	for i, ln := range lines {
		if len(ln) > 2048 {
			t.Fatalf("第 %d 行长度 %d 超过 2KB 上限", i+1, len(ln))
		}
		if !utf8.ValidString(ln) {
			t.Fatalf("第 %d 行截断破坏了 UTF-8 编码", i+1)
		}
	}
	// 写入日志不含调用方直接回车换行产生的伪造行

	day2, err := os.ReadFile(filepath.Join(dir, "app-2026-12-31.log"))
	if err != nil || !strings.Contains(string(day2), "[WARN] 新的一天") {
		t.Fatalf("跨天后未写入新的日期日志文件: %q err=%v", day2, err)
	}
	fl.Close()
	// Close 后再写应静默忽略，不 panic 不写文件
	fl.LogApp("info", "after close")
	fl.LogTask("t1", "after close")
	// 确认两个日期的文件均无句柄占用（带重试抵御 Defender/索引器瞬态扫描）
	for _, f := range []string{"app-2026-12-30.log", "app-2026-12-31.log"} {
		fp := filepath.Join(dir, f)
		var lastErr error
		for i := 0; i < 40; i++ {
			if lastErr = os.Rename(fp, fp+".ok"); lastErr == nil {
				_ = os.Rename(fp+".ok", fp)
				lastErr = nil
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if lastErr != nil {
			t.Fatalf("Close 后日志文件仍被占用: %s: %v", f, lastErr)
		}
	}
}

func TestFileLoggerRetentionAndActiveTaskSkip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	fl := newFileLogger(dir, 7) // 只保留 7 天
	fl.nowFn = func() time.Time { return now }

	mkOld := func(name string, ageDays int) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("old content"), 0o644); err != nil {
			t.Fatal(err)
		}
		ts := now.AddDate(0, 0, -ageDays)
		_ = os.Chtimes(p, ts, ts)
		return p
	}
	oldApp := mkOld("app-2026-12-10.log", 20)             // 过期，应删
	oldTask := mkOld("task-deadbeef-dead-beef-1.log", 20) // 过期，应删
	oldTaskBusy := mkOld("task-busytask.log", 20)         // 过期但正在写入，跳过
	freshApp := mkOld("app-2026-12-28.log", 2)            // 2 天前，保留
	freshTask := mkOld("task-freshtask.log", 1)           // 1 天前，保留
	otherFile := mkOld("notes.txt", 60)                   // 非日志文件，绝不动

	fl.LogTask("busytask", "正在写入的第一行")

	removed := fl.CleanExpired()
	if removed != 2 {
		t.Fatalf("首次清理应删除 2 个过期日志，实际 %d", removed)
	}
	for _, p := range []string{oldApp, oldTask} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("过期日志应被删除: %s", p)
		}
	}
	for _, p := range []string{oldTaskBusy, freshApp, freshTask, otherFile} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("应保留的文件不存在: %s (%v)", p, err)
		}
	}

	// 自动清理节流期内再次调用不重复扫描，但显式 CleanExpired 立即执行
	if n := fl.maybeCleanExpired(); n != 0 {
		t.Fatalf("30 分钟节流窗口内自动清理不应重复扫描，实际删了 %d", n)
	}

	// 任务结束后 CloseTaskLog 释放句柄，时间推进超过节流期后可清理该旧任务文件
	fl.CloseTaskLog("busytask")
	cur := now.Add(40 * time.Minute)
	// 把 busytask 文件 mtime 再回拨到 20 天前（刚才追加写刷新了 mtime）
	oldTs := now.AddDate(0, 0, -20)
	_ = os.Chtimes(filepath.Join(dir, "task-busytask.log"), oldTs, oldTs)
	fl.nowFn = func() time.Time { return cur }
	if n := fl.CleanExpired(); n != 1 {
		t.Fatalf("任务关闭后超期文件应可清理，实际删除 %d 个", n)
	}
	if _, err := os.Stat(filepath.Join(dir, "task-busytask.log")); !os.IsNotExist(err) {
		t.Fatal("已关闭任务的超期日志应被清理")
	}
	fl.Close()
}

func TestLoggingRunnerRecordsArgsTailAndRedactsThroughTaskLog(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	fl := newFileLogger(dir, 30)
	token := "ghp_abcdefghijklmnopqrstuv"
	fl.setSecrets(token, "")
	defer fl.Close()

	base := fakeExtractRunner{fn: func(ctx context.Context, opts extract.RunCmdOptions) (extract.RunCmdResult, error) {
		// 验证透传回调原样生效
		if opts.StdoutLine != nil {
			opts.StdoutLine("12%")
		}
		return extract.RunCmdResult{
			ExitCode:   2,
			StdoutTail: "line1\nDownloading with token=" + token + "\nline3\n",
			StderrTail: "Warning: http://user:pass123@proxy.local:8080 failed auth\n",
			OutputTail: "combined",
		}, nil
	}}

	var pctSeen int
	r := loggingRunner{base: base, log: func(line string) { fl.LogTask("run-test-1", line) }}
	res, err := r.Run(context.Background(), extract.RunCmdOptions{
		Exe: `D:\Tools\7z.exe`, Args: []string{"x", "-tNsis", `-oD:\tmp\out dir`, "pkg.exe"},
		StdoutLine: func(s string) { pctSeen++ },
	})
	_ = err
	if res.ExitCode != 2 || pctSeen != 1 {
		t.Fatalf("Runner 返回值与回调透传异常: rc=%d pct=%d", res.ExitCode, pctSeen)
	}
	fl.CloseTaskLog("run-test-1")

	b, rerr := os.ReadFile(filepath.Join(dir, "task-run-test-1.log"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	s := string(b)
	for _, want := range []string{"外部命令：", "7z.exe", "out dir\"", "rc=2", "status=exit_2", "stdout 尾部", "stderr 尾部", "***TOKEN***", "***@"} {
		if !strings.Contains(s, want) {
			t.Fatalf("任务日志缺少 %q:\n%s", want, s)
		}
	}
	for _, bad := range []string{token, "pass123"} {
		if strings.Contains(s, bad) {
			t.Fatalf("任务日志泄露敏感明文 %q:\n%s", bad, s)
		}
	}
	// 恶意 taskID 不得拼出目录外路径
	if n := safeTaskLogName(`..\..\evil`); strings.Contains(n, `\`) || strings.Contains(n, "/") || strings.Contains(n, "..") {
		t.Fatalf("taskID 清洗后仍含路径分隔符或 ..: %q", n)
	}
}

type fakeExtractRunner struct {
	fn func(ctx context.Context, opts extract.RunCmdOptions) (extract.RunCmdResult, error)
}

func (f fakeExtractRunner) Run(ctx context.Context, opts extract.RunCmdOptions) (extract.RunCmdResult, error) {
	return f.fn(ctx, opts)
}

func TestServiceLifecycleWritesLogsAndClosesHandlesOnShutdown(t *testing.T) {
	base := t.TempDir()
	dataDir := filepath.Join(base, "data")
	token := "ghp_servicelifecycle987654"
	sec := secrets.NewMemoryStore()
	if err := sec.Set(context.Background(), secrets.AccountGitHubToken, []byte(token)); err != nil {
		t.Fatal(err)
	}

	svc, err := NewService(dataDir, ServiceOptions{
		AppDir:  filepath.Join(base, "appdir"),
		Secrets: sec,
		ToolsExecFn: func(ctx context.Context, exe string, args []string, workDir string, timeout time.Duration) (string, string, int, error) {
			return "", "", 1, nil
		},
		OpenURLFn:   func(string) error { return nil },
		OpenDirFn:   func(string) error { return nil },
		LaunchExeFn: func(string, []string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := svc.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	// 预置一个 60 天前的旧 app 日志，修改保留天数为 30 天后重新 Initialize（新 Store 不可重入，改调 flog 方法模拟配置热更）或另建服务
	// 这里直接验证 LogRetentionDays 保存到设置后热更新 flog 保留天数：
	setForm := svc.LoadSettingsForm()
	setForm.LogRetentionDays = 15
	if _, err := svc.SaveSettingsForm(ctx, setForm, SettingsSaveOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := svc.flog.retentionDay; got != 15 {
		t.Fatalf("SaveSettingsForm 应同步热更新日志保留天数为 15，实际 %d", got)
	}

	// 任务日志写一行并立即关闭，验证 HistoryLog 可从落盘文件读回完整日志（包括超过 400 行内存上限的更早内容）
	svc.appendTaskLog("task-hist-123", "早期步骤：携带 token="+token+" 请求")
	for i := 0; i < 450; i++ {
		svc.appendTaskLog("task-hist-123", strings.Repeat("第"+strings.Repeat("x", i%50)+"行填充内容", 1))
	}
	svc.flog.CloseTaskLog("task-hist-123")
	// 清空内存缓冲模拟重启后内存丢失
	svc.progMu.Lock()
	delete(svc.logBufs, "task-hist-123")
	svc.progMu.Unlock()

	// 关闭前文件句柄处于打开状态（app 日志），Shutdown 后必须完全释放，Windows 下可重命名/删除
	svc.Shutdown(2 * time.Second)

	logsDir := svc.LogsDir()
	entries, rerr := os.ReadDir(logsDir)
	if rerr != nil || len(entries) == 0 {
		t.Fatalf("Shutdown 后 logs 目录应有日志文件: %v len=%d", rerr, len(entries))
	}
	hasApp, hasTask := false, false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "app-") && strings.HasSuffix(e.Name(), ".log") {
			hasApp = true
		}
		if e.Name() == "task-task-hist-123.log" {
			hasTask = true
		}
		// 重命名成功证明没有任何残留打开句柄（Windows 不允许重命名仍被打开的文件）
		full := filepath.Join(logsDir, e.Name())
		if rerr := os.Rename(full, full+".renamed"); rerr != nil {
			t.Fatalf("Shutdown 后日志文件句柄未释放（无法重命名）%s: %v", e.Name(), rerr)
		}
	}
	if !hasApp || !hasTask {
		t.Fatalf("应同时存在 app-*.log 与 task-*.log（hasApp=%v hasTask=%v）", hasApp, hasTask)
	}

	// 重启新 Service 实例读取同一 dataDir：HistoryLog 应从落盘 task 文件读到 450 行之前的“早期步骤”，且完整脱敏
	svc2, err := NewService(dataDir, ServiceOptions{
		AppDir: filepath.Join(base, "appdir"), Secrets: sec,
		ToolsExecFn: func(ctx context.Context, exe string, args []string, workDir string, timeout time.Duration) (string, string, int, error) {
			return "", "", 1, nil
		},
		OpenURLFn: func(string) error { return nil }, OpenDirFn: func(string) error { return nil }, LaunchExeFn: func(string, []string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc2.Shutdown(2 * time.Second)
	// 把重命名文件恢复原名以便 svc2 读取
	_ = os.Rename(filepath.Join(logsDir, "task-task-hist-123.log.renamed"), filepath.Join(logsDir, "task-task-hist-123.log"))
	// 修正 svc2 的 retention 不被 30 天默认值影响：直接调用 HistoryLog
	gotLog := svc2.HistoryLog(taskHistoryWithID("task-hist-123"))
	if !strings.Contains(gotLog, "早期步骤") {
		t.Fatalf("HistoryLog 应从落盘文件读到早期日志行（内存截断前的内容）: 长度=%d", len(gotLog))
	}
	if strings.Contains(gotLog, token) {
		t.Fatalf("HistoryLog 返回内容未脱敏 Token")
	}
}

func TestFileLoggerRealInstallWith7zLogsExternalCommands(t *testing.T) {
	// 用真实 7z 安装 zip：验证外部 7z 命令参数、退出码、目录改名步骤、带回与状态全部写入 task-<taskid>.log 与 app-*.log
	zipData := makeZipForLogTest(t, "Tool-1.0/", map[string]string{"Tool.exe": "MZ-fake-log-binary", "readme.txt": "hello"})
	frt := &fakeRoundTripper{assetBytes: map[string][]byte{}, rateLimit: 60, rateRem: 55, etag: `"etag-log1"`}
	frt.assetBytes["/files/tool-log.zip"] = zipData
	sum := sha256SumLog(zipData)
	frt.releases = []map[string]any{{
		"id": 1, "tag_name": "v1.0.0", "name": "v1.0.0", "draft": false, "prerelease": false,
		"published_at": "2026-12-01T08:00:00Z", "html_url": "https://github.com/acme/tool/releases/tag/v1.0.0",
		"body": "release body",
		"assets": []map[string]any{{
			"id": 901, "name": "tool-1.0.0-windows-amd64.zip", "size": len(zipData), "digest": "sha256:" + sum,
			"browser_download_url": "https://dl.test/files/tool-log.zip", "updated_at": "2026-12-01T08:05:00Z",
		}},
	}}

	base := t.TempDir()
	root := filepath.Join(base, "apps")
	svc, _ := NewService(filepath.Join(base, "data"), ServiceOptions{
		AppDir:      filepath.Join(base, "ghstash-self"),
		Secrets:     secrets.NewMemoryStore(),
		HTTPClient:  &http.Client{Transport: frt},
		OpenURLFn:   func(string) error { return nil },
		OpenDirFn:   func(string) error { return nil },
		LaunchExeFn: func(string, []string) error { return nil },
		RecycleFn:   func([]string) (bool, error) { return false, nil },
	})
	rec := &eventRecorder{}
	svc.SetCallbacks(ServiceCallbacks{OnDiscrete: rec.record})
	defer svc.Shutdown(5 * time.Second)
	if _, err := svc.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 15*time.Second, "7z 探测就绪", func() bool {
		for _, tv := range svc.ToolStatusViews() {
			if tv.ID == "7z" && tv.CheckedAtText != "" {
				return tv.Ready
			}
		}
		return false
	})

	form := svc.LoadSettingsForm()
	form.DefaultInstallRoot = root
	form.AutoCheckOnLaunch = false
	if _, err := svc.SaveSettingsForm(context.Background(), form, SettingsSaveOptions{}); err != nil {
		t.Fatal(err)
	}
	entry, err := svc.SaveAppForm(context.Background(), AppFormInput{Repo: "https://github.com/acme/tool", Name: "LogTool"}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}
	taskID, err := svc.StartInstallTask(entry.ID, "install")
	if err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 30*time.Second, "首次安装进入根目录等待", func() bool {
		_, ok := svc.WaitingSessionForApp(entry.ID)
		return ok
	})
	sess, _ := svc.SessionInfoForApp(entry.ID)
	children, err := svc.ListTreeChildren(sess.RootC, ".")
	if err != nil || len(children) == 0 {
		t.Fatalf("读取根目录子项失败: %v", err)
	}
	if !svc.ResolveWait(entry.ID, WaitDecision{Action: "confirm", SelectedRel: children[0].Rel}) {
		t.Fatal("ResolveWait 失败")
	}
	waitForCond(t, 30*time.Second, "安装完成", func() bool {
		ev, ok := rec.lastFinished()
		return ok && ev.TaskID == taskID
	})
	if fin, _ := rec.lastFinished(); fin.Level != "success" {
		t.Fatalf("安装失败: %+v", fin)
	}
	// 等待 unregisterTaskHandle 在 defer 中把句柄关闭（Complete 先于 unregisterTaskHandle，轮询确认文件可重命名）
	var taskLogPath string
	waitForCond(t, 5*time.Second, "任务日志句柄关闭", func() bool {
		taskLogPath = filepath.Join(svc.LogsDir(), safeTaskLogName(taskID))
		return os.Rename(taskLogPath, taskLogPath+".chk") == nil
	})
	_ = os.Rename(taskLogPath+".chk", taskLogPath)

	b, rerr := os.ReadFile(taskLogPath)
	if rerr != nil {
		t.Fatal(rerr)
	}
	txt := string(b)
	for _, want := range []string{"创建任务", "下载完成并校验通过", "外部命令：", "rc=0", "swap 步骤B", "安装成功：版本 v1.0.0"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("落盘任务日志缺少关键行 %q:\n%s", want, txt)
		}
	}
	appFiles, _ := filepath.Glob(filepath.Join(svc.LogsDir(), "app-*.log"))
	if len(appFiles) == 0 {
		t.Fatal("logs 目录下应生成 app-YYYY-MM-DD.log")
	}
	appData, _ := os.ReadFile(appFiles[0])
	if !strings.Contains(string(appData), "GhStash 启动初始化") || !strings.Contains(string(appData), "任务成功") {
		t.Fatalf("app 运行日志内容不完整:\n%s", string(appData))
	}
}

func taskHistoryWithID(taskID string) domain.HistoryEntry {
	return domain.HistoryEntry{TaskID: taskID}
}

func makeZipForLogTest(t *testing.T, top string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for rel, body := range files {
		w, err := zw.Create(top + rel)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, body)
	}
	_ = zw.Close()
	return buf.Bytes()
}

func sha256SumLog(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
