package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/netx"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResp(status int, body string, hdr map[string]string) *http.Response {
	h := make(http.Header)
	for k, v := range hdr {
		h.Set(k, v)
	}
	if _, ok := h["Content-Type"]; !ok {
		h.Set("Content-Type", "application/json")
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func newMockClient(rt roundTripFunc, token string) *Client {
	tr := &mockTransportWithRedirect{rt: rt}
	hc := &http.Client{Transport: tr, CheckRedirect: netx.CheckRedirect}
	c := NewClient(Options{
		HTTPClient: hc,
		Token:      token,
		Redactor:   netx.NewRedactor(token, ""),
	})
	// 测试加速：退避缩到毫秒级（生产默认 1s/3s 与 60s/120s 保持不变）
	c.networkRetryDelays = []time.Duration{time.Millisecond, 2 * time.Millisecond}
	c.secondaryRetryDelays = []time.Duration{time.Millisecond, 2 * time.Millisecond}
	return c
}

// mockTransportWithRedirect 让 http.Client 正常处理重定向，同时在真正发网络前拦截 RoundTrip：
// 每次 RoundTrip 前模拟 http.Transport 的跨域处理，由 http.Client.CheckRedirect 负责策略。
type mockTransportWithRedirect struct {
	rt roundTripFunc
}

func (m *mockTransportWithRedirect) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := m.rt(r)
	if resp != nil {
		resp.Request = r
	}
	return resp, err
}

func TestParseRepoInputStrictHost(t *testing.T) {
	for _, in := range []string{
		"BurntSushi/ripgrep",
		"https://github.com/BurntSushi/ripgrep",
		"https://github.com/BurntSushi/ripgrep/",
		"https://github.com/BurntSushi/ripgrep.git",
		"https://github.com/BurntSushi/ripgrep/releases/tag/14.1.1",
		"http://www.github.com/BurntSushi/ripgrep",
	} {
		o, r, u, err := ParseRepoInput(in)
		if err != nil || o != "BurntSushi" || r != "ripgrep" || u != "https://github.com/BurntSushi/ripgrep" {
			t.Fatalf("合法输入解析失败 %q: %s %s %s %v", in, o, r, u, err)
		}
	}
	for _, bad := range []string{
		"", "just-a-word", "https://gitlab.com/a/b", "https://evil.com/github.com/a/b",
		"https://github.com@evil.com/a/b", "https://github.com/onlyowner", "https://api.github.com/repos/a/b",
	} {
		_, _, _, err := ParseRepoInput(bad)
		if err == nil {
			t.Fatalf("非法仓库地址竟通过: %q", bad)
		} else {
			ae := domain.AsAppError(err, "", "")
			if ae.Code != domain.ErrRepoURLInvalid {
				t.Fatalf("错误码应为 E_REPO_URL_INVALID，got %s", ae.Code)
			}
		}
	}
}

func TestTokenOnlyOnExactAPIHost(t *testing.T) {
	c := newMockClient(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, `{}`, nil), nil
	}, "ghp_supersecret123456")

	cases := []struct {
		u    string
		want bool
	}{
		{"https://api.github.com/repos/a/b", true},
		{"https://api.github.com:443/repos/a/b", true},
		{"https://api.github.com:8443/repos/a/b", false},
		{"http://api.github.com/repos/a/b", false},
		{"https://api.github.com.evil.com/repos/a/b", false},
		{"https://notapi.github.com/repos/a/b", false},
		{"https://objects.githubusercontent.com/dl", false},
	}
	for _, tc := range cases {
		req, err := c.NewAPIRequest(context.Background(), http.MethodGet, tc.u, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := req.Header.Get("Authorization") != ""
		if got != tc.want {
			t.Fatalf("URL %s Token 附加=%v 期望 %v", tc.u, got, tc.want)
		}
		if req.Header.Get("User-Agent") == "" || req.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Fatal("缺少 GitHub 要求的 User-Agent 或版本头")
		}
	}
}

func TestClientRealRedirectStripsToken(t *testing.T) {
	var mu sync.Mutex
	var seenAuth []string
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		mu.Unlock()
		switch r.URL.Hostname() {
		case "api.github.com":
			h := http.Header{}
			h.Set("Location", "https://objects.githubusercontent.com/download/123")
			return jsonResp(302, ``, map[string]string{"Location": h.Get("Location")}), nil
		case "objects.githubusercontent.com":
			return jsonResp(200, `{"ok":true}`, nil), nil
		default:
			return jsonResp(500, `{}`, nil), nil
		}
	})
	c := newMockClient(rt, "ghp_tokenvalue123456")
	req, _ := c.NewAPIRequest(context.Background(), http.MethodGet, "https://api.github.com/repos/a/b/releases", nil)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()
	if len(seenAuth) != 2 || seenAuth[0] == "" || seenAuth[1] != "" {
		t.Fatalf("跨域重定向应剥离 Authorization: %+v", seenAuth)
	}

	// https -> http 降级必须被拒绝，且绝不向 http 地址发出请求
	calledHTTP := false
	rtBad := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme == "http" {
			calledHTTP = true
			return jsonResp(200, `{}`, nil), nil
		}
		return jsonResp(302, "", map[string]string{"Location": "http://evil.test/plain"}), nil
	})
	cBad := newMockClient(rtBad, "ghp_tokenvalue123456")
	req2, _ := cBad.NewAPIRequest(context.Background(), http.MethodGet, "https://api.github.com/repos/a/b", nil)
	_, err2 := cBad.httpClient.Do(req2)
	if err2 == nil || calledHTTP {
		t.Fatalf("降级到 HTTP 的重定向必须被拒绝: err=%v calledHTTP=%v", err2, calledHTTP)
	}
}

