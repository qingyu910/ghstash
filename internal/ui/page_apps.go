package ui

import (
	"fmt"
	"strings"

	appsvc "github.com/qingyu910/ghstash/internal/app"
	"github.com/vivaui/viva/gfx"
	"github.com/vivaui/viva/ui"
)

// pageApps 软件列表页：工具栏、四宫格摘要筛选条、列表/网格主体、底部上下文详情区。
func (m *Model) pageApps() {
	m.rebuildFiltered()
	m.renderAppsToolbar()
	m.renderSummaryCards()

	switch {
	case len(m.apps) == 0:
		m.renderEmptyAppsState()
	case len(m.filtered) == 0:
		m.renderNoMatchState()
	default:
		if m.viewMode == "list" {
			m.renderAppsList()
		} else {
			m.renderAppsGrid()
		}
	}
	m.renderDetailStrip()
}

func (m *Model) renderAppsToolbar() {
	ui.Row().Gap(8).Items(ui.Center).FillWidth().Height(32).Children(func() {
		sb := ui.TextField(&m.search, "搜索软件", "搜索名称或 owner/repo…（Ctrl+F）").Width(196).Shrink(0)
		if m.wantFocusSearch {
			m.wantFocusSearch = false
			sb.RequestFocus()
		}
		ui.Select(&m.statusFilter, []string{filterAll, filterUpdate, filterNew, filterIssue, filterOK}, filterLabel).Width(118).Label("状态筛选").Shrink(0)
		ui.Choice(&m.viewMode, []string{"list", "grid"}, viewModeLabel).Shrink(0)

		ui.Spacer()
		updCnt := 0
		for _, v := range m.apps {
			if v.StatusKey == appsvc.VSUpdate && v.PrimaryEnabled {
				updCnt++
			}
		}
		updBtn := ui.Button("更新全部可更新").Small().Shrink(0).Disabled(updCnt == 0)
		if updCnt == 0 {
			updBtn = updBtn.Tooltip("当前没有可更新的软件")
		} else {
			updBtn = updBtn.Tooltip("批量更新有可用新版本的软件（先统一确认列表）")
		}
		if updBtn.Clicked() {
			m.updateAllModalOpen = true
		}

		if m.chkAll.Running {
			if ui.Button(fmt.Sprintf("正在检查 %d/%d", m.chkAll.Done, m.chkAll.Total)).Small().Shrink(0).Tooltip("再次点击取消本次检查").Clicked() {
				m.svc.CancelCheckAll()
			}
		} else {
			if ui.Button("检查全部更新").Small().Shrink(0).Disabled(len(m.apps) == 0).Tooltip("检查所有条目的最新 Release（只检查不下载）").Clicked() {
				m.svc.RunCheckAllAsync(true)
			}
		}
		if actionButton("+ 添加软件", true, false).Shrink(0).Clicked() {
			m.openAppForm("", false, false)
		}
	})
	if m.viewMode != m.renderedViewMode {
		// 用户点击列表/网格分段按钮：保留选中项、搜索词与筛选状态，持久化 main_view_mode
		m.setViewMode(m.viewMode)
	}
}

func (m *Model) renderSummaryCards() {
	all, upd, nw, iss := summaryCounts(m.apps)
	items := []struct {
		key, label string
		n          int
	}{
		{filterAll, "软件总数", all},
		{filterUpdate, "可更新", upd},
		{filterNew, "未安装", nw},
		{filterIssue, "需处理 / 异常", iss},
	}
	ui.Row().Gap(12).FillWidth().Height(46).Children(func() {
		for i, it := range items {
			active := m.statusFilter == it.key
			bd := m.pal.border
			bg := m.pal.surface
			if active {
				bd = m.pal.accentText
				bg = m.pal.selectedBg
			}
			key := it.key
			card := ui.Row().Grow(1).Height(46).PadX(12).Items(ui.Center).Justify(ui.Between).
				Background(bg).Border(1, bd).Radius(4)
			card.Hit(gfx.Item(9000+i), it.label+" 筛选")
			clicked := card.Clicked()
			card.Children(func() {
				ui.Text(it.label).FontSize(13).Color(m.pal.text2).Ellipsis()
				ui.Text(fmt.Sprint(it.n)).Mono().Bold().FontSize(14).Color(m.pal.text)
			})
			if clicked {
				// 点击摘要卡切换状态筛选（点击“软件总数”回到全部）
				m.statusFilter = key
				m.rebuildFiltered()
			}
		}
	})
}

