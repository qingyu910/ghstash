package download

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/netx"
)

const (
	DefaultIdleTimeout = 45 * time.Second // §6.1：连续 45 秒无任何字节到达才判超时取消
	DefaultTailBuffer  = 32 * 1024
)

// Item 一次下载任务的输入（只来自 Release API 的 browser_download_url，不拼猜测 URL、不带 Token）。
type Item struct {
	ID     int64
	Name   string // 原始附件名（会强制取 basename 防路径逃逸）
	URL    string
	Size   int64  // GitHub API size 字段；>0 时必须与实际字节数精确相等
	Digest string // "sha256:<64hex>" 或空字符串
}

// Options 下载器参数。
type Options struct {
	HTTPClient  *http.Client
	Redactor    *netx.Redactor
	IdleTimeout time.Duration   // 默认 45s；<=0 用默认（测试注入小值）
	RetryDelays []time.Duration // 瞬时网络错误退避，默认 {1s, 3s}（最多重试 2 次）
}

// Downloader 流式下载器（worker goroutine 中同步调用，绝不阻塞窗口线程）。
type Downloader struct {
	hc          *http.Client
	redactor    *netx.Redactor
	idleTimeout time.Duration
	retries     []time.Duration
}

func New(opts Options) *Downloader {
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{CheckRedirect: netx.CheckRedirect}
	}
	idle := opts.IdleTimeout
	if idle <= 0 {
		idle = DefaultIdleTimeout
	}
	delays := opts.RetryDelays
	if delays == nil {
		delays = []time.Duration{time.Second, 3 * time.Second}
	}
	red := opts.Redactor
	if red == nil {
		red = netx.NewRedactor("", "")
	}
	return &Downloader{hc: hc, redactor: red, idleTimeout: idle, retries: delays}
}

// Result 下载完成结果（文件已移动到 dlDir 下原始附件名并完成校验）。
type Result struct {
	FinalPath      string // <parent>\.ghstash-dl-<id8>\<assetName>
	DLDir          string // <parent>\.ghstash-dl-<id8>
	BytesWritten   int64
	SHA256Hex      string
	VerifiedMethod string // "sha256" | "size"
	VerifiedLabel  string // 详情页直接展示文案（绝不在未验哈希时谎称 SHA-256 已校验）
}

