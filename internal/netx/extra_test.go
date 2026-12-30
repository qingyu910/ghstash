package netx

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
)

type rtFuncExtra func(*http.Request) (*http.Response, error)

func (f rtFuncExtra) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSharedClientLifecycleAndProxyReload(t *testing.T) {
	sc, err := NewSharedClient(ProxyOptions{Mode: domain.ProxyDirect}, "", "")
	if err != nil {
		t.Fatalf("NewSharedClient direct: %v", err)
	}
	defer sc.CloseIdle()
	if sc.Client() == nil || sc.Transport() == nil || sc.Redactor() == nil {
		t.Fatal("SharedClient 访问器返回空")
	}
	tr1 := sc.Transport()
	sc.SetToken("new-token-123456")
	if !strings.Contains(sc.Redactor().Redact("new-token-123456"), "***TOKEN***") {
		t.Fatal("SetToken 后 Redactor 未更新")
	}

	// 热重载为 custom http 代理（含密码）-> 新请求走新 Transport，旧 Transport 不被强杀
	if err := sc.Reload(ProxyOptions{Mode: domain.ProxyCustom, CustomURL: "http://u:pw@127.0.0.1:7890", ProxyPassword: "pw"}, "new-token-123456"); err != nil {
		t.Fatalf("Reload custom 失败: %v", err)
	}
	tr2 := sc.Transport()
	if tr2 == tr1 {
		t.Fatal("Reload 后应使用新 Transport 实例")
	}
	// 重载为 socks5h 代理
	if err := sc.Reload(ProxyOptions{Mode: domain.ProxyCustom, CustomURL: "socks5h://127.0.0.1:1080"}, ""); err != nil {
		t.Fatalf("Reload socks5h 失败: %v", err)
	}
	if sc.Transport().Proxy != nil {
		t.Fatal("SOCKS5 模式下必须走 DialContext 而不能同时设置 HTTP Proxy")
	}
	// 非法代理 URL 重载报错且保留旧 Transport
	prevTr := sc.Transport()
	if err := sc.Reload(ProxyOptions{Mode: domain.ProxyCustom, CustomURL: ""}, ""); err == nil {
		t.Fatal("空 custom URL 重载必须报错")
	}
	if sc.Transport() != prevTr {
		t.Fatal("重载失败时不得破坏原有 Transport")
	}
	_ = domain.ProxySystem
}

func TestRedactHeadersAndDefaultRedact(t *testing.T) {
	h := http.Header{
		"Authorization":       {"Bearer secret-token"},
		"Proxy-Authorization": {"Basic cGFzcw=="},
		"X-Custom":            {"keep-me"},
	}
	r := NewRedactor("secret-token", "")
	out := r.RedactHeaders(h)
	if out.Get("Authorization") != "***REDACTED***" || out.Get("Proxy-Authorization") != "***REDACTED***" || out.Get("X-Custom") != "keep-me" {
		t.Fatalf("RedactHeaders 处理异常: %v", out)
	}
	// 原 header 不被修改（返回副本）
	if h.Get("Authorization") != "Bearer secret-token" {
		t.Fatal("RedactHeaders 修改了调用方原 Header")
	}
	// nil Redactor 也可调用
	var nilR *Redactor
	if !strings.Contains(nilR.Redact("https://u:p@h.com/?token=abc"), "***") {
		t.Fatal("nil Redactor 仍应执行通用脱敏")
	}
	got := DefaultRedact("GET https://user:pw@example.com/dl?sig=abc123&x-amz-signature=deadbeef Authorization: Bearer tok123")
	for _, s := range []string{"pw@", "abc123", "deadbeef", "tok123"} {
		if strings.Contains(got, s) {
			t.Fatalf("DefaultRedact 泄漏敏感子串 %q: %s", s, got)
		}
	}
}

func TestProbeThreeWayAllBranches(t *testing.T) {
	sc, err := NewSharedClient(ProxyOptions{Mode: domain.ProxyDirect}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer sc.CloseIdle()

	// 1) 全部通过：rate_limit 200 带余量头，CDN HEAD 200/404 均算 TLS 通过
	sc.mu.Lock()
	sc.client = &http.Client{Transport: rtFuncExtra(func(r *http.Request) (*http.Response, error) {
		h := make(http.Header)
		if r.URL.Path == "/rate_limit" {
			h.Set("X-RateLimit-Remaining", "58")
			h.Set("X-RateLimit-Limit", "60")
			return &http.Response{StatusCode: 200, Header: h, Body: http.NoBody}, nil
		}
		if strings.Contains(r.Header.Get("User-Agent"), "") == false || r.Header.Get("User-Agent") == "" {
			t.Errorf("探测请求缺少 User-Agent")
		}
		return &http.Response{StatusCode: 404, Header: h, Body: http.NoBody}, nil
	})}
	sc.mu.Unlock()
	res := sc.ProbeThreeWay(context.Background(), "tok")
	if !res[0].OK || !res[1].OK || !res[2].OK || !strings.Contains(res[1].Detail, "58/60") {
		t.Fatalf("ProbeThreeWay 全通过场景失败: %+v", res)
	}

	// 2) Token 无效（401）→ 第 1 项 OK（401<500），第 2 项报 Token 无效，第 3 项 CDN 仍 OK
	sc.mu.Lock()
	sc.client = &http.Client{Transport: rtFuncExtra(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/rate_limit" {
			return &http.Response{StatusCode: 401, Header: make(http.Header), Body: http.NoBody}, nil
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: http.NoBody}, nil
	})}
	sc.mu.Unlock()
	res401 := sc.ProbeThreeWay(context.Background(), "bad-token")
	if !res401[0].OK || res401[1].OK || !strings.Contains(res401[1].Detail, "401") || !res401[2].OK {
		t.Fatalf("401 场景判定不符: %+v", res401)
	}

	// 3) 网络超时且错误里含密码/Token → 第 1 项失败并脱敏，第 2、3 项标记前置失败未执行
	sc.mu.Lock()
	sc.client = &http.Client{Transport: rtFuncExtra(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New(`dial tcp proxy http://user:myproxysecret@127.0.0.1:7890 i/o timeout token=ghp_supersecrettoken999`)
	})}
	sc.mu.Unlock()
	// 通过 SetToken + ProxyPassword 更新 Redactor（用 NewRedactor 覆盖两个敏感串）
	sc.mu.Lock()
	sc.redactor = NewRedactor("ghp_supersecrettoken999", "myproxysecret")
	sc.mu.Unlock()
	resTimeout := sc.ProbeThreeWay(context.Background(), "ghp_supersecrettoken999")
	if resTimeout[0].OK || resTimeout[0].ErrCode != "E_PROXY_TIMEOUT" || resTimeout[1].OK || resTimeout[2].OK {
		t.Fatalf("超时场景判定不符: %+v", resTimeout)
	}
	joined := resTimeout[0].Detail + resTimeout[1].Detail + resTimeout[2].Detail
	for _, leak := range []string{"myproxysecret", "ghp_supersecrettoken999"} {
		if strings.Contains(joined, leak) {
			t.Fatalf("ProbeThreeWay 详情泄漏敏感串 %s: %s", leak, joined)
		}
	}
	_ = url.URL{}
}
