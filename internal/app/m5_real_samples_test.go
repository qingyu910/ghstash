package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/qingyu910/ghstash/internal/install"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/download"
	"github.com/qingyu910/ghstash/internal/github"
	"github.com/qingyu910/ghstash/internal/netx"
	"github.com/qingyu910/ghstash/internal/secrets"
)

type m5SampleEntry struct {
	Key          string `json:"key"`
	Repo         string `json:"repo"`
	Tag          string `json:"tag"`
	AssetName    string `json:"asset_name"`
	Size         int64  `json:"size"`
	Digest       string `json:"digest"`
	SHA256Hex    string `json:"sha256_hex"`
	BrowserURL   string `json:"browser_url"`
	LocalFile    string `json:"local_file"`
	ReleasesJSON string `json:"releases_json"`
	Found        bool   `json:"found"`
}

func m5CacheDir() string {
	if d := strings.TrimSpace(os.Getenv("GHSTASH_M5_CACHE_DIR")); d != "" {
		return d
	}
	return filepath.Join(os.TempDir(), "ghstash-m5-real-cache")
}

func m5FileSHA256(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	_, _ = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))
}

func m5FetchReleaseByTag(ctx context.Context, hc *http.Client, ownerRepo, tag string) (*github.Release, error) {
	u := fmt.Sprintf("https://api.github.com/repos/%s/releases/tags/%s", ownerRepo, tag)
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		req.Header.Set("User-Agent", "ghstash-m5-sample-fetcher")
		resp, err := hc.Do(req)
		if err == nil {
			if resp.StatusCode == http.StatusOK {
				var rel github.Release
				derr := json.NewDecoder(resp.Body).Decode(&rel)
				_ = resp.Body.Close()
				return &rel, derr
			}
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			_ = resp.Body.Close()
			lastErr = fmt.Errorf("GET %s 返回 %d: %s", u, resp.StatusCode, string(b))
			if resp.StatusCode == 404 {
				return nil, lastErr // 404 不重试
			}
		} else {
			lastErr = err
		}
		if attempt < 3 {
			select {
			case <-time.After(time.Duration(2*(attempt+1)) * time.Second):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return nil, lastErr
}

// TestM5FetchRealSamples 从真实 GitHub 抓取 §14.4 固定 tag 样本资产与 Release JSON 到本地缓存目录（只运行一次或需要刷新时开启 GHSTASH_M5_FETCH=1）。
func TestM5FetchRealSamples(t *testing.T) {
	if os.Getenv("GHSTASH_M5_FETCH") != "1" {
		t.Skip("设置 GHSTASH_M5_FETCH=1 时执行真实 GitHub 样本抓取缓存")
	}
	cacheDir := m5CacheDir()
	_ = os.MkdirAll(filepath.Join(cacheDir, "files"), 0o755)
	_ = os.MkdirAll(filepath.Join(cacheDir, "releases"), 0o755)

	proxyMode := strings.TrimSpace(os.Getenv("GHSTASH_M5_PROXY_MODE"))
	if proxyMode == "" {
		proxyMode = domain.ProxySystem
	}
	sc, err := netx.NewSharedClient(netx.ProxyOptions{Mode: proxyMode}, "", "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	defer sc.CloseIdle()
	hc := sc.Client()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	type targetSpec struct {
		key      string
		repo     string
		tag      string
		matchFn  func(github.Asset) bool
		optional bool
	}

	containsFold := func(s, sub string) bool { return strings.Contains(strings.ToLower(s), strings.ToLower(sub)) }
	endsFold := func(s, suf string) bool { return strings.HasSuffix(strings.ToLower(s), strings.ToLower(suf)) }

	targets := []targetSpec{
		{key: "ripgrep", repo: "BurntSushi/ripgrep", tag: "16.0.0", matchFn: func(a github.Asset) bool { return a.Name == "ripgrep-16.0.0-x86_64-pc-windows-msvc.zip" }},
		{key: "fzf-flat", repo: "junegunn/fzf", tag: "v0.77.0", matchFn: func(a github.Asset) bool {
			return endsFold(a.Name, "windows_amd64.zip") || (containsFold(a.Name, "windows") && containsFold(a.Name, "amd64") && endsFold(a.Name, ".zip"))
		}},
		{key: "pot-nsis", repo: "pot-app/pot-desktop", tag: "3.0.7", matchFn: func(a github.Asset) bool { return a.Name == "pot_3.0.7_x64-setup.exe" }},
		{key: "mpvnet-inno", repo: "mpvnet-player/mpv.net", tag: "v7.1.2.0", matchFn: func(a github.Asset) bool { return a.Name == "mpv.net-v7.1.2.0-setup-x64.exe" }},
		{key: "drawio-nsis", repo: "jgraph/drawio-desktop", tag: "v33.0.9", matchFn: func(a github.Asset) bool { return a.Name == "draw.io-33.0.9-windows-installer.exe" }},
		{key: "drawio-portable", repo: "jgraph/drawio-desktop", tag: "v33.0.9", optional: true, matchFn: func(a github.Asset) bool {
			low := strings.ToLower(a.Name)
			return strings.HasSuffix(low, ".exe") && (strings.Contains(low, "portable") || strings.Contains(low, "no-installer"))
		}},
		{key: "drawio-zip", repo: "jgraph/drawio-desktop", tag: "v33.0.9", optional: true, matchFn: func(a github.Asset) bool {
			low := strings.ToLower(a.Name)
			return strings.HasSuffix(low, ".zip") && !strings.HasSuffix(low, ".nsis.zip") && strings.Contains(low, "win")
		}},
	}

	manifest := make(map[string]m5SampleEntry)
	relCache := make(map[string]*github.Release)
	relFileCache := make(map[string]string)

	var summaryLines []string
	for _, spec := range targets {
		entry := m5SampleEntry{Key: spec.key, Repo: spec.repo, Tag: spec.tag}
		relKey := spec.repo + "@" + spec.tag
		rel, okRel := relCache[relKey]
		if !okRel {
			var rerr error
			rel, rerr = m5FetchReleaseByTag(ctx, hc, spec.repo, spec.tag)
			if rerr != nil {
				t.Fatalf("拉取 Release 失败 %s tag %s: %v", spec.repo, spec.tag, rerr)
			}
			relCache[relKey] = rel
		}
		if relFileCache[relKey] == "" {
			rf := filepath.Join(cacheDir, "releases", fmt.Sprintf("rel-%s.json", spec.key))
			if spec.key == "drawio-portable" || spec.key == "drawio-zip" {
				rf = relFileCache["jgraph/drawio-desktop@v33.0.9"]
			}
			b, _ := json.Marshal([]github.Release{*rel})
			if err := os.WriteFile(rf, b, 0o644); err != nil {
				t.Fatal(err)
			}
			relFileCache[relKey] = rf
		}
		entry.ReleasesJSON = relFileCache[relKey]

		var names []string
		for _, a := range rel.Assets {
			names = append(names, a.Name)
		}
		t.Logf("Release %s %s 资产共 %d 个: %v", spec.repo, spec.tag, len(rel.Assets), names)
		summaryLines = append(summaryLines, fmt.Sprintf("%s %s 资产: %s", spec.repo, spec.tag, strings.Join(names, ", ")))

		var chosen *github.Asset
		for i := range rel.Assets {
			if spec.matchFn(rel.Assets[i]) {
				chosen = &rel.Assets[i]
				break
			}
		}
		if chosen == nil {
			if spec.optional {
				entry.Found = false
				manifest[spec.key] = entry
				summaryLines = append(summaryLines, fmt.Sprintf("  %s: 该固定 Release 未提供可选资产（已记录，不算伪造通过）", spec.key))
				t.Logf("可选样本 %s 在 %s %s 未找到对应资产，记 Found=false", spec.key, spec.repo, spec.tag)
				continue
			}
			t.Fatalf("必需样本 %s 在 %s %s 未匹配到资产，现有: %v", spec.key, spec.repo, spec.tag, names)
		}

		t.Logf("开始下载样本 %s：%s（%.2f MiB）…", spec.key, chosen.Name, float64(chosen.Size)/(1024*1024))
		dlDirParent := filepath.Join(cacheDir, "dl-tmp", spec.key)
		_ = os.MkdirAll(dlDirParent, 0o755)
		dl := download.New(download.Options{HTTPClient: hc})
		res, derr := dl.Download(ctx, spec.key, download.Item{
			ID: chosen.ID, Name: chosen.Name, URL: chosen.BrowserDownloadURL,
			Size: chosen.Size, Digest: chosen.Digest,
		}, dlDirParent, nil)
		if derr != nil {
			t.Fatalf("下载样本 %s 失败: %v", spec.key, derr)
		}
		dstDir := filepath.Join(cacheDir, "files", spec.key)
		_ = os.MkdirAll(dstDir, 0o755)
		dstFile := filepath.Join(dstDir, chosen.Name)
		_ = os.Remove(dstFile)
		if rerr := os.Rename(res.FinalPath, dstFile); rerr != nil {
			// 跨设备时复制
			srcF, oerr := os.Open(res.FinalPath)
			if oerr != nil {
				t.Fatal(oerr)
			}
			dstF, cerr := os.Create(dstFile)
			if cerr != nil {
				_ = srcF.Close()
				t.Fatal(cerr)
			}
			_, cerr = io.Copy(dstF, srcF)
			_ = srcF.Close()
			_ = dstF.Close()
			if cerr != nil {
				t.Fatal(cerr)
			}
		}
		_ = os.RemoveAll(dlDirParent) // 只删本样本刚创建的临时父目录

		shaHex := m5FileSHA256(dstFile)
		if chosen.Digest != "" {
			want := strings.TrimPrefix(strings.ToLower(chosen.Digest), "sha256:")
			if !strings.EqualFold(want, shaHex) {
				t.Fatalf("样本 %s SHA-256 不符: got %s want %s", spec.key, shaHex, want)
			}
		}
		fi, _ := os.Stat(dstFile)
		entry.AssetName = chosen.Name
		entry.Size = fi.Size()
		entry.Digest = chosen.Digest
		entry.SHA256Hex = shaHex
		entry.BrowserURL = chosen.BrowserDownloadURL
		entry.LocalFile = dstFile
		entry.Found = true
		manifest[spec.key] = entry
		summaryLines = append(summaryLines, fmt.Sprintf("  已缓存 %s → %s（%d 字节, sha256=%s, verify=%s）", spec.key, dstFile, fi.Size(), shaHex, res.VerifiedLabel))
		t.Logf("样本 %s 下载与校验完成：%s（%s）", spec.key, dstFile, res.VerifiedLabel)
	}

	mb, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(filepath.Join(cacheDir, "manifest.json"), mb, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(cacheDir, "fetch-summary.txt"), []byte(strings.Join(summaryLines, "\n")), 0o644)
	t.Logf("全部样本缓存清单已写入 %s", filepath.Join(cacheDir, "manifest.json"))
}

// ---- 本地磁盘缓存 RoundTripper（模拟真实 api.github.com 与 browser_download_url，支持 ETag 304 与 Range） ----

type m5CachedRT struct {
	mu            sync.Mutex
	entries       map[string]m5SampleEntry
	releasesByKey map[string][]byte // path (/repos/o/r/releases) -> JSON
	etagByKey     map[string]string
	extraBytes    map[string][]byte // 完整 URL -> 内联字节内容（构造小型 zip 样本用）
	extraReleases map[string][]byte // 小写 /repos/o/r/releases -> 覆盖 Release 列表 JSON
	customFn      func(*http.Request) (*http.Response, bool)
}

func loadM5Manifest(t *testing.T) map[string]m5SampleEntry {
	t.Helper()
	mb, err := os.ReadFile(filepath.Join(m5CacheDir(), "manifest.json"))
	if err != nil {
		t.Skipf("未找到样本缓存 manifest.json（先运行 GHSTASH_M5_FETCH=1 抓取一次）: %v", err)
	}
	var m map[string]m5SampleEntry
	if err := json.Unmarshal(mb, &m); err != nil {
		t.Fatal(err)
	}
	// 缓存目录搬家后可移植解析：manifest 内记录的绝对路径若已失效，回退到当前 m5CacheDir() 下的同名相对位置
	cacheRoot := m5CacheDir()
	for k, e := range m {
		if e.LocalFile == "" || !m5IsRegularFile(e.LocalFile) {
			base := e.AssetName
			if base == "" && e.LocalFile != "" {
				base = filepath.Base(e.LocalFile)
			}
			cand := filepath.Join(cacheRoot, "files", e.Key, base)
			if m5IsRegularFile(cand) {
				e.LocalFile = cand
			}
		}
		if e.ReleasesJSON == "" || !m5IsRegularFile(e.ReleasesJSON) {
			relName := "rel-" + e.Key + ".json"
			if e.ReleasesJSON != "" {
				relName = filepath.Base(e.ReleasesJSON)
			}
			cand := filepath.Join(cacheRoot, "releases", relName)
			if m5IsRegularFile(cand) {
				e.ReleasesJSON = cand
			}
		}
		m[k] = e
	}
	return m
}

func m5IsRegularFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

func newM5CachedRT(t *testing.T, manifest map[string]m5SampleEntry) *m5CachedRT {
	t.Helper()
	rt := &m5CachedRT{
		entries:       manifest,
		releasesByKey: make(map[string][]byte),
		etagByKey:     make(map[string]string),
		extraBytes:    make(map[string][]byte),
		extraReleases: make(map[string][]byte),
	}
	seen := map[string]bool{}
	for _, e := range manifest {
		if !e.Found || e.ReleasesJSON == "" || seen[e.ReleasesJSON] {
			continue
		}
		seen[e.ReleasesJSON] = true
		b, err := os.ReadFile(e.ReleasesJSON)
		if err != nil {
			t.Fatal(err)
		}
		// 解析第一个 release 的 repo 得到路径键
		var rels []github.Release
		_ = json.Unmarshal(b, &rels)
		ownerRepo := strings.TrimPrefix(e.Repo, "https://github.com/")
		pathKey := "/repos/" + strings.ToLower(ownerRepo) + "/releases"
		rt.releasesByKey[pathKey] = b
		etag := e.SHA256Hex
		if len(etag) > 16 {
			etag = etag[:16]
		}
		rt.etagByKey[pathKey] = `"m5-etag-` + etag + `"`
	}
	return rt
}

func (r *m5CachedRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if r.customFn != nil {
		if resp, handled := r.customFn(req); handled {
			return resp, nil
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	hdr := make(http.Header)
	hdr.Set("X-RateLimit-Limit", "60")
	hdr.Set("X-RateLimit-Remaining", "45")
	hdr.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))

	if strings.EqualFold(req.URL.Hostname(), "api.github.com") {
		p := strings.ToLower(req.URL.Path)
		b, ok := r.extraReleases[p]
		if !ok {
			b, ok = r.releasesByKey[p]
		}
		if !ok {
			nb := `{"message":"Not Found"}`
			hdr.Set("Content-Type", "application/json")
			return &http.Response{StatusCode: 404, Status: "404 Not Found", Header: hdr, Body: io.NopCloser(strings.NewReader(nb)), ContentLength: int64(len(nb)), Request: req}, nil
		}
		etag := r.etagByKey[p]
		if _, isExtra := r.extraReleases[p]; isExtra {
			sum := sha256.Sum256(b)
			etag = fmt.Sprintf("%q", hex.EncodeToString(sum[:8]))
		}
		hdr.Set("Content-Type", "application/json")
		hdr.Set("ETag", etag)
		if req.Header.Get("If-None-Match") == etag {
			return &http.Response{StatusCode: 304, Status: "304 Not Modified", Header: hdr, Body: io.NopCloser(strings.NewReader("")), ContentLength: 0, Request: req}, nil
		}
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: hdr, Body: io.NopCloser(strings.NewReader(string(b))), ContentLength: int64(len(b)), Request: req}, nil
	}

	// 资产 URL 匹配（完整 URL 或路径）
	uStr := req.URL.String()
	if b, ok := r.extraBytes[uStr]; ok {
		hdr.Set("Content-Type", "application/octet-stream")
		hdr.Set("Content-Length", strconv.Itoa(len(b)))
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: hdr, Body: io.NopCloser(bytes.NewReader(b)), ContentLength: int64(len(b)), Request: req}, nil
	}
	for _, e := range r.entries {
		if !e.Found {
			continue
		}
		if uStr == e.BrowserURL || req.URL.Path == assetURLPath(e.BrowserURL) {
			f, err := os.Open(e.LocalFile)
			if err != nil {
				return nil, err
			}
			fi, err := f.Stat()
			if err != nil {
				_ = f.Close()
				return nil, err
			}
			hdr.Set("Content-Type", "application/octet-stream")
			hdr.Set("Accept-Ranges", "bytes")
			status := 200
			var start int64
			if rg := req.Header.Get("Range"); rg != "" && strings.HasPrefix(rg, "bytes=") {
				part := strings.TrimPrefix(rg, "bytes=")
				part = strings.SplitN(part, ",", 2)[0]
				parts := strings.SplitN(part, "-", 2)
				if s0, err := strconv.ParseInt(parts[0], 10, 64); err == nil && s0 >= 0 && s0 < fi.Size() {
					start = s0
					status = 206
					hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, fi.Size()-1, fi.Size()))
				}
			}
			if start > 0 {
				_, _ = f.Seek(start, io.SeekStart)
			}
			hdr.Set("Content-Length", strconv.FormatInt(fi.Size()-start, 10))
			return &http.Response{
				StatusCode: status, Status: fmt.Sprintf("%d OK", status), Header: hdr,
				Body: f, ContentLength: fi.Size() - start, Request: req,
			}, nil
		}
	}

	hdr.Set("Content-Type", "application/octet-stream")
	return &http.Response{StatusCode: 404, Status: "404 Not Found", Header: hdr, Body: io.NopCloser(strings.NewReader("asset not cached")), ContentLength: int64(len("asset not cached")), Request: req}, nil
}

