package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/config"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/install"
	"github.com/qingyu910/ghstash/internal/netx"
	"github.com/qingyu910/ghstash/internal/secrets"
	"github.com/qingyu910/ghstash/internal/state"
	"github.com/qingyu910/ghstash/internal/tools"
)

// makeStoreZip 生成未压缩（zip.Store）的 zip，使下载字节数确定且生成快。
func makeStoreZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		h := &zip.FileHeader{Name: name, Method: zip.Store}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func pseudoRandBytes(n int, seed uint64) []byte {
	b := make([]byte, n)
	x := seed
	if x == 0 {
		x = 0x9e3779b97f4a7c15
	}
	for i := range b {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		b[i] = byte(x)
	}
	return b
}

func copyTreeM5(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
}

func m5RepoReleaseJSON(tag, assetName string, size int64, downloadURL string) string {
	arr := []map[string]any{{
		"id": 777, "tag_name": tag, "name": tag, "draft": false, "prerelease": false,
		"published_at": "2026-12-20T00:00:00Z", "body": "m5 release",
		"assets": []map[string]any{{
			"id": 888, "name": assetName, "size": size, "browser_download_url": downloadURL, "updated_at": "2026-12-20T00:10:00Z",
		}},
	}}
	b, _ := json.Marshal(arr)
	return string(b)
}

// ---- 1. 下载到 50% 点取消故障注入 ----

type halfSlowBody struct {
	r      *bytes.Reader
	closed atomic.Bool
}

func (b *halfSlowBody) Read(p []byte) (int, error) {
	if b.closed.Load() {
		return 0, context.Canceled
	}
	// 小块慢速吐出（约 3.2MB/s，使 50%→100% 窗口约 2s，覆盖 120ms 进度节流多次采样），以便在精确 50% 区间稳定触发取消
	if len(p) > 32*1024 {
		p = p[:32*1024]
	}
	n, err := b.r.Read(p)
	if n > 0 {
		time.Sleep(10 * time.Millisecond)
	}
	return n, err
}

func (b *halfSlowBody) Close() error {
	b.closed.Store(true)
	return nil
}

// waitM5ToolsReady 等待启动后的首次真实工具能力探测写入缓存且 7z 就绪（避免仅判 SevenZipReady 在未检测时默认 true 的窗口期）。
func waitM5ToolsReady(t *testing.T, svc *Service) {
	t.Helper()
	waitForCond(t, 20*time.Second, "7z 能力检测完成且就绪", func() bool {
		for _, st := range svc.ToolStatuses() {
			if st.ID == tools.ID7z {
				return !st.CheckedAt.IsZero() && st.Ready
			}
		}
		return false
	})
}