// Download 执行流式下载、重试续传、校验与清理。
// destParent 为目标安装目录的父目录（同级隐藏目录 .ghstash-dl-<id8>，保证同卷原子改名且不占 data\）。
// onProgress 在下载 worker goroutine 中被调用（节流约每 120ms 或阶段切换一次），调用方负责 PostLatest 到 UI。
func (d *Downloader) Download(ctx context.Context, appID string, item Item, destParent string, onProgress func(domain.DownloadProgress)) (Result, error) {
	cleanName, err := safeAssetBaseName(item.Name)
	if err != nil {
		return Result{}, domain.NewAppError(domain.ErrUnsafeArchive, "download", "附件文件名不合法", err)
	}
	if strings.TrimSpace(item.URL) == "" {
		return Result{}, domain.NewAppError(domain.ErrNetworkUnreachable, "download", "下载地址为空", nil)
	}
	dlDir := filepath.Join(destParent, domain.ManagedTempDirName("dl", domain.AppID8(appID)))
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		return Result{}, domain.NewAppError(domain.ErrPermissionDenied, "download", "无法创建同级下载临时目录："+redErr(d, err), err)
	}

	partialPath := filepath.Join(dlDir, cleanName+".part")
	finalPath := filepath.Join(dlDir, cleanName)

	// 清理本任务目录内可能的旧 final（dlDir 属于本 app 独占临时目录，先确保路径位于 dlDir 直接子级）
	for _, p := range []string{partialPath, finalPath} {
		if filepath.Dir(p) != dlDir {
			return Result{}, errors.New("内部路径校验失败：目标文件不在 dlDir 内")
		}
	}
	// 跨任务不续传：每次新任务默认重新下载，删除上次残留的 .part（§10.3）
	_ = os.Remove(partialPath)
	_ = os.Remove(finalPath)

	// 下载期间若 panic 或提前返回，兜底删除 .part（不留垃圾）
	defer func() {
		_ = os.Remove(partialPath)
	}()

	// 取一次基础请求头的 ETag 供本任务内部续传 If-Range 使用
	var etagForResume string
	written := int64(0) // 当前 .part 已写入字节数（跨重试保留）
	startedAt := time.Now()

	totalAttempts := 1 + len(d.retries)
	var lastErr error

	for attempt := 0; attempt < totalAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			_ = os.Remove(partialPath)
			return Result{}, context.Canceled
		}
		if attempt > 0 {
			delay := d.retries[attempt-1]
			// 退避前把进度回调切到“重试等待”
			emitProgress(onProgress, domain.DownloadProgress{
				BytesDone: written, BytesTotal: item.Size, Percent: percentOf(written, item.Size),
				Stage: domain.StageDownload, Message: fmt.Sprintf("网络波动，准备第 %d/%d 次重试…", attempt, len(d.retries)),
			})
			if err := sleepCtx(ctx, delay); err != nil {
				_ = os.Remove(partialPath)
				return Result{}, context.Canceled
			}
		}

		// 校验磁盘上 .part 与内存 written 一致（若外部变动或 416 删除过则按磁盘真实大小对齐）
		if st, serr := os.Stat(partialPath); serr == nil {
			written = st.Size()
		} else if os.IsNotExist(serr) {
			written = 0
		}

		retryable, resumeOffset, attemptErr, newETag := d.runOneAttempt(ctx, item, cleanName, partialPath, written, etagForResume, attempt == 0, onProgress, startedAt)
		if newETag != "" && etagForResume == "" {
			etagForResume = newETag
		}
		written = resumeOffset

		if attemptErr == nil {
			// 流读取完成：先校验期望大小是否精确相等（GitHub size > 0 时必须精确相等）
			if item.Size > 0 && written != item.Size {
				lastErr = fmt.Errorf("已下载字节数 %d 与 GitHub API 声明的 %d 不一致（疑似截断）", written, item.Size)
				if written < item.Size && attempt < totalAttempts-1 {
					// 少字节视同未完成，下一轮带 Range 续传剩余部分
					continue
				}
				_ = os.Remove(partialPath)
				return Result{}, domain.NewAppError(domain.ErrAssetDigestMismatch, "verify",
					fmt.Sprintf("下载文件大小校验失败（期望 %d 字节，实际 %d 字节），已删除临时文件", item.Size, written), lastErr)
			}

			// 哈希与大小校验（在重命名前对 .part 校验）
			sum, verErr := verifyFileIntegrity(partialPath, item)
			if verErr != nil {
				_ = os.Remove(partialPath) // 摘要不符立即删除临时文件（§10.3 / §12.2）
				return Result{}, verErr
			}

			if err := os.Rename(partialPath, finalPath); err != nil {
				_ = os.Remove(finalPath)
				if err2 := os.Rename(partialPath, finalPath); err2 != nil {
					return Result{}, domain.NewAppError(domain.ErrPermissionDenied, "download", "临时下载文件重命名失败："+redErr(d, err2), err2)
				}
			}
			method := "size"
			label := "大小已校验（作者未提供摘要）"
			if item.Digest != "" {
				method = "sha256"
				label = "SHA-256 已校验"
			}
			totalForReport := item.Size
			if totalForReport <= 0 {
				totalForReport = written
			}
			emitProgress(onProgress, domain.DownloadProgress{
				BytesDone: written, BytesTotal: totalForReport, Percent: 100, SpeedBPS: avgSpeed(written, time.Since(startedAt)),
				Stage: domain.StageVerify, Message: "下载与完整性校验完成",
			})
			return Result{
				FinalPath: finalPath, DLDir: dlDir, BytesWritten: written,
				SHA256Hex: sum, VerifiedMethod: method, VerifiedLabel: label,
			}, nil
		}

		if errors.Is(attemptErr, context.Canceled) || ctx.Err() != nil {
			_ = os.Remove(partialPath)
			return Result{}, context.Canceled
		}
		lastErr = attemptErr
		if !retryable || attempt >= totalAttempts-1 {
			break
		}
	}

	// 终败清理 .part（§10.3 任务最终失败立即删除 .part）
	_ = os.Remove(partialPath)
	var lastAE *domain.AppError
	if errors.As(lastErr, &lastAE) && lastAE != nil {
		ae := *lastAE
		ae.Message = d.redactor.Redact(ae.Message)
		if ae.Cause == nil {
			ae.Cause = lastErr
		}
		return Result{}, &ae
	}
	msg := "下载失败："
	code := domain.ErrNetworkUnreachable
	if lastErr != nil {
		var ite *idleTimeoutError
		l := strings.ToLower(lastErr.Error())
		if errors.As(lastErr, &ite) || strings.Contains(l, "timeout") || strings.Contains(l, "timed out") || strings.Contains(l, "deadline") {
			code = domain.ErrProxyTimeout
		}
		msg += d.redactor.Redact(lastErr.Error())
	}
	return Result{}, domain.NewAppError(code, domain.StageDownload, msg, lastErr)
}

