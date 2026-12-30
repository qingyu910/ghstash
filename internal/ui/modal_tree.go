package ui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	appsvc "github.com/qingyu910/ghstash/internal/app"
	"github.com/vivaui/viva/ui"
)

func (m *Model) initRootTreeData(rootC string) {
	m.rootNodes = make(map[string]*treeDirNode)
	root := &treeDirNode{name: "解包输出总根", rel: ".", depth: 0, branch: true, expanded: true}
	m.rootNodes["."] = root

	// 总根直接同步读一层（本地单次 ReadDir 毫秒级，立即有内容无闪烁）
	children, err := m.svc.ListTreeChildren(rootC, ".")
	if err == nil {
		m.fillLoadedChildren(root, children)
	}

	// 若建议根在子目录，沿建议路径自动展开各级祖先并加载直接子项
	if m.rootSelectedRel != "" && m.rootSelectedRel != "." {
		segs := strings.Split(m.rootSelectedRel, "/")
		curRel := "."
		for _, seg := range segs {
			if curRel == "." {
				curRel = seg
			} else {
				curRel = curRel + "/" + seg
			}
			n := m.rootNodes[curRel]
			if n == nil {
				break
			}
			if n.branch {
				n.expanded = true
				if !n.loaded {
					ch, e := m.svc.ListTreeChildren(rootC, curRel)
					if e == nil {
						m.fillLoadedChildren(n, ch)
					}
				}
			}
		}
	}
	m.rebuildRootVisible()
	m.wantTreeSelectRoot = true
}

func (m *Model) fillLoadedChildren(parent *treeDirNode, children []appsvc.TreeChildInfo) {
	// 移除旧的直接子节点记录
	for _, oldRel := range parent.childRels {
		delete(m.rootNodes, oldRel)
	}
	parent.childRels = parent.childRels[:0]
	for _, ch := range children {
		n := &treeDirNode{
			name: ch.Name, rel: ch.Rel, depth: parent.depth + 1,
			branch: ch.HasSubdirs, itemCount: ch.ItemCount, exeCount: ch.ExeCount,
		}
		m.rootNodes[ch.Rel] = n
		parent.childRels = append(parent.childRels, ch.Rel)
	}
	parent.loaded = true
	parent.loading = false
}

func (m *Model) rebuildRootVisible() {
	m.rootVisible = m.rootVisible[:0]
	var walk func(n *treeDirNode)
	walk = func(n *treeDirNode) {
		m.rootVisible = append(m.rootVisible, n)
		if !n.expanded || !n.loaded {
			return
		}
		for _, rel := range n.childRels {
			if ch, ok := m.rootNodes[rel]; ok {
				walk(ch)
			}
		}
	}
	if root := m.rootNodes["."]; root != nil {
		walk(root)
	}
}

func (m *Model) toggleRootNode(rel string) {
	n := m.rootNodes[rel]
	if n == nil || !n.branch {
		return
	}
	n.expanded = !n.expanded
	if n.expanded && !n.loaded && !n.loading {
		n.loading = true
		rootC := m.rootSession.RootC
		// 后台 worker 执行只读一层 ReadDir，完成后 del.Post 回窗口线程插入子节点（§11.5）
		go func(targetRel string) {
			children, err := m.svc.ListTreeChildren(rootC, targetRel)
			m.postUI(func() {
				cur := m.rootNodes[targetRel]
				if cur == nil {
					return
				}
				cur.loading = false
				cur.loaded = true
				if err == nil {
					m.fillLoadedChildren(cur, children)
				} else {
					cur.branch = false // 目录不可读（如权限不足）时不再显示展开箭头
					cur.expanded = false
				}
				m.rebuildRootVisible()
			})
		}(rel)
	}
	m.rebuildRootVisible()
}

func (m *Model) activeRootIgnores() []string {
	if m.rootSelectedRel != "." {
		return nil
	}
	out := make([]string, 0, len(m.rootIgnoreList))
	for _, ig := range m.rootIgnoreList {
		if ig.checked {
			out = append(out, ig.name)
		}
	}
	return out
}

func (m *Model) computeRootPreviewIfNeeded() {
	ignores := m.activeRootIgnores()
	sortedIgn := append([]string(nil), ignores...)
	sort.Strings(sortedIgn)
	key := fmt.Sprintf("%s\x00%s\x00%s", m.rootSelectedRel, strings.Join(sortedIgn, "|"), m.rootLaunchOverride)
	if key == m.rootPrevKey {
		return
	}
	prev := m.svc.ComputeRootSelectionPreview(
		m.ctx, m.rootSession.RootC, m.rootSelectedRel, ignores,
		m.rootLaunchOverride, m.rootSession.AppName, m.rootSession.RepoLabel,
		m.rootSession.PayloadRule, m.rootSession.TargetDir,
	)
	m.rootPreview = prev
	m.rootPrevKey = key
}