func (m *Model) renderEmptyAppsState() {
	ui.Column().FillWidth().Grow(1).Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Items(ui.Center).Justify(ui.Center).Gap(10).Children(func() {
		ui.Icon(iconBox).Width(36).Height(36).Color(m.pal.accentText)
		ui.Text("还没有软件条目").Bold().FontSize(15).Color(m.pal.text)
		ui.Text("粘贴一个公开 GitHub 仓库地址即可添加。").Muted().FontSize(12)
		ui.Row().Gap(10).Justify(ui.Center).Height(32).Children(func() {
			if actionButton("+ 添加软件", true, false).Clicked() {
				m.openAppForm("", false, false)
			}
			if ui.Button("打开 apps.json 目录").Small().Clicked() {
				_ = m.svc.OpenDataDir()
			}
		})
	})
}

func (m *Model) renderNoMatchState() {
	ui.Column().FillWidth().Height(130).Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Items(ui.Center).Justify(ui.Center).Gap(10).Children(func() {
		ui.Text("没有符合当前筛选条件的软件").FontSize(14).Bold()
		if ui.Button("清除筛选").Small().Clicked() {
			m.search = ""
			m.statusFilter = filterAll
			m.rebuildFiltered()
		}
	})
}

// renderStatusBadge 细边框 + 文字颜色双编码状态徽标（无圆点、不铺大色块）。
func (m *Model) renderStatusBadge(label, tone string) {
	c := m.pal.toneColor(tone)
	ui.Row().PadX(7).PadY(2).Radius(3).Border(1, c).Items(ui.Center).Shrink(0).Children(func() {
		ui.Text(label).FontSize(12).Color(c).Ellipsis()
	})
}

func (m *Model) renderProgressBar(v appsvc.AppViewItem, width float32) {
	// 有明确百分比显示真实进度条；不定进度阶段显示静态滑块轨道，不伪造百分比
	if v.ProgressPct >= 0 && v.ShowProgress {
		frac := float32(v.ProgressPct) / 100.0
		if frac < 0 {
			frac = 0
		}
		if frac > 1 {
			frac = 1
		}
		ui.Progress(frac).Width(width).Height(4)
		return
	}
	ui.Row().Width(width).Height(4).Background(m.pal.track).Radius(2).Children(func() {
		ui.Column().Width(36).Height(4).Background(m.pal.accentSolid).Radius(2)
	})
}

