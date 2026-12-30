package install

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mkF(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBaselineCarryDiffAndFiltersMatrix(t *testing.T) {
	// 纯净包目录（生成旧基线的来源）
	pristine := t.TempDir()
	mkF(t, filepath.Join(pristine, "app.exe"), "v1-app-binary")
	mkF(t, filepath.Join(pristine, "plugin.dll"), "v1-dll-binary")
	mkF(t, filepath.Join(pristine, "resources", "app.asar"), "v1-asar")
	mkF(t, filepath.Join(pristine, "resources", "default.json"), `{"theme":"dark"}`)
	mkF(t, filepath.Join(pristine, "config.ini"), "[ui]\nwindow=800x600\n")
	mkF(t, filepath.Join(pristine, "data", "seed.dat"), "seed-binary-like-but-dat-ext")
	mkF(t, filepath.Join(pristine, "data", "user.yaml"), "user: alice\n")

	oldBase, err := BuildBaselineFromDir(pristine, "app-baseline-1")
	if err != nil {
		t.Fatal(err)
	}
	// 校验基线格式：正斜杠 p、按小写排序、AppID/Schema 正确
	for i, f := range oldBase.Files {
		if strings.Contains(f.P, `\`) || f.M == 0 {
			t.Fatalf("基线路径应正斜杠且含 mtime: %+v", f)
		}
		if i > 0 && strings.ToLower(oldBase.Files[i-1].P) > strings.ToLower(f.P) {
			t.Fatal("基线文件应按小写路径排序")
		}
	}

	// 构造已安装旧目录 currentDir：部分文件与基线保持一致 mtime/size，部分修改或新增，部分是被排除的干扰项
	cur := t.TempDir()
	copyDirSimple(t, pristine, cur)

	// 把“未改动文件”的 mtime 精确设为基线 mtime（模拟正常安装后未被触碰）
	for _, f := range oldBase.Files {
		_ = os.Chtimes(filepath.Join(cur, filepath.FromSlash(f.P)), time.Unix(0, f.M), time.Unix(0, f.M))
	}
	// 未改动的 config 文件验证不带回：比如 pristine 里新增一个不变配置 untouched.ini
	mkF(t, filepath.Join(pristine, "untouched.ini"), "same")
	b2, _ := BuildBaselineFromDir(pristine, "app-baseline-1")
	for _, f := range b2.Files {
		if strings.EqualFold(f.P, "untouched.ini") {
			// 同步复制到 cur 并设相同 mtime
			mkF(t, filepath.Join(cur, "untouched.ini"), "same")
			_ = os.Chtimes(filepath.Join(cur, "untouched.ini"), time.Unix(0, f.M), time.Unix(0, f.M))
		}
	}
	oldBase = b2

	// 1) 修改的配置（不同 size）应带回
	mkF(t, filepath.Join(cur, "config.ini"), "[ui]\nwindow=1920x1080\ntheme=custom\n")
	// 2) 修改的 .yaml（改 mtime 超过 2s，size 故意保持不变验证 mtime 容差逻辑）应带回
	mkF(t, filepath.Join(cur, "data", "user.yaml"), "user: bob\ntime: 12\n") // size 可能不同；再精确测同 size 改 mtime：
	mkF(t, filepath.Join(cur, "data", "profile.json"), `{"v":1}`)
	for _, f := range oldBase.Files {
		_ = f
	}
	// 3) 新增非二进制文件应带回
	mkF(t, filepath.Join(cur, "data", "foo.json"), `{"custom":true}`)
	mkF(t, filepath.Join(cur, "notes.md"), "# 我的使用笔记\n")
	mkF(t, filepath.Join(cur, "custom.cfg"), "key=value\n")

	// 排除类：即使修改了 .exe/.dll/.asar 也不带回
	mkF(t, filepath.Join(cur, "app.exe"), "MODIFIED-APP-BINARY-NEW-LENGTH")
	mkF(t, filepath.Join(cur, "plugin.dll"), "MODIFIED-DLL-NEW-LENGTH")
	mkF(t, filepath.Join(cur, "resources", "app.asar"), "MODIFIED-ASAR-NEW-LENGTH")
	// 排除类：缓存/日志/临时目录与日志锁文件名
	mkF(t, filepath.Join(cur, "logs", "x.log"), "log")
	mkF(t, filepath.Join(cur, "GPUCache", "cache_data.json"), `{"not":"carried"}`)
	mkF(t, filepath.Join(cur, "Code Cache", "js", "index.json"), "{}")
	mkF(t, filepath.Join(cur, "Crashpad", "report.txt"), "crash")
	mkF(t, filepath.Join(cur, "singleton.lock"), "lock")
	mkF(t, filepath.Join(cur, "SingletonLock"), "lock")
	mkF(t, filepath.Join(cur, "trace.log"), "log")
	mkF(t, filepath.Join(cur, "unins000.exe"), "uninstaller-updated")
	// 排除类：插件目录下用户自己放的 .exe（二进制后缀）——默认排除，但 preserve_extra_paths 指定后强制带回
	mkF(t, filepath.Join(cur, "plugins", "my-plugin.exe"), "USER-PLUGIN-EXE")
	// preserve_extra_paths 目录与通配测试文件
	mkF(t, filepath.Join(cur, "config", "a.yaml"), "a: 1")
	mkF(t, filepath.Join(cur, "config", "b.yaml"), "b: 2")
	mkF(t, filepath.Join(cur, "config", "skip.txt"), "skip")

	plan, err := ComputeCarryPlan(cur, &oldBase, true, []string{
		`plugins\my-plugin.exe`, // 显式保留豁免二进制后缀
		"config/*.yaml",         // 通配匹配 a.yaml 与 b.yaml
		`../outside-escape.txt`, // 越界拒绝
		`C:\abs\forbidden.txt`,  // 绝对路径拒绝
	})
	if err != nil {
		t.Fatal(err)
	}
	sel := strings.ToLower(strings.Join(plan.Selected, "\n"))
	mustHave := []string{"config.ini", "data/user.yaml", "data/foo.json", "notes.md", "custom.cfg", "plugins/my-plugin.exe", "config/a.yaml", "config/b.yaml"}
	for _, m := range mustHave {
		if !strings.Contains(sel, strings.ToLower(m)) {
			t.Errorf("应带回的文件缺失: %s（实际 %v）", m, plan.Selected)
		}
	}
	mustNotHave := []string{"untouched.ini", "app.exe", "plugin.dll", "app.asar", "logs/x.log", "gpucache", "code cache", "crashpad", "singleton", "trace.log", "unins000.exe", "config/skip.dll", "outside-escape", "forbidden"}
	for _, bad := range mustNotHave {
		if strings.Contains(sel, strings.ToLower(bad)) {
			t.Errorf("不应带回的文件被包含（%s）: %v", bad, plan.Selected)
		}
	}
	if plan.AutoExcludedOut < 4 {
		t.Fatalf("应统计到被排除的自动候选数，got %d", plan.AutoExcludedOut)
	}

	// effectiveCarry=false 开关关闭：自动带回全关，preserve_extra_paths 仍然生效
	planOff, err := ComputeCarryPlan(cur, &oldBase, false, []string{"config/a.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	if len(planOff.Selected) != 1 || !strings.EqualFold(planOff.Selected[0], "config/a.yaml") {
		t.Fatalf("开关关闭时仍必须保留 preserve_extra_paths: %+v", planOff)
	}

	// 基线缺失：不自动猜测带回，写提示，仅保留 extra
	planNilBase, err := ComputeCarryPlan(cur, nil, true, []string{"notes.md"})
	if err != nil || len(planNilBase.Selected) != 1 || len(planNilBase.Warnings) == 0 {
		t.Fatalf("无基线时行为不符: %+v err=%v", planNilBase, err)
	}

	// 同 size 但 mtime 差 > 2s 也算被修改
	oldMod := time.Unix(1700000000, 0)
	mkF(t, filepath.Join(cur, "same-size.txt"), "abcde")
	bMod, _ := BuildBaselineFromDir(cur, "app-baseline-1")
	for i := range bMod.Files {
		if bMod.Files[i].P == "same-size.txt" {
			bMod.Files[i].M = oldMod.UnixNano()
			bMod.Files[i].S = 5
		}
	}
	_ = os.Chtimes(filepath.Join(cur, "same-size.txt"), oldMod.Add(10*time.Second), oldMod.Add(10*time.Second))
	pMod, _ := ComputeCarryPlan(cur, &bMod, true, nil)
	if !strings.Contains(strings.Join(pMod.Selected, ","), "same-size.txt") {
		t.Fatal("mtime 变化超过 2s（即使 size 相同）应识别为被修改并带回")
	}
}

func TestCopyCarriedAndPristineBaselineStaysClean(t *testing.T) {
	pristine := t.TempDir()
	mkF(t, filepath.Join(pristine, "config.ini"), "default-config")
	mkF(t, filepath.Join(pristine, "app.exe"), "app-bin")

	cur := t.TempDir()
	copyDirSimple(t, pristine, cur)
	mkF(t, filepath.Join(cur, "config.ini"), "user-modified-config")

	oldBase, _ := BuildBaselineFromDir(pristine, "app-pure")
	// 对齐未修改 app.exe 的 mtime 防误判
	for _, f := range oldBase.Files {
		_ = os.Chtimes(filepath.Join(cur, f.P), time.Unix(0, f.M), time.Unix(0, f.M))
	}
	plan, _ := ComputeCarryPlan(cur, &oldBase, true, nil)
	if len(plan.Selected) != 1 || plan.Selected[0] != "config.ini" {
		t.Fatalf("应只带回修改过的 config.ini: %+v", plan.Selected)
	}

	// 构建新 staging（新纯净包内容）并复制带回
	stg := t.TempDir()
	mkF(t, filepath.Join(stg, "config.ini"), "v2-default-config")
	mkF(t, filepath.Join(stg, "app.exe"), "v2-app-bin")

	// 先取纯净 staging 基线（在复制用户带回文件之前！）
	pureNewBase, err := BuildBaselineFromDir(stg, "app-pure")
	if err != nil {
		t.Fatal(err)
	}
	copied, err := CopyCarriedFilesToStaging(context.Background(), cur, stg, plan.Selected)
	if err != nil || len(copied) != 1 {
		t.Fatalf("复制带回失败: %v %v", copied, err)
	}
	// 验证暂存里用户配置是旧的修改版（带回生效）
	if b, _ := os.ReadFile(filepath.Join(stg, "config.ini")); string(b) != "user-modified-config" {
		t.Fatalf("暂存中的用户配置应为带回版本，got %q", b)
	}
	// 验证纯净基线不含带回的用户修改（仍为默认配置对应的大小）
	for _, f := range pureNewBase.Files {
		if f.P == "config.ini" && f.S == int64(len("user-modified-config")) {
			t.Fatal("纯净基线被用户带回修改污染了（下次更新会漏带回）！")
		}
	}

	// 路径越界拒绝
	if _, err := CopyCarriedFilesToStaging(context.Background(), cur, stg, []string{"../escape.ini"}); err == nil {
		t.Fatal("越界带回路径必须拒绝")
	}
}

func copyDirSimple(t *testing.T, src, dst string) {
	t.Helper()
	_ = filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if d != nil && d.IsDir() {
				rel, _ := filepath.Rel(src, p)
				_ = os.MkdirAll(filepath.Join(dst, rel), 0o755)
			}
			return nil
		}
		rel, _ := filepath.Rel(src, p)
		b, rerr := os.ReadFile(p)
		if rerr == nil {
			_ = os.MkdirAll(filepath.Dir(filepath.Join(dst, rel)), 0o755)
			_ = os.WriteFile(filepath.Join(dst, rel), b, 0o644)
		}
		return nil
	})
}
