package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/github"
)

func newTestStateStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	// 放置哨兵 apps.json：任何时候 state 恢复/删除都绝不能碰它
	sentinel := []byte(`{"schema_version":1,"apps":[{"id":"keep-me"}]}`)
	if err := os.WriteFile(filepath.Join(dir, "apps.json"), sentinel, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return s, dir
}

func assertAppsSentinelUntouched(t *testing.T, dataDir string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dataDir, "apps.json"))
	if err != nil || string(b) != `{"schema_version":1,"apps":[{"id":"keep-me"}]}` {
		t.Fatalf("apps.json 被动过！err=%v content=%s", err, b)
	}
}

func TestStateDefaultsHistoryCapAndPersistence(t *testing.T) {
	s, dir := newTestStateStore(t)
	st, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.UI.MainViewMode != "list" || st.UI.WindowWidth != 1120 || st.Installs == nil || st.Checks == nil || st.SchemaVersion != 1 {
		t.Fatalf("默认 state 不符 §4.3/§11.1: %+v", st)
	}

	// 写入 Install 与 Check 事实，外部篡改返回切片不得污染内存
	ins := domain.InstallState{InstalledDir: `D:\Apps\Pot`, InstalledTag: "3.0.6", InstalledReleaseID: 10, InstalledMainExe: "pot.exe"}
	if err := s.PutInstall("app-1", ins); err != nil {
		t.Fatal(err)
	}
	if err := s.PutCheck("app-1", domain.CheckState{LatestTag: "3.0.7", CheckState: domain.StUpdateAvailable}); err != nil {
		t.Fatal(err)
	}
	snap, _ := s.Get()
	snap.Installs["app-1"] = domain.InstallState{InstalledTag: "HACKED"}
	if cur, _ := s.Get(); cur.Installs["app-1"].InstalledTag != "3.0.6" {
		t.Fatal("Get 未做深拷贝，外部修改污染了内存状态")
	}

	// 历史 250 条截断到 200 且最新在后
	for i := 0; i < 250; i++ {
		res := "ok"
		if i%5 == 0 {
			res = "fail"
		}
		if err := s.AddHistory(domain.HistoryEntry{AppID: "app-1", Action: "install", Result: res, Message: fmt.Sprintf("m-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	cur, _ := s.Get()
	if len(cur.History) != MaxHistoryEntries || cur.History[0].Message != "m-50" || cur.History[199].Message != "m-249" {
		t.Fatalf("历史记录截断规则错误: n=%d first=%s last=%s", len(cur.History), cur.History[0].Message, cur.History[len(cur.History)-1].Message)
	}
	fails, err := s.RecentHistory(0, "fail")
	if err != nil || len(fails) == 0 || fails[0].Result != "fail" {
		t.Fatalf("RecentHistory 过滤错误: %v", err)
	}
	// 检查最新一条在前（倒序）
	allTop, _ := s.RecentHistory(1, "all")
	if allTop[0].Message != "m-249" {
		t.Fatalf("RecentHistory 应按时间倒序: %+v", allTop)
	}

	// 磁盘重开验证持久化与 .bak 存在
	s2, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	st2, err := s2.Load()
	if err != nil || st2.Installs["app-1"].InstalledTag != "3.0.6" || len(st2.History) != 200 {
		t.Fatalf("重开 state.json 数据不符: err=%v", err)
	}
	if _, err := os.Stat(s.StateJSONPath() + ".bak"); err != nil {
		t.Fatal("state.json.bak 应存在（§5.2）")
	}
	assertAppsSentinelUntouched(t, dir)
}

func TestStateCorruptionRecoveryPreservesAppsAndBacksUpCorruptFile(t *testing.T) {
	// 场景 A：有有效 .bak 时优先从 .bak 恢复
	s, dir := newTestStateStore(t)
	_ = s.PutInstall("app-1", domain.InstallState{InstalledTag: "9.9.9", InstalledDir: `D:\Apps\X`})
	if err := os.WriteFile(s.StateJSONPath(), []byte("{corrupted!!"), 0o644); err != nil {
		t.Fatal(err)
	}
	s2, _ := NewStore(dir)
	st, err := s2.Load()
	if err != nil {
		t.Fatal(err)
	}
	// 第一次 PutInstall 前 .bak 是默认 state.json（无 app-1），确认能成功恢复且不报错即可
	if st.SchemaVersion != 1 || len(s2.RecoveryNotes()) == 0 {
		t.Fatalf("损坏恢复应有提示且状态合法: %+v notes=%v", st, s2.RecoveryNotes())
	}
	corrupts, _ := filepath.Glob(filepath.Join(s.StateDir(), "state.corrupt-*.json"))
	if len(corrupts) != 1 {
		t.Fatalf("应生成 1 个 state.corrupt-<时间戳>.json 备份，got %v", corrupts)
	}
	if _, err := os.Stat(s.StateJSONPath()); err != nil {
		t.Fatal("恢复后 state.json 应已重建")
	}
	assertAppsSentinelUntouched(t, dir)

	// 场景 B：无有效 .bak 时重置默认，仍保留 corrupt 备份且不删 apps.json
	s3, dir2 := newTestStateStore(t)
	_ = s3.PutInstall("a", domain.InstallState{InstalledTag: "1"})
	// 破坏主文件和 .bak
	_ = os.WriteFile(s3.StateJSONPath(), []byte("!!!"), 0o644)
	_ = os.WriteFile(s3.StateJSONPath()+".bak", []byte("!!!"), 0o644)
	s4, _ := NewStore(dir2)
	st4, err := s4.Load()
	if err != nil || len(st4.Installs) != 0 || st4.UI.MainViewMode != "list" {
		t.Fatalf("无可用 .bak 时应重置为默认状态: %+v err=%v", st4, err)
	}
	corrupts2, _ := filepath.Glob(filepath.Join(s3.StateDir(), "state.corrupt-*.json"))
	if len(corrupts2) != 1 {
		t.Fatalf("损坏文件必须改名保留而不是直接删除: %v", corrupts2)
	}
	assertAppsSentinelUntouched(t, dir2)

	// 场景 C：更高 schema_version 不覆盖原文件
	s5, dir3 := newTestStateStore(t)
	future := []byte(`{"schema_version":999,"ui":{"main_view_mode":"grid"}}`)
	_ = os.WriteFile(s5.StateJSONPath(), future, 0o644)
	s6, _ := NewStore(dir3)
	_, _ = s6.Load()
	after, _ := os.ReadFile(s5.StateJSONPath())
	if !bytes.Equal(after, future) {
		t.Fatal("更高 schema_version 的 state.json 绝不能被覆盖或改名")
	}
	_ = corrupts
	assertAppsSentinelUntouched(t, dir3)
}

func TestReleaseCacheBodyAndPathSafety(t *testing.T) {
	s, _ := newTestStateStore(t)
	now := "2026-12-29T10:00:00Z"
	rels := []github.Release{
		{ID: 101, TagName: "v1.2.0", PublishedAt: &now, Assets: []github.Asset{{ID: 7, Name: "tool-win-x64.zip", Size: 12345}}},
	}
	if err := s.SaveReleaseList("app-x", rels); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadReleaseList("app-x")
	if err != nil || len(got) != 1 || got[0].Assets[0].Name != "tool-win-x64.zip" {
		t.Fatalf("Release 列表缓存往返失败: %+v %v", got, err)
	}
	if _, err := s.LoadReleaseList("never-cached"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("无缓存应返回 ErrNotFound，got %v", err)
	}

	body := "# Release v1.2.0\n\n中文说明 + emoji ✓\n"
	relPath, n, err := s.SaveReleaseBody("app-x", body)
	if err != nil || relPath != "release-notes/app-x.md" || n != len(body) {
		t.Fatalf("SaveReleaseBody 返回值错误: %q %d %v", relPath, n, err)
	}
	readBack, err := s.LoadReleaseBody("app-x", relPath)
	if err != nil || readBack != body {
		t.Fatalf("LoadReleaseBody 读取不一致: %q %v", readBack, err)
	}
	// 路径逃逸防御：若 state.json 被手改成 ../../apps.json 必须拒绝
	if _, err := s.LoadReleaseBody("app-x", "../../apps.json"); err == nil {
		t.Fatal("路径逃逸 relPath 必须被拒绝")
	}
	// 非法 appID 含分隔符拒绝
	if err := s.SaveReleaseList("../evil", rels); err == nil {
		t.Fatal("含 ../ 的 appID 必须被拒绝")
	}
}

func TestBaselineOwnershipAndRollbackSwap(t *testing.T) {
	s, _ := newTestStateStore(t)
	b := domain.Baseline{InstalledDir: `D:\Apps\Pot`, Files: []domain.BaselineFileInfo{
		{P: `resources\app.asar`, S: 100, M: 111}, {P: "pot.exe", S: 200, M: 222},
	}}
	if err := s.SaveBaseline("app-b", b); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadBaseline("app-b")
	if err != nil || got.AppID != "app-b" || got.SchemaVersion != 1 || len(got.Files) != 2 {
		t.Fatalf("LoadBaseline: %+v %v", got, err)
	}
	// 归属不符：伪造 app_id 为别的软件必须拒绝
	foreign := filepath.Join(s.baselinesDir, "app-b.json")
	fb, _ := json.Marshal(domain.Baseline{AppID: "OTHER-APP", Files: []domain.BaselineFileInfo{}})
	_ = os.WriteFile(foreign, fb, 0o644)
	if _, err := s.LoadBaseline("app-b"); err == nil || !strings.Contains(err.Error(), "归属不符") {
		t.Fatalf("基线归属不符必须拒绝: %v", err)
	}
	// 路径逃逸的基线拒绝写入
	bad := domain.Baseline{Files: []domain.BaselineFileInfo{{P: "../evil.dll", S: 1}}}
	if err := s.SaveBaseline("app-b", bad); err == nil {
		t.Fatal("基线包含 ../ 逃逸路径必须拒绝")
	}

	// 成对交换回滚基线
	_ = s.SaveBaseline("app-r", domain.Baseline{InstalledDir: `D:\Apps\R`, Files: []domain.BaselineFileInfo{{P: "cfg.json", S: 2}}})
	_ = s.SaveBackupBaseline("app-r", domain.Baseline{InstalledDir: `D:\Apps\R`, Files: []domain.BaselineFileInfo{{P: "cfg.json", S: 1}}})
	sw, err := s.SwapRollbackBaselines("app-r")
	if err != nil || len(sw.Files) != 1 || sw.Files[0].S != 1 {
		t.Fatalf("回滚基线交换失败: %+v %v", sw, err)
	}
	backBak, _ := s.LoadBackupBaseline("app-r")
	if backBak.Files[0].S != 2 {
		t.Fatalf("交换后备份基线应保存原当前基线: %+v", backBak)
	}
}

func TestJournalPersistenceAndCorruptListing(t *testing.T) {
	s, _ := newTestStateStore(t)
	j := TxJournal{
		AppID: "6f2b9c40-1a2b-4c3d", Kind: "update",
		Target: `D:\Apps\Pot`, Staging: `D:\Apps\.ghstash-staging-6f2b9c40`, Backup: `D:\Apps\.ghstash-backup-6f2b9c40`,
		KeepBackup: true, HadPreviousInstall: true, TargetTag: "3.0.7", Step: TxStepOldMoved,
	}
	if err := s.SaveJournal(j); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadJournal("6f2b9c40-1a2b-4c3d")
	if err != nil || got.Step != TxStepOldMoved || got.TargetTag != "3.0.7" {
		t.Fatalf("LoadJournal 不符: %+v %v", got, err)
	}
	// 写入一个损坏的 journal
	_ = os.WriteFile(filepath.Join(s.StateDir(), "tx-deadbeef.json"), []byte("{bad"), 0o644)
	valid, corrupt, err := s.ListJournals()
	if err != nil || len(valid) != 1 || len(corrupt) != 1 {
		t.Fatalf("ListJournals 分类错误: valid=%d corrupt=%d err=%v", len(valid), len(corrupt), err)
	}
	if err := s.DeleteJournal("6f2b9c40-1a2b-4c3d"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoadJournal("6f2b9c40-1a2b-4c3d"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("删除后应返回 ErrNotFound: %v", err)
	}
}