func TestETag304ReusesCachedReleases(t *testing.T) {
	relsJSON := `[{"id":501,"tag_name":"v1.2.0","prerelease":false,"published_at":"2026-12-01T00:00:00Z","html_url":"https://github.com/o/r/releases/tag/v1.2.0","body":"notes","assets":[{"id":9,"name":"app-1.2.0-x64.zip","size":1234,"digest":"sha256:aa","browser_download_url":"https://github.com/o/r/releases/download/v1.2.0/app-1.2.0-x64.zip"}]}]`
	calls := 0
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			if r.Header.Get("If-None-Match") != "" {
				t.Error("首次请求不应带 If-None-Match")
			}
			return jsonResp(200, relsJSON, map[string]string{"ETag": `"etag-v1"`, "X-RateLimit-Remaining": "58", "X-RateLimit-Limit": "60"}), nil
		}
		if r.Header.Get("If-None-Match") != `"etag-v1"` {
			t.Errorf("第二次请求应带 If-None-Match: got %q", r.Header.Get("If-None-Match"))
		}
		return jsonResp(304, "", map[string]string{"X-RateLimit-Remaining": "57"}), nil
	})
	c := newMockClient(rt, "")

	app := domain.AppEntry{Repo: "https://github.com/o/r", Arch: "x64", PackagePreference: domain.PkgArchiveFirst}
	out1, err := c.CheckRelease(context.Background(), app, CheckOptions{Settings: domain.DefaultSettings()})
	if err != nil || out1.Match == nil || out1.Match.Status != MatchUnique || out1.Check.CheckState != domain.StNotInstalled {
		t.Fatalf("首次检查失败: %+v err=%v", out1, err)
	}

	out2, err := c.CheckRelease(context.Background(), app, CheckOptions{
		Settings: domain.DefaultSettings(), PrevCheck: out1.Check, PrevReleases: out1.Releases,
	})
	if err != nil {
		t.Fatalf("304 检查不应报错: %v", err)
	}
	if calls != 2 || out2.Check.Etag != `"etag-v1"` || out2.Check.LatestTag != "v1.2.0" || out2.Match == nil || out2.Match.Selected.Name != "app-1.2.0-x64.zip" {
		t.Fatalf("304 未正确复用本地缓存 Release 数据: %+v", out2.Check)
	}
}

func TestPrimaryRateLimitCircuitBreaker(t *testing.T) {
	resetSec := time.Now().Add(20 * time.Minute).Unix()
	calls := 0
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return jsonResp(403, `{"message":"API rate limit exceeded"}`, map[string]string{
			"X-RateLimit-Remaining": "0", "X-RateLimit-Limit": "60", "X-RateLimit-Reset": fmt.Sprint(resetSec), "X-RateLimit-Resource": "core",
		}), nil
	})
	c := newMockClient(rt, "") // 匿名
	_, err1 := c.ListReleases(context.Background(), "o1", "r1", "")
	ae1 := domain.AsAppError(err1, "", "")
	if ae1.Code != domain.ErrRateLimit || calls != 1 {
		t.Fatalf("首次应触发 E_RATE_LIMIT: code=%s calls=%d", ae1.Code, calls)
	}
	// 第二次请求（即使换不同仓库）必须被本地熔断直接拦截，不再向 GitHub 发请求
	_, err2 := c.ListReleases(context.Background(), "o2", "r2", "")
	ae2 := domain.AsAppError(err2, "", "")
	if ae2.Code != domain.ErrRateLimit || calls != 1 {
		t.Fatalf("熔断后应快速失败且不增加网络调用: code=%s calls=%d", ae2.Code, calls)
	}
}

