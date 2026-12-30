package download

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testHTTPClient(rt rtFunc) *http.Client {
	return &http.Client{Transport: rt}
}

func respBody(status int, hdr map[string]string, body io.ReadCloser) *http.Response {
	h := make(http.Header)
	for k, v := range hdr {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: status, Header: h, Body: body}
}

// failAfterReader 前 N 字节正常返回，随后返回指定错误（模拟下载中途网络断开）。
type failAfterReader struct {
	data []byte
	pos  int
	err  error
}

func (f *failAfterReader) Read(p []byte) (int, error) {
	if f.pos >= len(f.data) {
		return 0, f.err
	}
	n := copy(p, f.data[f.pos:])
	f.pos += n
	// 若这次正好读完 data，下次才返回错误（模拟读到中途断流）
	return n, nil
}

func (f *failAfterReader) Close() error { return nil }

func sha256HexOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestDownloadSuccessSHA256AndSizeOnly(t *testing.T) {
	content := bytes.Repeat([]byte("ghstash-download-payload-0123456789"), 5000) // ~200KB
	sumHex := sha256HexOf(content)
	dest := t.TempDir()

	c := testHTTPClient(func(r *http.Request) (*http.Response, error) {
		return respBody(200, map[string]string{"Content-Length": strconv.Itoa(len(content))}, io.NopCloser(bytes.NewReader(content))), nil
	})
	d := New(Options{HTTPClient: c})
	res, err := d.Download(context.Background(), "6f2b9c40-1a2b", Item{
		Name: "tool-windows-amd64.zip", URL: "https://github.com/o/r/releases/download/v1/tool.zip",
		Size: int64(len(content)), Digest: "sha256:" + sumHex,
	}, dest, nil)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if res.VerifiedMethod != "sha256" || res.VerifiedLabel != "SHA-256 已校验" || res.BytesWritten != int64(len(content)) {
		t.Fatalf("SHA-256 校验结果不符: %+v", res)
	}
	if filepath.Base(res.FinalPath) != "tool-windows-amd64.zip" || filepath.Base(res.DLDir) != ".ghstash-dl-6f2b9c40" {
		t.Fatalf("临时目录/文件命名不符 §10.3: %+v", res)
	}
	b, _ := os.ReadFile(res.FinalPath)
	if !bytes.Equal(b, content) {
		t.Fatal("落盘文件内容与原包不一致")
	}
	if _, err := os.Stat(filepath.Join(res.DLDir, "tool-windows-amd64.zip.part")); !os.IsNotExist(err) {
		t.Fatal("成功后 .part 应已重命名消失")
	}

	// 无 digest 时只按大小校验，文案绝不谎称 SHA-256 已校验
	res2, err := d.Download(context.Background(), "6f2b9c40-1a2b", Item{
		Name: "no-digest.zip", URL: "https://github.com/o/r/releases/download/v1/no.zip",
		Size: int64(len(content)), Digest: "",
	}, dest, nil)
	if err != nil || res2.VerifiedMethod != "size" || strings.Contains(res2.VerifiedLabel, "SHA-256") {
		t.Fatalf("无摘要时校验方式必须如实展示为大小校验: %+v err=%v", res2, err)
	}
}

func TestDownloadDigestMismatchDeletesTemp(t *testing.T) {
	content := []byte("some bytes content")
	c := testHTTPClient(func(r *http.Request) (*http.Response, error) {
		return respBody(200, nil, io.NopCloser(bytes.NewReader(content))), nil
	})
	d := New(Options{HTTPClient: c})
	dest := t.TempDir()
	_, err := d.Download(context.Background(), "app1", Item{
		Name: "pkg.zip", URL: "https://github.com/o/r/a.zip", Size: int64(len(content)),
		Digest: "sha256:" + strings.Repeat("0", 64), // 错误摘要
	}, dest, nil)
	ae := domain.AsAppError(err, "", "")
	if ae.Code != domain.ErrAssetDigestMismatch || !ae.Retryable || ae.Action != domain.ActionRetry {
		t.Fatalf("摘要错误码/策略不符: %+v", ae)
	}
	dlDir := filepath.Join(dest, ".ghstash-dl-"+domain.AppID8("app1"))
	entries, _ := os.ReadDir(dlDir)
	if len(entries) != 0 {
		t.Fatalf("SHA-256 不匹配后临时目录应无残留文件: %v", entries)
	}
}