func (m *Model) renderAppsList() {
	availW := ui.PageBounds().Width - 28
	cw := computeColumns(availW - 20) // 扣除 PadX(10)*2 后表头与行严格同宽

	ui.Column().Grow(1).FillWidth().Border(1, m.pal.border).Radius(4).Background(m.pal.surface).Children(func() {
		// 表头 34px
		ui.Row().Height(34).Gap(8).PadX(10).Items(ui.Center).FillWidth().Background(m.pal.surf2).Shrink(0).Children(func() {
			headers := []string{"软件", "当前 → 最新", "状态", "安装目录", "操作"}
			for i, h := range headers {
				ui.Text(h).Width(cw[i]).FontSize(12).Muted().Ellipsis()
			}
		})
		ui.Divider()

		ui.List(&m.appList, len(m.filtered), func(row ui.ListRow) {
			v := m.filtered[row.Index]
			selected := v.ID == m.selectedID
			bg := m.pal.surface
			if selected {
				bg = m.pal.selectedBg
			}
			rowBox := row.Element.Height(54).Gap(8).PadX(10).Items(ui.Center).Background(bg)
			rowBox.Children(func() {
				// ① 软件（左侧 2px 指示条占列宽内部空间，保证表头列对齐）
				ui.Row().Width(cw[0]).Gap(8).Items(ui.Center).Children(func() {
					barCol := gfx.Color{}
					if selected {
						barCol = m.pal.accentText
					}
					ui.Column().Width(2).Height(34).Background(barCol).Shrink(0)
					ui.Column().Grow(1).Gap(2).Children(func() {
						ui.Row().Gap(4).Items(ui.Center).FillWidth().Children(func() {
							ui.Text(v.Name).Bold().FontSize(13).Ellipsis()
							if v.NameLocked {
								ui.Icon(iconLock).Width(12).Height(12).Color(m.pal.muted).OverflowTooltip("名称已手动锁定").Shrink(0)
							}
						})
						ui.Text(v.RepoOwnerName).Muted().FontSize(12).Ellipsis().FillWidth()
					})
				})
				// ② 当前 → 最新
				ui.Text(v.VersionDisplay).Mono().FontSize(12).Width(cw[1]).Ellipsis()
				// ③ 状态
				ui.Column().Width(cw[2]).Gap(4).Children(func() {
					ui.Row().FillWidth().Children(func() { m.renderStatusBadge(v.StatusLabel, v.StatusTone) })
					if v.StatusKey == appsvc.VSRunning {
						m.renderProgressBar(v, cw[2]-4)
					}
				})
				// ④ 安装目录
				dirLabel := v.InstallDir
				tip := v.InstallDir
				if v.DirIsPlanned {
					dirLabel += "（计划）"
					tip = "计划安装路径（尚未安装）：" + v.InstallDir
				}
				ui.Text(dirLabel).Mono().FontSize(12).Color(m.pal.muted).Width(cw[3]).Ellipsis().OverflowTooltip(tip)
				// ⑤ 操作：最多平铺 1 个主按钮 + `…` 更多菜单
				ui.Row().Width(cw[4]).Gap(6).Items(ui.Center).Children(func() {
					m.renderPrimaryButton(v)
					more := ui.Button("更多操作 " + v.Name).Small().Ghost().Shrink(0).Children(func() { ui.Text("…") })
					p := m.menuPtrForApp(v.ID)
					if more.Clicked() {
						*p = !*p
					}
					ui.Menu(more, p, func(menu *ui.MenuItems) {
						m.renderMenuItems(menu, appsvc.BuildAppMenuItems(v), v)
					})
				})
			})
			ui.ContextMenu(rowBox, func(menu *ui.MenuItems) {
				m.renderMenuItems(menu, appsvc.BuildAppMenuItems(v), v)
			})
		}).Grow(1).FillWidth()

		// 同步 ListState 选中项与 model.selectedID（必须在 ui.List 声明之后读写）
		if m.appList.Changed() {
			idx := m.appList.Selected()
			if idx >= 0 && idx < len(m.filtered) {
				m.selectedID = m.filtered[idx].ID
			}
		}
		if idx, ok := m.appList.Submitted(); ok && idx >= 0 && idx < len(m.filtered) {
			// Enter 打开/展开详情，绝不直接装软件
			m.selectedID = m.filtered[idx].ID
			m.detailExpanded = true
		}
		for i, v := range m.filtered {
			if v.ID == m.selectedID && m.appList.Selected() != i {
				m.appList.Select(i)
				break
			}
		}
	})
}

func (m *Model) renderPrimaryButton(v appsvc.AppViewItem) {
	b := actionButton(v.PrimaryLabel, v.PrimaryPrimary, !v.PrimaryEnabled).Shrink(0)
	if v.PrimaryTip != "" {
		b = b.Tooltip(v.PrimaryTip)
	}
	if b.Clicked() {
		m.dispatchAppAction(v.PrimaryAction, v)
	}
}

