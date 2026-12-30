package extract

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/win32"
)

func TestValidateRelativePathSecurityRules(t *testing.T) {
	bad := []string{
		`..\evil.dll`, `a/../../b.exe`, `/abs/path`, `C:\evil.exe`,
		`config.ini:evilstream`, // NTFS ADS 备用数据流
		"bad\x01name.exe",       // 控制字符
		`a//b`,                  // 空路径段
		"",
	}
	for _, s := range bad {
		if err := ValidateRelativePath(s); err == nil {
			t.Errorf("危险相对路径未被拦截: %q", s)
		}
	}
	good := []string{`bin\pot.exe`, "resources/app.asar", "中文目录/配置文件.json", "a[1].txt"}
	for _, s := range good {
		if err := ValidateRelativePath(s); err != nil {
			t.Errorf("正常相对路径被误杀 %q: %v", s, err)
		}
	}
}

func TestInspectTreeStatsAndIgnoredTopSubtrees(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "app.exe"), "1234567890")                      // 10 bytes
	writeTestFile(t, filepath.Join(dir, "sub", "cfg.json"), "12345")                   // 5 bytes
	writeTestFile(t, filepath.Join(dir, "$PLUGINSDIR", "junk.dll"), "123456789012345") // 15 bytes in ignored subtree

	st, err := InspectTree(context.Background(), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if st.FileCount != 3 || st.TotalBytes != 30 {
		t.Fatalf("全量统计不符: %+v", st)
	}

	// 忽略 $PLUGINSDIR 顶层目录后不计入也不深入遍历
	st2, err := InspectTree(context.Background(), dir, map[string]bool{"$pluginsdir": true})
	if err != nil {
		t.Fatal(err)
	}
	if st2.FileCount != 2 || st2.TotalBytes != 15 {
		t.Fatalf("忽略顶层子树后统计不符: %+v", st2)
	}
}

func TestInspectTreeRejectsReparsePointsWhenPresent(t *testing.T) {
	if !reparseCreationLikelyAllowed() {
		t.Skip("当前环境无法创建符号链接/联接（权限受限），重解析点分支改由 Windows 集成测试在有权限时验证")
	}
	root := t.TempDir()
	outside := t.TempDir()
	writeTestFile(t, filepath.Join(outside, "outside.txt"), "outside")
	linkPath := filepath.Join(root, "junction-link")

	err := tryCreateSymlinkOrJunction(linkPath, outside)
	if err != nil {
		t.Skipf("环境不允许创建符号链接/目录联接，跳过实链验证: %v", err)
	}
	_, ierr := InspectTree(context.Background(), root, nil)
	if ierr == nil || domain.AsAppError(ierr, "", "").Code != domain.ErrUnsafeArchive {
		t.Fatalf("包含重解析点（联接）的目录必须报 E_UNSAFE_ARCHIVE，got %v", ierr)
	}

	// 忽略顶层联接后允许通过（说明 SkipDir 生效且没走进联接外部）
	st, ierr2 := InspectTree(context.Background(), root, map[string]bool{"junction-link": true})
	if ierr2 != nil || st.FileCount != 0 {
		t.Fatalf("被忽略的顶层联接不应穿透扫描也不应报错: st=%+v err=%v", st, ierr2)
	}
}

func TestVerifyDiskBudgetRealWin32(t *testing.T) {
	dir := t.TempDir()
	// 1 MiB 小预算必然通过（只要磁盘不是全满到连 256MB 余量都没有）
	if err := VerifyDiskBudget(dir, 1024*1024, 0); err != nil {
		t.Logf("小预算空间检查返回（磁盘剩余不足 257MB 时合理）: %v", err)
	}
	// 10 TiB 需求必然超过目标盘容量 -> E_DISK_SPACE 且消息含 GB 数值
	err := VerifyDiskBudget(dir, 10*(1<<40), 0)
	if err == nil || domain.AsAppError(err, "", "").Code != domain.ErrDiskSpace {
		t.Fatalf("超大预算必须报 E_DISK_SPACE: %v", err)
	}
	if !strings.Contains(err.Error(), "GB") {
		t.Fatalf("空间不足提示应给出 GB 数值: %v", err)
	}

	// 长路径前缀辅助函数纯逻辑检查
	p := `\\?\C:\foo`
	if got := win32.LongPathDir(p); got != p {
		t.Fatalf("已带 \\\\?\\ 前缀的路径不应重复添加: %s", got)
	}
}
