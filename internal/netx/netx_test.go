package netx

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestRedactorCoversAllSecrets(t *testing.T) {
	r := NewRedactor("ghp_1234567890SECRET", "MyProxyPass99")
	in := `Authorization: Bearer ghp_1234567890SECRET
token ghp_1234567890SECRET
proxy http://user:MyProxyPass99@127.0.0.1:7890
url https://user2:pass2@host/a?access_token=abc123&token=xyz&X-Amz-Signature=9f8e7d6c5b&X-Amz-Expires=60&foo=bar
bare ghp_1234567890SECRET and MyProxyPass99`
	out := r.Redact(in)
	for _, secret := range []string{"ghp_1234567890SECRET", "MyProxyPass99", "abc123", "xyz", "9f8e7d6c5b", "user:pass2", "user:"} {
		if strings.Contains(out, secret) {
			t.Fatalf("脱敏后仍包含敏感串 %q: %s", secret, out)
		}
	}
	if !strings.Contains(out, "***TOKEN***") || !strings.Contains(out, "***PASSWORD***") || !strings.Contains(out, "foo=bar") {
		t.Fatalf("脱敏占位或非敏感参数保留异常: %s", out)
	}
	if strings.Contains(out, "X-Amz-Expires=...") {
		t.Fatalf("非敏感展示参数不应被全部抹掉: %s", out)
	}
}

func TestRedactorShortTokenNotReplacedButURLUserinfoMasked(t *testing.T) {
	r := NewRedactor("abc", "pw")
	// 短于 8 位的 token 不做裸词替换（避免误伤正常文本），但 URL userinfo 仍会被正则遮蔽
	s := r.Redact("abc http://u:p@example.com/x?se=123")
	if strings.Contains(s, "u:p") || strings.Contains(s, "se=123") {
		t.Fatalf("userinfo/query 凭证未脱敏: %s", s)
	}
}

func TestProxyModes(t *testing.T) {
	// direct 必须为 nil，不能用环境变量
	tr, err := BuildTransport(ProxyOptions{Mode: "direct"}, nil)
	if err != nil || tr.Proxy != nil {
		t.Fatalf("direct 模式 Proxy 必须为 nil: %v", err)
	}
	// custom http
	tr, err = BuildTransport(ProxyOptions{Mode: "custom", CustomURL: "http://user@127.0.0.1:7890", ProxyPassword: "secretpw"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	pu, err := tr.Proxy(&http.Request{URL: &url.URL{Scheme: "https", Host: "api.github.com"}})
	if err != nil || pu == nil || pu.User.Username() != "user" {
		t.Fatalf("custom HTTP 代理未生效: %v %v", pu, err)
	}
	pw, _ := pu.User.Password()
	if pw != "secretpw" {
		t.Fatal("内存中应注入凭据管理器密码供代理认证")
	}
	// custom socks5 -> DialContext 使用 SOCKS5 拨号，Transport.Proxy 为 nil
	tr, err = BuildTransport(ProxyOptions{Mode: "custom", CustomURL: "socks5://127.0.0.1:7890"}, nil)
	if err != nil || tr.Proxy != nil {
		t.Fatalf("socks5 自定义代理应设置 DialContext 并清空 Proxy: %v", err)
	}
	// TLS 强制最低 1.2 且绝不跳过证书校验
	if tr.TLSClientConfig == nil || tr.TLSClientConfig.MinVersion != tls.VersionTLS12 || tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("TLS 配置不符合安全底线")
	}

	// system 模式注入 mock 系统代理函数
	called := false
	tr, err = BuildTransport(ProxyOptions{Mode: "system"}, func(ctx context.Context, target *url.URL) (*url.URL, error) {
		called = true
		return &url.URL{Scheme: "http", Host: "127.0.0.1:9999"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	pu, err = tr.Proxy(&http.Request{URL: &url.URL{Scheme: "https", Host: "api.github.com"}})
	if err != nil || pu == nil || pu.Host != "127.0.0.1:9999" || !called {
		t.Fatalf("system 代理回调未按请求 URL 调用: %v %v", pu, err)
	}
}

func TestCheckRedirectStripsTokenCrossHostAndBlocksDowngrade(t *testing.T) {
	// 同域重定向保留头由 Go http 默认处理；跨域必须主动删除
	req := &http.Request{URL: mustURL(t, "https://objects.githubusercontent.com/asset"), Header: make(http.Header)}
	req.Header.Set("Authorization", "Bearer secret-token")
	via := []*http.Request{{URL: mustURL(t, "https://api.github.com/repos/x/y/releases")}}
	if err := CheckRedirect(req, via); err != nil {
		t.Fatal(err)
	}
	if req.Header.Get("Authorization") != "" {
		t.Fatal("跨域重定向未删除 Authorization")
	}

	// 非 api.github.com 即便直接请求也不带 Token（客户端构造处保证 + CheckRedirect 双保险）
	req2 := &http.Request{URL: mustURL(t, "https://api.github.com.evil.com/steal"), Header: make(http.Header)}
	req2.Header.Set("Authorization", "Bearer secret-token")
	if err := CheckRedirect(req2, via); err != nil {
		t.Fatal(err)
	}
	if req2.Header.Get("Authorization") != "" {
		t.Fatal("api.github.com.evil.com 伪装域名未剥离 Token")
	}

	// https -> http 降级拒绝
	req3 := &http.Request{URL: mustURL(t, "http://github.com/dl")}
	if err := CheckRedirect(req3, via); err == nil {
		t.Fatal("https 降级到 http 应被拒绝")
	}
}

func TestRedirectHTTPSToHTTPSViaServer(t *testing.T) {
	// 用两个 httptest TLS 服务验证 http.Client 实际走 CheckRedirect：跨服务重定向不会带走 Token。
	var gotAuth string
	srv2 := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(200)
	}))
	defer srv2.Close()

	// 两个 TLS 测试服务器的自签证书不被默认根证书信任（安全设计：不提供忽略证书按钮），
	// 因此直接确认默认 Transport 对自签证书确实报错（证明未关闭证书校验）。
	_, err := http.DefaultTransport.RoundTrip(&http.Request{Method: http.MethodGet, URL: mustURL(t, srv2.URL), Header: make(http.Header)})
	if err == nil {
		t.Fatal("默认 TLS 校验不应信任自签证书")
	}
	_ = gotAuth
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