func TestDownloadTransientResumeWithRange(t *testing.T) {
	full := bytes.Repeat([]byte("0123456789abcdef"), 20000) // 320KB
	partFailAt := 130000
	calls := 0
	var gotRanges []string
	c := testHTTPClient(func(r *http.Request) (*http.Response, error) {
		calls++
		gotRanges = append(gotRanges, r.Header.Get("Range"))
		rng := r.Header.Get("Range")
		if rng == "" {
			return respBody(200, map[string]string{"Content-Length": strconv.Itoa(len(full)), "ETag": `"etag-1"`},
				&failAfterReader{data: full[:partFailAt], err: io.ErrUnexpectedEOF}), nil
		}
		// 第二次请求应带 Range: bytes=<已写字节数>-
		var start int
		fmt.Sscanf(rng, "bytes=%d-", &start)
		if start < 0 || start >= len(full) {
			t.Errorf("非法 Range: %s", rng)
		}
		return respBody(206, map[string]string{
			"Content-Range":  fmt.Sprintf("bytes %d-%d/%d", start, len(full)-1, len(full)),
			"Content-Length": strconv.Itoa(len(full) - start),
		}, io.NopCloser(bytes.NewReader(full[start:]))), nil
	})

	d := New(Options{HTTPClient: c, RetryDelays: []time.Duration{time.Millisecond, 2 * time.Millisecond}})
	dest := t.TempDir()
	res, err := d.Download(context.Background(), "resume-app", Item{
		Name: "big.zip", URL: "https://github.com/o/r/big.zip", Size: int64(len(full)), Digest: "sha256:" + sha256HexOf(full),
	}, dest, nil)
	if err != nil {
		t.Fatalf("断点续传应成功: %v", err)
	}
	if calls != 2 || len(gotRanges) != 2 || gotRanges[0] != "" || gotRanges[1] != fmt.Sprintf("bytes=%d-", partFailAt) {
		t.Fatalf("续传 Range 请求头不符: calls=%d ranges=%v", calls, gotRanges)
	}
	got, _ := os.ReadFile(res.FinalPath)
	if !bytes.Equal(got, full) {
		t.Fatal("续传拼接后的文件与原文件不一致")
	}
}

func TestDownloadServerIgnoresRangeRestartsCleanly(t *testing.T) {
	full := bytes.Repeat([]byte("ABCDEFGH"), 30000) // 240KB
	calls := 0
	c := testHTTPClient(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return respBody(200, nil, &failAfterReader{data: full[:50000], err: io.ErrUnexpectedEOF}), nil
		}
		// 服务器不支持 Range：即使收到 Range 也返回 200 完整文件 -> 客户端必须截断重写而不是追加成两倍！
		return respBody(200, map[string]string{"Content-Length": strconv.Itoa(len(full))}, io.NopCloser(bytes.NewReader(full))), nil
	})
	d := New(Options{HTTPClient: c, RetryDelays: []time.Duration{time.Millisecond}})
	res, err := d.Download(context.Background(), "no-range-app", Item{
		Name: "nr.zip", URL: "https://github.com/o/r/nr.zip", Size: int64(len(full)), Digest: "sha256:" + sha256HexOf(full),
	}, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("服务器忽略 Range 时应从头重下并成功: %v", err)
	}
	b, _ := os.ReadFile(res.FinalPath)
	if !bytes.Equal(b, full) {
		t.Fatalf("200 重下后文件长度错误: got %d want %d", len(b), len(full))
	}
}