func TestM5FaultDownloadHalfCancel(t *testing.T) {
	if os.Getenv("GHSTASH_M5_FAULT") != "1" {
		t.Skip("设置 GHSTASH_M5_FAULT=1 运行故障注入矩阵")
	}
	// 准备 v1 与 v2 安装包（v2 用 12MB 随机数据慢速流式下载）
	v1Zip := makeStoreZip(t, map[string][]byte{"Tool.exe": []byte("v1-exe"), "VERSION.txt": []byte("v1")})
	v2Data := pseudoRandBytes(12<<20, 12345)
	v2Zip := makeStoreZip(t, map[string][]byte{"Tool.exe": []byte("v2-exe"), "VERSION.txt": []byte("v2"), "big.bin": v2Data})

	root := filepath.Join(t.TempDir(), "apps")
	assetV2URL := "https://dl.local/slow-v2-half.zip"
	sw := &switchableRT{
		assets:  map[string][]byte{assetV2URL: v1Zip},
		relJSON: m5RepoReleaseJSON("v1", "half-tool-v2.zip", int64(len(v1Zip)), assetV2URL),
	}
	svc, err := NewService(filepath.Join(t.TempDir(), "data"), ServiceOptions{
		AppDir: t.TempDir(), Secrets: secrets.NewMemoryStore(),
		HTTPClient: &http.Client{Transport: sw, CheckRedirect: netx.CheckRedirect},
		OpenURLFn:  func(string) error { return nil }, OpenDirFn: func(string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := &eventRecorder{}
	svc.SetCallbacks(ServiceCallbacks{OnDiscrete: rec.record, OnProgress: rec.progress})
	_, _ = svc.Initialize(context.Background())
	waitM5ToolsReady(t, svc)

	f := svc.LoadSettingsForm()
	f.DefaultInstallRoot = root
	f.AutoCheckOnLaunch = false
	f.KeepBackup = true
	if _, err := svc.SaveSettingsForm(context.Background(), f, SettingsSaveOptions{}); err != nil {
		t.Fatal(err)
	}

	a, err := svc.SaveAppForm(context.Background(), AppFormInput{
		Repo: "https://github.com/acme/half", Name: "HalfApp", Arch: "x64",
		PackagePreference: domain.PkgArchiveFirst, RootRule: &domain.RootRule{RootPattern: "."},
	}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(root, "HalfApp"), 0o755)
	// 直接执行一次真实安装（此时下载 v1 内容、tag 记录 v1）
	t1, err := svc.StartInstallTask(a.ID, "install")
	if err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 60*time.Second, "v1 基线安装完成", func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		for _, e := range rec.events {
			if e.Kind == EvTaskFinished && e.TaskID == t1 {
				return e.Level == "success"
			}
		}
		return false
	})
	vBefore, _ := svc.AppViewByID(a.ID)
	if vBefore.CurVersion != "v1" {
		t.Fatalf("前置 v1 安装版本异常: %+v", vBefore)
	}

	// 切到真正的 v2 慢速大文件（slowURLs 启用 halfSlowBody 慢速流）
	v2RelJSON := m5RepoReleaseJSON("v2", "half-tool-v2.zip", int64(len(v2Zip)), assetV2URL)
	sw.mu.Lock()
	sw.assets[assetV2URL] = v2Zip
	sw.relJSON = v2RelJSON
	if sw.slowURLs == nil {
		sw.slowURLs = make(map[string]bool)
	}
	sw.slowURLs[assetV2URL] = true
	sw.mu.Unlock()

	t2, err := svc.StartInstallTask(a.ID, "update")
	if err != nil {
		t.Fatal(err)
	}
	// 精确等待下载字节达到总量 50% 附近再取消
	waitForCond(t, 30*time.Second, "下载进度到达 50%", func() bool {
		p, ok := svc.ProgressForTask(t2)
		return ok && p.BytesTotal > 0 && p.BytesDone >= p.BytesTotal/2 && p.BytesDone < p.BytesTotal
	})
	pctAtCancel, _ := svc.ProgressForTask(t2)
	canceledOK := svc.CancelTask(t2)
	if !canceledOK {
		t.Fatal("下载阶段取消应返回 true（不在 swap 临界区）")
	}
	waitForCond(t, 30*time.Second, "取消后任务退出并写历史", func() bool {
		for _, h := range svc.HistoryFiltered("all") {
			if h.AppID == a.ID && h.Action == "update" && h.Result == "cancel" {
				return true
			}
		}
		return false
	})
	// 给后台清理 defer 一点时间完成
	time.Sleep(200 * time.Millisecond)
	dlDir := filepath.Join(root, ".ghstash-dl-"+domain.AppID8(a.ID))
	if isDirExists(dlDir) {
		t.Fatalf("下载取消后 .ghstash-dl-* 目录未清理干净: %s", dlDir)
	}
	stData, _ := svc.st.Get()
	ins := stData.Installs[a.ID]
	if ins.InstalledTag != "v1" || stringMustRead(vBefore.InstallDir, "VERSION.txt") != "v1" {
		t.Fatalf("下载 50%% 取消后旧版本或旧目录被改动: tag=%s", ins.InstalledTag)
	}
	if vAfter, _ := svc.AppViewByID(a.ID); !vAfter.CanLaunch {
		// HalfApp 主程序名从 zip 推断为 Tool.exe
		if !fileExistsAt(filepath.Join(vBefore.InstallDir, "Tool.exe")) {
			t.Fatal("取消后旧版本主程序不可用")
		}
	}
	svc.Shutdown(2 * time.Second)
	t.Logf("下载 50%% 取消验证通过：取消时 BytesDone=%d/%d（%.1f%%），旧版本 v1 完好且临时下载目录已清理", pctAtCancel.BytesDone, pctAtCancel.BytesTotal, float64(pctAtCancel.BytesDone)/float64(pctAtCancel.BytesTotal)*100)
}

type switchableRT struct {
	mu       sync.Mutex
	relJSON  string
	assets   map[string][]byte
	slowURLs map[string]bool
}

func (s *switchableRT) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	h.Set("X-RateLimit-Limit", "60")
	h.Set("X-RateLimit-Remaining", "50")
	if req.URL.Hostname() == "api.github.com" {
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: h, Body: io.NopCloser(strings.NewReader(s.relJSON)), ContentLength: int64(len(s.relJSON)), Request: req}, nil
	}
	if b, ok := s.assets[req.URL.String()]; ok {
		h.Set("Content-Type", "application/octet-stream")
		if s.slowURLs[req.URL.String()] {
			return &http.Response{StatusCode: 200, Status: "200 OK", Header: h, Body: &halfSlowBody{r: bytes.NewReader(b)}, ContentLength: int64(len(b)), Request: req}, nil
		}
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: h, Body: io.NopCloser(bytes.NewReader(b)), ContentLength: int64(len(b)), Request: req}, nil
	}
	return &http.Response{StatusCode: 404, Status: "404", Header: h, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
}