func (m *Model) renderMenuItems(menu *ui.MenuItems, entries []appsvc.MenuEntry, v appsvc.AppViewItem) {
	menu.WidthRange(196, 340)
	for _, e := range entries {
		if e.Sep {
			menu.Separator()
			continue
		}
		it := menu.Item(e.Label).Disabled(e.Disabled)
		if e.Danger {
			it = it.Destructive()
		}
		if it.Clicked() && !e.Disabled {
			m.dispatchAppAction(e.Action, v)
		}
	}
}

func (m *Model) renderAppsGrid() {
	availW := ui.PageBounds().Width - 28 - 16 // 预留垂直滚动条宽度
	cols := int((availW + 12) / (230 + 12))
	if cols < 1 {
		cols = 1
	}
	if cols > 5 {
		cols = 5
	}
	cardW := (availW - float32(cols-1)*12) / float32(cols)
	rows := (len(m.filtered) + cols - 1) / cols
	var clickedID string

	ui.Column().Grow(1).FillWidth().Background(m.pal.windowBg).Children(func() {
		ui.List(&m.gridList, rows, func(row ui.ListRow) {
			row.Element.Height(218).Gap(12).FillWidth().Children(func() {
				for j := 0; j < cols; j++ {
					idx := row.Index*cols + j
					if idx >= len(m.filtered) {
						ui.Column().Width(cardW).Shrink(0)
						continue
					}
					v := m.filtered[idx]
					ui.Key(v.ID)
					selected := v.ID == m.selectedID
					bd := m.pal.border
					if selected {
						bd = m.pal.accentText // 选中只改边框颜色，不改宽度，零位移
					}
					card := ui.Column().Width(cardW).Shrink(0).Height(206).Pad(10).Gap(4).Background(m.pal.surface).Border(1, bd).Radius(4)
					card.Children(func() {
						// 顶部名称行：左侧可点击选中区（Hit）与右侧 … 菜单按钮互不重叠
						ui.Row().Height(24).Gap(6).Items(ui.Center).FillWidth().Children(func() {
							titleBox := ui.Row().Grow(1).Gap(4).Items(ui.Center).Children(func() {
								ui.Text(v.Name).Bold().FontSize(13).Ellipsis().Grow(1)
								if v.NameLocked {
									ui.Icon(iconLock).Width(12).Height(12).Color(m.pal.muted).OverflowTooltip("名称已手动锁定").Shrink(0)
								}
							})
							titleBox.Hit(gfx.Item(20000+m.cardHitKey(v.ID)), "选择软件 "+v.Name)
							if titleBox.Clicked() {
								clickedID = v.ID
							}
							ui.ContextMenu(titleBox, func(menu *ui.MenuItems) {
								m.renderMenuItems(menu, appsvc.BuildAppMenuItems(v), v)
							})

							more := ui.Button("更多操作 " + v.Name).Small().Ghost().Shrink(0).Children(func() { ui.Text("…") })
							p := m.menuPtrForApp(v.ID)
							if more.Clicked() {
								*p = !*p
							}
							ui.Menu(more, p, func(menu *ui.MenuItems) {
								m.renderMenuItems(menu, appsvc.BuildAppMenuItems(v), v)
							})
						})

						// 中部信息区（纯文本与状态条，不含按钮，可整体点击选中）
						infoBox := ui.Column().Grow(1).Gap(4).FillWidth()
						infoBox.Hit(gfx.Item(30000+m.cardHitKey(v.ID)), "选择软件 "+v.Name+" 信息")
						if infoBox.Clicked() {
							clickedID = v.ID
						}
						ui.ContextMenu(infoBox, func(menu *ui.MenuItems) {
							m.renderMenuItems(menu, appsvc.BuildAppMenuItems(v), v)
						})
						infoBox.Children(func() {
							ui.Text(v.RepoOwnerName).Muted().FontSize(12).Ellipsis().FillWidth().Height(16)
							ui.Text(v.VersionDisplay).Mono().FontSize(12).Ellipsis().FillWidth().Height(18)

							// 状态 + 进度区固定 40px 占位（无进度时留空不塌陷）
							ui.Column().Height(40).FillWidth().Gap(5).Children(func() {
								ui.Row().FillWidth().Height(22).Items(ui.Center).Children(func() {
									m.renderStatusBadge(v.StatusLabel, v.StatusTone)
								})
								ui.Row().Height(8).FillWidth().Items(ui.Center).Children(func() {
									if v.StatusKey == appsvc.VSRunning && v.ShowProgress {
										m.renderProgressBar(v, 150)
									}
								})
							})

							dirLabel := v.InstallDir
							if v.DirIsPlanned {
								dirLabel += "（计划）"
							}
							ui.Text(dirLabel).Mono().FontSize(12).Color(m.pal.muted).Ellipsis().FillWidth().Height(16)
						})

						// 底部行：上下文主按钮 + 详情按钮（位于所有 Hit 区域之外，零重叠）
						ui.Row().Height(28).Gap(6).Items(ui.Center).FillWidth().Children(func() {
							m.renderPrimaryButton(v)
							ui.Spacer()
							if ui.Button("详情").Small().Shrink(0).Clicked() {
								clickedID = v.ID
								m.detailExpanded = true
							}
						})
					})
				}
			})
		}).Grow(1).FillWidth()
	})
	if clickedID != "" {
		m.selectedID = clickedID
	}
}