func assetURLPath(raw string) string {
	// 提取路径部分供精确匹配
	u, err := urlParseLocal(raw)
	if err != nil {
		return ""
	}
	return u
}

// ---- 使用缓存样本的 Service 构造助手 ----

func newM5Service(t *testing.T, rt *m5CachedRT, optsOverride ...func(*ServiceOptions)) (*Service, *eventRecorder, string) {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "apps")
	rec := &eventRecorder{}
	sopts := ServiceOptions{
		AppDir:      filepath.Join(base, "ghstash-app"),
		Secrets:     secrets.NewMemoryStore(),
		HTTPClient:  &http.Client{Transport: rt, CheckRedirect: netx.CheckRedirect},
		OpenURLFn:   func(string) error { return nil },
		OpenDirFn:   func(string) error { return nil },
		LaunchExeFn: func(string, []string) error { return nil },
		RecycleFn: func(paths []string) (bool, error) {
			trash := filepath.Join(base, "trash")
			_ = os.MkdirAll(trash, 0o755)
			for _, p := range paths {
				_ = os.Rename(p, filepath.Join(trash, filepath.Base(p)+"-"+domain.NewUUIDv4()[:8]))
			}
			return false, nil
		},
	}
	for _, fn := range optsOverride {
		fn(&sopts)
	}
	svc, err := NewService(filepath.Join(base, "data"), sopts)
	if err != nil {
		t.Fatal(err)
	}
	svc.SetCallbacks(ServiceCallbacks{OnDiscrete: rec.record, OnProgress: rec.progress})
	if _, err := svc.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	// 等待初始工具检测全部返回一次结果
	waitForCond(t, 20*time.Second, "三个解包工具初始检测返回", func() bool {
		views := svc.ToolStatusViews()
		cnt := 0
		for _, v := range views {
			if v.CheckedAtText != "" {
				cnt++
			}
		}
		return cnt >= 3
	})
	if !svc.SevenZipReady() {
		t.Skip("本机 7z 未就绪，跳过真实解包样本测试")
	}

	f := svc.LoadSettingsForm()
	f.DefaultInstallRoot = root
	f.AutoCheckOnLaunch = false
	f.MaxParallelInstalls = 3
	f.KeepBackup = true
	f.AutoCarryUserChanges = true
	if _, err := svc.SaveSettingsForm(context.Background(), f, SettingsSaveOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Shutdown(2 * time.Second) })
	return svc, rec, root
}

