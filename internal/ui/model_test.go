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

func TestQuickActionsAndCompactGridHelpers(t *testing.T) {
	// 网格面积约为原卡片（260×206）的 1/4，列数 >= 1
	origArea := float32(260 * 206)
	for _, w := range []float32{360, 640, 1076, 1560} {
		cols, cardW := computeCompactGridCols(w)
		if cols < 1 {
			t.Fatalf("computeCompactGridCols(%v) 列数异常: %d", w, cols)
		}
		area := cardW * compactCardHeight
		ratio := area / origArea
		if ratio < 0.18 || ratio > 0.30 {
			t.Fatalf("紧凑卡片面积比偏离 1/4 过远: availW=%v cardW=%v ratio=%.3f", w, cardW, ratio)
		}
		totalW := cardW*float32(cols) + compactCardGap*float32(cols-1)
		if totalW > w+0.5 || (w >= 130 && totalW < w-30) {
			t.Fatalf("紧凑网格总宽超出合理范围: availW=%v totalW=%v cols=%d cardW=%v", w, totalW, cols, cardW)
		}
	}

	// 各状态下平铺项均不超过 6 个，且带非空图标、名称与悬浮提示
	states := []string{
		appsvc.VSNotInstalled, appsvc.VSUpdate, appsvc.VSUpToDate, appsvc.VSRunning, appsvc.VSQueued,
		appsvc.VSWaitingRoot, appsvc.VSWaitingProcess, appsvc.VSNeedRule, appsvc.VSCheckFailed,
	}
	for _, st := range states {
		v := appsvc.AppViewItem{
			ID: "a", Name: "demo", StatusKey: st, StatusLabel: st, PrimaryAction: "install",
			PrimaryLabel: "安装", PrimaryEnabled: true, CanLaunch: st == appsvc.VSUpToDate, CanOpenDir: st == appsvc.VSUpToDate,
		}
		if st == appsvc.VSWaitingRoot {
			v.PrimaryAction, v.PrimaryLabel = "root", "去确认"
		}
		if st == appsvc.VSCheckFailed {
			v.PrimaryAction, v.PrimaryLabel = "recheck", "重试"
		}
		qs := quickActionsFor(v)
		if len(qs) == 0 || len(qs) > 6 {
			t.Fatalf("状态 %s 平铺操作数量异常: %d", st, len(qs))
		}
		seen := map[string]bool{}
		for _, q := range qs {
			if !q.icon.HasContent() || q.label == "" || q.tip == "" {
				t.Fatalf("状态 %s 存在缺少图标/名称/悬浮提示的操作: %+v", st, q)
			}
			if seen[q.action] {
				t.Fatalf("状态 %s 平铺操作重复: %s", st, q.action)
			}
			seen[q.action] = true
		}
	}

	// 紧凑卡片状态文案与版本号去空格
	if got := compactStatusLabel(appsvc.AppViewItem{StatusKey: appsvc.VSWaitingRoot, StatusLabel: "等待确认根目录"}); got != "待确认目录" {
		t.Fatalf("compactStatusLabel 待确认目录文案不符: %q", got)
	}
	if got := compactVersionLabel(appsvc.AppViewItem{VersionDisplay: "1.2.0 → 1.2.3"}); got != "1.2.0→1.2.3" {
		t.Fatalf("compactVersionLabel 去空格不符: %q", got)
	}
}
