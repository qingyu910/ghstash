//go:build vivahead

package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	appsvc "github.com/qingyu910/ghstash/internal/app"

	"github.com/vivaui/viva/app"
	"github.com/vivaui/viva/headless"
	"github.com/vivaui/viva/ui"
	"github.com/vivaui/viva/ui/desktop"
)

// TestExportReadmeScreenshots 仅在显式设置 GHSTASH_EXPORT_SHOTS 环境变量时运行：
// 使用干净的 D:\Apps 示例路径渲染各核心界面与弹窗的高清离屏截图，用于 README 展示（不写入个人路径）。
func TestExportReadmeScreenshots(t *testing.T) {
	outDir := strings.TrimSpace(os.Getenv("GHSTASH_EXPORT_SHOTS"))
	if outDir == "" {
		t.Skip("设置 GHSTASH_EXPORT_SHOTS=<dir> 时导出 README 展示截图")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}

	pick := func(names ...string) []hlScenario {
		all := buildHeadlessScenarios()
		byName := map[string]hlScenario{}
		for _, sc := range all {
			byName[sc.name] = sc
		}
		var out []hlScenario
		for _, n := range names {
			if sc, ok := byName[n]; ok {
				out = append(out, sc)
			}
		}
		return out
	}

	type shotReq struct {
		file string
		dark bool
		sc   hlScenario
	}
	reqs := []shotReq{
		{"01-list-dark.png", true, pick("列表视图_展开详情")[0]},
		{"02-grid-dark.png", true, pick("网格视图_默认收起详情")[0]},
		{"03-grid-light.png", false, pick("浅色主题网格卡片")[0]},
		{"04-modal-root.png", true, pick("根目录确认树_总根带顶层忽略与文件标签")[0]},
		{"05-modal-add.png", true, pick("添加软件弹窗_高级选项展开_唯一匹配")[0]},
		{"06-tasks.png", true, pick("任务与日志页_有活动任务与错误详情")[0]},
		{"07-settings.png", true, pick("设置页_默认系统代理")[0]},
		{"08-modal-direct-exe.png", true, pick("添加软件弹窗_高级选项_单体EXE直通")[0]},
	}

	for _, r := range reqs {
		t.Run(r.file, func(t *testing.T) {
			del := &app.Delivery{}
			inv := &app.Invalidator{}
			mb := newMockBackend()
			mb.settings.DefaultInstallRoot = `D:\Apps`
			mb.form.DefaultInstallRoot = `D:\Apps`
			mb.addSampleViews(t)
			// 将模拟视图中的路径统一替换为通用演示路径，避免截图暴露开发者机器目录名
			prettyMap := map[string]string{
				"a-upd": `D:\Apps\Pot`, "c-ok": `D:\Apps\fzf`, "d-wait": `D:\Apps\draw.io`, "g-long": `D:\Apps\ToolboxPro`,
			}
			for i := range mb.views {
				if p, ok := prettyMap[mb.views[i].ID]; ok {
					mb.views[i].InstallDir = p
					mb.views[i].DirIsPlanned = false
				}
			}
			if sess, ok := mb.sessions["d-wait"]; ok {
				sess.RootC = `D:\ghstash-work\draw-io`
				mb.sessions["d-wait"] = sess
			}

			fm := NewModel(mb, del)
			fm.initDone = true
			fm.dark = r.dark
			fm.theme = BuildTheme(r.dark)
			fm.pal = makePalette(r.dark)
			fm.refreshSnapshots()

			sharedTheme := fm.theme
			viewFn := func() { fm.page() }
			cfg := desktop.Configure(ui.NewPage(ui.PageConfig{View: viewFn, Theme: &sharedTheme}), app.Config{
				Title: "GhStash", Width: 1120, Height: 720,
				MinWidth: 920, MinHeight: 650,
				Delivery: del, Invalidator: inv,
				OnShortcut: fm.handleShortcut, OnKey: fm.handleKey,
			})
			s, err := headless.Open(cfg, nil, headless.Options{Scale: 1})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()

			r.sc.setup(s, fm, mb)
			// 再覆盖一次场景 setup 可能读到的 mb.instDir 路径
			fm.refreshSnapshots()
			for i := range mb.views {
				if p, ok := prettyMap[mb.views[i].ID]; ok {
					for j := range fm.apps {
						if fm.apps[j].ID == mb.views[i].ID {
							fm.apps[j].InstallDir = p
							fm.apps[j].DirIsPlanned = false
						}
					}
					for j := range fm.filtered {
						if fm.filtered[j].ID == mb.views[i].ID {
							fm.filtered[j].InstallDir = p
							fm.filtered[j].DirIsPlanned = false
						}
					}
				}
			}
			// 去掉专门压测超宽文本的占位条目，替换为正常工具名保持列表美观
			cleanViews := make([]appsvc.AppViewItem, 0, len(fm.apps))
			for _, v := range fm.apps {
				if v.ID == "g-long" {
					continue
				}
				cleanViews = append(cleanViews, v)
			}
			fm.apps = cleanViews
			fm.rebuildFiltered()
			sharedTheme = fm.theme
			pumpFrames(s, 10)

			outFile := filepath.Join(outDir, r.file)
			_ = s.Driver().Paint()
			if err := s.Screenshot(filepath.ToSlash(outFile)); err != nil {
				t.Fatalf("保存截图失败: %v", err)
			}
		})
	}
}