func TestDownloadCancelDeletesPartAndDoesNotResumeAcrossTasks(t *testing.T) {
	full := bytes.Repeat([]byte("XYZ12345"), 50000) // 400KB
	ctx, cancel := context.WithCancel(context.Background())
	var readerCalls atomic.Int32
	c := testHTTPClient(func(r *http.Request) (*http.Response, error) {
		// 慢速流：每次 Read 一小段并短暂停顿，直到 ctx 取消
		pr, pw := io.Pipe()
		go func() {
			chunk := full[:4096]
			for i := 0; i < len(full)/4096; i++ {
				if r.Context().Err() != nil {
					_ = pw.CloseWithError(io.ErrClosedPipe)
					return
				}
				if readerCalls.Add(1) == 10 {
					cancel() // 下载约 40KB 后外部取消任务
				}
				_, err := pw.Write(chunk)
				if err != nil {
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
			_ = pw.Close()
		}()
		return respBody(200, nil, pr), nil
	})

	d := New(Options{HTTPClient: c, RetryDelays: []time.Duration{time.Millisecond}})
	dest := t.TempDir()
	_, err := d.Download(ctx, "cancel-app", Item{
		Name: "c.zip", URL: "https://github.com/o/r/c.zip", Size: int64(len(full)),
	}, dest, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("用户取消应返回 context.Canceled 而非网络错误: %v", err)
	}
	dlDir := filepath.Join(dest, ".ghstash-dl-"+domain.AppID8("cancel-app"))
	entries, _ := os.ReadDir(dlDir)
	if len(entries) != 0 {
		t.Fatalf("取消后 .part 必须删除，目录残留: %v", entries)
	}

	// 预置陈旧 .part：新任务开始必须清掉从头下（不带 Range 请求）
	_ = os.WriteFile(filepath.Join(dlDir, "c.zip.part"), []byte("STALE-PARTIAL-BYTES"), 0o644)
	sawRange := ""
	c2 := testHTTPClient(func(r *http.Request) (*http.Response, error) {
		sawRange = r.Header.Get("Range")
		return respBody(200, nil, io.NopCloser(bytes.NewReader(full))), nil
	})
	d2 := New(Options{HTTPClient: c2})
	_, err2 := d2.Download(context.Background(), "cancel-app", Item{
		Name: "c.zip", URL: "https://github.com/o/r/c.zip", Size: int64(len(full)),
	}, dest, nil)
	if err2 != nil || sawRange != "" {
		t.Fatalf("跨任务不应续传旧 .part（应全新下载）: err=%v Range=%q", err2, sawRange)
	}
}

func TestDownloadIdleWatchdogTriggersTimeoutRetry(t *testing.T) {
	calls := 0
	c := testHTTPClient(func(r *http.Request) (*http.Response, error) {
		calls++
		// 模拟连接建立后一直 0 字节到达：Read 阻塞直到请求 ctx 被取消
		pr, pw := io.Pipe()
		go func() {
			<-r.Context().Done()
			_ = pw.CloseWithError(r.Context().Err())
		}()
		return respBody(200, nil, pr), nil
	})
	d := New(Options{HTTPClient: c, IdleTimeout: 80 * time.Millisecond, RetryDelays: []time.Duration{time.Millisecond, time.Millisecond}})
	_, err := d.Download(context.Background(), "idle-app", Item{
		Name: "i.zip", URL: "https://github.com/o/r/i.zip", Size: 1000,
	}, t.TempDir(), nil)
	if err == nil {
		t.Fatal("持续 0 字节到达应触发空闲超时失败")
	}
	if calls != 3 { // 1 次首发 + 2 次重试
		t.Fatalf("空闲超时后应按重试策略尝试 3 次，got %d", calls)
	}
}

func TestSafeAssetBaseNameBlocksTraversal(t *testing.T) {
	b, err := safeAssetBaseName(`../../evil.exe`)
	if err != nil || b != "evil.exe" || strings.ContainsAny(b, `\/`) {
		t.Fatalf("basename 归一化失败: %q %v", b, err)
	}
	if _, err := safeAssetBaseName(""); err == nil {
		t.Fatal("空文件名必须报错")
	}
	if _, err := safeAssetBaseName("a<b>.zip"); err == nil {
		t.Fatal("含 Windows 非法字符的文件名必须报错")
	}
}

// ctxIgnoringBody 模拟自定义 RoundTripper 返回的 Body：Read 阻塞在管道上，
// 写端完全不读 reqCtx；只有外部显式调用 Close() 才会打断 Read。
// 若没有 Downloader 的“reqCtx 取消时主动 Close Body”保障，看门狗超时后 Read 会永久死锁。
type ctxIgnoringBody struct{ pr *io.PipeReader }

func (b *ctxIgnoringBody) Read(p []byte) (int, error) { return b.pr.Read(p) }
func (b *ctxIgnoringBody) Close() error               { return b.pr.Close() }

func TestDownloadIdleWatchdogClosesUnresponsiveBody(t *testing.T) {
	c := testHTTPClient(func(r *http.Request) (*http.Response, error) {
		pr, _ := io.Pipe() // 写端永不写数据，且完全不关心 r.Context()
		return respBody(200, nil, &ctxIgnoringBody{pr: pr}), nil
	})
	d := New(Options{HTTPClient: c, IdleTimeout: 60 * time.Millisecond, RetryDelays: []time.Duration{time.Millisecond, time.Millisecond}})
	start := time.Now()
	_, err := d.Download(context.Background(), "stubborn-body", Item{
		Name: "s.bin", URL: "https://github.com/o/r/s.bin", Size: 500,
	}, t.TempDir(), nil)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("持续空闲必须返回超时错误")
	}
	ae := domain.AsAppError(err, "", "")
	if ae.Code != domain.ErrProxyTimeout {
		t.Fatalf("空闲看门狗超时错误码应为 E_PROXY_TIMEOUT，got %s (%v)", ae.Code, ae)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("看门狗取消未及时打断 Read，耗时 %v", elapsed)
	}
}

func TestDownloadHTTPClientStatusClassificationAnd416Restart(t *testing.T) {
	// 1) 404 直接返回非可重试 AppError（E_REPO_NOT_FOUND），不被包装成网络不可达
	c404 := testHTTPClient(func(r *http.Request) (*http.Response, error) {
		return respBody(404, nil, io.NopCloser(strings.NewReader("not found"))), nil
	})
	d404 := New(Options{HTTPClient: c404, RetryDelays: []time.Duration{time.Millisecond}})
	_, err404 := d404.Download(context.Background(), "http404", Item{
		Name: "x.zip", URL: "https://github.com/o/r/x.zip", Size: 100,
	}, t.TempDir(), nil)
	ae := domain.AsAppError(err404, "", "")
	if ae.Code != domain.ErrRepoNotFound || ae.Retryable {
		t.Fatalf("404 应映射为非可重试 E_REPO_NOT_FOUND，got %+v", ae)
	}

	// 2) 503 重试耗尽后保留可重试属性并删除 .part
	c503 := testHTTPClient(func(r *http.Request) (*http.Response, error) {
		return respBody(503, nil, io.NopCloser(strings.NewReader("busy"))), nil
	})
	d503 := New(Options{HTTPClient: c503, RetryDelays: []time.Duration{time.Millisecond, time.Millisecond}})
	dest503 := t.TempDir()
	_, err503 := d503.Download(context.Background(), "http503", Item{
		Name: "x.zip", URL: "https://github.com/o/r/x.zip", Size: 100,
	}, dest503, nil)
	ae503 := domain.AsAppError(err503, "", "")
	if ae503.Code != domain.ErrProxyTimeout || !ae503.Retryable {
		t.Fatalf("503 重试耗尽应返回可重试 E_PROXY_TIMEOUT，got %+v", ae503)
	}
	if entries, _ := os.ReadDir(filepath.Join(dest503, ".ghstash-dl-"+domain.AppID8("http503"))); len(entries) != 0 {
		t.Fatalf("503 失败后临时目录应无残留: %v", entries)
	}

	// 3) 第一次写一半后 416：删除本地偏移重新完整下载并成功
	full := bytes.Repeat([]byte("R416-0123456789abcdef"), 10000) // 200KB
	attempt := 0
	c416 := testHTTPClient(func(r *http.Request) (*http.Response, error) {
		attempt++
		rng := r.Header.Get("Range")
		if attempt == 1 {
			return respBody(200, nil, &failAfterReader{data: full[:30000], err: io.ErrUnexpectedEOF}), nil
		}
		if attempt == 2 {
			if rng == "" {
				t.Errorf("第二次尝试应带 Range，got empty")
			}
			return respBody(416, nil, io.NopCloser(strings.NewReader(""))), nil
		}
		// 第三次必须是不带 Range 的全新完整下载
		if rng != "" {
			t.Errorf("416 截断后重下不应再带 Range，got %q", rng)
		}
		return respBody(200, nil, io.NopCloser(bytes.NewReader(full))), nil
	})
	d416 := New(Options{HTTPClient: c416, RetryDelays: []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}})
	res416, err416 := d416.Download(context.Background(), "r416", Item{
		Name: "f.zip", URL: "https://github.com/o/r/f.zip", Size: int64(len(full)), Digest: "sha256:" + sha256HexOf(full),
	}, t.TempDir(), nil)
	if err416 != nil || res416.BytesWritten != int64(len(full)) {
		t.Fatalf("416 后完整重下应成功: %+v err=%v", res416, err416)
	}
}

