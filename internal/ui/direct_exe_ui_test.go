package ui

import (
	"strings"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/vivaui/viva/app"
	"github.com/vivaui/viva/gfx"
)

func TestDirectExeLinkagePureLogic(t *testing.T) {
	cases := []struct {
		name    string
		initPkg string
		initExt string
		setPkg  string
		setExt  string
		wantPkg string
		wantExt string
	}{
		{"初始跟随全局", "inherit", "auto", "inherit", "auto", "inherit", "auto"},
		{"包类型切到单体EXE→解包器联动none", "inherit", "auto", domain.PkgExeOnly, "auto", domain.PkgExeOnly, domain.ExtractorNone},
		{"解包器切到不解包→包类型联动exe_only", "inherit", "auto", "inherit", domain.ExtractorNone, domain.PkgExeOnly, domain.ExtractorNone},
		{"直通下包类型改回优先ZIP→解包器回auto", domain.PkgExeOnly, domain.ExtractorNone, "archive_first", domain.ExtractorNone, "archive_first", "auto"},
		{"直通下包类型改回跟随全局→解包器回auto", domain.PkgExeOnly, domain.ExtractorNone, "inherit", domain.ExtractorNone, "inherit", "auto"},
		{"直通下解包器改回只用7z→包类型回inherit", domain.PkgExeOnly, domain.ExtractorNone, domain.PkgExeOnly, "7z", "inherit", "7z"},
		{"直通下解包器改回自动识别→包类型回inherit", domain.PkgExeOnly, domain.ExtractorNone, domain.PkgExeOnly, "auto", "inherit", "auto"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &Model{fPkgSel: tc.initPkg, fExtSel: tc.initExt, prevFPkgSel: tc.initPkg, prevFExtSel: tc.initExt}
			m.syncPkgExtLinkage()
			if tc.setPkg != tc.initPkg {
				m.fPkgSel = tc.setPkg
			} else {
				m.fExtSel = tc.setExt
			}
			m.syncPkgExtLinkage()
			// 再调一次验证幂等（不会来回抖动）
			m.syncPkgExtLinkage()
			if m.fPkgSel != tc.wantPkg || m.fExtSel != tc.wantExt {
				t.Fatalf("联动结果 got (%q, %q)，want (%q, %q)", m.fPkgSel, m.fExtSel, tc.wantPkg, tc.wantExt)
			}
			in := m.formDraftToInput()
			wantInPref := tc.wantPkg
			if wantInPref == "inherit" {
				wantInPref = ""
			}
			if in.PackagePreference != wantInPref || in.Extractor != tc.wantExt {
				t.Fatalf("formDraftToInput 映射不符: %+v", in)
			}
		})
	}

}

func TestDriverDirectExeDropdownLinkageAndSave(t *testing.T) {
	mb := newMockBackend()
	mb.addSampleViews(t)
	m := NewModel(mb, &app.Delivery{})
	m.refreshSnapshots()

	// 选一个非 7z 依赖工具都缺的模拟状态不影响表单联动与保存
	m.openAppForm("", true, false)
	d := newUIDriver(t, m, 1120, 720)

	// 定位「包类型优先级」下拉（RoleCombobox 且 Label 匹配）
	pickOption := func(triggerLabel, optionText string) {
		t.Helper()
		snap := d.Snapshot()
		var triggerRect gfx.Rect
		found := false
		for _, h := range snap.Hits {
			if h.Role == gfx.RoleCombobox && h.Label == triggerLabel {
				triggerRect = h.Bounds
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("未找到下拉触发器 %q（hits=%v）", triggerLabel, listHitLabels(d))
		}
		if err := d.Click(triggerRect.X+triggerRect.Width/2, triggerRect.Y+triggerRect.Height/2); err != nil {
			t.Fatalf("点开 %q 失败: %v", triggerLabel, err)
		}
		pumpPaint(t, d, 3)
		clickLabelExact(t, d, optionText)
		pumpPaint(t, d, 3)
	}

	// 1) 包类型选「只选单体 EXE（不解包）」→ 解包器立即变「不解包（单体 EXE 直通）」
	pickOption("包类型优先级", "只选单体 EXE（不解包）")
	if m.fPkgSel != domain.PkgExeOnly || m.fExtSel != domain.ExtractorNone {
		t.Fatalf("包类型选直通后未联动解包器: pkg=%q ext=%q", m.fPkgSel, m.fExtSel)
	}
	// 直通说明盒与提示文案真实出现在渲染文本里
	var allText strings.Builder
	for _, tx := range d.Snapshot().Texts {
		allText.WriteString(tx.Value)
		allText.WriteByte('\n')
	}
	if !strings.Contains(allText.String(), "单体 EXE 直通：只匹配") {
		t.Fatal("开启直通后应显示直通说明提示盒")
	}

	// 2) 把解包器改为「只用 7z」→ 包类型自动回「跟随全局」
	pickOption("解包器", "只用 7z")
	if m.fPkgSel != "inherit" || m.fExtSel != "7z" {
		t.Fatalf("解包器改回 7z 后包类型应回跟随全局: pkg=%q ext=%q", m.fPkgSel, m.fExtSel)
	}

	// 3) 这次从解包器侧选「不解包（单体 EXE 直通）」→ 包类型自动到「只选单体 EXE（不解包）」
	pickOption("解包器", "不解包（单体 EXE 直通）")
	if m.fPkgSel != domain.PkgExeOnly || m.fExtSel != domain.ExtractorNone {
		t.Fatalf("解包器选不解包后包类型应联动 exe_only: pkg=%q ext=%q", m.fPkgSel, m.fExtSel)
	}

	// 4) 保存表单：写入 lastSavedIn 的两个字段
	typeReplaceField(t, d, "GitHub 仓库地址 *", "https://github.com/acme/greenapp")
	typeReplaceField(t, d, "软件名称 *", "greenapp")
	clickLabelExact(t, d, "仅保存")
	pumpPaint(t, d, 4)

	if mb.saveAppCalls != 1 {
		t.Fatalf("应调用一次 SaveAppForm，实际 %d；formErr=%s", mb.saveAppCalls, m.formErr)
	}
	gotIn := mb.lastSavedIn
	if gotIn.PackagePreference != domain.PkgExeOnly || gotIn.Extractor != domain.ExtractorNone {
		t.Fatalf("保存输入未带直通值: %+v", gotIn)
	}

	// 5) 重新打开该已保存直通条目编辑，应回显两个直通选项；改回跟随全局后输入恢复普通模式
	// 注意 mb 是模拟后端，把刚保存的条目补进 entries 以便 AppByID 查询
	savedID := ""
	for id, en := range mb.entries {
		if en.Name == "greenapp" {
			savedID = id
			break
		}
	}
	if savedID == "" {
		t.Fatal("mock 中未找到刚保存的 greenapp")
	}
	m.openAppForm(savedID, true, false)
	if m.fPkgSel != domain.PkgExeOnly || m.fExtSel != domain.ExtractorNone {
		t.Fatalf("编辑直通条目应回显直通选项: pkg=%q ext=%q", m.fPkgSel, m.fExtSel)
	}
	pumpPaint(t, d, 2)
	pickOption("包类型优先级", "跟随全局")
	in2 := m.formDraftToInput()
	if m.fPkgSel != "inherit" || in2.PackagePreference != "" || in2.Extractor != domain.ExtractorAuto {
		t.Fatalf("改回跟随全局后输入应为普通模式: pkg=%q in=%+v", m.fPkgSel, in2)
	}
}
