package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/secrets"
	"github.com/qingyu910/ghstash/internal/tools"
)

func TestDirectExeFullLifecycleWithout7z(t *testing.T) {
	// 读取当前测试可执行文件本体（真实 PE，内容非脚本假文件），验证直通绝不执行它、只原样复制字节
	selfPE, rerr := os.ReadFile(os.Args[0])
	if rerr != nil || len(selfPE) < 1024 {
		t.Fatalf("读取测试宿主 exe 失败: %v", rerr)
	}
	v2Bytes := append(append([]byte(nil), selfPE...), []byte("\n<!-- ghstash-direct-v2-marker -->\n")...)

	sumV1 := sha256.Sum256(selfPE)
	sumV2 := sha256.Sum256(v2Bytes)

	frt := &fakeRoundTripper{
		assetBytes: make(map[string][]byte),
		rateLimit:  60, rateRem: 58, etag: `"etag-dv1"`,
	}
	assetsFor := func(ver string, exeData []byte, sum [32]byte) []map[string]any {
		return []map[string]any{
			{"id": 11, "name": "greenapp-" + ver + "-windows-x64.zip", "size": 123, "browser_download_url": "https://dl.test/greenapp-" + ver + ".zip", "updated_at": "2026-12-01T08:05:00Z"},
			{"id": 12, "name": "greenapp-" + ver + "-windows-amd64.exe", "size": len(exeData), "digest": "sha256:" + hex.EncodeToString(sum[:]), "browser_download_url": "https://dl.test/greenapp-" + ver + ".exe", "updated_at": "2026-12-01T08:05:00Z"},
			{"id": 13, "name": "greenapp-" + ver + "-web-setup.exe", "size": 999, "browser_download_url": "https://dl.test/setup.exe", "updated_at": "2026-12-01T08:05:00Z"},
		}
	}
	frt.releases = []map[string]any{{
		"id": 1001, "tag_name": "v1.0.0", "name": "Release v1.0.0", "draft": false, "prerelease": false,
		"published_at": "2026-12-01T08:00:00Z", "html_url": "https://github.com/acme/greenapp/releases/tag/v1.0.0",
		"body": "## v1", "assets": assetsFor("v1.0.0", selfPE, sumV1),
	}}
	// 预置 CDN 字节
	frt.assetBytes["/greenapp-v1.0.0.exe"] = selfPE
	frt.assetBytes["/greenapp-v2.0.0.exe"] = v2Bytes

	base := t.TempDir()
	root := filepath.Join(base, "apps")
	var toolExecCalls atomic.Int32
	var launched []string
	rec := &eventRecorder{}

	svc, err := NewService(filepath.Join(base, "data"), ServiceOptions{
		AppDir:  filepath.Join(base, "ghstash-self"),
		Secrets: secrets.NewMemoryStore(),
		HTTPClient: &http.Client{
			Transport:     frt,
			CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse },
		},
		// 强制指定一个不存在的 7z 路径，并让 ExecFunc 模拟 7z 完全不可用
		ToolsExecFn: func(ctx context.Context, exe string, args []string, workDir string, timeout time.Duration) (string, string, int, error) {
			toolExecCalls.Add(1)
			return "", "7z unavailable (simulated missing 7z)", 1, fmt.Errorf("simulated missing 7z: %s", exe)
		},
		OpenURLFn: func(string) error { return nil },
		OpenDirFn: func(string) error { return nil },
		LaunchExeFn: func(exe string, args []string) error {
			launched = append(launched, exe)
			return nil
		},
		RecycleFn: func(paths []string) (bool, error) {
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
	svc.SetCallbacks(ServiceCallbacks{OnDiscrete: rec.record})
	ctx := context.Background()
	defer svc.Shutdown(5 * time.Second)
	if _, err := svc.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	// 手动刷新工具缓存，确认 7z 明确处于未就绪状态（而不是未探测默认 true）
	settingNow := svc.CurrentSettings()
	svc.tools.Refresh(ctx, tools.DiscoverOptions{Manual: domain.ToolPaths{SevenZip: filepath.Join(base, "nonexistent-7z.exe")}}, svc.toolsExec)
	_ = settingNow
	if svc.SevenZipReady() {
		t.Fatal("模拟缺 7z 环境下 SevenZipReady 应为 false")
	}

	form := svc.LoadSettingsForm()
	form.DefaultInstallRoot = root
	form.AutoCheckOnLaunch = false
	form.KeepBackup = true
	form.AutoCarryUserChanges = true
	form.MaxParallelInstalls = 1
	if _, err := svc.SaveSettingsForm(ctx, form, SettingsSaveOptions{}); err != nil {
		t.Fatal(err)
	}

	// 1. 表单只把解包器设为 none、包类型留空跟随全局 → BuildAppEntryFromForm 自动联动包类型为 exe_only
	entry, err := svc.SaveAppForm(ctx, AppFormInput{
		Repo: "https://github.com/acme/greenapp", Name: "GreenApp",
		Extractor:       domain.ExtractorNone, // PackagePreference 故意留空验证联动
		ShortcutDesktop: true,
	}, SaveAppFormOptions{})
	if err != nil {
		t.Fatalf("保存直通表单失败: %v", err)
	}
	if entry.PackagePreference != domain.PkgExeOnly || entry.Extractor != domain.ExtractorNone {
		t.Fatalf("保存后两字段应联动为直通: pref=%q ext=%q", entry.PackagePreference, entry.Extractor)
	}
	if entry.RootRule != nil {
		t.Fatalf("直通模式 RootRule 应为 nil: %+v", entry.RootRule)
	}

	// 2. 检查更新：应选中 .exe 而非 .zip / web-setup.exe
	if err := svc.CheckApp(ctx, entry.ID, false); err != nil {
		t.Fatalf("直通条目 CheckApp 失败: %v", err)
	}
	v, ok := svc.AppViewByID(entry.ID)
	if !ok || v.StatusKey != VSNotInstalled {
		t.Fatalf("检查完成应未安装: %+v", v)
	}
	if !strings.HasSuffix(v.SelectedAssetInfo, ")") && v.SelectedAssetInfo == "" {
		t.Fatalf("SelectedAssetInfo 不应为空: %+v", v)
	}
	stData, _ := svc.st.Get()
	chk := stData.Checks[entry.ID]
	if chk.SelectedAsset == nil || chk.SelectedAsset.Name != "greenapp-v1.0.0-windows-amd64.exe" {
		t.Fatalf("应选中单体 EXE 而非 zip/setup: %+v", chk.SelectedAsset)
	}
	// 即使 7z 不可用，安装主按钮必须可用
	v, _ = svc.AppViewByID(entry.ID)
	if !v.PrimaryEnabled || v.PrimaryAction != "install" {
		t.Fatalf("缺 7z 时直通条目安装按钮必须可用: enabled=%v tip=%q", v.PrimaryEnabled, v.PrimaryTip)
	}
	// 普通压缩包条目在同样缺 7z 下应禁用安装
	normApp := domain.AppEntry{ID: "norm", Name: "norm", Extractor: "auto"}
	normView := ComputeAppView(normApp, domain.InstallState{}, domain.CheckState{}, settingNow, nil, nil, false)
	if normView.PrimaryEnabled {
		t.Fatal("普通 auto 条目缺 7z 时安装按钮应禁用")
	}

	// 3. 执行首次安装：全程不得进入 waiting_root、不得调用解包进程、不得执行被安装软件
	execBefore := toolExecCalls.Load()
	taskID, err := svc.StartInstallTask(entry.ID, "install")
	if err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 25*time.Second, "直通首次安装完成", func() bool {
		ev, ok := rec.lastFinished()
		return ok && ev.TaskID == taskID
	})
	if fin, _ := rec.lastFinished(); fin.Level != "success" {
		t.Fatalf("直通首次安装应成功: %+v (log=%s)", fin, svc.TaskLogTail(taskID))
	}
	targetDir := filepath.Join(root, "GreenApp")
	exeDst := filepath.Join(targetDir, "GreenApp.exe")
	gotV1, rerr := os.ReadFile(exeDst)
	if rerr != nil || !bytes.Equal(gotV1, selfPE) {
		t.Fatalf("落地 GreenApp.exe 字节应与下载内容完全一致: err=%v len=%d want=%d", rerr, len(gotV1), len(selfPE))
	}
	if len(launched) != 0 {
		t.Fatalf("安装阶段绝不能执行被安装软件，launchExe 被调用: %v", launched)
	}
	savedAfter1, _ := svc.AppByID(entry.ID)
	if savedAfter1.RootRule != nil {
		t.Fatal("直通安装不应向 apps.json 写入 RootRule")
	}
	// 核对 dl/staging 临时目录已清理，同级 backup 存在（keep_backup=true 首装无旧版则可能没有，只查无 dl/staging 残留）
	if execAfter := toolExecCalls.Load(); execAfter != execBefore {
		t.Fatalf("直通安装全程不应调用任何外部解包工具进程，但 toolsExec 多调用了 %d 次", execAfter-execBefore)
	}
	if entries, _ := filepath.Glob(filepath.Join(root, ".ghstash-*")); len(entries) > 0 {
		for _, e := range entries {
			if strings.Contains(e, ".ghstash-dl-") || strings.Contains(e, ".ghstash-staging-") {
				t.Fatalf("临时目录未清理干净: %s", e)
			}
		}
	}

	// 4. 模拟用户在软件同目录新增配置 ini（非二进制）并修改，随后发布 v2.0.0 更新 → 应自动带回 ini、替换 exe、生成备份
	cfgPath := filepath.Join(targetDir, "settings.ini")
	if err := os.WriteFile(cfgPath, []byte("theme=night\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	frt.mu.Lock()
	frt.releases = []map[string]any{{
		"id": 1002, "tag_name": "v2.0.0", "name": "Release v2.0.0", "draft": false, "prerelease": false,
		"published_at": "2026-12-20T08:00:00Z", "html_url": "https://github.com/acme/greenapp/releases/tag/v2.0.0",
		"body": "## v2", "assets": assetsFor("v2.0.0", v2Bytes, sumV2),
	}}
	frt.etag = `"etag-dv2"`
	frt.mu.Unlock()

	taskUpd, err := svc.StartInstallTask(entry.ID, "update")
	if err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 25*time.Second, "直通更新完成", func() bool {
		ev, ok := rec.lastFinished()
		return ok && ev.TaskID == taskUpd
	})
	if fin, _ := rec.lastFinished(); fin.Level != "success" {
		t.Fatalf("直通更新应成功: %+v (log=%s)", fin, svc.TaskLogTail(taskUpd))
	}
	gotV2, rerr := os.ReadFile(exeDst)
	if rerr != nil || !bytes.Equal(gotV2, v2Bytes) {
		t.Fatalf("更新后 exe 应为 v2 字节: err=%v len=%d", rerr, len(gotV2))
	}
	cfgAfter, rerr := os.ReadFile(cfgPath)
	if rerr != nil || string(cfgAfter) != "theme=night\n" {
		t.Fatalf("直通更新应通过基线对比自动带回用户新增 settings.ini: %q err=%v", cfgAfter, rerr)
	}
	if len(launched) != 0 {
		t.Fatalf("更新阶段也绝不能自动执行软件: %v", launched)
	}
	// 手动点「启动」时才调用启动接口，且指向落地后的 GreenApp.exe
	if err := svc.LaunchApp(entry.ID); err != nil {
		t.Fatalf("启动直通软件失败: %v", err)
	}
	if len(launched) != 1 || filepath.Clean(launched[0]) != filepath.Clean(exeDst) {
		t.Fatalf("LaunchApp 应启动 %s，实际 %v", exeDst, launched)
	}

	// 5. 回滚到上一版本（目录+基线成对互换），不依赖 7z
	taskRB, err := svc.StartRollbackTask(entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 25*time.Second, "直通回滚任务终态事件", func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		for _, e := range rec.events {
			if e.Kind == EvTaskFinished && e.TaskID == taskRB {
				return true
			}
		}
		return false
	})
	stRBNow, _ := svc.st.Get()
	if stRBNow.Installs[entry.ID].InstalledTag != "v1.0.0" {
		t.Fatalf("回滚终态后版本应为 v1.0.0，实际 %s", stRBNow.Installs[entry.ID].InstalledTag)
	}
	rolledBytes, rerr := os.ReadFile(exeDst)
	if rerr != nil || !bytes.Equal(rolledBytes, selfPE) {
		t.Fatalf("回滚后 GreenApp.exe 应恢复为 v1 字节: err=%v", rerr)
	}

	// 6. MatchPreview 直通提示文案与无 EXE 文案
	pv, perr := svc.MatchPreview(ctx, MatchPreviewRequest{
		Repo: "https://github.com/acme/greenapp", Arch: "x64", PackagePreference: domain.PkgExeOnly,
	}, true)
	if perr != nil || !pv.OK || !strings.Contains(pv.Message, "单体直通") {
		t.Fatalf("直通 MatchPreview 应成功并带提示: %+v err=%v", pv, perr)
	}
	// 临时改为只有 zip 与 msi 的 Release：直通模式必须返回专属提示且绝不匹配压缩包
	frt.mu.Lock()
	frt.releases = []map[string]any{{
		"id": 1003, "tag_name": "v3.0.0", "name": "Release v3.0.0", "draft": false, "prerelease": false,
		"published_at": "2026-12-25T08:00:00Z", "html_url": "https://github.com/acme/greenapp/releases/tag/v3.0.0",
		"body": "## v3",
		"assets": []map[string]any{
			{"id": 31, "name": "greenapp-3.0.0-windows-amd64.zip", "size": 12345, "browser_download_url": "https://dl.test/g.zip", "updated_at": "2026-12-25T08:05:00Z"},
			{"id": 32, "name": "greenapp-3.0.0-x64.msi", "size": 23456, "browser_download_url": "https://dl.test/g.msi", "updated_at": "2026-12-25T08:05:00Z"},
		},
	}}
	frt.etag = `"etag-dv3-onlyzip"`
	frt.mu.Unlock()
	pvNoExe, _ := svc.MatchPreview(ctx, MatchPreviewRequest{
		Repo: "https://github.com/acme/greenapp", Arch: "x64", PackagePreference: domain.PkgExeOnly,
	}, true)
	if pvNoExe.OK || pvNoExe.SubReason != "exe_only_empty" || !strings.Contains(pvNoExe.Message, "已排除 ZIP/7z/MSI") {
		t.Fatalf("无 EXE 时应返回 exe_only_empty 专属提示: %+v", pvNoExe)
	}
	// CheckApp 对列表徽章/详情也应给出直通专属提示
	_ = svc.CheckApp(ctx, entry.ID, false)
	stZip, _ := svc.st.Get()
	if msg := stZip.Checks[entry.ID].CheckErrorMessage; !strings.Contains(msg, "单体 EXE 直通模式") {
		t.Fatalf("CheckApp 无 EXE 时详情错误消息应提示单体直通模式: %q", msg)
	}

	// 7. 从直通切回普通模式：PackagePreference 清回跟随全局、Extractor 回 auto；非法 LaunchFile 在保存时拦截
	backIn := AppFormFromEntry(savedAfter1)
	backIn.PackagePreference = ""
	backIn.Extractor = domain.ExtractorAuto
	backEntry, err := svc.SaveAppForm(ctx, backIn, SaveAppFormOptions{BaseHash: svc.AppsBaseHash()})
	if err != nil || backEntry.PackagePreference != "" || backEntry.Extractor != domain.ExtractorAuto || backEntry.EffectiveDirectExe() {
		t.Fatalf("从直通切回普通模式失败: %+v err=%v", backEntry, err)
	}
	badLF := AppFormFromEntry(backEntry)
	badLF.PackagePreference = domain.PkgExeOnly
	badLF.LaunchFile = `..\evil.exe`
	if _, err := svc.SaveAppForm(ctx, badLF, SaveAppFormOptions{BaseHash: svc.AppsBaseHash()}); err == nil {
		t.Fatal("直通模式 LaunchFile 含 .. 逃逸应拒绝保存")
	}
	badLF.LaunchFile = "tool.dll"
	if _, err := svc.SaveAppForm(ctx, badLF, SaveAppFormOptions{BaseHash: svc.AppsBaseHash()}); err == nil {
		t.Fatal("直通模式 LaunchFile 非 .exe 应拒绝保存")
	}

	// 8. 卸载直通软件（模拟移入回收站）：安装目录移除、apps.json 条目移除
	taskUn, err := svc.StartUninstallTask(entry.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	waitForCond(t, 25*time.Second, "直通卸载任务终态事件与任务回收", func() bool {
		rec.mu.Lock()
		found := false
		for _, e := range rec.events {
			if e.Kind == EvTaskFinished && e.TaskID == taskUn {
				found = true
				break
			}
		}
		rec.mu.Unlock()
		return found && len(svc.TaskSnapshots()) == 0
	})
	if isDirExists(targetDir) {
		t.Fatalf("卸载后安装目录应已移入回收站: %s", targetDir)
	}
	// 显式关闭所有后台句柄与监听器，保证 t.TempDir() 在 Windows 下清理目录时零并发写入
	svc.Shutdown(5 * time.Second)
}
