package netx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	DefaultUserAgent = "ghstash/0.1.0"
)

// SharedClient 封装共享 *http.Client 与 Transport 热重载（设置保存后立即切换代理而不丢正在执行的任务连接——
// 新请求用新 Transport，旧 Transport 关闭空闲连接但不主动中断在途下载）。
type SharedClient struct {
	mu       sync.RWMutex
	tr       *http.Transport
	client   *http.Client
	version  string
	redactor *Redactor
}

func NewSharedClient(opts ProxyOptions, token string, version string) (*SharedClient, error) {
	tr, err := BuildTransport(opts, nil)
	if err != nil {
		return nil, err
	}
	if version == "" {
		version = DefaultUserAgent
	}
	red := NewRedactor(token, opts.ProxyPassword)
	sc := &SharedClient{
		tr:       tr,
		version:  version,
		redactor: red,
	}
	sc.client = &http.Client{
		Transport:     tr,
		Timeout:       0, // 不设整 client 超时，防止慢速大文件被误杀（首字节由 ResponseHeaderTimeout 控制）
		CheckRedirect: CheckRedirect,
	}
	return sc, nil
}

// CheckRedirect 按 §6.2 重定向策略：最多 10 次、禁止 https→http 降级、跨域或离开 api.github.com 主动剥离 Authorization。
func CheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("重定向次数超过上限（10 次）")
	}
	if req.URL == nil || req.URL.Scheme != "https" {
		return errors.New("安全策略拒绝非 HTTPS 重定向（禁止 TLS 降级到 http）")
	}
	prevHost := ""
	if len(via) > 0 {
		prevHost = via[len(via)-1].URL.Hostname()
	}
	curHost := req.URL.Hostname()
	if prevHost != "" && !strings.EqualFold(curHost, prevHost) {
		req.Header.Del("Authorization")
		req.Header.Del("Proxy-Authorization")
	}
	// 双保险：Authorization 只允许出现在精确 https://api.github.com 上
	if !(req.URL.Scheme == "https" && strings.EqualFold(curHost, "api.github.com")) {
		req.Header.Del("Authorization")
	}
	return nil
}

// Client 返回当前 *http.Client（只读并发安全；切换 Transport 后旧 client 指针不要在长任务中途混用）。
func (sc *SharedClient) Client() *http.Client {
	sc.mu.RLock()
	defer sc.mu.RUnlock()
	return sc.client
}

// Transport 返回当前 *http.Transport。
func (sc *SharedClient) Transport() *http.Transport {
	sc.mu.RLock()
	defer sc.mu.RUnlock()
	return sc.tr
}

// Redactor 返回当前脱敏器。
func (sc *SharedClient) Redactor() *Redactor {
	sc.mu.RLock()
	defer sc.mu.RUnlock()
	return sc.redactor
}

// SetToken 更新当前 Token 对应的脱敏器（请求方每次发请求前从 secrets 读最新 token 传入）。
func (sc *SharedClient) SetToken(token string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.redactor = NewRedactor(token, "")
}

// Reload 用新代理配置重建 Transport（保存设置后调用）：新请求立即走新 Transport；
// 旧 Transport 只关闭空闲连接，正在进行的下载/检查不会被强杀，跑完自然回收。
func (sc *SharedClient) Reload(opts ProxyOptions, token string) error {
	newTr, err := BuildTransport(opts, nil)
	if err != nil {
		return err
	}
	sc.mu.Lock()
	oldTr := sc.tr
	sc.tr = newTr
	sc.client = &http.Client{Transport: newTr, Timeout: 0, CheckRedirect: CheckRedirect}
	sc.redactor = NewRedactor(token, opts.ProxyPassword)
	sc.mu.Unlock()
	if oldTr != nil {
		oldTr.CloseIdleConnections()
	}
	return nil
}

// CloseIdle 关闭所有当前 Transport 空闲连接（退出收尾调用）。
func (sc *SharedClient) CloseIdle() {
	sc.mu.RLock()
	tr := sc.tr
	sc.mu.RUnlock()
	if tr != nil {
		tr.CloseIdleConnections()
	}
}

// ProbeResult 是“测试连接”三项独立报告的结果（§6.1）。
type ProbeResult struct {
	Name      string
	OK        bool
	LatencyMS int64
	Detail    string
	ErrCode   string
}

// ProbeThreeWay 在后台 goroutine 中执行三项独立探测（窗口线程绝不调用）：
func (sc *SharedClient) ProbeThreeWay(ctx context.Context, token string) [3]ProbeResult {
	return probeThreeWayCore(ctx, sc.Client(), sc.Redactor(), sc.version, token)
}

