package app

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/netx"
	"github.com/qingyu910/ghstash/internal/secrets"
	"github.com/qingyu910/ghstash/internal/tools"
)

func TestM5TaskLogBufferBounds(t *testing.T) {
	svc, err := NewService(t.TempDir(), ServiceOptions{Secrets: secrets.NewMemoryStore(), AppDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Shutdown(time.Second)

	for i := 0; i < 460; i++ {
		svc.appendTaskLog("task-main", fmt.Sprintf("line-%d", i))
	}
	tail := svc.TaskLogTail("task-main")
	lines := strings.Split(tail, "\n")
	if len(lines) != 400 {
		t.Fatalf("单任务内存日志缓冲应封顶 400 行，实际 %d", len(lines))
	}
	if !strings.Contains(lines[0], "line-60") || !strings.Contains(lines[399], "line-459") {
		t.Fatalf("日志缓冲应保留最新尾部 400 行，首=%q 尾=%q", lines[0], lines[399])
	}
	for i := 0; i < 80; i++ {
		svc.appendTaskLog(fmt.Sprintf("task-%03d", i), "x")
	}
	svc.progMu.Lock()
	nBuf, nOrder := len(svc.logBufs), len(svc.logOrder)
	_, oldestKept := svc.logBufs["task-000"]
	_, newestKept := svc.logBufs["task-079"]
	_, mainKept := svc.logBufs["task-main"]
	svc.progMu.Unlock()
	if nBuf > 64 || nOrder > 64 {
		t.Fatalf("logBufs/logOrder 总槽位应封顶 64，实际 logBufs=%d logOrder=%d", nBuf, nOrder)
	}
	if oldestKept || !newestKept || mainKept {
		t.Fatalf("超出 64 个任务后应淘汰最老任务保留最新：oldestKept=%v newestKept=%v mainKept=%v", oldestKept, newestKept, mainKept)
	}
}

func TestM5TaskCanContinueAndAsyncCheckHelpers(t *testing.T) {
	ctxOK, cancelOK := context.WithCancel(context.Background())
	if !taskCanContinue(ctxOK) {
		t.Fatal("未取消 ctx 应 taskCanContinue=true")
	}
	cancelOK()
	if taskCanContinue(ctxOK) {
		t.Fatal("已取消 ctx 应 taskCanContinue=false")
	}

	frt := &fakeRoundTripper{
		rateLimit: 60, rateRem: 50, etag: `"m5-hygiene-v1"`,
		releases: []map[string]any{{
			"id": 9001, "tag_name": "v9.1.0", "name": "v9.1.0", "draft": false, "prerelease": false,
			"published_at": "2026-12-20T00:00:00Z", "body": "notes",
			"assets": []map[string]any{
				{"id": 1, "name": "Hyg-9.1.0-win-x64.zip", "size": 2048, "browser_download_url": "https://dl.local/hyg.zip", "digest": "sha256:abc", "updated_at": "2026-12-20T00:10:00Z"},
			},
		}},
	}
	svc, err := NewService(t.TempDir(), ServiceOptions{
		AppDir: t.TempDir(), Secrets: secrets.NewMemoryStore(),
		HTTPClient: &http.Client{Transport: frt, CheckRedirect: netx.CheckRedirect},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Shutdown(2 * time.Second)

	a, err := svc.SaveAppForm(context.Background(), AppFormInput{
		Repo: "https://github.com/acme/hyg", Name: "Hyg", Arch: "x64", PackagePreference: domain.PkgArchiveFirst,
	}, SaveAppFormOptions{})
	if err != nil {
		t.Fatal(err)
	}

	svc.CheckAppAsync(a.ID, true)
	waitForCond(t, 10*time.Second, "CheckAppAsync 完成且记录 LatestTag", func() bool {
		st, _ := svc.st.Get()
		return st.Checks[a.ID].LatestTag == "v9.1.0"
	})
	detail := svc.CandidateDetailText(a.ID)
	if !strings.Contains(detail, "已选中附件：Hyg-9.1.0-win-x64.zip") || !strings.Contains(detail, "带 SHA-256 摘要") {
		t.Fatalf("CandidateDetailText 应包含选中附件与摘要标记: %s", detail)
	}

	// 构造带错误码/详情与 25 个候选附件的缓存检查记录，覆盖截断与错误详情分支
	st, _ := svc.st.Get()
	chk := st.Checks[a.ID]
	chk.CheckState = domain.StCheckFailed
	chk.CheckErrorCode = domain.ErrRateLimit
	chk.CheckErrorMessage = "API rate limit exceeded"
	chk.CandidateAssets = make([]domain.AssetSummary, 25)
	for i := range chk.CandidateAssets {
		chk.CandidateAssets[i] = domain.AssetSummary{Name: fmt.Sprintf("cand-%02d.zip", i), Size: 1024}
	}
	_ = svc.st.PutCheck(a.ID, chk)
	d2 := svc.CandidateDetailText(a.ID)
	if !strings.Contains(d2, "错误码："+domain.ErrRateLimit) || !strings.Contains(d2, "cand-19.zip") || strings.Contains(d2, "cand-20.zip") {
		t.Fatalf("CandidateDetailText 错误详情与 20 条候选截断不符: %s", d2)
	}
	chk.CandidateAssets = nil
	_ = svc.st.PutCheck(a.ID, chk)
	_ = svc.CandidateDetailText(a.ID)

	svc.RunCheckAllAsync(true)
	time.Sleep(50 * time.Millisecond)
	waitForCond(t, 10*time.Second, "RunCheckAllAsync 完成", func() bool {
		return !svc.CheckAllStatus().Running
	})

	// SevenZipReady 在未检测（ok=false）时允许继续，缓存写入 Ready=false 后返回 false
	_ = svc.SevenZipReady()
	svc.tools.Refresh(context.Background(), tools.DiscoverOptions{
		Manual: domain.ToolPaths{SevenZip: filepath.Join(t.TempDir(), "not-exist", "7z.exe")},
	}, func(ctx context.Context, exe string, args []string, workDir string, timeout time.Duration) (string, string, int, error) {
		return "", "", 1, fmt.Errorf("not exist")
	})
	if svc.SevenZipReady() {
		t.Fatal("探测确认 7z 不可用时 SevenZipReady 应返回 false")
	}
}
