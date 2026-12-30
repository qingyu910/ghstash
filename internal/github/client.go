package github

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/netx"
)

const (
	defaultAPIBase = "https://api.github.com"
	maxBodyBytes   = 16 << 20 // 单次 API JSON 响应上限 16MB，防异常超大响应撑爆内存
)

// RateSnapshot GitHub API 配额快照（每次响应头更新）。
type RateSnapshot struct {
	Limit     int
	Remaining int
	Reset     time.Time
	Resource  string
}

// Client GitHub REST API 客户端（仅公开仓库；Token 只在精确 https://api.github.com 上附加）。
type Client struct {
	httpClient *http.Client
	baseURL    string // 默认 https://api.github.com
	userAgent  string
	redactor   *netx.Redactor

	mu           sync.RWMutex
	token        string
	rate         RateSnapshot
	lastStatus   int
	lastRedirect string // 上一次 301 永久重定向后的最终 URL（记录供迁移提示）

	// 匿名/认证分桶的主限额熔断：剩余额度 0 后，到 reset 之前对同桶请求快速失败，不再刷请求（§6.3）
	rateBlocked map[string]time.Time

	// 二级限流冷却截止时间（60s 内不手动重复重试）与退避参数（测试可注入小数值加速）
	secondaryCooldownUntil time.Time
	networkRetryDelays     []time.Duration // 默认 1s、3s（§12.2 瞬时网络错误内部退避重试 2 次）
	secondaryRetryDelays   []time.Duration // 默认 60s、120s（无 Retry-After 时的退避）
	maxAutoRetryAfter      time.Duration   // Retry-After 超过此上限不自动长挂起，直接报限额稍后重试

	// nowFunc 便于测试注入时钟（默认 time.Now）
	nowFunc func() time.Time
}

// Options 构造参数。
type Options struct {
	HTTPClient *http.Client
	BaseURL    string // 默认 https://api.github.com；测试指向本地 mock 时 Token 规则仍严格校验目标 host 是否为 api.github.com
	UserAgent  string
	Token      string
	Redactor   *netx.Redactor
}

func NewClient(opts Options) *Client {
	ua := opts.UserAgent
	if ua == "" {
		ua = "ghstash/0.1.0"
	}
	base := opts.BaseURL
	if base == "" {
		base = defaultAPIBase
	}
	hc := opts.HTTPClient
	if hc == nil {
		tr, err := netx.BuildTransport(netx.ProxyOptions{Mode: domain.ProxySystem}, nil)
		if err != nil {
			panic("github: default transport build failed: " + err.Error())
		}
		hc = &http.Client{Transport: tr, CheckRedirect: netx.CheckRedirect}
	}
	red := opts.Redactor
	if red == nil {
		red = netx.NewRedactor(opts.Token, "")
	}
	return &Client{
		httpClient:           hc,
		baseURL:              strings.TrimRight(base, "/"),
		userAgent:            ua,
		redactor:             red,
		token:                opts.Token,
		rateBlocked:          make(map[string]time.Time),
		networkRetryDelays:   []time.Duration{time.Second, 3 * time.Second},
		secondaryRetryDelays: []time.Duration{60 * time.Second, 120 * time.Second},
		maxAutoRetryAfter:    10 * time.Minute,
		nowFunc:              time.Now,
	}
}

func (c *Client) SetToken(token string) {
	c.mu.Lock()
	c.token = token
	c.redactor = netx.NewRedactor(token, "")
	c.mu.Unlock()
}

// SetHTTPClient 热重载底层 *http.Client（代理设置变更后切换 Transport，不丢失 Token 与限额状态）。
func (c *Client) SetHTTPClient(hc *http.Client) {
	if hc == nil {
		return
	}
	c.mu.Lock()
	c.httpClient = hc
	c.mu.Unlock()
}

func (c *Client) getHTTPClient() *http.Client {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.httpClient
}

func (c *Client) Token() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.token
}