func (m *Model) cardHitKey(appID string) int {
	if k, ok := m.cardHitKeys[appID]; ok {
		return k
	}
	m.nextKey++
	m.cardHitKeys[appID] = m.nextKey
	return m.nextKey
}

func (m *Model) renderDetailStrip() {
	v, ok := m.selectedAppView()
	if !ok {
		return
	}
	ui.Column().FillWidth().Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Pad(10).Gap(6).Shrink(0).Children(func() {
		if !m.detailExpanded {
			// 网格默认收起为一行紧凑摘要
			ui.Row().Height(28).Gap(10).Items(ui.Center).FillWidth().Children(func() {
				ui.Text(v.Name).Bold().FontSize(13).Ellipsis()
				m.renderStatusBadge(v.StatusLabel, v.StatusTone)
				ui.Text("最后检查：" + v.CheckedAtText).Muted().FontSize(12).Shrink(0)
				brief := "匹配资源：" + v.SelectedAssetInfo
				if v.ErrorDetail != "" {
					brief = v.CheckErrorCode + "：" + v.ErrorDetail
				}
				ui.Text(brief).Muted().FontSize(12).Grow(1).Ellipsis()
				if ui.Button("展开完整详情").Small().Shrink(0).Clicked() {
					m.detailExpanded = true
				}
			})
			return
		}

		ui.Row().Height(24).Gap(10).Items(ui.Center).FillWidth().Children(func() {
			ui.Text(v.Name).Bold().FontSize(13).Shrink(0)
			if strings.TrimSpace(v.OverrideNote) != "" && strings.Contains(v.OverrideNote, "覆盖") {
				ui.Text("上级目录单独指定").FontSize(12).Color(m.pal.muted).Shrink(0)
			}
			if v.NameLocked {
				ui.Text("名称已手动锁定").FontSize(12).Color(m.pal.muted).Shrink(0)
			}
			ui.Text("最后检查：" + v.CheckedAtText).Muted().FontSize(12).Shrink(0)
			ui.Spacer()
			lbl := "收起"
			if m.viewMode == "grid" {
				lbl = "收起详情"
			}
			if ui.Button(lbl).Small().Ghost().Shrink(0).Clicked() {
				m.detailExpanded = false
			}
		})

		// 信息 KV 区（两行紧凑排布，长路径省略 + tooltip）
		ui.Row().Gap(20).FillWidth().Height(22).Items(ui.Center).Children(func() {
			ui.Row().Gap(6).Items(ui.Center).Grow(1).Children(func() {
				ui.Text("安装目录").FontSize(12).Color(m.pal.muted).Shrink(0)
				t := v.InstallDir
				if v.DirIsPlanned {
					t += "（计划）"
				}
				ui.Text(t).Mono().FontSize(12).Ellipsis().Grow(1).OverflowTooltip(v.InstallDir)
			})
			ui.Row().Gap(6).Items(ui.Center).Grow(1).Children(func() {
				ui.Text("校验方式").FontSize(12).Color(m.pal.muted).Shrink(0)
				ui.Text(v.VerifyLabel).FontSize(12).Ellipsis().Grow(1)
			})
			ui.Row().Gap(6).Items(ui.Center).Width(230).Children(func() {
				ui.Text("主程序").FontSize(12).Color(m.pal.muted).Shrink(0)
				me := v.MainExe
				if me == "" {
					me = "未确定"
				}
				ui.Text(me).Mono().FontSize(12).Ellipsis().Grow(1).OverflowTooltip(me)
			})
		})
		ui.Row().Gap(20).FillWidth().Height(22).Items(ui.Center).Children(func() {
			ui.Row().Gap(6).Items(ui.Center).Grow(2).Children(func() {
				ui.Text("匹配资源").FontSize(12).Color(m.pal.muted).Shrink(0)
				ui.Text(v.SelectedAssetInfo).FontSize(12).Ellipsis().Grow(1).OverflowTooltip(v.CandidateInfo)
			})
			ui.Row().Gap(6).Items(ui.Center).Grow(2).Children(func() {
				ui.Text("上级位置").FontSize(12).Color(m.pal.muted).Shrink(0)
				ui.Text(v.OverrideNote).FontSize(12).Ellipsis().Grow(1).OverflowTooltip(v.OverrideNote)
			})
			ui.Row().Gap(6).Items(ui.Center).Grow(1).Children(func() {
				ui.Text("上次带回").FontSize(12).Color(m.pal.muted).Shrink(0)
				ui.Text(v.LastCarriedSummary).FontSize(12).Ellipsis().Grow(1).OverflowTooltip(v.LastCarriedSummary)
			})
		})
		if v.DirMismatchNote != "" {
			ui.Text(v.DirMismatchNote).FontSize(12).Color(m.pal.muted).Ellipsis()
		}
		if v.Note != "" {
			ui.Text(v.Note).FontSize(12).Color(m.pal.text2).Ellipsis()
		}
		if v.ErrorDetail != "" || v.CheckErrorCode != "" {
			msg := v.ErrorDetail
			if msg == "" {
				msg = v.ErrorCode
			}
			ui.Row().Gap(8).FillWidth().Background(m.pal.surf2).Radius(3).PadY(5).PadX(8).Items(ui.Start).Children(func() {
				ui.Column().Width(3).Height(44).Background(m.pal.dangerSolid).Shrink(0)
				ui.Column().Grow(1).Gap(2).Children(func() {
					ui.Text(v.CheckErrorCode + " · " + msg).FontSize(12).Bold().Color(m.pal.dangerText).Ellipsis().FillWidth()
					ui.Text("建议：" + appsvc.AdviceForCode(v.CheckErrorCode)).FontSize(12).Color(m.pal.text2).Ellipsis().FillWidth()
				})
			})
		}

		// 操作分层：只平铺启动 / 打开目录 + 更多操作 ▾
		ui.Row().Height(28).Gap(8).Items(ui.Center).FillWidth().Children(func() {
			lb := ui.Button("启动").Small().Disabled(!v.CanLaunch)
			if v.LaunchTip != "" {
				lb = lb.Tooltip(v.LaunchTip)
			}
			if lb.Clicked() {
				m.doLaunch(v.ID)
			}
			ob := ui.Button("打开目录").Small().Disabled(!v.CanOpenDir)
			if !v.CanOpenDir {
				ob = ob.Tooltip("尚未安装，目录尚未创建")
			}
			if ob.Clicked() {
				m.doOpenDir(v.ID)
			}
			more := ui.Button("更多操作 ▾").Small()
			if more.Clicked() {
				m.detailMenuOpen = !m.detailMenuOpen
			}
			ui.Menu(more, &m.detailMenuOpen, func(menu *ui.MenuItems) {
				m.renderMenuItems(menu, appsvc.DetailMenuItems(v), v)
			})
		})
	})
}