type idleTimeoutError struct{ dur time.Duration }

func (e *idleTimeoutError) Error() string {
	return fmt.Sprintf("下载空闲超时：连续 %s 无任何字节到达（已断开重试）", e.dur)
}

func (e *idleTimeoutError) Timeout() bool { return true }

type atomicBool = atomic.Bool

func isCertError(err error) bool {
	if err == nil {
		return false
	}
	var unknownAuth x509.UnknownAuthorityError
	var certInvalid x509.CertificateInvalidError
	lower := strings.ToLower(err.Error())
	return errors.As(err, &unknownAuth) || errors.As(err, &certInvalid) ||
		strings.Contains(lower, "x509") || strings.Contains(lower, "certificate")
}

func isDiskFullError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "no space left on device") ||
		strings.Contains(lower, "not enough space on the disk") ||
		strings.Contains(lower, "there is not enough space") ||
		errors.Is(err, syscall.ENOSPC)
}

func (d *Downloader) runOneAttempt(
	ctx context.Context, item Item, cleanName, partialPath string, offset int64, ifRangeETag string, firstAttempt bool,
	onProgress func(domain.DownloadProgress), startedAt time.Time,
) (retryable bool, newOffset int64, retErr error, etagOut string) {
	// 子 context 用于空闲看门狗超时取消底层连接（取消 req 会让 Read 立即返回）
	reqCtx, cancelReq := context.WithCancel(ctx)
	defer cancelReq()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, item.URL, nil)
	if err != nil {
		return false, offset, err, ""
	}
	// 下载用 browser_download_url 绝不带 Authorization；User-Agent 兼容 GitHub CDN
	req.Header.Set("User-Agent", "ghstash/0.1.0")
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		if ifRangeETag != "" && !strings.HasPrefix(ifRangeETag, "W/") {
			req.Header.Set("If-Range", ifRangeETag)
		}
	}

	resp, err := d.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, offset, context.Canceled, ""
		}
		if isCertError(err) {
			return false, offset, domain.NewAppError(domain.ErrTLSCert, domain.StageDownload,
				"HTTPS 证书验证失败。请检查系统时间或代理是否开启了证书拦截（本工具不提供忽略证书选项）", err), ""
		}
		return true, offset, err, ""
	}
	defer resp.Body.Close()

	// 确保 reqCtx（父取消或空闲看门狗 cancelReq）取消时主动关闭 Body：
	// 标准 http.Transport 收到 reqCtx 取消会关连接，但自定义 RoundTripper / io.Pipe / 第三方 Body
	// 不一定监听 ctx，若不在此显式 Close，resp.Body.Read 会永久阻塞。
	// 非阻塞尝试 Close：某些自定义 Body.Close 会等读端退出而死锁，放到独立 goroutine 并随 readLoopDone 回收主流程。
	readLoopDone := make(chan struct{})
	defer close(readLoopDone)
	go func() {
		select {
		case <-reqCtx.Done():
			_ = resp.Body.Close()
		case <-readLoopDone:
		}
	}()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		drainClose(resp.Body, 2048)
		// 5xx / 429 / 408 为瞬时错误可重试；416 Range Not Satisfiable 截断重来或重下
		if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
			if offset > 0 {
				// 本地 .part 已等于或超过远端大小，或远端包已变化：安全删除重下整个包（本 attempt 返回 special restart）
				_ = os.Remove(partialPath)
				return true, 0, errors.New("HTTP 416 Range 范围不满足，将重新完整下载"), ""
			}
		}
		retryable := resp.StatusCode >= 500 || resp.StatusCode == 408 || resp.StatusCode == 429
		var code string
		switch {
		case resp.StatusCode == http.StatusForbidden || resp.StatusCode == 429:
			code = domain.ErrRateLimit
		case resp.StatusCode == http.StatusNotFound:
			code = domain.ErrRepoNotFound
		case retryable:
			code = domain.ErrProxyTimeout
		default:
			code = domain.ErrNetworkUnreachable
		}
		// 用 AppError 承载状态码错误，Download 末尾透传 AppError 而不错误归类为纯断网
		ae := domain.NewAppError(code, domain.StageDownload, fmt.Sprintf("下载服务器返回 HTTP %d", resp.StatusCode), nil)
		ae.Retryable = retryable
		return retryable, offset, ae, ""
	}

	useOffset := int64(0)
	appendMode := false
	etagOut = resp.Header.Get("ETag")

	if offset > 0 && resp.StatusCode == http.StatusPartialContent {
		// 验证 Content-Range 起点是否与本地偏移一致
		crStart, crOK := parseContentRangeStart(resp.Header.Get("Content-Range"))
		if crOK && crStart == offset {
			useOffset = offset
			appendMode = true
		}
	}

	// 组装打开方式：append 或 覆盖截断（服务器不支持 Range 返回 200 时干净地从 0 重写，不拼出重复文件）
	flag := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if appendMode {
		flag = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	}
	f, err := os.OpenFile(partialPath, flag, 0o644)
	if err != nil {
		if isDiskFullError(err) {
			return false, offset, domain.NewAppError(domain.ErrDiskSpace, domain.StageDownload, "磁盘空间不足，无法创建下载临时文件", err), etagOut
		}
		return false, offset, domain.NewAppError(domain.ErrPermissionDenied, domain.StageDownload,
			"无法写入下载临时目录（权限不足或被占用）："+redErr(d, err), err), etagOut
	}

	h := sha256.New()
	if useOffset > 0 {
		// 续传时需把已有 .part 前缀也喂给哈希器才能校验整文件 SHA-256
		existing, e := os.Open(partialPath)
		if e == nil {
			_, _ = io.Copy(h, existing)
			_ = existing.Close()
		}
	}

	w := io.MultiWriter(f, h)
	var copied int64
	buf := make([]byte, DefaultTailBuffer)

	// 空闲看门狗：每收到任意字节重置 45s 计时；超时触发 cancelReq 关闭连接
	var activity sync.Mutex
	lastActivity := time.Now()
	stopWatch := make(chan struct{})
	var watchDone sync.WaitGroup
	watchDone.Add(1)
	go func() {
		defer watchDone.Done()
		interval := d.idleTimeout / 4
		if interval < 20*time.Millisecond {
			interval = 20 * time.Millisecond
		}
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-stopWatch:
				return
			case <-t.C:
				activity.Lock()
				idleFor := time.Since(lastActivity)
				activity.Unlock()
				if idleFor >= d.idleTimeout {
					cancelReq() // 触发 reqCtx 取消；上方监听 goroutine 同步 Close(resp.Body)
					return
				}
			}
		}
	}()

	lastReport := time.Now()
	var readErr error
	var diskFull atomicBool
	totalEstimate := item.Size
	if totalEstimate <= 0 && resp.ContentLength > 0 {
		totalEstimate = useOffset + resp.ContentLength // 未知 API size 时用 HTTP Content-Length（续传时为 偏移+剩余长度）
	}
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			activity.Lock()
			lastActivity = time.Now()
			activity.Unlock()

			wn, werr := w.Write(buf[:n])
			if werr != nil {
				if isDiskFullError(werr) {
					diskFull.Store(true)
				}
				readErr = werr
				break
			}
			if wn != n {
				diskFull.Store(true)
				readErr = io.ErrShortWrite
				break
			}
			copied += int64(n)
			if time.Since(lastReport) >= 120*time.Millisecond {
				lastReport = time.Now()
				cur := useOffset + copied
				emitProgress(onProgress, domain.DownloadProgress{
					BytesDone: cur, BytesTotal: totalEstimate, Percent: percentOf(cur, totalEstimate),
					SpeedBPS: avgSpeed(cur-useOffset, time.Since(startedAt)), // 近似总均速
					Stage:    domain.StageDownload,
				})
			}
		}
		if rerr != nil {
			if rerr != io.EOF {
				readErr = rerr // io.EOF 表示正常读到流末尾，不是错误
			}
			break
		}
	}

	close(stopWatch)
	watchDone.Wait()
	syncErr := f.Sync()
	closeErr := f.Close()

	newOffset = useOffset + copied
	if diskFull.Load() {
		return false, newOffset, domain.NewAppError(domain.ErrDiskSpace, domain.StageDownload,
			"磁盘空间不足，无法继续写入下载临时文件（已清理 .part）", readErr), etagOut
	}
	if readErr != nil {
		if ctx.Err() != nil {
			return false, newOffset, context.Canceled, etagOut
		}
		// 空闲看门狗触发：reqCtx 被取消且 Body 被看门狗关闭。标记为超时错误以便上层区分 E_PROXY_TIMEOUT。
		if reqCtx.Err() != nil {
			return true, newOffset, &idleTimeoutError{dur: d.idleTimeout}, etagOut
		}
		return true, newOffset, readErr, etagOut
	}
	if syncErr != nil {
		if isDiskFullError(syncErr) {
			return false, newOffset, domain.NewAppError(domain.ErrDiskSpace, domain.StageDownload,
				"磁盘空间不足，写入校验失败（已清理 .part）", syncErr), etagOut
		}
		return true, newOffset, syncErr, etagOut
	}
	if closeErr != nil {
		return false, newOffset, closeErr, etagOut
	}
	return false, newOffset, nil, etagOut
}