func TestSecondaryRateLimitRetryAndCooldown(t *testing.T) {
	calls := 0
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls <= 2 {
			return jsonResp(403, `{"message":"secondary rate limit"}`, map[string]string{
				"X-RateLimit-Remaining": "50", "Retry-After": "0",
			}), nil
		}
		return jsonResp(200, `[]`, map[string]string{"X-RateLimit-Remaining": "49"}), nil
	})
	c := newMockClient(rt, "")
	_, err := c.ListReleases(context.Background(), "o", "r", "")
	if err != nil || calls != 3 {
		t.Fatalf("二级限流应自动退避重试最多 2 次后成功: err=%v calls=%d", err, calls)
	}

	// 一直 429 -> 2 次重试后失败并设 60s 冷却
	calls = 0
	rtAlways := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return jsonResp(429, `{}`, map[string]string{"X-RateLimit-Remaining": "10", "Retry-After": "0"}), nil
	})
	c2 := newMockClient(rtAlways, "")
	_, err2 := c2.ListReleases(context.Background(), "o", "r", "")
	ae := domain.AsAppError(err2, "", "")
	if ae.Code != domain.ErrSecondaryRateLimit || calls != 3 {
		t.Fatalf("持续 429 应在 3 次尝试后报 E_SECONDARY_RATE_LIMIT: code=%s calls=%d", ae.Code, calls)
	}
	// 60s 冷却期内再点立即被拒，不再发请求
	_, err3 := c2.ListReleases(context.Background(), "o", "r", "")
	if domain.AsAppError(err3, "", "").Code != domain.ErrSecondaryRateLimit || calls != 3 {
		t.Fatalf("60s 冷却期应拒绝重复请求: calls=%d", calls)
	}
}

func TestNetworkTransientRetryAnd401And404(t *testing.T) {
	calls := 0
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls <= 2 {
			return nil, errors.New("dial tcp 127.0.0.1:7890: connectex: connection reset") // 瞬时网络错误
		}
		return jsonResp(200, `[]`, nil), nil
	})
	c := newMockClient(rt, "")
	_, err := c.ListReleases(context.Background(), "o", "r", "")
	if err != nil || calls != 3 {
		t.Fatalf("瞬时网络错误应内部重试 2 次后成功: err=%v calls=%d", err, calls)
	}

	// 持续代理超时 -> E_PROXY_TIMEOUT 且脱敏代理密码
	cProxy := newMockClient(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("proxy http://user:ProxySecretPass99@127.0.0.1:7890 dial tcp i/o timeout")
	}, "")
	cProxy.redactor = netx.NewRedactor("", "ProxySecretPass99")
	_, errP := cProxy.ListReleases(context.Background(), "o", "r", "")
	aeP := domain.AsAppError(errP, "", "")
	if aeP.Code != domain.ErrProxyTimeout || strings.Contains(aeP.Message, "ProxySecretPass99") {
		t.Fatalf("代理超时错误码/脱敏不符: %+v", aeP)
	}

	// 404 无 Token -> 统一文案
	c404 := newMockClient(func(r *http.Request) (*http.Response, error) {
		return jsonResp(404, `{"message":"Not Found"}`, nil), nil
	}, "")
	_, _, err404 := c404.GetRepo(context.Background(), "o", "private-repo")
	if domain.AsAppError(err404, "", "").Message != "仓库不存在、地址有误，或为私有仓库（当前仅支持公开仓库）" {
		t.Fatalf("404 文案不符: %+v", err404)
	}

	// 401 带 Token -> 提示 Token 无效
	c401 := newMockClient(func(r *http.Request) (*http.Response, error) {
		return jsonResp(401, `{"message":"Bad credentials"}`, nil), nil
	}, "ghp_badtoken123456")
	_, _, err401 := c401.GetRepo(context.Background(), "o", "r")
	if err401 == nil || !strings.Contains(err401.Error(), "Token 无效") {
		t.Fatalf("401 带 Token 应提示 Token 无效: %v", err401)
	}
}

func TestCheckReleaseStatusAndErrors(t *testing.T) {
	// 无 Release
	cEmpty := newMockClient(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, `[]`, map[string]string{"X-RateLimit-Remaining": "59", "X-RateLimit-Reset": "1800000000"}), nil
	}, "")
	app := domain.AppEntry{Repo: "owner/repo", Arch: "x64"}
	out, err := cEmpty.CheckRelease(context.Background(), app, CheckOptions{Settings: domain.DefaultSettings()})
	if err == nil || domain.AsAppError(err, "", "").Code != domain.ErrNoRelease || out.Check.CheckState != "no_release" {
		t.Fatalf("无 Release 处理不符: %+v err=%v", out, err)
	}

	// 同 Release 同 Tag 但附件 digest 变化 -> 有更新（防同 Tag 重打包）
	rels := `[{"id":10,"tag_name":"1.0.0","published_at":"2026-12-01T00:00:00Z","assets":[{"id":2,"name":"tool-x64.zip","size":100,"digest":"sha256:newhash","browser_download_url":"https://github.com/o/r/releases/download/1.0.0/tool-x64.zip"}]}]`
	cChg := newMockClient(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, rels, map[string]string{"X-RateLimit-Remaining": "58"}), nil
	}, "")
	inst := &domain.InstallState{InstalledDir: `D:\Apps\tool`, InstalledTag: "1.0.0", InstalledReleaseID: 10, InstalledDigest: "sha256:oldhash", InstalledSize: 100, InstalledAssetID: 2}
	outChg, err := cChg.CheckRelease(context.Background(), app, CheckOptions{Settings: domain.DefaultSettings(), PrevInstall: inst})
	if err != nil || outChg.Check.CheckState != domain.StUpdateAvailable {
		t.Fatalf("同 Tag digest 变化应判 update_available: %+v err=%v", outChg, err)
	}
}