func (c *Client) Redactor() *netx.Redactor {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.redactor
}

func (c *Client) Rate() RateSnapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.rate
}

func (c *Client) SecondaryCooldownUntil() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.secondaryCooldownUntil
}

// LastRedirectURL 返回最近一次 301 后的最终请求 URL（供识别仓库改名/迁移）。
func (c *Client) LastRedirectURL() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastRedirect
}

// shouldAttachToken 精确校验：Scheme=="https" 且 Hostname 为 api.github.com 且端口为空或 443。
// 绝不用 strings.Contains，防 api.github.com.evil.com 偷 Token。
func shouldAttachToken(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), "api.github.com") {
		return false
	}
	p := u.Port()
	return p == "" || p == "443"
}

// NewAPIRequest 构造带标准头的 API 请求，并按域限制附加 Token。
func (c *Client) NewAPIRequest(ctx context.Context, method, pathOrURL string, body io.Reader) (*http.Request, error) {
	u := pathOrURL
	if !strings.HasPrefix(pathOrURL, "http://") && !strings.HasPrefix(pathOrURL, "https://") {
		u = c.baseURL + "/" + strings.TrimLeft(pathOrURL, "/")
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", c.userAgent)
	if shouldAttachToken(req.URL) {
		if tok := c.Token(); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	return req, nil
}

// apiErrorJSON GitHub 错误响应体（message 字段可能含文档 URL，不直接透传敏感内容，只取简短摘要并脱敏）。
type apiErrorJSON struct {
	Message string `json:"message"`
}

func (c *Client) updateRateFromHeaders(h http.Header) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v := h.Get("X-RateLimit-Limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.rate.Limit = n
		}
	}
	if v := h.Get("X-RateLimit-Remaining"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.rate.Remaining = n
		}
	}
	if v := h.Get("X-RateLimit-Reset"); v != "" {
		if sec, err := strconv.ParseInt(v, 10, 64); err == nil {
			c.rate.Reset = time.Unix(sec, 0)
		}
	}
	if v := h.Get("X-RateLimit-Resource"); v != "" {
		c.rate.Resource = v
	}
}

func (c *Client) recordRateBlock(resource string, reset time.Time) {
	if resource == "" {
		resource = "core"
	}
	hasToken := c.Token() != ""
	key := fmt.Sprintf("%s|%t", resource, hasToken)
	c.mu.Lock()
	c.rateBlocked[key] = reset
	c.mu.Unlock()
}

func (c *Client) checkRateCircuit(resource string) error {
	if resource == "" {
		resource = "core"
	}
	key := fmt.Sprintf("%s|%t", resource, c.Token() != "")
	c.mu.RLock()
	reset, blocked := c.rateBlocked[key]
	c.mu.RUnlock()
	now := c.nowFunc()
	if blocked && now.Before(reset) {
		hh := reset.Local().Format("15:04")
		return domain.NewAppError(domain.ErrRateLimit, "check_release",
			fmt.Sprintf("GitHub API 请求额度已用尽（0/%d），预计 %s 重置。配置 Token 可提升额度至 5000 次/小时", c.Rate().LimitOrDefault(), hh), nil)
	}
	if blocked && !now.Before(reset) {
		// 已过重置时间：清除熔断标记放行
		c.mu.Lock()
		delete(c.rateBlocked, key)
		c.mu.Unlock()
	}
	return nil
}