func verifyFileIntegrity(path string, item Item) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", domain.NewAppError(domain.ErrPermissionDenied, "verify", "无法打开下载文件进行校验", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", domain.NewAppError(domain.ErrDiskSpace, "verify", "读取下载文件校验哈希失败", err)
	}
	sumHex := hex.EncodeToString(h.Sum(nil))

	if item.Digest != "" {
		d := strings.TrimSpace(item.Digest)
		lower := strings.ToLower(d)
		if strings.HasPrefix(lower, "sha256:") {
			want := d[len("sha256:"):] // 保留原始 hex 子串（比较时不区分大小写）
			if len(want) == 64 && strings.EqualFold(want, sumHex) {
				return sumHex, nil
			}
			return "", domain.NewAppError(domain.ErrAssetDigestMismatch, "verify",
				"下载文件校验失败（SHA-256 不匹配），已删除临时文件。可能下载损坏或链接过期，请重试", nil)
		}
	}
	return sumHex, nil
}

func safeAssetBaseName(name string) (string, error) {
	s := strings.TrimSpace(name)
	if s == "" {
		return "", errors.New("空文件名")
	}
	// 统一把正斜杠和反斜杠都视为分隔符取最后一段
	s = strings.ReplaceAll(s, "\\", "/")
	base := filepath.Base(filepath.FromSlash(s))
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." {
		return "", errors.New("非法文件基名")
	}
	if strings.ContainsAny(base, `<>:"/\|?*`+"\x00") {
		return "", errors.New("文件名含非法字符")
	}
	return base, nil
}

