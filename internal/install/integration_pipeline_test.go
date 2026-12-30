package install

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/extract"
	"github.com/qingyu910/ghstash/internal/tools"
)

func makeSampleZip(t *testing.T, zipPath, outerDir, exeContent, iniContent string) {
	t.Helper()
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	files := map[string]string{
		outerDir + "/app.exe":            exeContent,
		outerDir + "/config/default.ini": iniContent,
		outerDir + "/readme.txt":         "demo sample " + iniContent,
	}
	for name, content := range files {
		fw, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write([]byte(content))
	}
	_ = w.Close()
	_ = f.Close()
}

func TestBackendExtractToInstallCarryAndRollbackEndToEnd(t *testing.T) {
	ctx := context.Background()
	// 真实 7z 检测（无 7z 的非 Windows 环境自动跳过，保证跨平台 go test 可编译运行）
	tpStatus := tools.DiscoverAndProbe(ctx, tools.DiscoverOptions{}, nil)
	tp := extract.ToolPathsFromStatuses(tpStatus)
	if !tp.SevenZipReady || tp.SevenZipExe == "" {
		t.Skip("当前环境未找到完整 7z，跳过真 7z 集成用例（纯 install 逻辑已由其他用例覆盖）")
	}

	env, _ := newTestInstallEnv(t)
	base := t.TempDir()
	appID := domain.NewUUIDv4()

	v1Zip := filepath.Join(base, "demo-v1.0.0.zip")
	v2Zip := filepath.Join(base, "demo-v2.0.0.zip")
	makeSampleZip(t, v1Zip, "DemoApp-v1.0.0", "exe-v1-binary", "mode=default-v1\n")
	makeSampleZip(t, v2Zip, "DemoApp-v2.0.0", "exe-v2-binary", "mode=default-v2\n")

	pipeline := extract.NewPipeline(extract.NewRealEngine(tp), tp)
	installRoot := filepath.Join(base, "Apps")
	target := filepath.Join(installRoot, "DemoApp")

	// ---- 1. 首次安装 v1（RootRule=nil 必进根确认；确认外层目录后 root_pattern 泛化为 DemoApp-*） ----
	r1, err := pipeline.Run(ctx, extract.Request{AppID: appID, PackagePath: v1Zip, AppName: "DemoApp", Arch: "x64", ExtractorLock: "auto"})
	if err != nil {
		t.Fatalf("v1 解包失败: %v", err)
	}
	defer func() { _ = extract.CleanupWorkDir(r1.WorkRoot) }()
	if r1.Kind != extract.OutcomeNeedRootConfirm || len(r1.SuggestedRel) == 0 {
		t.Fatalf("首次安装应进入根确认: %+v", r1)
	}
	selRel := r1.SuggestedRel
	if selRel == "." {
		selRel = "DemoApp-v1.0.0"
	}

	// 用 .ghstash-staging-<id8> 规范暂存目录名（install.ExecuteInstallSwap 强制校验）
	stg1 := filepath.Join(targetParent(target), ".ghstash-staging-"+domain.AppID8(appID))
	_ = os.MkdirAll(targetParent(target), 0o755)
	cr1, err := pipeline.ConfirmSelection(ctx, r1, selRel, r1.SuggestedIgnores, "", stg1)
	if err != nil {
		t.Fatalf("v1 确认映射失败: %v", err)
	}
	stg1Actual := cr1.StagingDir
	if filepath.Base(stg1Actual) != ".ghstash-staging-"+domain.AppID8(appID) {
		t.Fatalf("暂存目录名应为规范 .ghstash-staging-<id8>，got %s", stg1Actual)
	}

	pureV1, err := BuildBaselineFromDir(stg1Actual, appID)
	if err != nil {
		t.Fatal(err)
	}
	swap1, err := ExecuteInstallSwap(ctx, env, SwapRequest{
		AppID: appID, Kind: "install", TargetDir: target, StagingDir: stg1Actual,
		AppName: "DemoApp", TargetTag: "1.0.0", ExpectedMainExe: cr1.MainExe, LaunchFile: cr1.MainExe,
		KeepBackup: true, PureBaseline: pureV1, Meta: NewInstallMeta{Tag: "1.0.0", ReleaseID: 101, AssetName: "demo-v1.zip"},
	})
	if err != nil {
		t.Fatalf("v1 安装交换失败: %v", err)
	}
	if swap1.Inst.InstalledMainExe != "app.exe" {
		t.Fatalf("main_exe 推断应为 app.exe，got %q", swap1.Inst.InstalledMainExe)
	}
	if cr1.RootRule.RootPattern != "DemoApp-*" {
		t.Fatalf("外层版本目录应泛化为 DemoApp-*，got %q", cr1.RootRule.RootPattern)
	}
	if b, _ := os.ReadFile(filepath.Join(target, "app.exe")); string(b) != "exe-v1-binary" {
		t.Fatal("v1 安装后 target 下应直接是 app.exe（无外层版本壳）")
	}

	// ---- 2. 用户修改 config/default.ini 并新增 notes.json，随后更新到 v2 ----
	mkF(t, filepath.Join(target, "config", "default.ini"), "mode=MY-CUSTOM-USER-CONFIG\n")
	mkF(t, filepath.Join(target, "user-notes.json"), `{"note":"my note"}`)

	r2, err := pipeline.Run(ctx, extract.Request{
		AppID: appID, PackagePath: v2Zip, AppName: "DemoApp", Arch: "x64",
		ExtractorLock: "auto", RootRule: cr1.RootRule,
	})
	if err != nil || r2.Kind != extract.OutcomeAutoMapped {
		t.Fatalf("v2 更新携带已保存 RootRule 应自动映射不弹窗: kind=%v err=%v reason=%s", r2.Kind, err, r2.NeedRootReason)
	}
	defer func() { _ = extract.CleanupWorkDir(r2.WorkRoot) }()

	// 在 target 同级准备干净 staging（目标父目录下的 .ghstash-staging-<id8>，不能放在 target 内部！）
	stg2 := filepath.Join(targetParent(target), ".ghstash-staging-"+domain.AppID8(appID))
	// 用 Pipeline.ConfirmSelection 把自动复用结果映射到 staging（同样做目录与内容校验）
	cr2, err := pipeline.ConfirmSelection(ctx, r2, r2.SelectedRel, r2.TopIgnores, "", stg2)
	if err != nil {
		t.Fatalf("v2 自动复用结果映射到 staging 失败: %v", err)
	}

	// 在带回之前先取纯净基线
	pureV2, err := BuildBaselineFromDir(cr2.StagingDir, appID)
	if err != nil {
		t.Fatal(err)
	}
	// 计算用户改动带回（读旧纯净基线 LoadBaseline）
	oldBase, _ := env.State.LoadBaseline(appID)
	plan, err := ComputeCarryPlan(target, oldBase, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	copiedList, err := CopyCarriedFilesToStaging(ctx, target, cr2.StagingDir, plan.Selected)
	if err != nil {
		t.Fatalf("带回复制失败: %v", err)
	}
	if len(copiedList) == 0 {
		t.Fatal("用户修改过的 default.ini 与新增 notes.json 应被识别带回")
	}

	swap2, err := ExecuteInstallSwap(ctx, env, SwapRequest{
		AppID: appID, Kind: "update", TargetDir: target, StagingDir: cr2.StagingDir,
		AppName: "DemoApp", TargetTag: "2.0.0", ExpectedMainExe: cr2.MainExe, LaunchFile: cr2.MainExe,
		KeepBackup: true, OldInstall: swap1.Inst, PureBaseline: pureV2, CarriedFiles: copiedList,
		Meta: NewInstallMeta{Tag: "2.0.0", ReleaseID: 202, AssetName: "demo-v2.zip"},
	})
	if err != nil || swap2.Inst.InstalledTag != "2.0.0" {
		t.Fatalf("v2 更新交换失败: %+v err=%v", swap2, err)
	}
	// 验证：主程序是新版、用户配置被带回、新增文件被带回
	if b, _ := os.ReadFile(filepath.Join(target, "app.exe")); string(b) != "exe-v2-binary" {
		t.Fatal("更新后 app.exe 应为 v2 新版二进制")
	}
	if b, _ := os.ReadFile(filepath.Join(target, "config", "default.ini")); string(b) != "mode=MY-CUSTOM-USER-CONFIG\n" {
		t.Fatalf("更新后用户改过的配置未被带回: %q", b)
	}
	if !fileExistsNonDirLocal(filepath.Join(target, "user-notes.json")) {
		t.Fatal("更新后用户新增的 notes.json 应被带回保留")
	}
	// 磁盘基线仍是纯净 v2 基线（default.ini 大小 = len("mode=default-v2\n") 而非用户版大小）
	savedPure, _ := env.State.LoadBaseline(appID)
	for _, f := range savedPure.Files {
		if f.P == "config/default.ini" && f.S == int64(len("mode=MY-CUSTOM-USER-CONFIG\n")) {
			t.Fatal("保存的基线被用户带回内容污染了！")
		}
	}

	// ---- 3. 手动回滚到上一版本：回到 v1 二进制与 v1 配置（回滚只恢复安装目录备份本身内容） ----
	rb, err := ExecuteRollback(ctx, env, appID, "DemoApp", true)
	if err != nil {
		t.Fatalf("回滚失败: %v", err)
	}
	if rb.ToTag != "1.0.0" {
		t.Fatalf("回滚目标 tag 应为 1.0.0，got %s", rb.ToTag)
	}
	if b, _ := os.ReadFile(filepath.Join(target, "app.exe")); string(b) != "exe-v1-binary" {
		t.Fatalf("回滚后 app.exe 应恢复为 v1 二进制，got %q", b)
	}
}

func targetParent(p string) string { return filepath.Dir(p) }
