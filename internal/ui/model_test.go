package ui

import (
	"strings"
	"testing"

	appsvc "github.com/qingyu910/ghstash/internal/app"
)

func TestPureHelpersColumnsFiltersAndCounts(t *testing.T) {
	for _, w := range []float32{700, 880, 1060, 1560} {
		cw := computeColumns(w)
		sum := cw[0] + cw[1] + cw[2] + cw[3] + cw[4]
		want := w - 32 // 4 个 8px 列间距
		if sum > want+1 || cw[3] < 60 || cw[0] < 100 {
			t.Fatalf("computeColumns(%v) 列宽和不合理: sum=%v want<=%v cw=%v", w, sum, want, cw)
		}
		hcw := computeHistoryColumns(w)
		hsum := hcw[0] + hcw[1] + hcw[2] + hcw[3] + hcw[4]
		if hsum > want+1 || hcw[1] <= 0 || hcw[2] <= 0 {
			t.Fatalf("computeHistoryColumns(%v) 异常: %v sum=%v", w, hcw, hsum)
		}
		tcw := toolColWidths(w)
		tsum := tcw[0] + tcw[1] + tcw[2] + tcw[3] + tcw[4]
		if tsum > want+1 {
			t.Fatalf("toolColWidths(%v) 总宽超出: %v > %v", w, tsum, want)
		}
	}

	// 需处理/异常 = need_rule + check_failed + waiting_root + waiting_process（§11.1 精确口径）
	apps := []appsvc.AppViewItem{
		{StatusKey: appsvc.VSUpdate},
		{StatusKey: appsvc.VSNotInstalled},
		{StatusKey: appsvc.VSUpToDate},
		{StatusKey: appsvc.VSNeedRule},
		{StatusKey: appsvc.VSCheckFailed},
		{StatusKey: appsvc.VSWaitingRoot},
		{StatusKey: appsvc.VSWaitingProcess},
		{StatusKey: appsvc.VSRunning},
		{StatusKey: appsvc.VSQueued},
	}
	all, upd, nw, iss := summaryCounts(apps)
	if all != 9 || upd != 1 || nw != 1 || iss != 4 {
		t.Fatalf("摘要计数不符: all=%d upd=%d nw=%d iss=%d（issue 期望 4）", all, upd, nw, iss)
	}
	if len(filterAppViews(apps, "pot", filterAll)) != 0 {
		// 无匹配字符串时按名称过滤
	}
	named := []appsvc.AppViewItem{{Name: "Pot", RepoOwnerName: "pot-app/pot-desktop", StatusKey: appsvc.VSUpdate}, {Name: "ripgrep", RepoOwnerName: "BurntSushi/ripgrep", StatusKey: appsvc.VSNotInstalled}}
	if got := filterAppViews(named, "POT-DESK", filterAll); len(got) != 1 || got[0].Name != "Pot" {
		t.Fatalf("仓库名大小写不敏感搜索失效: %+v", got)
	}
}

func TestPureKeywordAndTargetHelpers(t *testing.T) {
	if got := suggestKeywordFromCandidate("app_2.4.0_win_x64_portable.zip", []string{"app_2.4.0_win_x64_full.zip"}); got != "portable" {
		t.Fatalf("便携候选应建议 portable 关键词，got %q", got)
	}
	if got := suggestKeywordFromCandidate("app-2.4.0-linux-x64-lite.zip", []string{"app-2.4.0-linux-x64-full.zip"}); got != "lite" {
		t.Fatalf("应优先建议有语义变体词 lite，got %q", got)
	}
	if got := mergeIncludeKeyword("portable, x64", "portable"); got != "portable, x64" {
		t.Fatalf("重复关键词不应重复追加: %q", got)
	}
	if got := mergeIncludeKeyword("portable", "full"); got != "portable, full" {
		t.Fatalf("新关键词应逗号追加: %q", got)
	}

	got := computeFinalTargetPreview(`D:\Apps`, "default", `E:\Other`, "MyTool")
	if !strings.EqualFold(got, `D:\Apps\MyTool`) {
		t.Fatalf("默认安装目录预览错误: %q", got)
	}
	got2 := computeFinalTargetPreview(`D:\Apps`, "override", `E:\Tools\`, "My/Tool")
	// My/Tool 含非法斜杠会走 SanitizeDirName 错误回退 <软件名称> 或被清理，验证不 panic 且在 E:\Tools 下
	if !strings.HasPrefix(strings.ToLower(got2), strings.ToLower(`E:\Tools`)) {
		t.Fatalf("覆盖上级目录预览根错误: %q", got2)
	}

	if txt, tone := repoHintForInput("acme/tool"); tone != "success" || !strings.Contains(txt, "https://github.com/acme/tool") {
		t.Fatalf("owner/repo 提示错误: %q %s", txt, tone)
	}
	if _, tone := repoHintForInput("https://gitlab.com/acme/tool"); tone != "danger" {
		t.Fatal("非 GitHub 地址应提示 danger")
	}
	if txt, tone := nameHintForInput("CON", false); tone != "danger" || txt == "" {
		t.Fatalf("Windows 保留设备名 CON 应提示错误: %q %s", txt, tone)
	}
}