func TestDownloadContentRangeMismatchTruncatesInsteadOfAppending(t *testing.T) {
	full := bytes.Repeat([]byte("mismatch-"), 10000)
	calls := 0
	c := testHTTPClient(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return respBody(200, nil, &failAfterReader{data: full[:40000], err: io.ErrUnexpectedEOF}), nil
		}
		// 服务器回 206 但 Content-Range 起点错了（例如 0 而不是请求的 offset）——必须截断重写而不能盲追加
		return respBody(206, map[string]string{"Content-Range": "bytes 0-99999/90000"},
			io.NopCloser(bytes.NewReader(full))), nil
	})
	d := New(Options{HTTPClient: c, RetryDelays: []time.Duration{time.Millisecond}})
	res, err := d.Download(context.Background(), "cr-mismatch", Item{
		Name: "m.bin", URL: "https://github.com/o/r/m.bin", Size: int64(len(full)), Digest: "sha256:" + sha256HexOf(full),
	}, t.TempDir(), nil)
	if err != nil || res.BytesWritten != int64(len(full)) {
		t.Fatalf("Content-Range 起点不符时截断重写应成功: %+v err=%v", res, err)
	}
	b, _ := os.ReadFile(res.FinalPath)
	if !bytes.Equal(b, full) {
		t.Fatal("Content-Range 起点不符时产生了文件污染")
	}
}