func (m *Model) renderRootModal() {
	title := "选择程序根目录"
	closedByDismiss := ui.Modal(&m.rootModalOpen, title, ui.ModalSpec{
		Width: 920, Height: 650,
		Description: "样本软件 · 首次安装需手动确认，后续更新优先沿用此规则。关闭窗口不会取消任务。",
	}, func() { m.renderRootModalBody() }, func() { m.renderRootModalFooter() })
	if closedByDismiss {
		// Esc / 点遮罩 / 点叉号被动关闭：只收起窗口，任务保持 waiting_root（不占并发名额）
		m.rootDismissCount++
		m.showToast("info", "已收起窗口", "任务仍在等待确认根目录（不占并发名额），可随时点「去确认」继续")
	}
}

func (m *Model) renderRootModalBody() {
	// 实时校验会话是否仍在（若任务已被取消或外部完成，安全收起不触发 cancel）
	sess, ok := m.svc.SessionInfoForApp(m.rootModalAppID)
	if !ok || sess.Kind != appsvc.SessionKindRoot {
		// 会话已结束：延后到 ui.After 改 open，避免在当前 Modal 声明中途改布尔状态
		ui.After(func() { m.rootModalOpen = false })
		ui.Text("该任务已不在等待确认根目录状态。").Muted().FontSize(12)
		return
	}
	m.rootSession = sess
	if m.rootSession.RootC != "" {
		if m.rootNodes["."] == nil {
			m.initRootTreeData(sess.RootC)
			if m.rootSelectedRel == "" {
				m.rootSelectedRel = "."
			}
		}
	}
	m.computeRootPreviewIfNeeded()
	prev := m.rootPreview

	bodyH := float32(ui.PageBounds().Height) - 230
	if bodyH > 490 {
		bodyH = 490
	}
	if bodyH < 330 {
		bodyH = 330
	}
	ui.Scroll().FillWidth().Height(bodyH).Children(func() {
		ui.Column().FillWidth().Gap(8).Children(func() {
			// 顶部包类型提示条：surface 底 + 左侧 3px accent 色条
			ui.Row().FillWidth().Background(m.pal.surf2).Border(1, m.pal.border).Radius(4).Pad(8).Gap(8).Items(ui.Center).Children(func() {
				ui.Column().Width(3).Height(34).Background(m.pal.accentSolid).Shrink(0)
				ui.Column().Grow(1).Gap(3).Children(func() {
					bt := sess.PkgTitle
					if bt == "" {
						bt = "安装包已安全解包到临时目录"
					}
					ui.Text(bt).FontSize(12).Bold().Color(m.pal.text).Ellipsis().FillWidth()
					note := sess.NeedRootReason
					if note == "" {
						note = "选中包含主程序的目录作为程序根；选中总根时可勾选忽略的顶层插件/临时目录。"
					}
					ui.Text(note).FontSize(12).Color(m.pal.text2).Ellipsis().FillWidth().OverflowTooltip(note)
				})
			})

			// 中部：左目录树 + 右直接文件预览与校验条
			ui.Row().Gap(10).FillWidth().Height(236).Children(func() {
				// 左：目录树
				ui.Column().Width(316).Height(236).Background(m.pal.inputBg).Border(1, m.pal.border).Radius(4).Children(func() {
					ui.Row().Height(26).PadX(8).Items(ui.Center).Background(m.pal.surf2).FillWidth().Children(func() {
						ui.Text("目录树 · 点击目录行选择程序根").FontSize(12).Color(m.pal.muted).Ellipsis()
					})
					ui.Tree(&m.rootTree, len(m.rootVisible), func(i int) string {
						if i >= 0 && i < len(m.rootVisible) {
							return m.rootVisible[i].name
						}
						return ""
					}, func(i int) {
						if i < 0 || i >= len(m.rootVisible) {
							return
						}
						n := m.rootVisible[i]
						ui.Icon(iconFolder).Width(14).Height(14).Color(m.pal.accentText).Shrink(0)
						ui.Text(n.name).FontSize(12).Grow(1).Ellipsis().OverflowTooltip(n.rel)
						cnt := fmt.Sprintf("%d 项", n.itemCount)
						if n.exeCount > 0 {
							cnt = fmt.Sprintf("%d 项 · %d exe", n.itemCount, n.exeCount)
						}
						ui.Text(cnt).FontSize(12).Color(m.pal.muted).Shrink(0)
					}).FillWidth().Height(208)
				})

				// 右：直接文件列表
				ui.Column().Grow(1).Height(236).Background(m.pal.inputBg).Border(1, m.pal.border).Radius(4).Children(func() {
					ui.Row().Height(26).PadX(8).Items(ui.Center).Background(m.pal.surf2).FillWidth().Children(func() {
						ui.Text(fmt.Sprintf("直接文件 %d 个 · 约 %.1f MB", len(prev.Files), prev.TotalMB)).FontSize(12).Color(m.pal.muted).Ellipsis()
					})
					if len(prev.Files) == 0 {
						ui.Column().Height(176).FillWidth().Items(ui.Center).Justify(ui.Center).Children(func() {
							ui.Text("该目录下没有直接文件，请选择包含程序的子目录").FontSize(12).Color(m.pal.muted)
						})
					} else {
						ui.List(&m.rootFileList, len(prev.Files), func(row ui.ListRow) {
							f := prev.Files[row.Index]
							ui.Row().FillWidth().Height(28).Gap(8).PadX(8).Items(ui.Center).Children(func() {
								ui.Text(f.Name).Mono().FontSize(12).Grow(1).Ellipsis().OverflowTooltip(f.Name)
								ui.Text(f.SizeText).FontSize(12).Color(m.pal.muted).Width(76).Ellipsis()
								tagTone := "muted"
								switch f.Kind {
								case "main":
									tagTone = "success"
								case "webview2":
									tagTone = "warning"
								}
								ui.Text(f.KindText).FontSize(12).Color(m.pal.toneColor(tagTone)).Width(88).Ellipsis()
							})
						}).FillWidth().Height(176)
					}
					// 文件区底部校验条
					ui.Row().Height(30).PadX(8).Gap(8).Items(ui.Center).FillWidth().Background(m.pal.surf2).Children(func() {
						if prev.OK {
							ui.Text("校验通过").FontSize(12).Bold().Color(m.pal.success).Shrink(0)
							me := prev.MainExe
							if me == "" {
								me = "已指定启动文件"
							}
							ui.Text("找到主程序 " + me).FontSize(12).Color(m.pal.text2).Ellipsis().Grow(1)
						} else {
							ui.Text("校验未通过").FontSize(12).Bold().Color(m.pal.dangerText).Shrink(0)
							msg := "未找到可用主程序 .exe（已排除卸载程序与运行库安装器）"
							if len(prev.Warnings) > 0 {
								msg = prev.Warnings[0]
							}
							ui.Text(msg).FontSize(12).Color(m.pal.text2).Ellipsis().Grow(1).OverflowTooltip(msg)
						}
					})
				})
			})

			// 顶层忽略清单（仅选中总根时动态显示）/ 子目录提示盒
			if m.rootSelectedRel == "." {
				ui.Column().FillWidth().Height(96).Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Pad(8).Gap(6).Children(func() {
					ui.Row().Height(20).Gap(8).Items(ui.Center).FillWidth().Children(func() {
						ui.Text("顶层忽略清单").FontSize(12).Bold().Shrink(0)
						ui.Text("勾选的项目不会复制到安装目录（仅选中解包总根时生效）").FontSize(12).Color(m.pal.muted).Ellipsis()
					})
					ui.Scroll().FillWidth().Height(52).Children(func() {
						ui.Flow().Gap(12).Children(func() {
							for i := range m.rootIgnoreList {
								ig := &m.rootIgnoreList[i]
								kind := "文件"
								if ig.isDir {
									kind = "目录"
								}
								ui.Checkbox(&ig.checked, ig.name+"（"+kind+"）").Shrink(0)
							}
						})
					})
				})
			} else {
				ui.Column().FillWidth().Height(62).Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Pad(8).Gap(4).Children(func() {
					ui.Text("已选择子目录 " + filepath.FromSlash(m.rootSelectedRel)).FontSize(12).Bold().Ellipsis().FillWidth()
					ui.Text("该目录内的全部文件原样完整保留，外层包装目录自动去除，无需设置顶层忽略。").FontSize(12).Color(m.pal.muted).Ellipsis().FillWidth()
				})
			}

			// 安装后落地预览与规则字段预览
			ui.Column().FillWidth().Height(112).Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Pad(8).Gap(5).Children(func() {
				ui.Row().Gap(8).Items(ui.Center).FillWidth().Children(func() {
					ui.Text("安装后落地预览").FontSize(12).Bold().Shrink(0)
					ui.Text(prev.TargetDir).Mono().FontSize(12).Grow(1).Ellipsis().OverflowTooltip(prev.TargetDir)
				})
				if len(prev.TopLevelItems) > 0 {
					parts := prev.TopLevelItems
					if len(parts) > 18 {
						parts = parts[:18]
					}
					line := strings.Join(parts, "，")
					if len(prev.TopLevelItems) > 18 {
						line += fmt.Sprintf(" … 等 %d 项", len(prev.TopLevelItems))
					}
					ui.Text(line).FontSize(12).Color(m.pal.text2).Ellipsis().FillWidth().OverflowTooltip(strings.Join(prev.TopLevelItems, "、"))
				} else {
					ui.Text("当前勾选会复制出空目录，请调整忽略项或改选其他目录").FontSize(12).Color(m.pal.dangerText).Ellipsis()
				}
				ruleLine := fmt.Sprintf("root_pattern = %q · payload_rule = %q · 忽略 %d 项", prev.RootPattern, prev.PayloadRule, prev.ActiveIgnores)
				ui.Text(ruleLine).Mono().FontSize(12).Color(m.pal.accentText).Ellipsis().FillWidth().OverflowTooltip(ruleLine)
				ui.Text("下次更新优先套用这条规则；套不上或匹配到多个目录时会重新请你确认。").FontSize(12).Color(m.pal.muted).Ellipsis()
			})
		})
	})

	// 必须在 ui.Tree 声明之后再读取 Toggled()/Chosen()（base.Tree 声明起始重置 toggled/chosen = -1）
	m.handleRootTreeEvents()
	if m.wantTreeSelectRoot {
		m.wantTreeSelectRoot = false
		for i, n := range m.rootVisible {
			if n.rel == m.rootSelectedRel {
				m.rootTree.Select(i)
				break
			}
		}
	}
}