func parseContentRangeStart(h string) (int64, bool) {
	// 形如 "bytes 100-999/2000"
	h = strings.TrimSpace(h)
	if !strings.HasPrefix(strings.ToLower(h), "bytes ") {
		return 0, false
	}
	rest := strings.TrimSpace(h[len("bytes "):])
	idx := strings.IndexByte(rest, '-')
	if idx <= 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(rest[:idx], 10, 64)
	return n, err == nil && n >= 0
}

func percentOf(done, total int64) int {
	if total <= 0 {
		return -1 // -1 表示总量未知，UI 显示不定进度条而不伪造百分比
	}
	p := int(done * 100 / total)
	if p > 100 {
		return 100
	}
	if p < 0 {
		return 0
	}
	return p
}

func avgSpeed(bytes int64, elapsed time.Duration) float64 {
	sec := elapsed.Seconds()
	if sec <= 0 {
		return 0
	}
	return float64(bytes) / sec
}

func emitProgress(cb func(domain.DownloadProgress), p domain.DownloadProgress) {
	if cb != nil {
		cb(p)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func drainClose(rc io.ReadCloser, max int64) {
	_, _ = io.Copy(io.Discard, io.LimitReader(rc, max))
	_ = rc.Close()
}

func redErr(d *Downloader, err error) string {
	if err == nil {
		return ""
	}
	if d != nil && d.redactor != nil {
		return d.redactor.Redact(err.Error())
	}
	return err.Error()
}
