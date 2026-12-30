package install

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
)

func TestPureHelpersShortcutsPathsAndWildcards(t *testing.T) {
	// NormalizeExePath 前缀与边界
	if NormalizeExePath(`\\?\UNC\server\share\a.exe`) != `\\server\share\a.exe` {
		t.Fatalf("UNC 扩展前缀规范化不符: %s", NormalizeExePath(`\\?\UNC\server\share\a.exe`))
	}
	if NormalizeExePath(`\??\C:\Apps\A.exe`) != `c:\apps\a.exe` {
		t.Fatalf("\\??\\ 前缀规范化不符: %s", NormalizeExePath(`\??\C:\Apps\A.exe`))
	}
	// 补充离线盘符记录目录返回 E_INSTALL_DRIVE_OFFLINE 与非存在目录非空预览分支
	if _, err := ResolveTargetDir(domain.AppEntry{Name: "X"}, domain.DefaultSettings(), domain.InstallState{InstalledDir: `Q:\OfflineVolXYZ\App`}); err == nil {
		t.Fatal("已记录安装目录所在盘符离线时必须报离线错误")
	}
	ne := InspectNonEmptyDir(filepath.Join(t.TempDir(), "not-exist-sub"))
	if ne.Exists || ne.IsEmpty {
		t.Fatalf("不存在目录非空预览 Exists 应为 false: %+v", ne)
	}
	if env := (Env{}).normalized(); env.Recycle == nil || env.ProcessFinder == nil || env.Now == nil {
		t.Fatal("Env.normalized 默认依赖注入填充不完整")
	}
	if !IsPathInsideOrEqual(`D:\Apps\A\b.txt`, `D:\Apps\A`) || IsPathInsideOrEqual(`D:\Apps\A2\b.txt`, `D:\Apps\A`) || IsPathInsideOrEqual("", `D:\`) {
		t.Fatal("IsPathInsideOrEqual 分支错误")
	}

	// matchSingleSegWildcard 模式匹配边界
	wCases := []struct {
		pat, name string
		want      bool
	}{
		{"*", "abc", true}, {"*", "", false},
		{"a*b*c", "a12b34c", true}, {"a*b*c", "a12b34d", false},
		{"*config*", "myconfig.ini", true}, {"my[a]ll", "my[a]ll.exe", false}, {"my[1]", "my[1]", true},
	}
	for _, c := range wCases {
		if got := matchSingleSegWildcard(c.pat, c.name); got != c.want {
			t.Errorf("matchSingleSegWildcard(%q, %q) = %v want %v", c.pat, c.name, got, c.want)
		}
	}

	// ShortcutPath 未知类型与非法保留名报错
	dirs := ShortcutDirs{Desktop: t.TempDir(), StartMenu: t.TempDir()}
	if _, err := ShortcutPath("weird", "App", dirs); err == nil {
		t.Fatal("未知快捷方式类型必须报错")
	}
	if _, err := ShortcutPath("desktop", "CON", dirs); err == nil {
		t.Fatal("保留名 CON 快捷方式名必须报错")
	}

	// SyncShortcuts 开关关闭且归属项已不存在时从列表移除（不触发回收站调用）
	app := domain.AppEntry{ID: "s1", Name: "MyApp", ShortcutStartMenu: false, ShortcutDesktop: false}
	goneLnk := filepath.Join(dirs.StartMenu, "MyApp.lnk")
	mAfter, warns, err := SyncShortcuts(app, []string{goneLnk, "not-a-link.txt"}, "", dirs, nil)
	if err != nil || len(mAfter) != 0 || len(warns) != 0 {
		t.Fatalf("不存在归属快捷方式清理逻辑不符: %+v %v %v", mAfter, warns, err)
	}

	// 开关开启但 targetExeAbs 为空 -> 写警告不崩溃
	app2 := domain.AppEntry{ID: "s2", Name: "MyApp", ShortcutStartMenu: true}
	_, warns2, err2 := SyncShortcuts(app2, nil, "", dirs, nil)
	if err2 != nil || len(warns2) == 0 || !strings.Contains(warns2[0], "主程序") {
		t.Fatalf("空主程序路径应给出警告: %v %v", warns2, err2)
	}

	// 保留名 CON 名称时 handleKind 写警告不中断
	app3 := domain.AppEntry{ID: "s3", Name: "CON", ShortcutStartMenu: true, ShortcutDesktop: true}
	_, warns3, err3 := SyncShortcuts(app3, nil, "C:\\x\\a.exe", dirs, nil)
	if err3 != nil || len(warns3) < 2 {
		t.Fatalf("保留名导致两种快捷方式分别给出警告: %v %v", warns3, err3)
	}

	// updateManagedShortcutsTarget 对不存在的 .lnk 或非 .lnk 原样跳过不崩溃
	in := []string{filepath.Join(dirs.StartMenu, "missing.lnk"), "no-ext.txt"}
	out := updateManagedShortcutsTarget(in, `D:\old`, `D:\new`, "app.exe")
	if len(out) != 2 {
		t.Fatal("updateManagedShortcutsTarget 不应丢弃原有列表项")
	}
}

func TestVerifyManagedTempPathAllKindsAndEdgeNames(t *testing.T) {
	base := `D:/Apps`
	appID := "6f2b9c40-1234-5678-9abc-def012345678"
	id8 := domain.AppID8(appID)
	cases := []struct {
		dir  string
		kind TempKind
		ok   bool
	}{
		{base + `\.ghstash-staging-` + id8, TempStaging, true},
		{base + `\.ghstash-dl-` + id8, TempDL, true},
		{base + `\.ghstash-oldbackup-` + id8, TempOldBackup, true},
		{base + `\.ghstash-backup-` + id8, TempBackup, true},
		{base + `\.ghstash-staging-deadbeef`, TempStaging, false},     // id8 不符
		{`D:/Other/.ghstash-staging-` + id8, TempStaging, false},      // 父目录不符
		{base + `\.ghstash-unknown-` + id8, TempKind("weird"), false}, // 未知 kind
	}
	for _, c := range cases {
		err := VerifyManagedTempPath(c.dir, base, appID, c.kind)
		if (err == nil) != c.ok {
			t.Errorf("VerifyManagedTempPath(%q, %q) err=%v 期望 ok=%v", c.dir, c.kind, err, c.ok)
		}
	}
	// backup 归属校验补充
	if err := verifyBackupDirForTarget("", `D:/Apps/Pot`, appID); err == nil {
		t.Fatal("空 backupDir 必须报错")
	}
	if err := verifyBackupDirForTarget(base+`\.ghstash-backup-`+id8, base+`\Pot`, appID); err != nil {
		t.Fatalf("合法同级备份目录校验应通过: %v", err)
	}
}

func TestManagerHelpersAndExeDirHelpers(t *testing.T) {
	sem := NewDynamicSemaphore(0) // 下限钳位为 1
	sem.SetLimit(99)              // 上限钳位为 3
	if _, l := sem.Stats(); l != 3 {
		t.Fatalf("SetLimit 上限钳位 3 不符: %d", l)
	}
	sem.SetLimit(0)
	if _, l := sem.Stats(); l != 1 {
		t.Fatalf("SetLimit 下限钳位 1 不符: %d", l)
	}

	m := NewManager(2)
	m.SetMaxParallel(3)
	h, err := m.TryStartTask("id-getter-test", "install")
	if err != nil {
		t.Fatal(err)
	}
	if h.ID() == "" || h.Snapshot().TaskID != h.ID() {
		t.Fatal("taskHandle.ID 不符")
	}
	h.SetStage("extract", "正在解压")
	if h.Snapshot().Stage != "extract" || h.Snapshot().Status != TaskStatusRunning {
		t.Fatalf("SetStage 未生效: %+v", h.Snapshot())
	}
	h.SetStage("stage_build", "") // 空消息保留原消息
	h.Complete(nil)

	// RunningAppsError Error/Unwrap
	rae := newRunningAppsError([]ProcessInfo{{PID: 1, Name: "a.exe"}})
	if rae.Error() == "" || rae.Unwrap() == nil || (*RunningAppsError)(nil).Error() != "" {
		t.Fatal("RunningAppsError Error/Unwrap 方法异常")
	}

	// dirHasExeFile 与 findFirstRootExeRel
	d := t.TempDir()
	if dirHasExeFile(d) {
		t.Fatal("空目录 dirHasExeFile 应为 false")
	}
	mkF(t, filepath.Join(d, "sub", "Inner.exe"), "x")
	if !dirHasExeFile(d) {
		t.Fatal("子目录含 .exe 时 dirHasExeFile 应为 true")
	}
	d2 := t.TempDir()
	mkF(t, filepath.Join(d2, "unins000.exe"), "u")
	mkF(t, filepath.Join(d2, "RealApp.exe"), "r")
	if got := findFirstRootExeRel(d2); got != "RealApp.exe" {
		t.Fatalf("findFirstRootExeRel 应跳过卸载器找到 RealApp.exe，got %q", got)
	}
}