// ResetAPI rate 显示辅助（0 时按匿名 60 展示文案）
func (r RateSnapshot) LimitOrDefault() int {
	if r.Limit > 0 {
		return r.Limit
	}
	return 60
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// doGET 执行幂等 GET 请求，内置网络瞬时错误退避重试（1s、3s）与二级限流退避重试（最多 2 次）。
// 返回 *http.Response（调用方负责关闭 Body）。非 2xx 直接返回对应的结构化 *domain.AppError（并关闭响应体）。
func (c *Client) doGET(ctx context.Context, stage string, makeReq func() (*http.Request, error)) (*http.Response, error) {
	// 二级限流手动冷却守卫（60 秒内重复点重试直接提示稍后）
	c.mu.RLock()
	cdUntil := c.secondaryCooldownUntil
	c.mu.RUnlock()
	if now := c.nowFunc(); now.Before(cdUntil) {
		waitSec := int(cdUntil.Sub(now).Seconds()) + 1
		return nil, domain.NewAppError(domain.ErrSecondaryRateLimit, stage,
			fmt.Sprintf("请求过于频繁触发 GitHub 限流保护，请约 %d 秒后再试", waitSec), nil)
	}

	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		req, err := makeReq()
		if err != nil {
			return nil, domain.NewAppError(domain.ErrRepoURLInvalid, stage, "请求地址构造失败："+err.Error(), err)
		}
		// 每次真实发出前检查当前桶的主限额熔断（解析目标 URL 默认 core 资源，端点 /rate_limit 不消耗主限额也不熔断）
		isRateEndpoint := strings.HasSuffix(req.URL.Path, "/rate_limit")
		if !isRateEndpoint {
			if e := c.checkRateCircuit("core"); e != nil {
				return nil, e
			}
		}

		resp, err := c.getHTTPClient().Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err() // 用户取消任务：原样返回 ctx 取消错误，不当网络失败写历史
			}
			// 网络瞬时错误：1s、3s 两次退避重试（仅在没有已建立的响应体时安全重试 GET）
			if attempt < len(c.networkRetryDelays) {
				if !sleepWithBackoff(ctx, c.networkRetryDelays[attempt]) {
					return nil, ctx.Err()
				}
				continue
			}
			return nil, c.classifyNetworkError(stage, err)
		}

		c.updateRateFromHeaders(resp.Header)
		if resp.Request != nil && resp.Request.URL != nil {
			c.mu.Lock()
			c.lastStatus = resp.StatusCode
			if resp.Request.URL.Path != req.URL.Path || resp.Request.URL.Host != req.URL.Host {
				c.lastRedirect = resp.Request.URL.String()
			} else if resp.StatusCode != http.StatusMovedPermanently {
				// 记录响应最终 URL 路径供 /repos 重定向识别
				c.lastRedirect = resp.Request.URL.String()
			}
			c.mu.Unlock()
		}

		// 记录主限额熔断（403/429 且 remaining=0）
		if (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) && resp.Header.Get("X-RateLimit-Remaining") == "0" {
			remResource := resp.Header.Get("X-RateLimit-Resource")
			reset := c.Rate().Reset
			c.recordRateBlock(remResource, reset)
			_ = drainAndClose(resp.Body, 4096)
			hh := reset.Local().Format("15:04")
			return nil, domain.NewAppError(domain.ErrRateLimit, stage,
				fmt.Sprintf("GitHub API 请求额度已用尽（0/%d），预计 %s 重置。配置 Token 可提升额度至 5000 次/小时", c.Rate().LimitOrDefault(), hh), nil)
		}

		// 二级限流：403（remaining > 0 或缺头）或 429 -> 最多自动重试 2 次，间隔 Retry-After 或 60s/120s
		if (resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") != "0") || resp.StatusCode == http.StatusTooManyRequests {
			if attempt < len(c.secondaryRetryDelays) {
				wait := c.secondaryRetryDelays[attempt]
				if ra := resp.Header.Get("Retry-After"); ra != "" {
					if sec, e := strconv.Atoi(strings.TrimSpace(ra)); e == nil && sec >= 0 {
						wait = time.Duration(sec) * time.Second
					}
				}
				if wait <= c.maxAutoRetryAfter {
					_ = drainAndClose(resp.Body, 4096)
					if !sleepWithBackoff(ctx, wait) {
						return nil, ctx.Err()
					}
					continue
				}
			}
			// 自动重试耗尽或 Retry-After 太长：记 60s 手动重试冷却，报 E_SECONDARY_RATE_LIMIT
			c.mu.Lock()
			c.secondaryCooldownUntil = c.nowFunc().Add(60 * time.Second)
			c.mu.Unlock()
			_ = drainAndClose(resp.Body, 4096)
			return nil, domain.NewAppError(domain.ErrSecondaryRateLimit, stage,
				"请求过于频繁触发 GitHub 限流保护，请稍后再试（或配置 Token 提高限额）", nil)
		}

		// 成功响应（2xx 或 ETag 304 Not Modified）直接返回调用方处理
		if (resp.StatusCode >= 200 && resp.StatusCode < 300) || resp.StatusCode == http.StatusNotModified {
			return resp, nil
		}

		// 401 / 403(非限流) / 404 等业务状态码
		errOut := c.classifyStatusError(stage, resp, len(c.Token()) > 0)
		_ = drainAndClose(resp.Body, 4096)
		return nil, errOut
	}
}

