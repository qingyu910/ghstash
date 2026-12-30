package netx

import (
	"net/http"
	"regexp"
	"sort"
	"strings"
)

var (
	userinfoRe   = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/@\s]+@`)
	queryCredRe  = regexp.MustCompile(`(?i)([?&])(access_token|token|sig|signature|se|sp|sv)=([^&\s#]*)`)
	amzCredRe    = regexp.MustCompile(`(?i)([?&])(x-amz-signature|x-amz-credential|x-amz-security-token)=([^&\s#]*)`)
	authHeaderRe = regexp.MustCompile(`(?i)(Authorization:\s*)(?:Bearer|token)\s+\S+`)
)

// Redactor 统一脱敏器（§12.3）：写日志、写 state.last_install_error、UI 错误详情、复制诊断信息前全部过一遍。
type Redactor struct {
	replacer *strings.Replacer // 预编译已知 Token 与代理密码字面量替换（长串优先）
}

// NewRedactor token 仅当长度 >= 8 时替换为 ***TOKEN***；proxyPassword 非空时替换为 ***PASSWORD***。
func NewRedactor(token, proxyPassword string) *Redactor {
	type pair struct{ old, new string }
	var pairs []pair
	if len(token) >= 8 {
		pairs = append(pairs, pair{token, "***TOKEN***"})
	}
	if proxyPassword != "" {
		pairs = append(pairs, pair{proxyPassword, "***PASSWORD***"})
	}
	// 长的先替换，避免短串把长串截断导致残留
	sort.SliceStable(pairs, func(i, j int) bool { return len(pairs[i].old) > len(pairs[j].old) })
	r := &Redactor{}
	if len(pairs) > 0 {
		args := make([]string, 0, len(pairs)*2)
		for _, p := range pairs {
			args = append(args, p.old, p.new)
		}
		r.replacer = strings.NewReplacer(args...)
	}
	return r
}

// Redact 对任意文本脱敏（线程安全，Replacer 只读可并发使用）。
func (r *Redactor) Redact(s string) string {
	if s == "" {
		return ""
	}
	if r != nil && r.replacer != nil {
		s = r.replacer.Replace(s)
	}
	// URL userinfo（http://user:pass@host）整段替换
	s = userinfoRe.ReplaceAllString(s, "${1}***@")
	// Authorization 头万一混入日志也抹掉
	s = authHeaderRe.ReplaceAllString(s, "${1}***")
	// 常见敏感查询参数
	s = queryCredRe.ReplaceAllString(s, "${1}${2}=***")
	// AWS / GitHub CDN 临时签名参数（保留参数名，值替换为 ... 避免单条日志几千字符）
	s = amzCredRe.ReplaceAllString(s, "${1}${2}=...")
	return s
}

// RedactHeaders 复制一份已脱敏的请求/响应头（Authorization 永不外泄）。
func (r *Redactor) RedactHeaders(h http.Header) http.Header {
	out := h.Clone()
	if out.Get("Authorization") != "" {
		out.Set("Authorization", "***REDACTED***")
	}
	if out.Get("Proxy-Authorization") != "" {
		out.Set("Proxy-Authorization", "***REDACTED***")
	}
	return out
}

// DefaultRedact 无密钥上下文时也可用包级脱敏（仅处理 URL userinfo、query 凭证与 Authorization 模式）。
func DefaultRedact(s string) string {
	return (*Redactor)(nil).Redact(s)
}