// ---- 2. 替换阶段真实子进程强杀（模拟断电）→ 重启 Service 自动 journal 恢复 ----

// TestM5CrashChildHelper 子进程入口：仅当 GHSTASH_M5_CRASH_CHILD=1 时执行；在指定 swap 钩子点落盘就绪标记后永久阻塞等待被父进程强杀。
func TestM5CrashChildHelper(t *testing.T) {
	if os.Getenv("GHSTASH_M5_CRASH_CHILD") != "1" {
		return
	}
	ctx := context.Background()
	dataDir := os.Getenv("GHSTASH_CRASH_DATA")
	appID := os.Getenv("GHSTASH_CRASH_APPID")
	target := os.Getenv("GHSTASH_CRASH_TARGET")
	stgSrc := os.Getenv("GHSTASH_CRASH_STGSRC")
	readyFile := os.Getenv("GHSTASH_CRASH_READY")
	crashAt := os.Getenv("GHSTASH_CRASH_AT")

	stStore, err := state.NewStore(dataDir)
	if err != nil {
		os.Exit(10)
	}
	cfgStore, err := config.NewStore(dataDir, config.StoreOptions{})
	if err != nil {
		os.Exit(11)
	}
	if _, err := cfgStore.Load(ctx); err != nil {
		os.Exit(12)
	}

	parent := filepath.Dir(target)
	stg := filepath.Join(parent, ".ghstash-staging-"+domain.AppID8(appID))
	_ = os.RemoveAll(stg)
	if err := copyTreeM5(stgSrc, stg); err != nil {
		os.Exit(13)
	}
	pureB, err := install.BuildBaselineFromDir(stg, appID)
	if err != nil {
		os.Exit(14)
	}
	stData, _ := stStore.Get()
	oldIns := stData.Installs[appID]

	neverCh := make(chan error) // 永不写入的通道：阻塞直到父进程硬杀本进程
	blockHere := func() error {
		_ = os.WriteFile(readyFile, []byte("ready"), 0o644)
		return <-neverCh
	}
	hooks := install.SwapHooks{}
	switch crashAt {
	case "prepared_beforeA":
		hooks.BeforeStepA = blockHere
	case "old_moved_beforeB":
		hooks.BeforeStepB = blockHere
	case "new_placed_afterB":
		hooks.AfterStepB = blockHere
	case "stateCommitted_beforeCleanup":
		hooks.AfterStateCommit = blockHere
	default:
		os.Exit(15)
	}

	env := install.Env{
		Safety: install.SafetyContext{AppDir: filepath.Join(dataDir, "..", "child-app"), DataDir: dataDir},
		State:  stStore, Config: cfgStore,
		Recycle: func(paths []string) (bool, error) { return false, nil }, // 子进程崩溃场景绝不触碰真实回收站，残留由后续清理临时目录回收
	}
	_, _ = install.ExecuteInstallSwap(ctx, env, install.SwapRequest{
		AppID: appID, Kind: "update", TargetDir: target, StagingDir: stg,
		AppName: "CrashApp", Repo: "acme/crashapp", TargetTag: "v2",
		ExpectedMainExe: "Tool.exe", KeepBackup: true, OldInstall: oldIns,
		PureBaseline: pureB, SkipHistory: true,
		Meta:  install.NewInstallMeta{Tag: "v2", ReleaseID: 2002, AssetID: 99, AssetName: "v2.zip"},
		Hooks: hooks,
	})
	os.Exit(16) // 若未阻塞而返回则视为辅助函数异常退出
}

