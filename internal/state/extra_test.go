package state

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
)

func TestStateSaveUIMutatorsAndRemoveAppData(t *testing.T) {
	s, dir := newTestStateStore(t)
	// Save 全量写入 + SetUI 持久化视图偏好
	st := DefaultState()
	st.UI.MainViewMode = "grid"
	st.UI.Theme = "light"
	st.Installs["a"] = domain.InstallState{InstalledTag: "1.0"}
	st.Checks["a"] = domain.CheckState{LatestTag: "1.1"}
	if err := s.Save(st); err != nil {
		t.Fatal(err)
	}
	if err := s.SetUI(domain.UIState{MainViewMode: "grid", WindowWidth: 1600, WindowHeight: 900, Theme: "light"}); err != nil {
		t.Fatal(err)
	}
	if cur, _ := s.Get(); cur.UI.MainViewMode != "grid" || cur.UI.Theme != "light" || cur.UI.WindowWidth != 1600 {
		t.Fatalf("SetUI 未生效: %+v", cur.UI)
	}

	// 写入附属缓存文件并确认 RemoveAppData 清理它们但不碰 apps.json
	_ = s.SaveReleaseList("a", nil)
	_, _, _ = s.SaveReleaseBody("a", "body text")
	_ = s.SaveBaseline("a", domain.Baseline{Files: []domain.BaselineFileInfo{{P: "x.exe", S: 1}}})
	_ = s.SaveBackupBaseline("a", domain.Baseline{Files: []domain.BaselineFileInfo{{P: "x.exe", S: 1}}})

	if err := s.RemoveAppData("a"); err != nil {
		t.Fatal(err)
	}
	cur, _ := s.Get()
	if _, ok := cur.Installs["a"]; ok {
		t.Fatal("RemoveAppData 后 installs 仍残留 a")
	}
	if _, ok := cur.Checks["a"]; ok {
		t.Fatal("RemoveAppData 后 checks 仍残留 a")
	}
	if _, err := s.LoadBaseline("a"); !errors.Is(err, ErrNotFound) {
		t.Fatal("RemoveAppData 应删除基线文件")
	}
	if _, err := s.LoadReleaseList("a"); !errors.Is(err, ErrNotFound) {
		t.Fatal("RemoveAppData 应删除 Release 列表缓存")
	}
	// 单独 RemoveInstall / RemoveCheck 空路径测试（appID 为空报错）
	if err := s.PutInstall("", domain.InstallState{}); err == nil {
		t.Fatal("空 appID PutInstall 必须报错")
	}
	if err := s.PutCheck("", domain.CheckState{}); err == nil {
		t.Fatal("空 appID PutCheck 必须报错")
	}
	_ = s.PutInstall("b", domain.InstallState{})
	_ = s.PutCheck("b", domain.CheckState{})
	_ = s.RemoveInstall("b")
	_ = s.RemoveCheck("b")
	cur, _ = s.Get()
	if _, ok := cur.Installs["b"]; ok {
		t.Fatal("RemoveInstall 未生效")
	}
	if _, ok := cur.Checks["b"]; ok {
		t.Fatal("RemoveCheck 未生效")
	}
	assertAppsSentinelUntouched(t, dir)
}

func TestLoadReleaseBodyDefaultPathAndSwapMissingBackup(t *testing.T) {
	s, _ := newTestStateStore(t)
	_, _, _ = s.SaveReleaseBody("app-z", "hello notes")
	txt, err := s.LoadReleaseBody("app-z", "") // 空 relPath 走默认 release-notes/<id>.md
	if err != nil || txt != "hello notes" {
		t.Fatalf("默认路径读取失败: %q %v", txt, err)
	}
	if _, err := s.LoadReleaseBody("app-z", "other-dir/x.md"); err == nil {
		t.Fatal("非 release-notes 目录的 relPath 必须拒绝")
	}
	if _, err := s.LoadReleaseBody("no-such-app", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在正文应返回 ErrNotFound: %v", err)
	}

	// SwapRollbackBaselines 缺 backup.json 时报错且不破坏当前基线
	_ = s.SaveBaseline("app-only-cur", domain.Baseline{Files: []domain.BaselineFileInfo{{P: "a.txt", S: 42}}})
	if _, err := s.SwapRollbackBaselines("app-only-cur"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("缺备份基线应返回 ErrNotFound: %v", err)
	}
	cur, _ := s.LoadBaseline("app-only-cur")
	if cur.Files[0].S != 42 {
		t.Fatal("失败的交换不应破坏当前基线")
	}
	// 缺当前基线时同样报错
	if _, err := s.SwapRollbackBaselines("not-exist"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("缺当前基线应返回 ErrNotFound: %v", err)
	}
	_ = filepath.Join
	_ = os.ErrNotExist
}

func TestStateRecentLimitAndRemoveAppDataSegmentErrors(t *testing.T) {
	s, _ := newTestStateStore(t)
	for i := 0; i < 10; i++ {
		_ = s.AddHistory(domain.HistoryEntry{AppID: "x", Action: "update", Result: "ok", Message: "m"})
	}
	// limit=3 只返回最新 3 条
	r, err := s.RecentHistory(3, "all")
	if err != nil || len(r) != 3 {
		t.Fatalf("RecentHistory(limit=3) 返回数量错误: %d %v", len(r), err)
	}
	// resultFilter="all" 不过滤；传具体字符串 "ok" 过滤
	r2, _ := s.RecentHistory(0, "ok")
	if len(r2) != 10 {
		t.Fatalf("resultFilter=ok 应返回全部 ok 记录: %d", len(r2))
	}
	// 非法 appID 含分隔符拒绝 RemoveAppData
	if err := s.RemoveAppData("../bad"); err == nil {
		t.Fatal("含 ../ 的 appID 在 RemoveAppData 必须拒绝")
	}
	// LoadReleaseBody 路径指向不存在文件返回 ErrNotFound
	_, _, _ = s.SaveReleaseBody("ok-id", "x")
	// 传入 release-notes 下不存在的文件名
	relDir := filepath.Join(s.StateDir(), "release-notes")
	_ = os.MkdirAll(relDir, 0o755)
	if _, err := s.LoadReleaseBody("ok-id", "release-notes/missing.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("缺失正文文件应返回 ErrNotFound: %v", err)
	}
}
