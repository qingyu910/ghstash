package config

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
)

func TestConfigStoreMiscBranchesAndFilters(t *testing.T) {
	s, dataDir := newTestStore(t)
	ctx := context.Background()
	if s.ConfigPath() != filepath.Join(dataDir, "config.toml") || s.AppsPath() != filepath.Join(dataDir, "apps.json") || s.DataDir() != dataDir {
		t.Fatal("Store 路径访问器不符")
	}
	// NewStore 空路径报错；对已存在的文件路径当目录用报错
	if _, err := NewStore("   ", StoreOptions{}); err == nil {
		t.Fatal("空白 dataDir 应报错")
	}
	fileP := filepath.Join(dataDir, "plain-file")
	_ = os.WriteFile(fileP, []byte("x"), 0o644)
	if _, err := NewStore(fileP, StoreOptions{}); err == nil {
		t.Fatal("把普通文件当 data 目录应报错")
	}

	// SortAppsByName 大小写稳定排序
	apps := []domain.AppEntry{{ID: "1", Name: "beta"}, {ID: "2", Name: "Alpha"}, {ID: "3", Name: "alpha"}}
	sorted := SortAppsByName(apps)
	if sorted[0].Name != "Alpha" && sorted[0].Name != "alpha" {
		t.Fatalf("SortAppsByName 排序错误: %+v", sorted)
	}
	if sorted[len(sorted)-1].Name != "beta" {
		t.Fatalf("SortAppsByName 末位应为 beta: %+v", sorted)
	}
	// 深拷贝验证
	sorted[0].Name = "HACK"
	if apps[0].Name != "beta" {
		t.Fatal("SortAppsByName 不应修改原切片元素")
	}
	if len(SortAppsByName(nil)) != 0 {
		t.Fatal("SortAppsByName(nil) 应返回空切片")
	}

	// ShouldProcessExternalFile 过滤临时文件 / .bak / 非目标文件 / 自写回声
	if s.ShouldProcessExternalFile("random.txt") || s.ShouldProcessExternalFile("config.toml.bak") || s.ShouldProcessExternalFile(".config.toml.tmp-123") {
		t.Fatal("非目标或临时文件不应触发外部重载")
	}
	// 刚 Load 后自写文件回声被抑制
	if s.ShouldProcessExternalFile("config.toml") {
		t.Fatal("Load 刚生成默认 config.toml 后应视为自写回声")
	}
	// 外部修改后则应处理
	_ = os.WriteFile(s.ConfigPath(), append(DefaultSettingsTemplate(`D:\Apps`), '\n'), 0o644)
	if !s.ShouldProcessExternalFile("CONFIG.TOML") {
		t.Fatal("外部手改 config.toml（大小写不同）应被识别为需要处理")
	}

	// ConflictError.Error() 与 shortHash 不同长度分支
	ce1 := &ConflictError{Path: "/tmp/config.toml", ExpectedHash: "1234567890abcdef", ActualHash: ""}
	if !strings.Contains(ce1.Error(), "1234567890") || !strings.Contains(ce1.Error(), "config.toml") {
		t.Fatalf("ConflictError.Error() 格式异常: %s", ce1.Error())
	}
	ce2 := &ConflictError{Path: "apps.json", ExpectedHash: "abc", ActualHash: "def"}
	_ = ce2.Error()

	// 未配置 ProxySecretSink 时带密码 proxy_url 拒绝落盘（绝不把密码写进 TOML）
	next := s.Settings()
	next.ProxyMode = domain.ProxyCustom
	next.ProxyURL = "http://u:pw123@127.0.0.1:7890"
	_, err := s.SaveSettings(ctx, next, s.SettingsBaseHash(), SaveSettingsOptions{})
	if domain.AsAppError(err, "", "").Code != domain.ErrConfigParse {
		t.Fatalf("无 sink 时应拒绝带密码代理地址: %v", err)
	}
	disk, _ := os.ReadFile(s.ConfigPath())
	if strings.Contains(string(disk), "pw123") {
		t.Fatal("拒绝时绝不能把密码写入 config.toml")
	}
}

func TestAppsParseEdgeCasesAndSaveValidationErrors(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()

	// 尾部多余 JSON 内容拒绝
	if _, err := parseAppsBytes([]byte(`{"schema_version":1,"apps":[]} {"extra":1}`)); err == nil {
		t.Fatal("JSON 尾部多余内容应被拒绝")
	}
	// 更高 schema_version 拒绝
	if _, err := parseAppsBytes([]byte(`{"schema_version":999,"apps":[]}`)); err == nil {
		t.Fatal("更高 schema_version 的 apps.json 应拒绝读取覆盖")
	}
	// 空文件与未知字段拒绝
	if _, err := parseAppsBytes([]byte("   ")); err == nil {
		t.Fatal("空白 apps.json 应报错")
	}
	if _, err := parseAppsBytes([]byte(`{"schema_version":1,"apps":[],"unknown_root":true}`)); err == nil {
		t.Fatal("未知根字段应触发严格解码报错")
	}
	// null apps 归一化为 [] 并合法写出
	apps, err := parseAppsBytes([]byte(`{"schema_version":1,"apps":null}`))
	if err != nil || apps == nil || len(apps) != 0 {
		t.Fatalf("apps:null 应归一化为非 nil 空切片: %#v %v", apps, err)
	}

	// 重复 ID 在保存前被拦截
	_, err = s.SaveApps(ctx, []domain.AppEntry{
		{ID: "dup", Name: "One"}, {ID: "dup", Name: "Two"},
	}, "", SaveAppsOptions{})
	if err == nil {
		t.Fatal("重复 ID 保存必须失败")
	}
	// 保留名 CON.txt 拒绝
	_, err = s.SaveApps(ctx, []domain.AppEntry{{ID: "x1", Name: "CON.txt"}}, "", SaveAppsOptions{})
	if err == nil {
		t.Fatal("保留设备名 CON.txt 必须拒绝")
	}
	// 无效 arch / package_preference / extractor / 重复 id 的 ValidateApps 分支
	for _, bad := range []domain.AppEntry{
		{ID: "1", Name: "A", Arch: "mips"},
		{ID: "1", Name: "A", PackagePreference: "weird"},
		{ID: "1", Name: "A", Extractor: "winrar"},
	} {
		if err := ValidateApps([]domain.AppEntry{bad}, `D:\Apps`); err == nil {
			t.Fatalf("非法字段应被 ValidateApps 拒绝: %+v", bad)
		}
	}
	// Merge SaveApps 时磁盘损坏文件拒绝在其上盲合
	_ = os.WriteFile(s.AppsPath(), []byte("{bad"), 0o644)
	_, err = s.SaveApps(ctx, nil, "", SaveAppsOptions{Merge: true, EditedApps: []domain.AppEntry{{ID: "1", Name: "A"}}})
	if domain.AsAppError(err, "", "").Code != domain.ErrConfigParse {
		t.Fatalf("磁盘 apps.json 损坏时 Merge 必须拒绝: %v", err)
	}

	// Settings Merge 磁盘损坏拒绝合并
	_ = os.WriteFile(s.ConfigPath(), []byte("bad = ["), 0o644)
	_, err = s.SaveSettings(ctx, s.Settings(), s.SettingsBaseHash(), SaveSettingsOptions{Merge: true})
	if domain.AsAppError(err, "", "").Code != domain.ErrConfigParse {
		t.Fatalf("磁盘 config.toml 损坏时 Merge 必须拒绝: %v", err)
	}
}