func (c *Client) classifyNetworkError(stage string, err error) *domain.AppError {
	msg := err.Error()
	lower := strings.ToLower(msg)
	// TLS 证书校验错误
	var unknownAuth x509.UnknownAuthorityError
	var certInvalid x509.CertificateInvalidError
	if errors.As(err, &unknownAuth) || errors.As(err, &certInvalid) || strings.Contains(lower, "x509") || strings.Contains(lower, "certificate") {
		return domain.NewAppError(domain.ErrTLSCert, stage,
			"HTTPS 证书验证失败。请检查系统时间或代理是否开启了证书拦截（本工具不提供忽略证书选项）", err)
	}
	red := c.Redactor().Redact(msg)
	// 代理连接失败/超时特征
	if strings.Contains(lower, "proxy") || strings.Contains(lower, "i/o timeout") || strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline exceeded") {
		return domain.NewAppError(domain.ErrProxyTimeout, stage,
			"网络连接超时或代理连接失败："+red+"。检查网络与代理客户端是否正在运行", err)
	}
	return domain.NewAppError(domain.ErrNetworkUnreachable, stage,
		"网络连接失败："+red+"。检查网络连接与代理设置", err)
}

func (c *Client) classifyStatusError(stage string, resp *http.Response, hasToken bool) error {
	code := resp.StatusCode
	switch code {
	case http.StatusUnauthorized:
		if hasToken {
			return domain.NewAppError(domain.ErrRepoNotFound, stage,
				"GitHub Token 无效或已过期（HTTP 401）。请在设置中更换或清除 Token（也可清除 Token 后对公开仓库匿名重试）", nil)
		}
		return domain.NewAppError(domain.ErrRepoNotFound, stage,
			"仓库不存在、地址有误，或为私有仓库（当前仅支持公开仓库）", nil)
	case http.StatusNotFound:
		return domain.NewAppError(domain.ErrRepoNotFound, stage,
			"仓库不存在、地址有误，或为私有仓库（当前仅支持公开仓库）", nil)
	case http.StatusForbidden:
		return domain.NewAppError(domain.ErrNetworkUnreachable, stage,
			fmt.Sprintf("GitHub 拒绝了本次请求（HTTP 403，非配额耗尽，可能被访问策略限制），请稍后再试"), nil)
	default:
		return domain.NewAppError(domain.ErrNetworkUnreachable, stage,
			fmt.Sprintf("GitHub 返回意外状态码 HTTP %d", code), nil)
	}
}

func drainAndClose(rc io.ReadCloser, maxBytes int64) error {
	if rc == nil {
		return nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(rc, maxBytes))
	return rc.Close()
}

func sleepWithBackoff(ctx context.Context, d time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	return sleepCtx(ctx, d) == nil
}

func readJSONBody(resp *http.Response, v any) error {
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return errors.New("空响应体")
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("解析 GitHub JSON 响应失败：%w", err)
	}
	return nil
}
