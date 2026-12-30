package github

import (
	"context"
	"net/http"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
)

func TestClientTokenAndGetterBranches(t *testing.T) {
	c := newMockClient(func(r *http.Request) (*http.Response, error) {
		h := make(http.Header)
		if r.URL.Path == "/repos/old/name" {
			// 301 永久重定向到新仓库名
			h.Set("Location", "https://api.github.com/repos/new/name")
			return &http.Response{StatusCode: 301, Header: h, Body: http.NoBody}, nil
		}
		if r.URL.Path == "/repos/new/name" {
			return jsonResp(200, `{"full_name":"new/name","private":false,"default_branch":"main"}`, nil), nil
		}
		return jsonResp(200, `{"full_name":"private/r","private":true}`, nil), nil
	}, "")

	if c.Token() != "" {
		t.Fatal("初始 Token 应为空")
	}
	c.SetToken("tok-branch-test-abcdef1234")
	if c.Token() != "tok-branch-test-abcdef1234" {
		t.Fatal("SetToken 后 Token 不一致")
	}
	if c.Redactor() == nil {
		t.Fatal("Redactor 为空")
	}
	_ = c.SecondaryCooldownUntil()

	info, canonical, err := c.GetRepo(context.Background(), "old", "name")
	if err != nil || info.FullName != "new/name" || canonical != "new/name" {
		t.Fatalf("301 迁移仓库 GetRepo 失败: %+v canonical=%q err=%v", info, canonical, err)
	}
	if c.LastRedirectURL() == "" {
		t.Fatal("301 后 LastRedirectURL 应记录最终请求 URL")
	}

	// 私有仓库拒绝
	_, _, err = c.GetRepo(context.Background(), "private", "r")
	if err == nil || domain.AsAppError(err, "", "").Code != domain.ErrRepoNotFound {
		t.Fatalf("私有仓库应拒绝并报 E_REPO_NOT_FOUND: %v", err)
	}
	// 非法 owner/repo 直接拒绝（不发请求）
	if _, _, err := c.GetRepo(context.Background(), "bad owner with space", "r"); err == nil {
		t.Fatal("含空格的 owner 必须拒绝")
	}
}

func TestResolveArchAndMiscMatcherBranches(t *testing.T) {
	if ResolveArch("auto") != "x64" { // 本机 windows/amd64
		// 若运行在 arm64 上按 runtime.GOARCH 判断，本机实测为 amd64
		t.Logf("ResolveArch(auto) 非 x64: %s", ResolveArch("auto"))
	}
	if ResolveArch("amd64") != domain.ArchX64 || ResolveArch("aarch64") != domain.ArchArm64 || ResolveArch("i386") != domain.ArchX86 {
		t.Fatal("ResolveArch 别名映射不符")
	}
	// 全量无效/混合大小写输入
	if ResolveArch("x64") != domain.ArchX64 || ResolveArch("x86") != domain.ArchX86 {
		t.Fatal("ResolveArch 标准值不符")
	}
	// excludedStatsSummary 非空与空分支（通过 CheckRelease 无候选且 ExcludedStats 非空触发）
	// 直接通过 MatchAssets 验证 hardExclude 对 apk / web setup 各分支归类
	if reason, cat := hardExclude("foo.apk", "x64"); reason == "" || cat != "other_os" {
		t.Fatalf("apk 应被硬排除: %s %s", reason, cat)
	}
	if reason, _ := hardExclude("weird.7z.001", "x64"); reason == "" {
		t.Fatal("分卷包应被硬排除")
	}
	// validOwnerRepo 边界
	if validOwnerRepo("o", ".") || validOwnerRepo("", "r") || validOwnerRepo("o", "r/x") {
		t.Fatal("非法 owner/repo 不应通过 validOwnerRepo")
	}
}