func (m *Model) handleRootTreeEvents() {
	if row, ok := m.rootTree.Toggled(); ok && row >= 0 && row < len(m.rootVisible) {
		m.toggleRootNode(m.rootVisible[row].rel)
		return // chevron 点击只负责展开/折叠，不同时触发选中变化
	}
	if row, ok := m.rootTree.Chosen(); ok && row >= 0 && row < len(m.rootVisible) {
		n := m.rootVisible[row]
		m.rootSelectedRel = n.rel
		m.rootTree.Select(row)
	}
}

func (m *Model) renderRootModalFooter() {
	m.computeRootPreviewIfNeeded()
	prev := m.rootPreview
	ui.Row().Gap(8).Justify(ui.End).Items(ui.Center).FillWidth().Children(func() {
		leftMsg := "确认前不会修改现有安装目录"
		leftCol := m.pal.muted
		if !prev.OK {
			leftMsg = "请先选择包含主程序的目录"
			leftCol = m.pal.dangerText
		} else if len(prev.TopLevelItems) == 0 {
			leftMsg = "落地内容为空，不能安装"
			leftCol = m.pal.dangerText
		}
		ui.Text(leftMsg).FontSize(12).Color(leftCol).Grow(1).Ellipsis()
		ui.Spacer()
		if ui.Button("取消安装").Small().Clicked() {
			m.rootCancelSentCount++
			m.rootModalOpen = false
			appID := m.rootModalAppID
			m.svc.ResolveWait(appID, appsvc.WaitDecision{Action: "cancel"})
			m.svc.CancelTaskForApp(appID)
			m.showToast("warning", "已取消安装", "已取消安装并清理临时解包目录，现有版本未改动")
		}
		okBtn := actionButton("确认根目录并安装", true, !prev.OK || len(prev.TopLevelItems) == 0)
		if okBtn.Clicked() && prev.OK && len(prev.TopLevelItems) > 0 {
			m.rootConfirmSentCount++
			appID := m.rootModalAppID
			ignores := m.activeRootIgnores()
			launchFile := m.rootLaunchOverride
			selRel := m.rootSelectedRel
			m.rootModalOpen = false
			m.svc.ResolveWait(appID, appsvc.WaitDecision{
				Action: "confirm", SelectedRel: selRel, TopIgnores: ignores, LaunchFile: launchFile,
			})
			m.showToast("info", "已确认程序根目录", "已提交程序根目录选择，正在继续安装任务")
		}
	})
}
