package netx

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	vproxy "github.com/vivaui/viva/app/proxy"
	xproxy "golang.org/x/net/proxy"
)

// ProxyOptions 三模式代理配置快照（密码只来自内存/凭据管理器，不落盘到 config.toml）。
type ProxyOptions struct {
	Mode          string // system | direct | custom
	CustomURL     string // 仅 custom 模式使用
	ProxyPassword string // 代理密码（由调用方从 secrets.Store 读取后传入，不写入磁盘与日志）
}

// SystemProxyFunc 系统代理解析函数签名（参数为 *url.URL，与 viva app/proxy 源码一致）。
type SystemProxyFunc func(ctx context.Context, target *url.URL) (*url.URL, error)

// DefaultSystemProxy 调用 Viva app/proxy（Windows 走 WinHTTP 支持静态代理/PAC/WPAD）。
// 注意 PAC 评估可能阻塞且 Windows 下 WinHTTP 原生评估不完全响应 ctx，必须在 worker goroutine 调用。
func DefaultSystemProxy(ctx context.Context, target *url.URL) (*url.URL, error) {
	return vproxy.SystemProxyContext(ctx, target)
}

// ErrSystemProxyUnavailable 包装系统代理设置读取失败（PAC 求值失败等），不静默绕过 PAC 策略直连。
var ErrSystemProxyUnavailable = errors.New("无法读取系统代理设置")

// BuildTransport 按 §6.1 构造共享 *http.Transport：连接池复用、TLS >= 1.2、不整 client 超时、三模式代理精确分流。
func BuildTransport(opts ProxyOptions, sysFn SystemProxyFunc) (*http.Transport, error) {
	t, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("默认 Transport 类型异常")
	}
	tr := t.Clone()
	tr.MaxIdleConns = 32
	tr.MaxIdleConnsPerHost = 8
	tr.IdleConnTimeout = 90 * time.Second
	tr.TLSHandshakeTimeout = 15 * time.Second
	tr.ResponseHeaderTimeout = 30 * time.Second
	baseDialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	tr.DialContext = baseDialer.DialContext

	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		tr.TLSClientConfig = tr.TLSClientConfig.Clone()
		tr.TLSClientConfig.MinVersion = tls.VersionTLS12
	}
	// 强制不跳过证书验证（硬性安全底线）
	tr.TLSClientConfig.InsecureSkipVerify = false

	switch strings.ToLower(strings.TrimSpace(opts.Mode)) {
	case "", domainProxySystem:
		if sysFn == nil {
			sysFn = DefaultSystemProxy
		}
		tr.Proxy = func(req *http.Request) (*url.URL, error) {
			u, err := sysFn(req.Context(), req.URL)
			if err != nil {
				if errors.Is(err, vproxy.ErrUnavailable) {
					return nil, fmt.Errorf("%w: %v", ErrSystemProxyUnavailable, err)
				}
				return nil, err
			}
			if u == nil {
				return nil, nil
			}
			// 兼容 WinHTTP 返回的 socks= / socks:// 形式：统一成标准 socks5:// 交给 Transport 的 SOCKS 拨号
			cu := *u
			if strings.EqualFold(cu.Scheme, "socks") || strings.EqualFold(cu.Scheme, "socks5") {
				cu.Scheme = "socks5"
			}
			return &cu, nil
		}
	case domainProxyDirect:
		// 显式 nil：不走系统代理也不走 HTTPS_PROXY 环境变量（§6.1）
		tr.Proxy = nil
	case domainProxyCustom:
		raw := strings.TrimSpace(opts.CustomURL)
		if raw == "" {
			return nil, errors.New("自定义代理模式必须填写代理地址")
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("自定义代理地址格式错误：%v", err)
		}
		scheme := strings.ToLower(u.Scheme)
		username := ""
		pwFromURL := ""
		if u.User != nil {
			username = u.User.Username()
			pwFromURL, _ = u.User.Password()
		}
		password := opts.ProxyPassword
		if password == "" {
			password = pwFromURL
		}
		// 注入凭据的内存副本，绝不写回磁盘配置
		switch scheme {
		case "http", "https":
			if username != "" || password != "" {
				u.User = url.UserPassword(username, password)
			} else {
				u.User = nil
			}
			tr.Proxy = http.ProxyURL(u)
		case "socks5", "socks5h":
			// 显式 x/net/proxy.SOCKS5 拨号，域名交给远端解析（socks5h 语义防本地 DNS 污染），Transport.Proxy 置 nil
			tr.Proxy = nil
			host := u.Hostname()
			port := u.Port()
			if port == "" {
				port = "1080"
			}
			addr := net.JoinHostPort(host, port)
			var auth *xproxy.Auth
			if username != "" || password != "" {
				auth = &xproxy.Auth{User: username, Password: password}
			}
			d, err := xproxy.SOCKS5("tcp", addr, auth, baseDialer)
			if err != nil {
				return nil, fmt.Errorf("创建 SOCKS5 拨号器失败：%w", err)
			}
			// x/net/proxy 的 Dialer 接口仅声明 Dial，实际 socks5 Dialer 实现 ContextDialer；断言后保留 ctx 取消能力
			if cd, ok := d.(interface {
				DialContext(ctx context.Context, network, address string) (net.Conn, error)
			}); ok {
				tr.DialContext = cd.DialContext
			} else {
				tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
					return d.Dial(network, address)
				}
			}
		default:
			return nil, fmt.Errorf("自定义代理 scheme %q 不支持（允许 http、https、socks5、socks5h）", u.Scheme)
		}
	default:
		return nil, fmt.Errorf("未知代理模式 %q", opts.Mode)
	}
	return tr, nil
}

const (
	domainProxySystem = "system"
	domainProxyDirect = "direct"
	domainProxyCustom = "custom"
)