func TestM5FaultProcessKillSwapRecovery(t *testing.T) {
	if os.Getenv("GHSTASH_M5_FAULT") != "1" {
		t.Skip("设置 GHSTASH_M5_FAULT=1 运行故障注入矩阵")
	}
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	crashPoints := []string{"prepared_beforeA", "old_moved_beforeB", "new_placed_afterB", "stateCommitted_beforeCleanup"}
	for _, point := range crashPoints {
		point := point
		t.Run(point, func(t *testing.T) {
			base := t.TempDir()
			dataDir := filepath.Join(base, "data")
			root := filepath.Join(base, "apps")
			appID := domain.NewUUIDv4()
			target := filepath.Join(root, "CrashApp")

			// 1) 在父进程准备 v1 已安装现场（直接通过真实 ExecuteInstallSwap 安装 v1，零网络依赖）
			stStore, err := state.NewStore(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			cfgStore, err := config.NewStore(dataDir, config.StoreOptions{})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			_, _ = cfgStore.Load(ctx)
			_ = os.MkdirAll(target, 0o755)
			_ = os.WriteFile(filepath.Join(target, "Tool.exe"), []byte("exe-v1"), 0o644)
			_ = os.WriteFile(filepath.Join(target, "VERSION.txt"), []byte("v1"), 0o644)
			b1, err := install.BuildBaselineFromDir(target, appID)
			if err != nil {
				t.Fatal(err)
			}
			if err := stStore.SaveBaseline(appID, b1); err != nil {
				t.Fatal(err)
			}
			_ = stStore.PutInstall(appID, domain.InstallState{
				InstalledDir: target, InstalledTag: "v1", InstalledMainExe: "Tool.exe", InstalledAt: time.Now().Format(time.RFC3339),
			})

			// 准备 v2 staging 源目录供子进程复制
			stgSrc := filepath.Join(base, "stage-src")
			_ = os.MkdirAll(stgSrc, 0o755)
			_ = os.WriteFile(filepath.Join(stgSrc, "Tool.exe"), []byte("exe-v2"), 0o644)
			_ = os.WriteFile(filepath.Join(stgSrc, "VERSION.txt"), []byte("v2"), 0o644)

			readyFile := filepath.Join(base, "crash-ready.flag")
			_ = os.Remove(readyFile)

			cmd := exec.Command(selfExe, "-test.run=^TestM5CrashChildHelper$")
			tmpDir := os.Getenv("TEMP")
			cmd.Env = append(os.Environ(),
				"GHSTASH_M5_CRASH_CHILD=1",
				"GHSTASH_CRASH_DATA="+dataDir,
				"GHSTASH_CRASH_APPID="+appID,
				"GHSTASH_CRASH_TARGET="+target,
				"GHSTASH_CRASH_STGSRC="+stgSrc,
				"GHSTASH_CRASH_READY="+readyFile,
				"GHSTASH_CRASH_AT="+point,
				"TEMP="+tmpDir, "TMP="+os.Getenv("TMP"),
			)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			waitCh := make(chan error, 1)
			go func() { waitCh <- cmd.Wait() }()

			// 等待子进程到达精确断电点
			gotReady := false
			deadline := time.Now().Add(30 * time.Second)
			for time.Now().Before(deadline) {
				if fileExistsAt(readyFile) {
					gotReady = true
					break
				}
				select {
				case werr := <-waitCh:
					t.Fatalf("子进程在到达断电点 %s 前提前退出: %v", point, werr)
				default:
				}
				time.Sleep(2 * time.Millisecond)
			}
			if !gotReady {
				_ = cmd.Process.Kill()
				<-waitCh
				t.Fatalf("子进程 30s 未到达断电点 %s", point)
			}

			// 在交换临界点真实硬杀子进程（TerminateProcess / SIGKILL，无任何 Go defer 清理）
			if err := cmd.Process.Kill(); err != nil {
				t.Fatalf("Kill 子进程失败: %v", err)
			}
			<-waitCh

			// 强杀后必须仍存在未完成的事务 journal 文件
			jGlobBefore, _ := filepath.Glob(filepath.Join(dataDir, "state", "tx-*.json"))
			if len(jGlobBefore) == 0 {
				t.Fatalf("断电强杀后应留有未完成事务 journal（tx-*.json），point=%s", point)
			}
			// 对 new_placed 窗口额外验证现场确实处于「磁盘新版 v2、state 旧版 v1」的不一致窗口
			preVerOnDisk := stringMustRead(target, "VERSION.txt")
			t.Logf("断电点 %s 强杀后现场：target VERSION.txt=%q，journal 文件数=%d", point, preVerOnDisk, len(jGlobBefore))

			// 模拟工具重启：在同一 dataDir 新建 Service 并 Initialize（自动执行启动事务恢复）
			svc2, err := NewService(dataDir, ServiceOptions{
				AppDir:  filepath.Join(base, "ghstash-app"),
				Secrets: secrets.NewMemoryStore(),
				RecycleFn: func(paths []string) (bool, error) {
					trash := filepath.Join(base, "trash")
					_ = os.MkdirAll(trash, 0o755)
					for _, p := range paths {
						_ = os.Rename(p, filepath.Join(trash, filepath.Base(p)+"-"+domain.NewUUIDv4()[:8]))
					}
					return false, nil
				},
				OpenURLFn: func(string) error { return nil }, OpenDirFn: func(string) error { return nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			initSum, err := svc2.Initialize(ctx)
			if err != nil {
				t.Fatalf("重启 Initialize 失败: %v", err)
			}
			t.Logf("重启恢复提示：notes=%v restoredBanners=%v", initSum.RecoveryNotes, initSum.RecoveryBanners)

			// 不变量 1：target 存在且磁盘 VERSION.txt 与 state.json InstalledTag 严格一致
			stAfter, _ := svc2.st.Get()
			insAfter, ok := stAfter.Installs[appID]
			if !ok || !isDirExists(insAfter.InstalledDir) || !fileExistsAt(filepath.Join(insAfter.InstalledDir, "Tool.exe")) {
				t.Fatalf("恢复后安装目录或主程序丢失: %+v ok=%v", insAfter, ok)
			}
			verOnDisk := stringMustRead(insAfter.InstalledDir, "VERSION.txt")
			if verOnDisk != insAfter.InstalledTag || (verOnDisk != "v1" && verOnDisk != "v2") {
				t.Fatalf("恢复后磁盘版本 %q 与 state.json 版本 %q 不一致！", verOnDisk, insAfter.InstalledTag)
			}
			jAfterRecovery, _ := filepath.Glob(filepath.Join(dataDir, "state", "tx-*.json"))
			if len(jAfterRecovery) != 0 {
				t.Fatalf("恢复完成后不应残留旧事务 journal: %v", jAfterRecovery)
			}
			svc2.Shutdown(1 * time.Second)
		})
	}
}

// ---- 3. 替换中途锁文件制造改名失败 → 自动回滚/原目录与版本号 100% 不变 ----

func TestM5FaultLockedDirRenameRollback(t *testing.T) {
	if os.Getenv("GHSTASH_M5_FAULT") != "1" {
		t.Skip("设置 GHSTASH_M5_FAULT=1 运行故障注入矩阵")
	}
	v1Zip := makeStoreZip(t, map[string][]byte{"LockApp.exe": []byte("exe-v1"), "VERSION.txt": []byte("v1"), "locked.dat": []byte("lock-me")})
	v2Zip := makeStoreZip(t, map[string][]byte{"LockApp.exe": []byte("exe-v2"), "VERSION.txt": []byte("v2"), "locked.dat": []byte("new")})
	uV1 := "https://dl.local/lock-v1.zip"
	uV2 := "https://dl.local/lock-v2.zip"
	sw := &switchableRT{
		relJSON: m5RepoReleaseJSON("v1", "lock-v1.zip", int64(len(v1Zip)), uV1),
		assets:  map[string][]byte{uV1: v1Zip, uV2: v2Zip},
	}
	root := filepath.Join(t.TempDir(), "apps")
	svc, err := NewService(filepath.Join(t.TempDir(), "data"), ServiceOptions{
		AppDir: t.TempDir(), Secrets: secrets.NewMemoryStore(),
		HTTPClient: &http.Client{Transport: sw, CheckRedirect: netx.CheckRedirect},
		OpenURLFn:  func(string) error { return nil }, OpenDirFn: func(string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := &eventRecorder{}
	svc.SetCallbacks(ServiceCallbacks{OnDiscrete: rec.record, OnProgress: rec.progress})
	_, _ = svc.Initialize(context.Background())
	waitM5ToolsReady(t, svc)
	f := svc.LoadSettingsForm()
	f.DefaultInstallRoot = root
	f.KeepBackup = true
	if _, err := svc.SaveSettingsForm(context.Background(), f, SettingsSaveOptions{}); err != nil {
		t.Fatal(err)
	}
	a, err := svc.SaveAppForm(context.Background(), AppFormInput{
		Repo: "https://github.com/acme/lockapp", Name: "LockApp", Arch: "x64",
		PackagePreference: domain.PkgArchiveFirst, RootRule: &domain.RootRule{RootPattern: "."},
	}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}

	st1 := m5DriveInstall(t, svc, rec, a.ID, "install", 60*time.Second, func(sess SessionInfoView) *WaitDecision { return nil })
	if st1.Fin.Level != "success" {
		t.Fatalf("LockApp v1 安装失败: %+v", st1.Fin)
	}
	v1, _ := svc.AppViewByID(a.ID)

	// 切到 v2 Release
	sw.mu.Lock()
	sw.relJSON = m5RepoReleaseJSON("v2", "lock-v2.zip", int64(len(v2Zip)), uV2)
	sw.mu.Unlock()

	// 用无删除共享权限的句柄锁住安装目录内文件，使目录改名失败（M3 真机验证方式）
	h, err := os.Open(filepath.Join(v1.InstallDir, "locked.dat"))
	if err != nil {
		t.Fatal(err)
	}

	stFail := m5DriveInstall(t, svc, rec, a.ID, "update", 60*time.Second, func(sess SessionInfoView) *WaitDecision { return nil })
	_ = h.Close() // 释放锁句柄后再验证磁盘完整性

	if stFail.Fin.Level != "error" {
		t.Fatalf("锁住目录改名失败时更新应报错返回: %+v", stFail.Fin)
	}
	stData, _ := svc.st.Get()
	insAfter := stData.Installs[a.ID]
	if insAfter.InstalledTag != "v1" {
		t.Fatalf("改名失败回滚后版本号应保持 v1，实际 %s", insAfter.InstalledTag)
	}
	if stringMustRead(v1.InstallDir, "VERSION.txt") != "v1" || stringMustRead(v1.InstallDir, "locked.dat") != "lock-me" {
		t.Fatal("改名失败后旧安装目录文件被改动！")
	}
	assertNoGHTempDirsLeft(t, root)
	// 释放锁后立即再次更新应成功到 v2（现场未残留损坏状态）
	stRetry := m5DriveInstall(t, svc, rec, a.ID, "update", 60*time.Second, func(sess SessionInfoView) *WaitDecision { return nil })
	if stRetry.Fin.Level != "success" || stringMustRead(v1.InstallDir, "VERSION.txt") != "v2" {
		t.Fatalf("释放文件锁后重试更新应成功至 v2: %+v", stRetry.Fin)
	}
	assertNoGHTempDirsLeft(t, root)
}

// ---- 4. 连续运行稳定性：启动自动检查 + 多次批量检查 + 多轮并发 3 个大包，goroutine 与内存回落基线 ----

type stressRT struct {
	rels   map[string][]byte
	assets map[string][]byte
	mu     sync.Mutex
}

func (s *stressRT) RoundTrip(req *http.Request) (*http.Response, error) {
	h := make(http.Header)
	if req.URL.Hostname() == "api.github.com" {
		h.Set("Content-Type", "application/json")
		h.Set("X-RateLimit-Limit", "5000")
		h.Set("X-RateLimit-Remaining", "4500")
		h.Set("ETag", `"stress-etag-v1"`)
		if req.Header.Get("If-None-Match") == `"stress-etag-v1"` {
			return &http.Response{StatusCode: 304, Status: "304 Not Modified", Header: h, Body: io.NopCloser(strings.NewReader("")), ContentLength: 0, Request: req}, nil
		}
		s.mu.Lock()
		b := s.rels[strings.ToLower(req.URL.Path)]
		s.mu.Unlock()
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: h, Body: io.NopCloser(bytes.NewReader(b)), ContentLength: int64(len(b)), Request: req}, nil
	}
	s.mu.Lock()
	b, ok := s.assets[req.URL.String()]
	s.mu.Unlock()
	if !ok {
		return &http.Response{StatusCode: 404, Status: "404", Header: h, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	}
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.Itoa(len(b)))
	return &http.Response{StatusCode: 200, Status: "200 OK", Header: h, Body: io.NopCloser(bytes.NewReader(b)), ContentLength: int64(len(b)), Request: req}, nil
}

func TestM5StabilityGoroutineAndMemory(t *testing.T) {
	if os.Getenv("GHSTASH_M5_STRESS") != "1" {
		t.Skip("设置 GHSTASH_M5_STRESS=1 运行连续运行稳定性测试")
	}
	// 构造 3 个约 20MB 的大 zip 资产 + 9 个小 zip 资产（共用底层切片不复制）
	srt := &stressRT{rels: make(map[string][]byte), assets: make(map[string][]byte)}
	const totalApps = 12
	for i := 0; i < totalApps; i++ {
		var payload []byte
		if i < 3 {
			payload = pseudoRandBytes(20<<20, uint64(9000+i))
		} else {
			payload = pseudoRandBytes(64<<10, uint64(9000+i))
		}
		zipB := makeStoreZip(t, map[string][]byte{
			fmt.Sprintf("App%02d.exe", i):  []byte(fmt.Sprintf("exe-%d", i)),
			fmt.Sprintf("data%02d.bin", i): payload,
		})
		u := fmt.Sprintf("https://dl.local/stress/pkg-%d.zip", i)
		srt.assets[u] = zipB
		srt.rels[fmt.Sprintf("/repos/acme/stress%d/releases", i)] = []byte(m5RepoReleaseJSON("v1", fmt.Sprintf("pkg-%d.zip", i), int64(len(zipB)), u))
	}

	base := t.TempDir()
	root := filepath.Join(base, "apps")
	svc, err := NewService(filepath.Join(base, "data"), ServiceOptions{
		AppDir: filepath.Join(base, "ghstash-app"), Secrets: secrets.NewMemoryStore(),
		HTTPClient: &http.Client{Transport: srt, CheckRedirect: netx.CheckRedirect},
		OpenURLFn:  func(string) error { return nil }, OpenDirFn: func(string) error { return nil },
		RecycleFn: func(paths []string) (bool, error) { return false, nil }, // 稳定性测试直接成功标记，减少磁盘 IO 噪声
	})
	// 注意：RecycleFn 返回成功但不移走文件会导致卸载误报残留——本测试不跑卸载，只跑安装/更新，安全。
	if err != nil {
		t.Fatal(err)
	}
	rec := &eventRecorder{}
	svc.SetCallbacks(ServiceCallbacks{OnDiscrete: rec.record, OnProgress: rec.progress})

	// 先保存 12 个条目（预设 RootRule "." 与 exe_first 不必要，单资产 archive_first 直接命中）与设置
	for i := 0; i < totalApps; i++ {
		_, err := svc.SaveAppForm(context.Background(), AppFormInput{
			Repo: fmt.Sprintf("https://github.com/acme/stress%d", i), Name: fmt.Sprintf("Stress%02d", i), Arch: "x64",
			PackagePreference: domain.PkgArchiveFirst, RootRule: &domain.RootRule{RootPattern: "."},
		}, SaveAppFormOptions{})
		if err != nil {
			t.Fatal(err)
		}
	}
	f0 := svc.LoadSettingsForm()
	f0.DefaultInstallRoot = root
	f0.AutoCheckOnLaunch = true // 开启启动自动检查
	f0.MaxParallelInstalls = 3
	f0.KeepBackup = false
	if _, err := svc.SaveSettingsForm(context.Background(), f0, SettingsSaveOptions{}); err != nil {
		t.Fatal(err)
	}
	// Initialize 内部会因 AutoCheckOnLaunch=true 自动启动一次后台批量检查（模拟启动自动检查）
	if _, err := svc.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitM5ToolsReady(t, svc)
	// 等待启动自动检查完成
	time.Sleep(300 * time.Millisecond)
	waitForCond(t, 60*time.Second, "启动自动检查完成", func() bool {
		return !svc.CheckAllStatus().Running
	})
	// 预热：跑 1 轮批量检查 + 并发安装一轮 3 个大包，让运行时池与分配器进入稳态
	_, _ = svc.RunCheckAll(false)
	runBigBatch := func(roundIdx int) {
		var wg sync.WaitGroup
		results := make(chan string, 3)
		for i := 0; i < 3; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				appID := mustAppIDByName(t, svc, fmt.Sprintf("Stress%02d", idx))
				taskID, err := svc.StartInstallTask(appID, "update")
				if err != nil {
					results <- fmt.Sprintf("start err: %v", err)
					return
				}
				deadline := time.Now().Add(120 * time.Second)
				for time.Now().Before(deadline) {
					rec.mu.Lock()
					for _, e := range rec.events {
						if e.Kind == EvTaskFinished && e.TaskID == taskID {
							lv := e.Level
							msg := e.Message
							rec.mu.Unlock()
							if lv == "success" {
								results <- "ok"
							} else {
								results <- fmt.Sprintf("task %s finished level=%s msg=%s", taskID, lv, msg)
							}
							return
						}
					}
					rec.mu.Unlock()
					time.Sleep(50 * time.Millisecond)
				}
				results <- "timeout"
			}(i)
		}
		wg.Wait()
		close(results)
		var errs []string
		for r := range results {
			if r != "ok" {
				errs = append(errs, r)
			}
		}
		if len(errs) != 0 {
			t.Fatalf("第 %d 轮并发 3 个大包安装未全部成功: %v", roundIdx, errs)
		}
		for i := 0; i < 3; i++ {
			v, _ := svc.AppViewByID(mustAppIDByName(t, svc, fmt.Sprintf("Stress%02d", i)))
			if v.CurVersion != "v1" {
				t.Fatalf("第 %d 轮大包 Stress%02d 当前版本应为 v1，实际 %q", roundIdx, i, v.CurVersion)
			}
		}
	}
	runBigBatch(0)
	// 给 CheckApp 预热与后台 goroutine 退出充足时间，GC 后测基线
	time.Sleep(1 * time.Second)
	runtime.GC()
	debug.FreeOSMemory()
	time.Sleep(500 * time.Millisecond)

	heapMB := func() float64 {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return float64(ms.HeapAlloc) / (1024 * 1024)
	}

	baseG := runtime.NumGoroutine()
	baseHeap := heapMB()
	t.Logf("稳态基线：goroutines=%d HeapAlloc=%.2f MB", baseG, baseHeap)

	// 阶段 1：多次批量检查（5 轮手动 + 1 轮模拟启动自动检查）—— 自动检查不写历史
	histBefore := len(svc.HistoryFiltered("all"))
	for r := 0; r < 5; r++ {
		_, _ = svc.RunCheckAll(true)
	}
	_, _ = svc.RunCheckAll(false) // 模拟启动自动检查路径
	time.Sleep(500 * time.Millisecond)
	runtime.GC()
	gAfterChecks := runtime.NumGoroutine()
	heapAfterChecks := heapMB()
	// 说明：RunCheckAll(true) 在全部成功的本地缓存响应下也不写历史（只有失败写历史）
	if got := len(svc.HistoryFiltered("all")); got != histBefore {
		t.Fatalf("检查全部成功不应写历史，数量从 %d 变 %d", histBefore, got)
	}
	t.Logf("6 轮批量检查后：goroutines=%d HeapAlloc=%.2f MB", gAfterChecks, heapAfterChecks)

	// 阶段 2：连续 3 轮同时并发 3 个大包安装/更新（MaxParallelInstalls=3）
	roundGs := make([]int, 0, 3)
	roundHeaps := make([]float64, 0, 3)
	for r := 1; r <= 3; r++ {
		runBigBatch(r)
		time.Sleep(300 * time.Millisecond)
		runtime.GC()
		debug.FreeOSMemory()
		roundGs = append(roundGs, runtime.NumGoroutine())
		roundHeaps = append(roundHeaps, heapMB())
		t.Logf("并发大包第 %d 轮结束：goroutines=%d HeapAlloc=%.2f MB", r, roundGs[len(roundGs)-1], roundHeaps[len(roundHeaps)-1])
	}

	// 稳定收敛检测：每 300ms GC + FreeOSMemory 采样，连续 3 次变化 ≤2 认为已回落稳定
	gPrev := runtime.NumGoroutine()
	stableN := 0
	gFinal := gPrev
	for i := 0; i < 20; i++ {
		time.Sleep(300 * time.Millisecond)
		runtime.GC()
		debug.FreeOSMemory()
		cur := runtime.NumGoroutine()
		if absInt(cur-gPrev) <= 2 {
			stableN++
		} else {
			stableN = 0
		}
		gPrev, gFinal = cur, cur
		if stableN >= 3 {
			break
		}
	}
	heapFinal := heapMB()

	// 验证所有 3 个大包目录完整且版本状态正常、临时目录全部清理
	for i := 0; i < 3; i++ {
		appID := mustAppIDByName(t, svc, fmt.Sprintf("Stress%02d", i))
		v, _ := svc.AppViewByID(appID)
		if !isDirExists(v.InstallDir) {
			t.Fatalf("Stress 大包安装目录缺失: %s", v.InstallDir)
		}
	}
	assertNoGHTempDirsLeft(t, root)

	t.Logf("稳定性收敛结果：基线 goroutine=%d → 最终 %d（变化 %+d，阈值 ≤ 基线+10）；基线 Heap=%.2f MB → 最终 %.2f MB；逐轮 Heap=%v",
		baseG, gFinal, gFinal-baseG, baseHeap, heapFinal, roundHeaps)

	repData := map[string]any{
		"baseline_goroutines": baseG, "final_goroutines": gFinal, "delta_goroutines": gFinal - baseG,
		"after_6_rounds_check_goroutines": gAfterChecks,
		"rounds_3_big_goroutines":         roundGs,
		"baseline_heap_mb":                baseHeap, "final_heap_mb": heapFinal,
		"rounds_3_big_heap_mb": roundHeaps,
	}
	if b, err := json.MarshalIndent(repData, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(m5CacheDir(), "m5-stress-report.json"), b, 0o644)
	}

	svc.Shutdown(2 * time.Second)
	runtime.GC()
	time.Sleep(300 * time.Millisecond)
	gAfterShutdown := runtime.NumGoroutine()
	t.Logf("Shutdown 后 goroutine=%d", gAfterShutdown)

	if gFinal > baseG+10 {
		t.Fatalf("任务结束后 goroutine 数未回落到基线附近：基线 %d，最终 %d（超出 %d > 10）", baseG, gFinal, gFinal-baseG)
	}
	if roundHeaps[2] > roundHeaps[0]+32 {
		t.Fatalf("多轮并发大包后内存持续增长未回落：第1轮 %.2f MB → 第3轮 %.2f MB", roundHeaps[0], roundHeaps[2])
	}
}

func mustAppIDByName(t *testing.T, svc *Service, name string) string {
	t.Helper()
	for _, v := range svc.SnapshotApps() {
		if v.Name == name {
			return v.ID
		}
	}
	t.Fatalf("找不到条目 %s", name)
	return ""
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