type m5RunStat struct {
	TaskID     string
	Fin        ServiceEvent
	Answered   int
	WaitEvents int // 本次任务期间产生的 EvWaitUser 离散等待事件数（0 表示规则自动复用无弹窗）
}

// m5DriveInstall 启动任务并在测试主 goroutine 循环响应等待会话（answer 返回 nil 表示暂不响应继续观察）。
func m5DriveInstall(t *testing.T, svc *Service, rec *eventRecorder, appID, kind string, timeout time.Duration, answer func(SessionInfoView) *WaitDecision) m5RunStat {
	t.Helper()
	countWaits := func() int {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		n := 0
		for _, e := range rec.events {
			if e.Kind == EvWaitUser {
				n++
			}
		}
		return n
	}
	waitBefore := countWaits()

	taskID, err := svc.StartInstallTask(appID, kind)
	if err != nil {
		t.Fatalf("StartInstallTask 失败: %v", err)
	}
	deadline := time.Now().Add(timeout)
	lastSent := time.Now().Add(-time.Second)
	answeredCount := 0
	for time.Now().Before(deadline) {
		rec.mu.Lock()
		for _, e := range rec.events {
			if e.Kind == EvTaskFinished && e.TaskID == taskID {
				finCopy := e
				rec.mu.Unlock()
				return m5RunStat{TaskID: taskID, Fin: finCopy, Answered: answeredCount, WaitEvents: countWaits() - waitBefore}
			}
		}
		rec.mu.Unlock()

		if time.Since(lastSent) > 200*time.Millisecond {
			if sess, ok := svc.SessionInfoForApp(appID); ok {
				if dec := answer(sess); dec != nil {
					if svc.ResolveWait(appID, *dec) {
						answeredCount++
						lastSent = time.Now()
					}
				}
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	snap := svc.TaskSnapshots()
	t.Fatalf("任务 %s (%s) 等待完成超时（>%v），当前任务快照=%+v", taskID, kind, timeout, snap)
	return m5RunStat{}
}

func urlParseLocal(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	return u.Path, nil
}

func assertNoGHTempDirsLeft(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("读取安装上级目录失败: %v", err)
	}
	for _, e := range entries {
		low := strings.ToLower(e.Name())
		// .ghstash-backup-<id8> 在 KeepBackup=true 且更新成功时是供「回滚」使用的受管保留备份，不属于临时垃圾；
		// 真正需要零容忍清理的是下载（.ghstash-dl-*）、暂存（.ghstash-staging-*）与解包（.ghstash-extract-*）临时目录。
		if strings.HasPrefix(low, ".ghstash-dl-") || strings.HasPrefix(low, ".ghstash-staging-") || strings.HasPrefix(low, ".ghstash-dl-") || strings.HasPrefix(low, ".ghstash-staging-") || strings.HasPrefix(low, "ghstash-extract-") || strings.HasPrefix(low, "ghstash-extract-") {
			t.Fatalf("任务结束后上级目录不应残留 .ghstash-* 临时/暂存/下载目录: %s", e.Name())
		}
	}
}

func ptrBoolVal(b bool) *bool { return &b }

// TestM5RealGitHubMatrix 执行 §14.4 真实 GitHub Release 固定 tag 样本端到端回归矩阵与异常样本矩阵（GHSTASH_E2E_M5=1 开启）。
func TestM5RealGitHubMatrix(t *testing.T) {
	if os.Getenv("GHSTASH_E2E_M5") != "1" {
		t.Skip("设置 GHSTASH_E2E_M5=1 时运行真实样本端到端矩阵（需先 GHSTASH_M5_FETCH=1 缓存样本）")
	}
	manifest := loadM5Manifest(t)
	ctx := context.Background()

	// ---- 1. 单层 zip 外壳（BurntSushi/ripgrep） ----
	t.Run("单层zip_ripgrep_去版本外壳与规则复用", func(t *testing.T) {
		e := manifest["ripgrep"]
		if !e.Found {
			t.Fatal("ripgrep 样本未缓存")
		}
		svc, rec, root := newM5Service(t, newM5CachedRT(t, manifest))
		a, err := svc.SaveAppForm(ctx, AppFormInput{Repo: "https://github.com/" + e.Repo, Name: "ripgrep", Arch: "x64", PackagePreference: domain.PkgArchiveFirst}, SaveAppFormOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var chosenRel, gotPattern string
		st1 := m5DriveInstall(t, svc, rec, a.ID, "install", 3*time.Minute, func(sess SessionInfoView) *WaitDecision {
			if sess.Kind != SessionKindRoot {
				return nil
			}
			children, err := svc.ListTreeChildren(sess.RootC, ".")
			if err != nil {
				t.Fatalf("ListTreeChildren 失败: %v", err)
			}
			rel := ""
			for _, ch := range children {
				if strings.HasPrefix(strings.ToLower(ch.Name), "ripgrep-") {
					rel = ch.Rel
					break
				}
			}
			if rel == "" {
				t.Fatalf("ripgrep 外层解包目录未找到 ripgrep-* 外壳子目录: %+v", children)
			}
			prev := svc.ComputeRootSelectionPreview(ctx, sess.RootC, rel, nil, "", sess.AppName, sess.RepoLabel, sess.PayloadRule, sess.TargetDir)
			if !prev.OK {
				t.Fatalf("ripgrep 子目录根预览未通过: %+v", prev)
			}
			chosenRel = rel
			gotPattern = prev.RootPattern
			return &WaitDecision{Action: "confirm", SelectedRel: rel, TopIgnores: nil}
		})
		if st1.Fin.Level != "success" {
			t.Fatalf("ripgrep 安装失败: %+v", st1.Fin)
		}
		if chosenRel == "." || gotPattern != "ripgrep-*" {
			t.Fatalf("ripgrep 应确认版本子目录且泛化出 ripgrep-*，实际 chosen=%q pattern=%q", chosenRel, gotPattern)
		}
		v1, _ := svc.AppViewByID(a.ID)
		if !fileExistsAt(filepath.Join(v1.InstallDir, "rg.exe")) {
			t.Fatalf("安装根目录下应直接有 rg.exe: %s", v1.InstallDir)
		}
		if extra, _ := filepath.Glob(filepath.Join(v1.InstallDir, "ripgrep-*", "rg.exe")); len(extra) > 0 {
			t.Fatalf("安装目录下多套了一层版本目录外壳: %v", extra)
		}
		saved, _ := svc.AppByID(a.ID)
		if saved.RootRule == nil || saved.RootRule.RootPattern != "ripgrep-*" {
			t.Fatalf("RootRule 未按泛化模式持久化: %+v", saved.RootRule)
		}
		assertNoGHTempDirsLeft(t, root)

		// 二次更新：规则自动复用零弹窗、安装路径不变
		st2 := m5DriveInstall(t, svc, rec, a.ID, "update", 3*time.Minute, func(sess SessionInfoView) *WaitDecision { return nil })
		if st2.Fin.Level != "success" || st2.WaitEvents != 0 {
			t.Fatalf("二次更新应自动复用规则零弹窗成功: level=%s waitEvents=%d msg=%s", st2.Fin.Level, st2.WaitEvents, st2.Fin.Message)
		}
		v2, _ := svc.AppViewByID(a.ID)
		if v2.InstallDir != v1.InstallDir || !fileExistsAt(filepath.Join(v2.InstallDir, "rg.exe")) {
			t.Fatalf("二次更新后路径变化或缺 rg.exe: %s -> %s", v1.InstallDir, v2.InstallDir)
		}
		assertNoGHTempDirsLeft(t, root)
	})

	// ---- 2. 平铺 zip（junegunn/fzf） ----
	t.Run("平铺zip_fzf_根pattern与无忽略清单", func(t *testing.T) {
		e := manifest["fzf-flat"]
		if !e.Found {
			t.Fatal("fzf 样本未缓存")
		}
		svc, rec, root := newM5Service(t, newM5CachedRT(t, manifest))
		a, err := svc.SaveAppForm(ctx, AppFormInput{Repo: "https://github.com/" + e.Repo, Name: "fzf", Arch: "x64", PackagePreference: domain.PkgArchiveFirst}, SaveAppFormOptions{})
		if err != nil {
			t.Fatal(err)
		}
		st := m5DriveInstall(t, svc, rec, a.ID, "install", 2*time.Minute, func(sess SessionInfoView) *WaitDecision {
			if sess.Kind != SessionKindRoot {
				return nil
			}
			// 平铺 zip 选总根 "." 预览应直接通过且有主程序
			prev := svc.ComputeRootSelectionPreview(ctx, sess.RootC, ".", nil, "", sess.AppName, sess.RepoLabel, sess.PayloadRule, sess.TargetDir)
			if !prev.OK {
				t.Fatalf("fzf 平铺 zip 总根预览应通过: %+v", prev)
			}
			if prev.RootPattern != "." || prev.ActiveIgnores != 0 {
				t.Fatalf("平铺总根应得到 root_pattern=. 且忽略 0 项，实际 %q ignores=%d", prev.RootPattern, prev.ActiveIgnores)
			}
			return &WaitDecision{Action: "confirm", SelectedRel: ".", TopIgnores: nil}
		})
		if st.Fin.Level != "success" {
			t.Fatalf("fzf 安装失败: %+v", st.Fin)
		}
		v, _ := svc.AppViewByID(a.ID)
		if !fileExistsAt(filepath.Join(v.InstallDir, "fzf.exe")) {
			t.Fatalf("fzf 平铺 zip 落地根应直接含 fzf.exe: %s", v.InstallDir)
		}
		saved, _ := svc.AppByID(a.ID)
		if saved.RootRule == nil || saved.RootRule.RootPattern != "." || len(saved.RootRule.TopIgnores) != 0 {
			t.Fatalf("平铺根规则不符: %+v", saved.RootRule)
		}
		assertNoGHTempDirsLeft(t, root)
	})

	// ---- 3. Tauri NSIS（pot-app/pot-desktop 3.0.7） ----
	t.Run("TauriNSIS_Pot_默认忽略干净落地与更新零弹窗", func(t *testing.T) {
		e := manifest["pot-nsis"]
		if !e.Found {
			t.Fatal("pot 样本未缓存")
		}
		svc, rec, root := newM5Service(t, newM5CachedRT(t, manifest))
		a, err := svc.SaveAppForm(ctx, AppFormInput{Repo: "https://github.com/" + e.Repo, Name: "Pot", Arch: "x64", PackagePreference: domain.PkgArchiveFirst}, SaveAppFormOptions{})
		if err != nil {
			t.Fatal(err)
		}
		st1 := m5DriveInstall(t, svc, rec, a.ID, "install", 5*time.Minute, func(sess SessionInfoView) *WaitDecision {
			if sess.Kind != SessionKindRoot {
				return nil
			}
			if !strings.Contains(strings.Join(sess.SuggestedIgnores, ","), "$PLUGINSDIR") {
				t.Fatalf("Tauri 根确认建议忽略项应包含 $PLUGINSDIR: %v", sess.SuggestedIgnores)
			}
			ignores := dedupeStrings(append(append([]string{}, sess.SuggestedIgnores...), "$PLUGINSDIR", "$TEMP", "uninstall.exe"))
			prev := svc.ComputeRootSelectionPreview(ctx, sess.RootC, ".", ignores, "", sess.AppName, sess.RepoLabel, sess.PayloadRule, sess.TargetDir)
			if !prev.OK {
				t.Fatalf("Pot 总根加默认忽略预览未通过: %+v", prev)
			}
			return &WaitDecision{Action: "confirm", SelectedRel: ".", TopIgnores: ignores, LaunchFile: "pot.exe"}
		})
		if st1.Fin.Level != "success" {
			t.Fatalf("Pot 安装失败: %+v", st1.Fin)
		}
		v, _ := svc.AppViewByID(a.ID)
		if !fileExistsAt(filepath.Join(v.InstallDir, "pot.exe")) {
			t.Fatalf("Pot 落地根应直接含 pot.exe（大小写不敏感）: %s", v.InstallDir)
		}
		if isDirExists(filepath.Join(v.InstallDir, "$PLUGINSDIR")) || isDirExists(filepath.Join(v.InstallDir, "$TEMP")) || fileExistsAt(filepath.Join(v.InstallDir, "uninstall.exe")) {
			t.Fatal("Pot 安装目录不应残留 $PLUGINSDIR / $TEMP / uninstall.exe")
		}
		saved, _ := svc.AppByID(a.ID)
		if saved.RootRule == nil || saved.RootRule.RootPattern != "." || len(saved.RootRule.TopIgnores) == 0 {
			t.Fatalf("Pot RootRule 未正确保存: %+v", saved.RootRule)
		}
		assertNoGHTempDirsLeft(t, root)

		st2 := m5DriveInstall(t, svc, rec, a.ID, "update", 5*time.Minute, func(sess SessionInfoView) *WaitDecision { return nil })
		if st2.Fin.Level != "success" || st2.WaitEvents != 0 {
			t.Fatalf("Pot 二次更新应自动复用规则零弹窗: level=%s wait=%d msg=%s", st2.Fin.Level, st2.WaitEvents, st2.Fin.Message)
		}
		if isDirExists(filepath.Join(v.InstallDir, "$PLUGINSDIR")) {
			t.Fatal("Pot 二次更新后 $PLUGINSDIR 又混入安装目录")
		}
	})

	// ---- 4. Electron NSIS（jgraph/drawio-desktop v33.0.9） ----
	t.Run("ElectronNSIS_drawio_只解app64载荷与更新无旧二进制残留", func(t *testing.T) {
		e := manifest["drawio-nsis"]
		if !e.Found {
			t.Fatal("drawio NSIS 样本未缓存")
		}
		svc, rec, root := newM5Service(t, newM5CachedRT(t, manifest))
		// IncludeKeywords 精确锁定 installer.exe 资产名，避免 Release 中其他 zip/exe 干扰验证 Electron NSIS 路由
		a, err := svc.SaveAppForm(ctx, AppFormInput{
			Repo: "https://github.com/" + e.Repo, Name: "draw.io", Arch: "x64",
			PackagePreference: domain.PkgExeFirst, IncludeKeywordsText: e.AssetName,
		}, SaveAppFormOptions{})
		if err != nil {
			t.Fatal(err)
		}
		st1 := m5DriveInstall(t, svc, rec, a.ID, "install", 8*time.Minute, func(sess SessionInfoView) *WaitDecision {
			if sess.Kind != SessionKindRoot {
				return nil
			}
			if sess.PayloadRule != "$PLUGINSDIR/app-64.7z" {
				t.Fatalf("Electron 内层应只解 $PLUGINSDIR/app-64.7z（不碰 app-32），实际 payload_rule=%q", sess.PayloadRule)
			}
			rel := sess.SuggestedRel
			if rel == "" {
				rel = "."
			}
			prev := svc.ComputeRootSelectionPreview(ctx, sess.RootC, rel, sess.SuggestedIgnores, "draw.io.exe", sess.AppName, sess.RepoLabel, sess.PayloadRule, sess.TargetDir)
			if !prev.OK {
				// 不强制指定 launchFile 让自动推断再试
				prev = svc.ComputeRootSelectionPreview(ctx, sess.RootC, rel, sess.SuggestedIgnores, "", sess.AppName, sess.RepoLabel, sess.PayloadRule, sess.TargetDir)
			}
			if !prev.OK {
				t.Fatalf("draw.io 内层根预览未通过: %+v", prev)
			}
			return &WaitDecision{Action: "confirm", SelectedRel: rel, TopIgnores: sess.SuggestedIgnores}
		})
		if st1.Fin.Level != "success" {
			t.Fatalf("draw.io 安装失败: %+v", st1.Fin)
		}
		v, _ := svc.AppViewByID(a.ID)
		if !fileExistsAt(filepath.Join(v.InstallDir, "draw.io.exe")) || !fileExistsAt(filepath.Join(v.InstallDir, "resources", "app.asar")) {
			t.Fatalf("draw.io 安装根应直接含 draw.io.exe 与 resources\\app.asar: %s", v.InstallDir)
		}
		if isDirExists(filepath.Join(v.InstallDir, "$PLUGINSDIR")) {
			t.Fatal("draw.io 安装根不应包含 $PLUGINSDIR")
		}
		saved, _ := svc.AppByID(a.ID)
		if saved.RootRule == nil || saved.RootRule.PayloadRule != "$PLUGINSDIR/app-64.7z" {
			t.Fatalf("Electron payload_rule 未正确持久化: %+v", saved.RootRule)
		}
		assertNoGHTempDirsLeft(t, root)

		// 在已安装目录放入旧二进制残留标记（.dll 属于程序二进制后缀不自动带回）与用户文本（应带回）
		staleDll := filepath.Join(v.InstallDir, "stale-old-marker.dll")
		userTxt := filepath.Join(v.InstallDir, "notes-user.txt")
		_ = os.WriteFile(staleDll, []byte("old-binary-should-not-remain"), 0o644)
		_ = os.WriteFile(userTxt, []byte("user-notes-keep"), 0o644)

		st2 := m5DriveInstall(t, svc, rec, a.ID, "update", 8*time.Minute, func(sess SessionInfoView) *WaitDecision { return nil })
		if st2.Fin.Level != "success" || st2.WaitEvents != 0 {
			t.Fatalf("draw.io 二次更新应规则复用零弹窗成功: level=%s wait=%d msg=%s", st2.Fin.Level, st2.WaitEvents, st2.Fin.Message)
		}
		if fileExistsAt(staleDll) {
			t.Fatal("更新后旧二进制标记文件未被干净替换清除！")
		}
		if stringMustRead(v.InstallDir, "notes-user.txt") != "user-notes-keep" {
			t.Fatal("更新后用户文本 notes-user.txt 未被带回")
		}
		if !fileExistsAt(filepath.Join(v.InstallDir, "resources", "app.asar")) {
			t.Fatal("更新后 resources\\app.asar 缺失")
		}
		assertNoGHTempDirsLeft(t, root)
	})

	// ---- 5. Electron 便携（portable / no-installer） ----
	t.Run("Electron便携_载荷定位与主程序落地", func(t *testing.T) {
		e := manifest["drawio-portable"]
		if !e.Found {
			t.Skip("draw.io v33.0.9 固定 Release 未提供 portable / no-installer exe 资产（已在抓取报告中如实记录 Found=false）")
		}
		svc, rec, root := newM5Service(t, newM5CachedRT(t, manifest))
		// draw.io v33.0.9 固定 Release 只提供 arm64 的 no-installer.exe（electron-builder portable 目标），按资产真实架构匹配
		portArch := "x64"
		lowAsset := strings.ToLower(e.AssetName)
		if strings.Contains(lowAsset, "arm64") || strings.Contains(lowAsset, "aarch64") {
			portArch = "arm64"
		}
		a, err := svc.SaveAppForm(ctx, AppFormInput{
			Repo: "https://github.com/" + e.Repo, Name: "drawio-portable", Arch: portArch,
			PackagePreference: domain.PkgExeFirst, IncludeKeywordsText: e.AssetName,
		}, SaveAppFormOptions{})
		if err != nil {
			t.Fatal(err)
		}
		st := m5DriveInstall(t, svc, rec, a.ID, "install", 8*time.Minute, func(sess SessionInfoView) *WaitDecision {
			switch sess.Kind {
			case SessionKindPayload:
				// 选择非运行库且体积最大的真实应用载荷（或高亮推荐第一个）
				chosenRel := ""
				var bestSize int64 = -1
				for _, c := range sess.Candidates {
					if c.IsRuntimeSetup {
						continue
					}
					// 优先名称含 app 的载荷
					if strings.Contains(strings.ToLower(c.RelPath), "app") {
						chosenRel = c.RelPath
						break
					}
					_ = bestSize
				}
				if chosenRel == "" {
					for _, c := range sess.Candidates {
						if !c.IsRuntimeSetup {
							chosenRel = c.RelPath
							break
						}
					}
				}
				if chosenRel == "" && len(sess.Candidates) > 0 {
					chosenRel = sess.Candidates[0].RelPath
				}
				return &WaitDecision{Action: "choose", PayloadRel: chosenRel}
			case SessionKindRoot:
				rel := sess.SuggestedRel
				if rel == "" {
					rel = "."
				}
				return &WaitDecision{Action: "confirm", SelectedRel: rel, TopIgnores: sess.SuggestedIgnores}
			}
			return nil
		})
		if st.Fin.Level != "success" {
			t.Fatalf("便携包安装失败: %+v", st.Fin)
		}
		v, _ := svc.AppViewByID(a.ID)
		if v.MainExe == "" || !fileExistsAt(filepath.Join(v.InstallDir, filepath.FromSlash(v.MainExe))) {
			t.Fatalf("便携包落地后推断主程序应存在: main=%q dir=%s", v.MainExe, v.InstallDir)
		}
		if isDirExists(filepath.Join(v.InstallDir, "$PLUGINSDIR")) || isDirExists(filepath.Join(v.InstallDir, "$TEMP")) {
			t.Fatal("便携包安装根不应混入 $PLUGINSDIR / $TEMP 垃圾目录")
		}
		saved, _ := svc.AppByID(a.ID)
		if saved.RootRule == nil {
			t.Fatal("便携包确认根后应保存 RootRule")
		}
		t.Logf("draw.io 便携包（%s）确认结果：arch=%s root_pattern=%q payload_rule=%q ignores=%v main=%s 首装等待次数=%d",
			e.AssetName, portArch, saved.RootRule.RootPattern, saved.RootRule.PayloadRule, saved.RootRule.TopIgnores, v.MainExe, st.WaitEvents)
		assertNoGHTempDirsLeft(t, root)

		// 二次更新应自动复用 payload_rule + root_pattern，零弹窗直接落地
		st2 := m5DriveInstall(t, svc, rec, a.ID, "update", 8*time.Minute, func(sess SessionInfoView) *WaitDecision { return nil })
		if st2.Fin.Level != "success" || st2.WaitEvents != 0 {
			t.Fatalf("便携包二次更新应复用 payload_rule 零弹窗成功: level=%s wait=%d msg=%s", st2.Fin.Level, st2.WaitEvents, st2.Fin.Message)
		}
		if isDirExists(filepath.Join(v.InstallDir, "$PLUGINSDIR")) {
			t.Fatal("便携包二次更新后 $PLUGINSDIR 不应混入安装根")
		}
		assertNoGHTempDirsLeft(t, root)
	})

	// ---- 6. Inno Setup（mpvnet-player/mpv.net v7.1.2.0） ----
	t.Run("Inno_mpvnet_优先innounp与app根落地", func(t *testing.T) {
		e := manifest["mpvnet-inno"]
		if !e.Found {
			t.Fatal("mpv.net Inno 样本未缓存")
		}
		svc, rec, root := newM5Service(t, newM5CachedRT(t, manifest))
		a, err := svc.SaveAppForm(ctx, AppFormInput{
			Repo: "https://github.com/" + e.Repo, Name: "mpv.net", Arch: "x64",
			PackagePreference: domain.PkgExeFirst, IncludeKeywordsText: e.AssetName,
		}, SaveAppFormOptions{})
		if err != nil {
			t.Fatal(err)
		}
		st1 := m5DriveInstall(t, svc, rec, a.ID, "install", 5*time.Minute, func(sess SessionInfoView) *WaitDecision {
			if sess.Kind != SessionKindRoot {
				return nil
			}
			if sess.SuggestedRel != "{app}" {
				t.Fatalf("Inno 建议根应为 {app}，实际 %q", sess.SuggestedRel)
			}
			prev := svc.ComputeRootSelectionPreview(ctx, sess.RootC, "{app}", nil, "", sess.AppName, sess.RepoLabel, sess.PayloadRule, sess.TargetDir)
			if !prev.OK || prev.RootPattern != "{app}" {
				t.Fatalf("{app} 根预览或泛化异常: %+v", prev)
			}
			return &WaitDecision{Action: "confirm", SelectedRel: "{app}", TopIgnores: nil}
		})
		if st1.Fin.Level != "success" {
			t.Fatalf("mpv.net Inno 安装失败: %+v", st1.Fin)
		}
		v, _ := svc.AppViewByID(a.ID)
		if !fileExistsAt(filepath.Join(v.InstallDir, "mpvnet.exe")) {
			t.Fatalf("mpv.net 安装根应直接含 mpvnet.exe: %s", v.InstallDir)
		}
		if isDirExists(filepath.Join(v.InstallDir, "{app}")) {
			t.Fatal("安装目录不应多套一层 {app} 目录")
		}
		saved, _ := svc.AppByID(a.ID)
		if saved.RootRule == nil || saved.RootRule.RootPattern != "{app}" || !strings.EqualFold(saved.RootRule.ConfirmedExtractor, "innounp") {
			t.Fatalf("Inno 应路由 innounp 并保存 root_pattern={app}: %+v", saved.RootRule)
		}
		assertNoGHTempDirsLeft(t, root)

		st2 := m5DriveInstall(t, svc, rec, a.ID, "update", 5*time.Minute, func(sess SessionInfoView) *WaitDecision { return nil })
		if st2.Fin.Level != "success" || st2.WaitEvents != 0 {
			t.Fatalf("Inno 二次更新应规则复用零弹窗: level=%s wait=%d", st2.Fin.Level, st2.WaitEvents)
		}
	})

	// ---- 7. 包优先级 / 多架构同名 / 多候选 / 无 Release / 仅预览版 / 404 / 空间超限与 carried_files ----
	t.Run("包优先级与异常样本状态文案及空间超限保护", func(t *testing.T) {
		rt := newM5CachedRT(t, manifest)
		repoURLs := map[string][]string{}
		mkAsset := func(id int64, name string, size int64, u string) map[string]any {
			return map[string]any{
				"id": id, "name": name, "size": size, "browser_download_url": u,
				"updated_at": "2026-12-01T08:05:00Z",
			}
		}
		mkRel := func(tag string, pre bool, assets []map[string]any) []map[string]any {
			return []map[string]any{{
				"id": 5001, "tag_name": tag, "name": tag, "draft": false, "prerelease": pre,
				"published_at": "2026-12-01T08:00:00Z", "body": "notes", "assets": assets,
			}}
		}
		serveJSON := func(repo, path string, v any) {
			b, _ := json.Marshal(v)
			rt.mu.Lock()
			rt.extraReleases[strings.ToLower(path)] = b
			rt.mu.Unlock()
			repoURLs[repo] = append(repoURLs[repo], path)
		}

		serveJSON("dual", "/repos/acme/dual/releases", mkRel("v1.2.0", false, []map[string]any{
			mkAsset(1, "App-1.2.0-win-x64.zip", 1024, "https://dl.local/dual.zip"),
			mkAsset(2, "App-1.2.0-win-x64-setup.exe", 1024, "https://dl.local/dual.exe"),
		}))
		serveJSON("onlyexe", "/repos/acme/onlyexe/releases", mkRel("v1.2.0", false, []map[string]any{
			mkAsset(3, "App-1.2.0-win-x64-setup.exe", 1024, "https://dl.local/only.exe"),
		}))
		serveJSON("multiarch", "/repos/acme/multiarch/releases", mkRel("v1.0.0", false, []map[string]any{
			mkAsset(4, "App-1.0.0-x64.zip", 1024, "https://dl.local/ma-x64.zip"),
			mkAsset(5, "App-1.0.0-arm64.zip", 1024, "https://dl.local/ma-arm.zip"),
		}))
		serveJSON("amb", "/repos/acme/amb/releases", mkRel("v2.0.0", false, []map[string]any{
			mkAsset(6, "tool-2.0.0-win-x64-part-a.zip", 1024, "https://dl.local/amb-a.zip"),
			mkAsset(7, "tool-2.0.0-win-x64-part-b.zip", 1024, "https://dl.local/amb-b.zip"),
		}))
		serveJSON("empty", "/repos/acme/empty/releases", []map[string]any{})
		serveJSON("pre", "/repos/acme/pre/releases", mkRel("v3.0.0-beta.1", true, []map[string]any{
			mkAsset(8, "App-3.0.0-beta.1-windows-amd64.zip", 1024, "https://dl.local/pre.zip"),
		}))

		svc, rec, root := newM5Service(t, rt)
		addApp := func(repoPath, name, pref, incKw string) domain.AppEntry {
			in := AppFormInput{Repo: "https://github.com/acme/" + repoPath, Name: name, Arch: "x64", PackagePreference: pref, IncludeKeywordsText: incKw}
			a, err := svc.SaveAppForm(ctx, in, SaveAppFormOptions{})
			if err != nil {
				t.Fatalf("添加 %s 失败: %v", name, err)
			}
			return a
		}

		// archive_first 选 zip
		aZip := addApp("dual", "DualZip", domain.PkgArchiveFirst, "")
		if err := svc.CheckApp(ctx, aZip.ID, true); err != nil {
			t.Fatalf("dual archive_first 检查失败: %v", err)
		}
		if v, _ := svc.AppViewByID(aZip.ID); v.SelectedAssetInfo == "" || !strings.Contains(v.SelectedAssetInfo, ".zip") {
			t.Fatalf("archive_first 应优先选中 zip，实际 %s", v.SelectedAssetInfo)
		}

		// exe_first 选 NSIS EXE
		aExe := addApp("dual", "DualExe", domain.PkgExeFirst, "")
		if err := svc.CheckApp(ctx, aExe.ID, true); err != nil {
			t.Fatalf("dual exe_first 检查失败: %v", err)
		}
		if v, _ := svc.AppViewByID(aExe.ID); !strings.Contains(v.SelectedAssetInfo, ".exe") {
			t.Fatalf("exe_first 应选中 NSIS EXE，实际 %s", v.SelectedAssetInfo)
		}

		// archive_only 且无 zip 可用时：提示只用压缩包、绝不偷选 EXE
		aOnly := addApp("onlyexe", "OnlyZip", domain.PkgArchiveOnly, "")
		errOnly := svc.CheckApp(ctx, aOnly.ID, true)
		if domain.AsAppError(errOnly, "", "").Code != domain.ErrNoAsset {
			t.Fatalf("archive_only 无 zip 时应报 E_NO_ASSET，got %v", errOnly)
		}
		vOnly, _ := svc.AppViewByID(aOnly.ID)
		if !strings.Contains(vOnly.ErrorDetail, "只用压缩包") || vOnly.StatusKey != VSNeedRule {
			t.Fatalf("archive_only 状态与提示不符: %+v", vOnly)
		}
		mpOnly, _ := svc.MatchPreview(ctx, MatchPreviewRequest{
			Repo: "https://github.com/acme/onlyexe", Arch: "x64", PackagePreference: domain.PkgArchiveOnly,
		}, true)
		if mpOnly.OK || mpOnly.SelectedName != "" || !strings.Contains(mpOnly.Message, "只用压缩包") {
			t.Fatalf("MatchPreview archive_only 不应选中 EXE 且提示只用压缩包: %+v", mpOnly)
		}
		_ = aOnly

		// 多架构同名：arch=x64 准确选中 x64 包不选 arm64
		aMA := addApp("multiarch", "MultiArch", domain.PkgArchiveFirst, "")
		if err := svc.CheckApp(ctx, aMA.ID, true); err != nil {
			t.Fatal(err)
		}
		if v, _ := svc.AppViewByID(aMA.ID); !strings.Contains(v.SelectedAssetInfo, "x64") {
			t.Fatalf("多架构同名应选中 x64 包: %s", v.SelectedAssetInfo)
		}

		// 多候选同分 → need_rule
		aAmb := addApp("amb", "Amb", domain.PkgArchiveFirst, "")
		errAmb := svc.CheckApp(ctx, aAmb.ID, true)
		if domain.AsAppError(errAmb, "", "").Code != domain.ErrAssetAmbiguous {
			t.Fatalf("同分多候选应报 E_ASSET_AMBIGUOUS: %v", errAmb)
		}
		if v, _ := svc.AppViewByID(aAmb.ID); v.StatusKey != VSNeedRule || v.PrimaryLabel != "去设置" {
			t.Fatalf("歧义样本应显示需选规则与「去设置」: %+v", v)
		}

		// 无 Release → no_release
		aNo := addApp("empty", "NoRel", domain.PkgArchiveFirst, "")
		errNo := svc.CheckApp(ctx, aNo.ID, true)
		if domain.AsAppError(errNo, "", "").Code != domain.ErrNoRelease {
			t.Fatalf("空 Release 列表应报 E_NO_RELEASE: %v", errNo)
		}
		if v, _ := svc.AppViewByID(aNo.ID); v.StatusLabel != "无正式 Release" {
			t.Fatalf("无 Release 文案不符: %+v", v)
		}

		// 只有预览版 → 默认仅预览版提示；开启包含预览版后成功命中
		aPre := addApp("pre", "OnlyPre", domain.PkgArchiveFirst, "")
		errPre := svc.CheckApp(ctx, aPre.ID, false)
		if domain.AsAppError(errPre, "", "").Code != domain.ErrOnlyPrerelease {
			t.Fatalf("仅预览版仓库默认应报 E_ONLY_PRERELEASE: %v", errPre)
		}
		if v, _ := svc.AppViewByID(aPre.ID); v.StatusLabel != "仅有预览版" {
			t.Fatalf("仅预览版徽章文案不符: %+v", v)
		}
		if _, err := svc.SaveAppForm(ctx, AppFormInput{ID: aPre.ID, Repo: "https://github.com/acme/pre", Name: "OnlyPre", Arch: "x64", PackagePreference: domain.PkgArchiveFirst, IncludePrerelease: ptrBoolVal(true)}, SaveAppFormOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := svc.CheckApp(ctx, aPre.ID, true); err != nil {
			t.Fatalf("开启包含预览版后检查应成功: %v", err)
		}
		if v, _ := svc.AppViewByID(aPre.ID); v.LatestVersion != "v3.0.0-beta.1" {
			t.Fatalf("开启预览版后未识别 v3.0.0-beta.1: %+v", v)
		}

		// 404 / 私有仓库：E_REPO_NOT_FOUND、不可重试主按钮「查看原因」、手动写历史自动不写
		serve404 := func(req *http.Request) (*http.Response, bool) {
			if req.URL.Path == "/repos/acme/missing404/releases" {
				h := make(http.Header)
				h.Set("Content-Type", "application/json")
				return &http.Response{StatusCode: 404, Status: "404 Not Found", Header: h, Body: io.NopCloser(strings.NewReader(`{"message":"Not Found"}`)), Request: req}, true
			}
			return nil, false
		}
		rt.customFn = serve404
		a404 := addApp("missing404", "Repo404", domain.PkgArchiveFirst, "")
		err404 := svc.CheckApp(ctx, a404.ID, true)
		if domain.AsAppError(err404, "", "").Code != domain.ErrRepoNotFound {
			t.Fatalf("404 应映射 E_REPO_NOT_FOUND: %v", err404)
		}
		if v, _ := svc.AppViewByID(a404.ID); v.StatusKey != VSCheckFailed || v.PrimaryLabel != "查看原因" || v.PrimaryAction != "view_detail" {
			t.Fatalf("404 检查失败主按钮应为「查看原因」: %+v", v)
		}
		histAfterManual := len(svc.HistoryFiltered("all"))
		_ = svc.CheckApp(ctx, a404.ID, false) // 自动检查失败不刷历史
		if len(svc.HistoryFiltered("all")) != histAfterManual {
			t.Fatal("自动检查失败不应写历史（检查失败去重规则）")
		}

		// 大文件空间预算超限拦截 + carried_files 记录正确性（小型本地 zip v1 → v2）
		zipV1 := makeNestedZip(t, "", map[string]string{
			"SpaceApp.exe": "binary-v1", "VERSION.txt": "v1.0.0", "config.ini": "默认配置",
		})
		zipV2 := makeNestedZip(t, "", map[string]string{
			"SpaceApp.exe": "binary-v2", "VERSION.txt": "v2.0.0", "config.ini": "默认配置-v2",
		})
		rt.mu.Lock()
		rt.extraBytes["https://dl.local/space-v1.zip"] = zipV1
		rt.extraBytes["https://dl.local/space-v2.zip"] = zipV2
		rt.mu.Unlock()
		serveJSON("spaceapp", "/repos/acme/spaceapp/releases", mkRel("v1.0.0", false, []map[string]any{
			mkAsset(20, "SpaceApp-1.0.0-win-x64.zip", int64(len(zipV1)), "https://dl.local/space-v1.zip"),
		}))

		aSp := addApp("spaceapp", "SpaceApp", domain.PkgArchiveFirst, "")
		// 预设根规则 "." 使安装无需弹根确认
		_, _ = svc.SaveAppForm(ctx, AppFormInput{ID: aSp.ID, Repo: "https://github.com/acme/spaceapp", Name: "SpaceApp", Arch: "x64", PackagePreference: domain.PkgArchiveFirst, RootRule: &domain.RootRule{RootPattern: "."}}, SaveAppFormOptions{})

		stV1 := m5DriveInstall(t, svc, rec, aSp.ID, "install", 60*time.Second, func(sess SessionInfoView) *WaitDecision { return nil })
		if stV1.Fin.Level != "success" {
			t.Fatalf("SpaceApp v1 安装失败: %+v", stV1.Fin)
		}
		v1, _ := svc.AppViewByID(aSp.ID)
		// 用户修改 config.ini 并新增 mydata.json
		_ = os.WriteFile(filepath.Join(v1.InstallDir, "config.ini"), []byte("用户自定义配置-保留我"), 0o644)
		_ = os.WriteFile(filepath.Join(v1.InstallDir, "mydata.json"), []byte(`{"user":true}`), 0o644)

		// 切到 v2 Release 并注入空间预算超限故障
		serveJSON("spaceapp", "/repos/acme/spaceapp/releases", mkRel("v2.0.0", false, []map[string]any{
			mkAsset(21, "SpaceApp-2.0.0-win-x64.zip", int64(len(zipV2)), "https://dl.local/space-v2.zip"),
		}))
		// 清除 ETag 缓存保证拉取新列表：直接清 st 的 etag 通过改 Check? CheckApp 自动带 ETag 若 If-None-Match 与缓存不匹配会返回 200；extraReleases etag 由内容 hash 计算自然变化 → 200
		svc.spaceBudgetFn = func(targetDir string, newBytes, oldDirSize int64) error {
			return domain.NewAppError(domain.ErrDiskSpace, "precheck", "模拟大文件空间超限拦截（测试注入）", nil)
		}
		stFail := m5DriveInstall(t, svc, rec, aSp.ID, "update", 60*time.Second, func(sess SessionInfoView) *WaitDecision { return nil })
		if stFail.Fin.Level != "error" {
			t.Fatalf("空间超限更新应失败: %+v", stFail.Fin)
		}
		foundDiskHist := false
		for _, h := range svc.HistoryFiltered("fail") {
			if h.AppID == aSp.ID && h.ErrorCode == domain.ErrDiskSpace {
				foundDiskHist = true
			}
		}
		if !foundDiskHist {
			t.Fatal("空间超限失败应写入带 E_DISK_SPACE 错误码的历史")
		}
		insAfterFail, _ := svc.st.Get()
		if insAfterFail.Installs[aSp.ID].InstalledTag != "v1.0.0" {
			t.Fatalf("空间超限失败后版本号变了: %s", insAfterFail.Installs[aSp.ID].InstalledTag)
		}
		if stringMustRead(v1.InstallDir, "VERSION.txt") != "v1.0.0" || stringMustRead(v1.InstallDir, "config.ini") != "用户自定义配置-保留我" {
			t.Fatal("空间超限失败后旧安装目录内容未保持 100% 不变！")
		}
		assertNoGHTempDirsLeft(t, root)

		// 恢复真实空间预算后正常更新到 v2：带回 config.ini 与 mydata.json，且 LastCarriedFiles 记录正确
		svc.spaceBudgetFn = install.VerifySpaceBudget
		stV2 := m5DriveInstall(t, svc, rec, aSp.ID, "update", 60*time.Second, func(sess SessionInfoView) *WaitDecision { return nil })
		if stV2.Fin.Level != "success" {
			t.Fatalf("恢复空间后更新 v2 应成功: %+v", stV2.Fin)
		}
		stOK, _ := svc.st.Get()
		insOK := stOK.Installs[aSp.ID]
		if insOK.InstalledTag != "v2.0.0" {
			t.Fatalf("更新后 InstalledTag 应为 v2.0.0: %s", insOK.InstalledTag)
		}
		joinedCarried := strings.Join(insOK.LastCarriedFiles, ",")
		if !strings.Contains(joinedCarried, "config.ini") || !strings.Contains(joinedCarried, "mydata.json") {
			t.Fatalf("LastCarriedFiles 应同时记录 config.ini 与 mydata.json: %v", insOK.LastCarriedFiles)
		}
		vAfter, _ := svc.AppViewByID(aSp.ID)
		if !strings.Contains(vAfter.LastCarriedSummary, "config.ini") || stringMustRead(v1.InstallDir, "config.ini") != "用户自定义配置-保留我" {
			t.Fatalf("详情带回摘要或实际带回文件内容不符: %s", vAfter.LastCarriedSummary)
		}
		assertNoGHTempDirsLeft(t, root)
	})
}

func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if strings.TrimSpace(s) == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