// ProbeThreeWayWithClientContext 使用指定的 *http.Client 与 ctx 执行三项独立探测（供未保存表单上测试连接时隔离临时 Transport 使用）。
func ProbeThreeWayWithClientContext(ctx context.Context, hc *http.Client, token string, version string) [3]ProbeResult {
	return probeThreeWayCore(ctx, hc, NewRedactor(token, ""), version, token)
}

func probeThreeWayCore(ctx context.Context, hc *http.Client, redactor *Redactor, version, token string) [3]ProbeResult {
	results := make([]ProbeResult, 3)

	// 1. 代理链路与目标可达
	start := time.Now()
	req1, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/rate_limit", nil)
	setCommonHeaders(req1, version)
	if token != "" {
		req1.Header.Set("Authorization", "Bearer "+token)
	}
	resp1, err1 := hc.Do(req1)
	lat1 := time.Since(start).Milliseconds()
	if err1 != nil {
		msg := redactor.Redact(err1.Error())
		code := "E_NETWORK_UNREACHABLE"
		if strings.Contains(strings.ToLower(msg), "timeout") || strings.Contains(strings.ToLower(msg), "timed out") {
			code = "E_PROXY_TIMEOUT"
		}
		results[0] = ProbeResult{Name: "代理链路", OK: false, LatencyMS: lat1, Detail: msg, ErrCode: code}
		return [3]ProbeResult{results[0], {Name: "GitHub API 与配额", OK: false, Detail: "前置代理链路失败，未执行"}, {Name: "附件 CDN TLS", OK: false, Detail: "前置代理链路失败，未执行"}}
	}
	defer resp1.Body.Close()
	// 关闭响应体确保读取头已完成（无需读 body）
	results[0] = ProbeResult{Name: "代理链路", OK: resp1.StatusCode < 500, LatencyMS: lat1,
		Detail: fmt.Sprintf("HTTP %d · %d ms", resp1.StatusCode, lat1)}

	// 2. GitHub API 配额解析（解析 rate_limit 头或 JSON）
	rem := resp1.Header.Get("X-RateLimit-Remaining")
	lim := resp1.Header.Get("X-RateLimit-Limit")
	rateDesc := ""
	if rem != "" && lim != "" {
		rateDesc = fmt.Sprintf("剩余额度 %s/%s", rem, lim)
	}
	if resp1.StatusCode == 401 && token != "" {
		results[1] = ProbeResult{Name: "GitHub API 与配额", OK: false, Detail: "Token 无效或已过期（HTTP 401）", ErrCode: "E_REPO_NOT_FOUND"}
	} else if resp1.StatusCode == 200 {
		results[1] = ProbeResult{Name: "GitHub API 与配额", OK: true, Detail: "api.github.com 可达 · " + rateDesc}
	} else {
		results[1] = ProbeResult{Name: "GitHub API 与配额", OK: false, Detail: fmt.Sprintf("GitHub API 返回 HTTP %d %s", resp1.StatusCode, rateDesc)}
	}

	// 3. 官方附件 CDN TLS（HEAD 请求，允许 404 等非 2xx 状态码）
	start3 := time.Now()
	cdnOK := 0
	var cdnNotes []string
	for _, u := range []string{"https://objects.githubusercontent.com/", "https://github.com/"} {
		rq, _ := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
		setCommonHeaders(rq, version)
		rs, e := hc.Do(rq)
		if e != nil {
			cdnNotes = append(cdnNotes, fmt.Sprintf("%s 失败：%s", u, redactor.Redact(e.Error())))
			continue
		}
		_ = rs.Body.Close()
		cdnOK++
		cdnNotes = append(cdnNotes, fmt.Sprintf("%s TLS 正常（HTTP %d）", u, rs.StatusCode))
	}
	lat3 := time.Since(start3).Milliseconds()
	results[2] = ProbeResult{
		Name: "附件 CDN TLS", OK: cdnOK > 0, LatencyMS: lat3,
		Detail: strings.Join(cdnNotes, "；") + fmt.Sprintf("（合计 %d ms）", lat3),
	}
	if !results[2].OK {
		results[2].ErrCode = "E_NETWORK_UNREACHABLE"
	}
	return [3]ProbeResult{results[0], results[1], results[2]}
}

func setCommonHeaders(req *http.Request, version string) {
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if version == "" {
		version = DefaultUserAgent
	}
	req.Header.Set("User-Agent", version)
}
