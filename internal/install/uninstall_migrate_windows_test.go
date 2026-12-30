//go:build windows

package install

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/config"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/state"
	"github.com/qingyu910/ghstash/internal/win32"
)

// newRepoEnv 建立同时带真实 config.Store 与真实 state.Store 的完整隔离环境（不碰用户真实 AppData/Desktop/StartMenu）。
func newRepoEnv(t *testing.T) (Env, *config.Store, *state.Store, domain.AppEntry, string) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "tool-data")
	cfgStore, err := config.NewStore(dataDir, config.StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfgStore.Load(ctx); err != nil {
		t.Fatal(err)
	}
	stStore, err := state.NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = stStore.Load()

	fakeAppDir := filepath.Join(root, "tool-bin")
	mkF(t, filepath.Join(fakeAppDir, "ghstash.exe"), "tool-binary")
	sc := SafetyContext{AppDir: fakeAppDir, DataDir: dataDir}

	shortcutRoot := filepath.Join(root, "shortcuts-sandbox")
	dirs := ShortcutDirs{StartMenu: filepath.Join(shortcutRoot, "StartMenuPrograms"), Desktop: filepath.Join(shortcutRoot, "Desktop")}
	_ = os.MkdirAll(dirs.StartMenu, 0o755)
	_ = os.MkdirAll(dirs.Desktop, 0o755)

	app := domain.AppEntry{
		ID: domain.NewUUIDv4(), Name: "MyTool", Repo: "https://github.com/o/my-tool",
		Arch: domain.ArchAuto, Extractor: domain.ExtractorAuto,
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	env := Env{
		Safety: sc, State: stStore, Config: cfgStore,
		Recycle: win32.RecyclePaths, Shortcuts: dirs,
	}
	return env, cfgStore, stStore, app, root
}

func seedInstalledWithShortcuts(t *testing.T, env Env, cfg *config.Store, st *state.Store, app domain.AppEntry, base string) (domain.AppEntry, string) {
	t.Helper()
	ctx := context.Background()
	target := filepath.Join(base, "installed", app.Name)
	backup := filepath.Join(base, "installed", ".ghstash-backup-"+domain.AppID8(app.ID))
	mkF(t, filepath.Join(target, "mytool.exe"), "exe-v1")
	mkF(t, filepath.Join(target, "user-config.json"), `{"user":"keep-outside"}`)
	mkF(t, filepath.Join(backup, "mytool.exe"), "exe-v0")

	// 用户配置目录在 AppData 模拟目录中（卸载绝不能碰它）
	userAppData := filepath.Join(base, "fake-AppData", app.Name, "settings.json")
	mkF(t, userAppData, `{"account":"user-login"}`)

	// 创建两个真实 .lnk 并记录 managed_shortcuts
	lnkSM, _ := ShortcutPath("start_menu", app.Name, env.Shortcuts)
	lnkDesk, _ := ShortcutPath("desktop", app.Name, env.Shortcuts)
	exeAbs := filepath.Join(target, "mytool.exe")
	if err := win32.CreateShortcut(win32.ShortcutSpec{LinkPath: lnkSM, Target: exeAbs, WorkingDir: target, Description: "ghstash managed"}); err != nil {
		t.Fatalf("创建开始菜单测试快捷方式失败: %v", err)
	}
	if err := win32.CreateShortcut(win32.ShortcutSpec{LinkPath: lnkDesk, Target: exeAbs, WorkingDir: target, Description: "ghstash managed"}); err != nil {
		t.Fatalf("创建桌面测试快捷方式失败: %v", err)
	}

	app.ShortcutStartMenu = true
	app.ShortcutDesktop = true
	app.InstallRootOverride = filepath.Join(base, "installed")
	now := time.Now().Format(time.RFC3339)
	app.UpdatedAt = now
	if _, err := cfg.SaveApps(ctx, []domain.AppEntry{app}, cfg.AppsBaseHash(), config.SaveAppsOptions{}); err != nil {
		t.Fatal(err)
	}
	ins := domain.InstallState{
		InstalledDir: target, InstalledTag: "1.0.0", InstalledMainExe: "mytool.exe",
		LastBackupDir: backup, BackupTag: "0.9.0", ManagedShortcuts: []string{lnkSM, lnkDesk},
	}
	if err := st.PutInstall(app.ID, ins); err != nil {
		t.Fatal(err)
	}
	if err := st.PutCheck(app.ID, domain.CheckState{LatestTag: "1.1.0", CheckState: domain.StUpdateAvailable}); err != nil {
		t.Fatal(err)
	}
	_ = st.SaveBaseline(app.ID, domain.Baseline{Files: []domain.BaselineFileInfo{{P: "mytool.exe", S: 6, M: 1}}})
	_ = st.SaveBackupBaseline(app.ID, domain.Baseline{Files: []domain.BaselineFileInfo{{P: "mytool.exe", S: 6, M: 0}}})
	_, _, _ = st.SaveReleaseBody(app.ID, "release notes cache")
	return app, userAppData
}

func TestUninstallWhitelistHardStopsNothingDeleted(t *testing.T) {
	ctx := context.Background()
	env, cfg, st, app, base := newRepoEnv(t)
	app, _ = seedInstalledWithShortcuts(t, env, cfg, st, app, base)
	stData, _ := st.Load()
	ins := stData.Installs[app.ID]
	otherApps := cfg.Apps()

	// 1) installed_dir 篡改为盘符根目录 -> 硬中止
	badIns := ins
	badIns.InstalledDir = volumeRootOf(base)
	_, err := ValidateUninstallSafety(badIns, app.ID, nil, env.Safety, env.Shortcuts)
	if err == nil {
		t.Fatal("installed_dir 为盘符根目录时必须拒绝卸载")
	}

	// 2) 备份路径被篡改为非精确 .ghstash-backup-<id8> 的同级目录 -> 硬中止且文件不删
	evilBackup := filepath.Join(filepath.Dir(ins.InstalledDir), "not-ghstash-backup")
	mkF(t, filepath.Join(evilBackup, "important.txt"), "do-not-delete")
	badBakIns := ins
	badBakIns.LastBackupDir = evilBackup
	_, err = UninstallRecycle(ctx, envWithIns(env, st, app.ID, badBakIns), app, otherApps)
	if err == nil || domain.AsAppError(err, "", "").Code != domain.ErrPermissionDenied {
		t.Fatalf("篡改备份路径应硬中止并报权限错误: %v", err)
	}
	if !fileExistsNonDirLocal(filepath.Join(evilBackup, "important.txt")) {
		t.Fatal("非法备份目录中的文件被删除了！")
	}

	// 3) managed_shortcuts 含不在白名单目录下的 .lnk -> 硬中止且不删
	outsideLnk := filepath.Join(t.TempDir(), "outside.lnk")
	mkF(t, outsideLnk, "fake-lnk")
	badLnkIns := ins
	badLnkIns.ManagedShortcuts = append(append([]string(nil), ins.ManagedShortcuts...), outsideLnk)
	_, err = ValidateUninstallSafety(badLnkIns, app.ID, nil, env.Safety, env.Shortcuts)
	if err == nil || !fileExistsNonDirLocal(outsideLnk) {
		t.Fatalf("越出白名单目录的快捷方式必须拒绝卸载: %v", err)
	}

	// 4) 安装目录是另一个软件安装目录的父目录（共享目录） -> 拒绝
	otherChildDir := filepath.Join(ins.InstalledDir, "other-app-sub")
	_, err = ValidateUninstallSafety(ins, app.ID, []string{otherChildDir}, env.Safety, env.Shortcuts)
	if err == nil {
		t.Fatal("与其他条目目录存在父子包含关系时必须拒绝卸载")
	}
}

func envWithIns(env Env, st *state.Store, appID string, ins domain.InstallState) Env {
	_ = st.PutInstall(appID, ins)
	return env
}

func TestUninstallUserCancelAndPartialRemainderKeepEntry(t *testing.T) {
	ctx := context.Background()
	env, cfg, st, app, base := newRepoEnv(t)
	app, _ = seedInstalledWithShortcuts(t, env, cfg, st, app, base)
	stData, _ := st.Load()
	target := stData.Installs[app.ID].InstalledDir

	// 1) 模拟用户在 Windows 原生“过大无法放入回收站是否永久删除”对话框点了“否”（aborted=true）：
	envCancel := env
	envCancel.Recycle = func(paths []string) (bool, error) {
		return true, win32.ErrUserCancelled
	}
	_, err := UninstallRecycle(ctx, envCancel, app, cfg.Apps())
	if domain.AsAppError(err, "", "").Code != domain.ErrUninstallCancelled {
		t.Fatalf("用户取消回收站操作应返回 E_UNINSTALL_CANCELLED，got %v", err)
	}
	if len(cfg.Apps()) != 1 || !isExistingDir(target) {
		t.Fatal("用户取消卸载后 apps.json 条目或磁盘目录被删除了！")
	}

	// 2) 模拟部分文件被锁定：快捷方式移走了但安装目录还在磁盘上 -> 报 E_UNINSTALL_PARTIAL 并保留条目
	envPartial := env
	envPartial.Recycle = func(paths []string) (bool, error) {
		// 只“移走” .lnk（删除测试临时快捷方式），不碰目录
		for _, p := range paths {
			if strings.HasSuffix(strings.ToLower(p), ".lnk") {
				_ = os.Remove(p)
			}
		}
		return false, nil
	}
	_, err = UninstallRecycle(ctx, envPartial, app, cfg.Apps())
	if domain.AsAppError(err, "", "").Code != domain.ErrUninstallPartial {
		t.Fatalf("部分残留应返回 E_UNINSTALL_PARTIAL，got %v", err)
	}
	if len(cfg.Apps()) != 1 || !isExistingDir(target) {
		t.Fatal("部分残留时必须保留 apps.json 条目和未删目录供用户重试")
	}
}

func TestUninstallRealWindowsRecycleBinAndRemoveEntryOnly(t *testing.T) {
	ctx := context.Background()

	// 1) 真实 Windows 回收站卸载（win32.RecyclePaths 把临时安装目录移入系统真实回收站）
	env, cfg, st, app, base := newRepoEnv(t)
	app, userAppData := seedInstalledWithShortcuts(t, env, cfg, st, app, base)
	res, err := UninstallRecycle(ctx, env, app, cfg.Apps())
	if err != nil {
		t.Fatalf("真实回收站卸载失败: %v", err)
	}
	if !res.EntryRemoved || len(cfg.Apps()) != 0 {
		t.Fatalf("卸载成功后条目应被移除: %+v apps=%d", res, len(cfg.Apps()))
	}
	stAfter, _ := st.Load()
	if _, ok := stAfter.Installs[app.ID]; ok {
		t.Fatal("卸载成功后 state.installs 应移除该条目")
	}
	if _, ok := stAfter.Checks[app.ID]; ok {
		t.Fatal("卸载成功后 state.checks 应移除该条目")
	}
	if _, err := st.LoadBaseline(app.ID); err == nil {
		t.Fatal("卸载成功后基线文件应删除")
	}
	// 安装目录、备份、快捷方式均已离开原路径
	for _, p := range res.RemovedPaths {
		if pathStillExists(p) {
			t.Fatalf("已移入回收站的路径仍在原位置: %s", p)
		}
	}
	// 用户个人配置（AppData）绝不被删除
	if !fileExistsNonDirLocal(userAppData) {
		t.Fatal("卸载不得删除存放在用户配置目录中的个人数据！")
	}

	// 2) 仅移除条目：文件原封不动留在磁盘上
	env2, cfg2, st2, app2, base2 := newRepoEnv(t)
	app2, _ = seedInstalledWithShortcuts(t, env2, cfg2, st2, app2, base2)
	stData2, _ := st2.Load()
	target2 := stData2.Installs[app2.ID].InstalledDir
	res2, err := UninstallRemoveEntryOnly(ctx, env2, app2)
	if err != nil || !res2.EntryRemoved {
		t.Fatalf("仅移除条目失败: %+v %v", res2, err)
	}
	if len(cfg2.Apps()) != 0 {
		t.Fatal("仅移除条目后 apps.json 应已无该条目")
	}
	if !isExistingDir(target2) || !fileExistsNonDirLocal(filepath.Join(target2, "mytool.exe")) {
		t.Fatal("仅移除条目绝不能删除磁盘上的安装目录！")
	}
	for _, lnk := range stData2.Installs[app2.ID].ManagedShortcuts {
		if !fileExistsNonDirLocal(lnk) {
			t.Fatal("仅移除条目绝不能删除快捷方式文件！")
		}
	}
	if len(res2.KeptPaths) == 0 {
		t.Fatal("应返回保留的磁盘路径列表供界面展示")
	}
}

// TestInstallProcHelper 供进程占用测试自拉起的辅助子进程入口。
func TestInstallProcHelper(t *testing.T) {
	if os.Getenv("GHSTASH_INSTALL_PROC_HELPER") != "1" {
		return
	}
	time.Sleep(90 * time.Second)
	os.Exit(0)
}

func TestRealProcessOccupancyDetectAndKillVerified(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "PotApp")
	sibling := filepath.Join(root, "PotApp-2")
	_ = os.MkdirAll(target, 0o755)
	_ = os.MkdirAll(sibling, 0o755)

	// 把当前测试二进制复制进 target 与兄弟目录 sibling 作为不同进程 exe 路径
	exeSelf, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exeInTarget := filepath.Join(target, "real-occupy.exe")
	exeInSibling := filepath.Join(sibling, "sibling-occupy.exe")
	copyFileForTest(t, exeSelf, exeInTarget)
	copyFileForTest(t, exeSelf, exeInSibling)

	p1 := startSleepHelper(t, exeInTarget)
	p2 := startSleepHelper(t, exeInSibling)
	defer func() {
		_ = p1.Process.Kill()
		_ = p2.Process.Kill()
		_ = p1.Wait()
		_ = p2.Wait()
	}()

	// 轮询等两个进程路径可被 QueryFullProcessImageName 查到
	deadline := time.Now().Add(5 * time.Second)
	var found []ProcessInfo
	for time.Now().Before(deadline) {
		found, _ = FindProcessesInDir(target)
		if len(found) == 1 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(found) != 1 || found[0].PID != uint32(p1.Process.Pid) {
		t.Fatalf("进程占用检测应只找到 target 内 1 个进程（兄弟目录不命中），got %+v", found)
	}

	// PID 复核护栏：用错误的 targetDir（兄弟目录）调用 TerminateVerifiedProcesses 绝不能杀掉 p1！
	killedWrong, _ := TerminateVerifiedProcesses([]uint32{uint32(p1.Process.Pid)}, sibling)
	if len(killedWrong) != 0 || processAlive(p1.Process.Pid) == false {
		t.Fatal("目标目录不匹配时 TerminateVerifiedProcesses 误杀了进程（PID 复核失效）！")
	}

	// 正确的 targetDir 只杀 target 内进程，兄弟目录进程保持存活
	killedRight, err := TerminateVerifiedProcesses([]uint32{uint32(p1.Process.Pid), uint32(p2.Process.Pid)}, target)
	if err != nil || len(killedRight) != 1 || killedRight[0] != uint32(p1.Process.Pid) {
		t.Fatalf("应只终止 target 内 PID: killed=%v err=%v", killedRight, err)
	}
	time.Sleep(200 * time.Millisecond)
	_ = p1.Wait()
	if processAlive(p2.Process.Pid) == false {
		t.Fatal("兄弟目录进程被误杀了！")
	}
}

func startSleepHelper(t *testing.T, exe string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(exe, "-test.run=TestInstallProcHelper")
	cmd.Env = append(os.Environ(), "GHSTASH_INSTALL_PROC_HELPER=1")
	cmd.SysProcAttr = noWindowAttr()
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动测试辅助进程失败: %v", err)
	}
	return cmd
}

