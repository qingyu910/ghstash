package download

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/netx"
)

func TestDownloadHelpersEdgeCases(t *testing.T) {
	if percentOf(10, 0) != -1 || percentOf(10, -5) != -1 {
		t.Fatal("未知或非法总量应返回 -1")
	}
	if percentOf(150, 100) != 100 || percentOf(-10, 100) != 0 {
		t.Fatal("百分比边界钳位错误")
	}
	if avgSpeed(100, 0) != 0 || avgSpeed(200, 2*time.Second) != 100 {
		t.Fatal("avgSpeed 计算错误")
	}
	if s, ok := parseContentRangeStart("bytes 130000-999999/1000000"); !ok || s != 130000 {
		t.Fatalf("Content-Range 解析失败: %d %v", s, ok)
	}
	for _, bad := range []string{"", "items 1-2/3", "bytes -5/100", "bytes abc-1/2"} {
		if _, ok := parseContentRangeStart(bad); ok {
			t.Fatalf("非法 Content-Range 不应解析成功: %q", bad)
		}
	}
	ite := &idleTimeoutError{dur: 45 * time.Second}
	if !ite.Timeout() || !strings.Contains(ite.Error(), "空闲超时") {
		t.Fatal("idleTimeoutError 属性错误")
	}
	if !isCertError(errors.New("x509: certificate signed by unknown authority")) || isCertError(errors.New("connection refused")) || isCertError(nil) {
		t.Fatal("isCertError 判断错误")
	}
	var xauth x509.UnknownAuthorityError
	_ = xauth
	if !isDiskFullError(errors.New("write file: There is not enough space on the disk.")) || isDiskFullError(errors.New("access denied")) || isDiskFullError(nil) {
		t.Fatal("isDiskFullError 判断错误")
	}

	// 默认参数填充
	d := New(Options{})
	if d.hc == nil || d.redactor == nil || d.idleTimeout != DefaultIdleTimeout || len(d.retries) != 2 {
		t.Fatalf("New 默认值填充失败: %+v", d)
	}
	emitProgress(nil, domain.DownloadProgress{}) // nil 回调不 panic
	dNilRed := &Downloader{}
	if !strings.Contains(redErr(dNilRed, errors.New("boom")), "boom") || redErr(dNilRed, nil) != "" {
		t.Fatal("redErr 分支错误")
	}
}

func TestDownloadUnknownSizeUsesContentLengthForProgressAndHonesty(t *testing.T) {
	content := bytes.Repeat([]byte("z"), 128*1024)
	var sawAuth string
	c := testHTTPClient(func(r *http.Request) (*http.Response, error) {
		sawAuth = r.Header.Get("Authorization") // 下载 CDN URL 绝不允许带 Token
		// 给一个渐进分块 reader 让 Read 多次触发，且设置 ContentLength
		body := ioNopCloserSlow{data: content, step: 16384}
		return &http.Response{
			StatusCode: 200, Header: http.Header{}, Body: &body,
			ContentLength: int64(len(content)),
		}, nil
	})
	d := New(Options{HTTPClient: c, RetryDelays: []time.Duration{time.Millisecond}})
	var last domain.DownloadProgress
	res, err := d.Download(context.Background(), "unknown-size-app", Item{
		Name: "pkg.zip", URL: "https://objects.githubusercontent.com/release.zip",
		Size: 0, Digest: "", // 调用方不知道 size 也无摘要
	}, t.TempDir(), func(p domain.DownloadProgress) { last = p })
	if err != nil {
		t.Fatalf("未知 size 下载失败: %v", err)
	}
	if sawAuth != "" {
		t.Fatalf("下载请求绝不能携带 Authorization 头，got %q", sawAuth)
	}
	if last.BytesTotal != int64(len(content)) || last.BytesDone != int64(len(content)) || last.Percent != 100 {
		t.Fatalf("完成回调进度总量不符: %+v", last)
	}
	if res.VerifiedMethod != "size" || strings.Contains(res.VerifiedLabel, "SHA-256 已校验") {
		t.Fatalf("无摘要时文案必须诚实标注大小校验: %+v", res)
	}
}

// ioNopCloserSlow 分段返回内容的 reader，配合 Content-Length 验证渐进进度回调
// 满足 io.ReadCloser 接口

type ioNopCloserSlow struct {
	data []byte
	pos  int
	step int
}

func (s *ioNopCloserSlow) Read(p []byte) (int, error) {
	if s.pos >= len(s.data) {
		return 0, io.EOF
	}
	end := s.pos + s.step
	if end > len(s.data) {
		end = len(s.data)
	}
	n := copy(p, s.data[s.pos:end])
	s.pos += n
	return n, nil
}
func (s *ioNopCloserSlow) Close() error { return nil }

func TestDownloaderRedactsPasswordInErrors(t *testing.T) {
	c := testHTTPClient(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New(`proxyconnect tcp: dial tcp 127.0.0.1:7890 failed for http://u:secretproxy123@127.0.0.1:7890 (i/o timeout)`)
	})
	d := New(Options{
		HTTPClient: c, Redactor: netx.NewRedactor("", "secretproxy123"),
		IdleTimeout: 50 * time.Millisecond, RetryDelays: []time.Duration{time.Millisecond},
	})
	_, err := d.Download(context.Background(), "proxyfail", Item{
		Name: "x.zip", URL: "https://github.com/o/r/releases/download/v1/x.zip?foo=1&bar=" + strconv.Itoa(2), Size: 10,
	}, t.TempDir(), nil)
	if err == nil || strings.Contains(err.Error(), "secretproxy123") {
		t.Fatalf("下载失败信息必须脱敏代理密码: %v", err)
	}
}
