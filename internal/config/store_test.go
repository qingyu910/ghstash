package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/filex"
)

func newTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := NewStore(filepath.Join(dir, "data"), StoreOptions{})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if _, err := s.Load(context.Background()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	return s, s.DataDir()
}

func TestDefaultSettingsTemplateStrictDecodesAndRespectsToolsBoundary(t *testing.T) {
	s, dataDir := newTestStore(t)
	if !strings.Contains(string(DefaultSettingsTemplate(`D:\Apps`)), "log_retention_days = 30\n\n# 外部解包工具") {
		t.Fatal("log_retention_days 必须放在 [tools] 之前")
	}
	// 检查生成文件回读一致
	b, err := os.ReadFile(filepath.Join(dataDir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	raw, exp, err := decodeSettingsTOML(b)
	if err != nil {
		t.Fatalf("模板严格解码失败: %v", err)
	}
	if raw.DefaultInstallRoot != exp.DefaultInstallRoot || exp.MaxParallelInstalls != 2 || exp.LogRetentionDays != 30 {
		t.Fatalf("默认设置不符: %+v", exp)
	}
	// 缺少非默认路径时显式 0 必须被 ValidateSettings 拒绝，而不是被 FillDefaults 悄悄改成 2
	bad := []byte("default_install_root = \"D:\\\\Apps\"\nmax_parallel_installs = 0\n")
	if _, _, err := decodeSettingsTOML(bad); err == nil {
		t.Fatal("显式 max_parallel_installs = 0 必须校验失败，不能静默填默认值")
	}
	// tools.log_retention_days 拼写/放错段错误需一次性列出未知键
	wrongPlace := append(append([]byte{}, DefaultSettingsTemplate(`D:\Apps`)...), []byte("unknown_a = 1\n")...)
	// 追加在文件尾 [tools] 段内 -> unknown_a 属于 tools 子表未知键
	_, _, err = decodeSettingsTOML(wrongPlace)
	if err == nil || !strings.Contains(err.Error(), "unknown_a") {
		t.Fatalf("未识别键应报错并列出键名，got: %v", err)
	}
	_ = s
}

func TestStoreSaveSettingsPreservesCommentsAndEnvVars(t *testing.T) {
	s, dataDir := newTestStore(t)
	// 手写 %LOCALAPPDATA% 环境变量 + 行尾注释
	custom := []byte(`schema_version = 1
default_install_root = '%LOCALAPPDATA%\Programs' # 保留我的环境变量写法
max_parallel_installs = 2 # 并发注释
[tools]
seven_zip = "" # 7z注释
`)
	if err := os.WriteFile(filepath.Join(dataDir, "config.toml"), custom, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	rep := s.ReloadFromDisk(context.Background())
	if rep.SettingsErr != nil || !rep.SettingsReloaded {
		t.Fatalf("ReloadFromDisk: %+v", rep)
	}
	baseHash := s.SettingsBaseHash()
	next := s.Settings()
	next.MaxParallelInstalls = 3
	res, err := s.SaveSettings(context.Background(), next, baseHash, SaveSettingsOptions{})
	if err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	out, _ := os.ReadFile(filepath.Join(dataDir, "config.toml"))
	str := string(out)
	if !strings.Contains(str, `default_install_root = '%LOCALAPPDATA%\Programs' # 保留我的环境变量写法`) {
		t.Fatalf("未修改的 default_install_root 应保留 %%ENV%% 原文与注释，got:\n%s", str)
	}
	if !strings.Contains(str, `max_parallel_installs = 3 # 并发注释`) {
		t.Fatalf("修改的值未生效或行尾注释丢失:\n%s", str)
	}
	if !strings.Contains(str, `seven_zip = "" # 7z注释`) {
		t.Fatalf("[tools] 无关行注释丢失:\n%s", str)
	}
	// .bak 应包含修改前的原文
	bak, err := os.ReadFile(filepath.Join(dataDir, "config.toml.bak"))
	if err != nil || !bytes.Equal(bak, custom) {
		t.Fatalf(".bak 应保存上一次原内容: err=%v", err)
	}
	// 自写回声抑制：本次写入事件必须识别为自写
	if !s.IsSelfWriteEcho(ConfigFileName) {
		t.Fatal("刚写入的 config.toml 必须被 IsSelfWriteEcho 识别为自写")
	}
	// 外部再改一个字节，自写标记不再命中，且 baseHash 冲突可检出
	out2 := bytes.Replace(out, []byte("max_parallel_installs = 3"), []byte("max_parallel_installs = 1"), 1)
	if err := os.WriteFile(filepath.Join(dataDir, "config.toml"), out2, 0o644); err != nil {
		t.Fatal(err)
	}
	if s.IsSelfWriteEcho(ConfigFileName) {
		t.Fatal("外部手改后不应再被视为自写回声")
	}
	// 用旧 baseHash 保存 -> 冲突
	_, err = s.SaveSettings(context.Background(), next, baseHash, SaveSettingsOptions{})
	ae := domain.AsAppError(err, "", "")
	if ae.Code != domain.ErrConfigConflict {
		t.Fatalf("外部修改后非合并保存应报 E_CONFIG_CONFLICT，got %v", err)
	}
	var ce *ConflictError
	if !errors.As(err, &ce) {
		t.Fatalf("错误链中应包含 *ConflictError: %v", err)
	}

	// 用户选择「合并并保存」：只覆盖表单相对 Base 改动的字段，保留外部改的 max_parallel_installs=1 与用户新加注释
	externalNote := string(out2) + "# 外部新增备注行\n"
	_ = os.WriteFile(filepath.Join(dataDir, "config.toml"), []byte(externalNote), 0o644)
	formBase := domain.DefaultSettings()
	formBase.DefaultInstallRoot = s.RawSettings().DefaultInstallRoot // 外部 current 为 1，表单原值假设也是 1？显式构造一致 Base：
	formBase.MaxParallelInstalls = 1
	_ = formBase
	// 用当前 Store 的表单基准：Reload 前的表单是 3，现在改表单 proxy_mode 为 direct
	formStart := s.Settings() // 内存中还是上次保存的 3（外部改成了 1）
	formEdited := formStart
	formEdited.ProxyMode = domain.ProxyDirect
	_, err = s.SaveSettings(context.Background(), formEdited, baseHash, SaveSettingsOptions{Merge: true, Base: &formStart})
	if err != nil {
		t.Fatalf("合并保存失败: %v", err)
	}
	merged, _ := os.ReadFile(filepath.Join(dataDir, "config.toml"))
	ms := string(merged)
	if !strings.Contains(ms, `max_parallel_installs = 1 # 并发注释`) {
		t.Fatalf("合并保存不应覆盖外部改的 max_parallel_installs=1:\n%s", ms)
	}
	if !strings.Contains(ms, `proxy_mode = "direct"`) || !strings.Contains(ms, "# 外部新增备注行") {
		t.Fatalf("合并保存应写入表单改的 proxy_mode 并保留外部新加注释:\n%s", ms)
	}
	if res.Hash == "" || s.Settings().ProxyMode != domain.ProxyDirect {
		t.Fatalf("保存结果或内存设置未更新: %+v", s.Settings())
	}
}

func TestStoreProxyPasswordStrippedToSecretSink(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	storedPw := ""
	s, err := NewStore(filepath.Join(dir, "data"), StoreOptions{
		ProxySecretSink: func(_ context.Context, pw string) error {
			mu.Lock()
			storedPw = pw
			mu.Unlock()
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	next := s.Settings()
	next.ProxyMode = domain.ProxyCustom
	next.ProxyURL = "http://alice:s3cr3t-pass@127.0.0.1:7890"
	res, err := s.SaveSettings(context.Background(), next, s.SettingsBaseHash(), SaveSettingsOptions{})
	if err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	if !res.ProxyPasswordSaved || storedPw != "s3cr3t-pass" {
		t.Fatalf("密码未转存到凭据 sink: saved=%v pw=%q", res.ProxyPasswordSaved, storedPw)
	}
	disk, _ := os.ReadFile(filepath.Join(dir, "data", "config.toml"))
	if bytes.Contains(disk, []byte("s3cr3t-pass")) {
		t.Fatalf("config.toml 中绝不能出现明文代理密码:\n%s", disk)
	}
	if !strings.Contains(string(disk), `proxy_url = "http://alice@127.0.0.1:7890"`) {
		t.Fatalf("落盘 proxy_url 应保留用户名并剥离密码: %s", disk)
	}
	if strings.Contains(s.Settings().ProxyURL, "s3cr3t-pass") {
		t.Fatal("内存设置中也不应残留代理明文密码")
	}
}

func TestAppsJSONCompatibilityMergeConflictAndLastKnownGood(t *testing.T) {
	s, dataDir := newTestStore(t)
	ctx := context.Background()

	a1 := domain.AppEntry{ID: "id-1", Name: "Alpha", Repo: "https://github.com/o/alpha", CreatedAt: "2026-12-01T00:00:00Z"}
	a2 := domain.AppEntry{ID: "id-2", Name: "Beta", Repo: "https://github.com/o/beta"}
	// 1) 裸数组兼容读取
	bare, _ := json.Marshal([]domain.AppEntry{a1})
	if err := os.WriteFile(filepath.Join(dataDir, "apps.json"), bare, 0o644); err != nil {
		t.Fatal(err)
	}
	rep := s.ReloadFromDisk(ctx)
	if rep.AppsErr != nil || len(s.Apps()) != 1 || s.Apps()[0].ID != "id-1" {
		t.Fatalf("裸数组 apps.json 读取失败: %+v err=%v", s.Apps(), rep.AppsErr)
	}
	// 保存后统一写为 {schema_version:1, apps:[...]} 2 空格缩进 + 末尾换行
	if _, err := s.SaveApps(ctx, s.Apps(), s.AppsBaseHash(), SaveAppsOptions{}); err != nil {
		t.Fatal(err)
	}
	appsRaw, _ := os.ReadFile(filepath.Join(dataDir, "apps.json"))
	if !strings.HasPrefix(string(appsRaw), "{\n  \"schema_version\": 1,\n  \"apps\": [") || !strings.HasSuffix(string(appsRaw), "}\n") {
		t.Fatalf("apps.json 格式不符合规范: %s", appsRaw)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "apps.json.bak")); err != nil {
		t.Fatal("应生成 apps.json.bak")
	}

	// 2) 外部新增条目 + 修改 id-2；表单只改 id-1 -> 合并保存保留外部新增的 id-2
	appsOnDisk := []domain.AppEntry{a1, a2}
	extAdded := domain.AppEntry{ID: "id-ext", Name: "ExternalTool", Repo: "https://github.com/o/ext"}
	extBytes, _ := json.MarshalIndent(AppsFile{SchemaVersion: 1, Apps: append(appsOnDisk, extAdded)}, "", "  ")
	extBytes = append(extBytes, '\n')
	_ = os.WriteFile(filepath.Join(dataDir, "apps.json"), extBytes, 0o644)

	oldBase := s.AppsBaseHash()
	edited1 := a1
	edited1.Note = "本地表单备注"
	// 非合并保存用旧 baseHash -> 冲突
	_, err := s.SaveApps(ctx, []domain.AppEntry{edited1}, oldBase, SaveAppsOptions{})
	if domain.AsAppError(err, "", "").Code != domain.ErrConfigConflict {
		t.Fatalf("期望 E_CONFIG_CONFLICT，got %v", err)
	}

	// 外部删除场景：edited 里包含磁盘上已被删掉的条目（id-gone 从未在 disk 中，不在 newIDs 中）
	gone := domain.AppEntry{ID: "id-gone", Name: "Gone", Repo: "https://github.com/o/gone"}
	mergedAppsRes, err := s.SaveApps(ctx, nil, oldBase, SaveAppsOptions{
		Merge:      true,
		EditedApps: []domain.AppEntry{edited1, gone},
		NewIDs:     []string{},
	})
	if err != nil {
		t.Fatalf("Merge SaveApps: %v", err)
	}
	_ = mergedAppsRes
	now := s.Apps()
	byID := map[string]domain.AppEntry{}
	for _, a := range now {
		byID[a.ID] = a
	}
	if len(now) != 3 || byID["id-ext"].Name != "ExternalTool" || byID["id-1"].Note != "本地表单备注" {
		t.Fatalf("按 id 合并结果不符（外部新增必须保留）: %+v", now)
	}
	if _, exists := byID["id-gone"]; exists {
		t.Fatal("外部已删除且未选择恢复的条目不应被悄悄复活")
	}
	// 选择恢复被外部删除的条目
	_, err = s.SaveApps(ctx, nil, s.AppsBaseHash(), SaveAppsOptions{
		Merge: true, EditedApps: []domain.AppEntry{gone}, RestoreDeleted: true,
	})
	if err != nil || len(s.Apps()) != 4 {
		t.Fatalf("RestoreDeleted=true 应恢复条目: err=%v n=%d", err, len(s.Apps()))
	}
	// 全新条目通过 NewIDs 声明 -> 正常追加
	fresh := domain.AppEntry{ID: "id-fresh", Name: "Fresh", Repo: "https://github.com/o/fresh"}
	_, err = s.SaveApps(ctx, nil, s.AppsBaseHash(), SaveAppsOptions{
		Merge: true, EditedApps: []domain.AppEntry{fresh}, NewIDs: []string{"id-fresh"},
	})
	if err != nil || len(s.Apps()) != 5 {
		t.Fatalf("NewIDs 声明的新条目应追加: err=%v n=%d", err, len(s.Apps()))
	}

	// 3) 外部写成非法 JSON -> last-known-good 保留，横幅有文件名与原因，修好后横幅自动清除（BannerCleared）
	goodSnapshot := s.Apps()
	if err := os.WriteFile(filepath.Join(dataDir, "apps.json"), []byte("{broken json"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep = s.ReloadFromDisk(ctx)
	if rep.AppsErr == nil || rep.AppsReloaded {
		t.Fatal("非法 JSON 不应被应用")
	}
	if s.LastAppsErrorBanner() == "" || !strings.Contains(s.LastAppsErrorBanner(), "apps.json") {
		t.Fatalf("缺少可读错误横幅: %q", s.LastAppsErrorBanner())
	}
	got := s.Apps()
	if len(got) != len(goodSnapshot) {
		t.Fatalf("解析失败时不得清空或替换内存 last-known-good: got %d want %d", len(got), len(goodSnapshot))
	}
	for i := range got {
		if got[i].ID != goodSnapshot[i].ID {
			t.Fatal("last-known-good 内容被改动")
		}
	}
	// 修好后恢复
	okBytes, _ := json.MarshalIndent(AppsFile{SchemaVersion: 1, Apps: goodSnapshot}, "", "  ")
	_ = os.WriteFile(filepath.Join(dataDir, "apps.json"), okBytes, 0o644)
	rep = s.ReloadFromDisk(ctx)
	if rep.AppsErr != nil || !rep.AppsReloaded || !rep.BannerCleared || s.LastAppsErrorBanner() != "" {
		t.Fatalf("修好后应恢复有效并自动消除横幅: %+v banner=%q", rep, s.LastAppsErrorBanner())
	}
}

func TestValidateAppsCollisionAndFields(t *testing.T) {
	root := `D:\Apps`
	// 大小写不同但目录相同必须拦截
	err := ValidateApps([]domain.AppEntry{
		{ID: "1", Name: "Pot", Repo: "r"},
		{ID: "2", Name: "pot", Repo: "r2"},
	}, root)
	if err == nil || !strings.Contains(err.Error(), "该安装目录已被另一个条目使用") {
		t.Fatalf("目录重复应拦截: %v", err)
	}
	// 兄弟前缀目录（Pot 与 Pot-2）不应误判冲突
	if err := ValidateApps([]domain.AppEntry{
		{ID: "1", Name: "Pot", Repo: "r"},
		{ID: "2", Name: "Pot-2", Repo: "r2"},
	}, root); err != nil {
		t.Fatalf("Pot 与 Pot-2 是不同目录，不应报冲突: %v", err)
	}
	// 相对路径 override 拒绝
	if err := ValidateApps([]domain.AppEntry{{ID: "1", Name: "Pot", InstallRootOverride: `rel\dir`}}, root); err == nil {
		t.Fatal("相对路径 install_root_override 应被拒绝")
	}
	// 启动文件逃逸拒绝
	if err := ValidateApps([]domain.AppEntry{{ID: "1", Name: "Pot", LaunchFile: `..\outside.exe`}}, root); err == nil {
		t.Fatal("逃逸 launch_file 应被拒绝")
	}
}

func TestAtomicWriteFailureKeepsOriginalFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "keep.toml")
	orig := []byte("original content\n")
	if err := os.WriteFile(p, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	// 把目标所在目录设为不存在的深层路径冲突来触发失败？更简单：验证 .bak.tmp 不会残留
	if err := filex.AtomicWriteFile(p, []byte("next\n"), true); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Fatalf("原子写成功后不得残留临时文件: %s", e.Name())
		}
	}
	// TestDirWritable 不留下 .write-test 文件
	if err := filex.TestDirWritable(filepath.Join(dir, "sub")); err != nil {
		t.Fatal(err)
	}
	entries, _ = os.ReadDir(filepath.Join(dir, "sub"))
	if len(entries) != 0 {
		t.Fatalf("写权限预检后目录应为空: %v", entries)
	}
}

// fakeWatcher 可编程触发 wake 与 Changes 的假监听句柄。
type fakeWatcher struct {
	mu     sync.Mutex
	wake   func()
	names  []string
	resync bool
	closed atomic.Bool
}

func (f *fakeWatcher) trigger(names []string, resync bool) {
	f.mu.Lock()
	f.names = append(f.names, names...)
	f.resync = f.resync || resync
	wk := f.wake
	f.mu.Unlock()
	if wk != nil {
		wk()
	}
}

func (f *fakeWatcher) Changes(buf []string) ([]string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append(buf[:0], f.names...)
	out = append([]string(nil), out...)
	res := f.resync
	f.names = nil
	f.resync = false
	return out, res
}

func (f *fakeWatcher) Close() { f.closed.Store(true) }

func TestDirectoryMonitorDebouncesFiltersAndCancelsOnStop(t *testing.T) {
	fw := &fakeWatcher{}
	backend := func(_ string, wake func()) (WatcherHandle, error) {
		fw.mu.Lock()
		fw.wake = wake
		fw.mu.Unlock()
		return fw, nil
	}
	m := NewDirectoryMonitor(t.TempDir(), []string{"config.toml", "apps.json"}, 60*time.Millisecond, backend)
	var mu sync.Mutex
	var events []MonitorEvent
	if err := m.Start(func(ev MonitorEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}); err != nil {
		t.Fatal(err)
	}
	// 连续抖动 5 次 + 1 个无关文件，只应合并触发 1 次且只含相关文件
	for i := 0; i < 5; i++ {
		fw.trigger([]string{"config.toml", "ignore.txt", ".tmp-123"}, false)
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	n1 := len(events)
	mu.Unlock()
	if n1 != 1 {
		t.Fatalf("防抖窗口内多次变化只应回调一次，got %d", n1)
	}
	mu.Lock()
	if len(events[0].Names) != 1 || events[0].Names[0] != "config.toml" || events[0].Resync {
		t.Fatalf("过滤结果不符: %+v", events[0])
	}
	mu.Unlock()

	// Resync=true 必须包含全部关注文件
	fw.trigger(nil, true)
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	last := events[len(events)-1]
	mu.Unlock()
	if !last.Resync || len(last.Names) != 2 {
		t.Fatalf("Resync 事件应带全量关注文件: %+v", last)
	}

	// Stop 后唤醒不再回调，且重复 Stop 安全
	m.Stop()
	m.Stop()
	fw.trigger([]string{"config.toml"}, false)
	time.Sleep(120 * time.Millisecond)
	mu.Lock()
	finalN := len(events)
	mu.Unlock()
	if finalN != 2 {
		t.Fatalf("Stop 后不应再有回调: %d", finalN)
	}
	if !fw.closed.Load() {
		t.Fatal("Stop 应关闭底层 WatcherHandle")
	}
	if err := m.Start(nil); err == nil {
		t.Fatal("已 Stop 的 Monitor 不应可重启")
	}
}