func copyFileForTest(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o755); err != nil {
		t.Fatal(err)
	}
}

func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil || p == nil {
		return false
	}
	// Windows 下用 OpenProcess SYNCHRONIZE 检测
	h, err := winOpenSync(uint32(pid))
	if err != nil {
		return false
	}
	defer winCloseHandle(h)
	return winWaitZero(h) == false
}

func TestUninstallBlocksWhenProcessRunning(t *testing.T) {
	ctx := context.Background()
	env, cfg, st, app, base := newRepoEnv(t)
	app, _ = seedInstalledWithShortcuts(t, env, cfg, st, app, base)
	stData, _ := st.Load()
	target := stData.Installs[app.ID].InstalledDir

	exeCopy := filepath.Join(target, "occupy-runner.exe")
	copyFileForTest(t, mustExePath(t), exeCopy)
	p := startSleepHelper(t, exeCopy)
	defer func() {
		_ = p.Process.Kill()
		_ = p.Wait()
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		procs, _ := FindProcessesInDir(target)
		if len(procs) >= 1 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	_, err := UninstallRecycle(ctx, env, app, cfg.Apps())
	var rae *RunningAppsError
	if !errors.As(err, &rae) || len(rae.Processes) == 0 {
		t.Fatalf("有进程在运行时必须阻止卸载并返回 RunningAppsError: %v", err)
	}
	if len(cfg.Apps()) != 1 || !isExistingDir(target) {
		t.Fatal("运行中阻止卸载后文件和条目必须原封不动")
	}
}

func TestShortcutsSyncRulesWithRealCOM(t *testing.T) {
	_, _, _, app, base := newRepoEnv(t)
	shortRoot := filepath.Join(base, "sc-test")
	dirs := ShortcutDirs{StartMenu: filepath.Join(shortRoot, "SM"), Desktop: filepath.Join(shortRoot, "Desktop")}
	_ = os.MkdirAll(dirs.StartMenu, 0o755)
	_ = os.MkdirAll(dirs.Desktop, 0o755)
	targetDir := filepath.Join(base, "install", "MyTool")
	exePath := filepath.Join(targetDir, "mytool.exe")
	mkF(t, exePath, "exe")

	app.ShortcutStartMenu = true
	app.ShortcutDesktop = false
	managed, warns, err := SyncShortcuts(app, nil, exePath, dirs, win32.RecyclePaths)
	if err != nil || len(managed) != 1 {
		t.Fatalf("创建开始菜单快捷方式失败: %+v %v %v", managed, warns, err)
	}
	lnkSM := filepath.Join(dirs.StartMenu, "MyTool.lnk")
	info, rerr := win32.ReadShortcut(lnkSM)
	if rerr != nil || !strings.EqualFold(info.Target, exePath) || !strings.EqualFold(info.WorkingDir, targetDir) {
		t.Fatalf("快捷方式 Target/WorkingDir 读回不符: %+v %v", info, rerr)
	}

	// 同名桌面快捷方式已存在但不是本工具创建（不在 managed 中）→ 绝不覆盖！
	lnkDesk := filepath.Join(dirs.Desktop, "MyTool.lnk")
	otherExe := filepath.Join(base, "other-app.exe")
	mkF(t, otherExe, "other")
	_ = win32.CreateShortcut(win32.ShortcutSpec{LinkPath: lnkDesk, Target: otherExe, WorkingDir: base, Description: "user-owned"})
	app.ShortcutDesktop = true
	managed2, warns2, err := SyncShortcuts(app, managed, exePath, dirs, win32.RecyclePaths)
	if err != nil {
		t.Fatal(err)
	}
	infoAfter, _ := win32.ReadShortcut(lnkDesk)
	if !strings.EqualFold(infoAfter.Target, otherExe) {
		t.Fatal("非本工具管理的同名快捷方式被覆盖了！")
	}
	for _, m := range managed2 {
		if strings.EqualFold(m, lnkDesk) {
			t.Fatal("未成功接管的外部同名快捷方式不应被加入 managed_shortcuts")
		}
	}
	if len(warns2) == 0 {
		t.Fatal("跳过同名外部快捷方式时应给出提示警告")
	}

	// 取消勾选开始菜单：把本工具管理的 .lnk 移入回收站并从列表移除（保留外部桌面 .lnk）
	app.ShortcutStartMenu = false
	managed3, warns3, err := SyncShortcuts(app, managed2, exePath, dirs, win32.RecyclePaths)
	if err != nil {
		t.Fatalf("取消勾选回收快捷方式失败: %v %v", err, warns3)
	}
	if pathStillExists(lnkSM) {
		t.Fatal("取消勾选且移入回收站后，原路径仍应已不存在")
	}
	for _, m := range managed3 {
		if strings.EqualFold(m, lnkSM) {
			t.Fatal("回收成功后应从 managed_shortcuts 移除")
		}
	}
}

func TestRenameThreeChoicesAndMoveDirectorySameAndCrossVolume(t *testing.T) {
	ctx := context.Background()
	before := domain.AppEntry{ID: "a1", Name: "Pot", Repo: "o/pot", InstallRootOverride: `D:\Old`, Note: "old-note"}
	after := domain.AppEntry{ID: "a1", Name: "Pot Pro", Repo: "o/pot", InstallRootOverride: `E:\NewRoot`, Note: "new-note", ExcludeKeywords: []string{"beta"}, ShortcutDesktop: true}
	settings := domain.DefaultSettings()

	// 空 choice 拒绝
	if _, err := ResolveRenameChoice("", before, after, settings, `D:\Old\Pot`); err == nil {
		t.Fatal("choice 为空必须拒绝确认")
	}
	// 取消路径修改：只回退 Name 与 InstallRootOverride，Note / ExcludeKeywords / ShortcutDesktop 保留修改
	decCancel, err := ResolveRenameChoice(RenameChoiceCancelChg, before, after, settings, `D:\Old\Pot`)
	if err != nil || decCancel.EntryToSave.Name != "Pot" || decCancel.EntryToSave.InstallRootOverride != `D:\Old` ||
		decCancel.EntryToSave.Note != "new-note" || len(decCancel.EntryToSave.ExcludeKeywords) != 1 || !decCancel.EntryToSave.ShortcutDesktop {
		t.Fatalf("取消路径修改分支逻辑错误: %+v err=%v", decCancel, err)
	}
	// 保留旧文件夹
	decKeep, _ := ResolveRenameChoice(RenameChoiceKeepOld, before, after, settings, `D:\Old\Pot`)
	if decKeep.ShouldMoveFolder || decKeep.EntryToSave.Name != "Pot Pro" {
		t.Fatalf("保留旧文件夹分支不符: %+v", decKeep)
	}
	// 移动文件夹
	decMove, _ := ResolveRenameChoice(RenameChoiceMove, before, after, settings, `D:\Old\Pot`)
	if !decMove.ShouldMoveFolder || decMove.NewExpectedDir != `E:\NewRoot\Pot Pro` {
		t.Fatalf("移动文件夹分支不符: %+v", decMove)
	}

	// ---- 真实磁盘迁移：同卷移动 + .lnk 跟随 ----
	env, cfg, st, app, base := newRepoEnv(t)
	app.Name = "Pot"
	app.ShortcutStartMenu = true
	lnkPath, _ := ShortcutPath("start_menu", app.Name, env.Shortcuts)
	oldDir := filepath.Join(base, "old-parent", "Pot")
	mkF(t, filepath.Join(oldDir, "Pot.exe"), "pot-exe-content")
	mkF(t, filepath.Join(oldDir, "user-config.json"), `{"user":"custom"}`)
	_ = win32.CreateShortcut(win32.ShortcutSpec{LinkPath: lnkPath, Target: filepath.Join(oldDir, "Pot.exe"), WorkingDir: oldDir})
	app.InstallRootOverride = filepath.Dir(oldDir)
	_, _ = cfg.SaveApps(ctx, []domain.AppEntry{app}, cfg.AppsBaseHash(), config.SaveAppsOptions{})
	_ = st.PutInstall(app.ID, domain.InstallState{
		InstalledDir: oldDir, InstalledTag: "3.0", InstalledMainExe: "Pot.exe", ManagedShortcuts: []string{lnkPath},
	})
	_ = st.SaveBaseline(app.ID, domain.Baseline{InstalledDir: oldDir, Files: []domain.BaselineFileInfo{{P: "Pot.exe", S: 16, M: 5}}})

	newDir := filepath.Join(base, "new-parent", "Pot")
	// 新路径已存在时拒绝覆盖
	mkF(t, filepath.Join(newDir, "existing.txt"), "occupied")
	if _, err := MoveInstalledDirectory(ctx, env, app, MoveDirRequest{AppID: app.ID, AppName: app.Name, OldDir: oldDir, NewDir: newDir, RepoApps: cfg.Apps()}); err == nil {
		t.Fatal("新路径已存在时移动必须拒绝")
	}
	_ = os.RemoveAll(newDir)

	resSame, err := MoveInstalledDirectory(ctx, env, app, MoveDirRequest{AppID: app.ID, AppName: app.Name, OldDir: oldDir, NewDir: newDir, RepoApps: cfg.Apps()})
	if err != nil {
		t.Fatalf("同卷移动失败: %v", err)
	}
	if isExistingDir(oldDir) || !fileExistsNonDirLocal(filepath.Join(newDir, "Pot.exe")) || !fileExistsNonDirLocal(filepath.Join(newDir, "user-config.json")) {
		t.Fatal("同卷移动后旧目录或新目录内容不正确")
	}
	stAfter, _ := st.Load()
	if filepath.Clean(stAfter.Installs[app.ID].InstalledDir) != newDir {
		t.Fatal("同卷移动后 state.installed_dir 未更新为新路径")
	}
	lnkInfo, _ := win32.ReadShortcut(lnkPath)
	if !strings.EqualFold(lnkInfo.Target, filepath.Join(newDir, "Pot.exe")) {
		t.Fatalf("移动文件夹后 .lnk Target 未跟随更新: %s", lnkInfo.Target)
	}
	_ = resSame

	// ---- 强制跨卷完整复制迁移：旧目录入回收站（真实 win32.RecyclePaths） ----
	crossNewDir := filepath.Join(base, "cross-target-parent", "PotCross")
	resCross, err := MoveInstalledDirectory(ctx, env, app, MoveDirRequest{
		AppID: app.ID, AppName: app.Name, OldDir: newDir, NewDir: crossNewDir, RepoApps: cfg.Apps(),
		ForceCrossVolumeCopy: true,
	})
	if err != nil {
		t.Fatalf("跨卷复制迁移失败: %v", err)
	}
	if !resCross.CrossVolume || !resCross.OldDirRecycled || isExistingDir(newDir) || !fileExistsNonDirLocal(filepath.Join(crossNewDir, "user-config.json")) {
		t.Fatalf("跨卷迁移结果或旧目录回收状态不符: %+v", resCross)
	}

	// ---- 跨卷迁移旧目录回收失败时保留旧目录并明确提示（绝不硬删） ----
	old3 := crossNewDir
	new3 := filepath.Join(base, "cross-target-2", "PotCross2")
	envKeepOld := env
	envKeepOld.Recycle = func(paths []string) (bool, error) { return true, win32.ErrUserCancelled } // 模拟回收站被拒绝/取消
	resKeep, err := MoveInstalledDirectory(ctx, envKeepOld, app, MoveDirRequest{
		AppID: app.ID, AppName: app.Name, OldDir: old3, NewDir: new3, RepoApps: cfg.Apps(),
		ForceCrossVolumeCopy: true,
	})
	if err != nil {
		t.Fatalf("跨卷复制本体成功但回收失败不应使整体报错（新目录已就位）: %v", err)
	}
	if resKeep.OldDirRecycled || !isExistingDir(old3) || resKeep.Warning == "" {
		t.Fatalf("旧目录回收失败时必须保留旧目录并给出警告: %+v", resKeep)
	}
	if !fileExistsNonDirLocal(filepath.Join(new3, "Pot.exe")) {
		t.Fatal("新目录应包含完整复制的主程序")
	}

	// 运行占用时禁止迁移
	oldBusy := new3
	exeBusy := filepath.Join(oldBusy, "busy-mover.exe")
	copyFileForTest(t, mustExePath(t), exeBusy)
	p := startSleepHelper(t, exeBusy)
	defer func() { _ = p.Process.Kill(); _ = p.Wait() }()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if ps, _ := FindProcessesInDir(oldBusy); len(ps) > 0 {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if _, err := MoveInstalledDirectory(ctx, env, app, MoveDirRequest{AppID: app.ID, AppName: app.Name, OldDir: oldBusy, NewDir: filepath.Join(base, "never-created-move"), RepoApps: cfg.Apps()}); err == nil {
		t.Fatal("运行中的安装目录必须拒绝移动")
	} else if _, targetState := cfg.Apps(), stDataTag(st, app.ID); targetState != "3.0" {
		t.Fatal("移动失败不应影响已安装版本号")
	}
}

func stDataTag(st *state.Store, appID string) string {
	d, _ := st.Load()
	return d.Installs[appID].InstalledTag
}

func mustExePath(t *testing.T) string {
	t.Helper()
	p, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return p
}
