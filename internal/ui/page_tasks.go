package ui

import (
	"fmt"
	"strings"

	appsvc "github.com/qingyu910/ghstash/internal/app"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/vivaui/viva/gfx"
	"github.com/vivaui/viva/ui"
	"github.com/vivaui/viva/ui/textview"
)

func historyFilterLabel(k string) string {
	switch k {
	case "fail":
		return "仅失败与取消"
	case "change":
		return "仅安装更新"
	default:
		return "全部记录"
	}
}

func computeHistoryColumns(w float32) [5]float32 {
	// w 为内容区宽度（不含两侧内边距与列间距）
	avail := w - 4*8
	const timeW, durW, opsW = 96.0, 68.0, 120.0
	rem := avail - timeW - durW - opsW
	nameW := float32(rem) * 0.46
	resW := float32(rem) - nameW
	if nameW < 110 {
		nameW = 110
		resW = float32(rem) - nameW
	}
	return [5]float32{timeW, nameW, resW, durW, opsW}
}

// pageTasks 任务与日志页：活动任务卡、最近记录筛选表格、日志与错误详情面板。
func (m *Model) pageTasks() {
	m.refreshHistoryOnlyIfFilterChanged()

	ui.Scroll().Grow(1).FillWidth().Children(func() {
		ui.Column().FillWidth().Gap(12).PadRight(4).Children(func() {
			// 上半部分：正在执行与等待处理
			ui.Row().Height(24).Gap(10).Items(ui.Center).FillWidth().Children(func() {
				ui.Text("正在执行与等待处理").Bold().FontSize(14).Color(m.pal.text)
				ui.Text(fmt.Sprintf("%d 项", len(m.tasks))).FontSize(12).Color(m.pal.accentText)
				ui.Spacer()
				ui.Text("等待确认根目录或等待关闭程序的任务不占用并发名额").Muted().FontSize(12).Ellipsis()
			})
			if len(m.tasks) == 0 {
				ui.Column().FillWidth().Height(42).Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Justify(ui.Center).PadX(12).Children(func() {
					ui.Text("当前没有正在执行或等待处理的任务。").FontSize(12).Muted()
				})
			} else {
				ui.Column().FillWidth().Gap(8).Children(func() {
					for _, t := range m.tasks {
						m.renderTaskCard(t)
					}
				})
			}

			// 下半部分：最近记录
			ui.Column().FillWidth().Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Children(func() {
				ui.Row().Height(42).PadX(12).Gap(8).Items(ui.Center).FillWidth().Children(func() {
					ui.Text("最近记录").Bold().FontSize(13).Shrink(0)
					ui.Select(&m.historyFilter, []string{"all", "fail", "change"}, historyFilterLabel).Width(130).Label("历史记录筛选").Shrink(0)
					ui.Spacer()
					ui.Text("检查成功只更新“最后检查时间”，不写入历史记录").Muted().FontSize(12).Ellipsis()
				})
				availW := ui.PageBounds().Width - 56
				cw := computeHistoryColumns(availW - 20)
				ui.Row().Height(28).Gap(8).PadX(10).Items(ui.Center).FillWidth().Background(m.pal.surf2).Children(func() {
					for i, h := range []string{"时间", "软件与动作", "结果", "耗时", "操作"} {
						ui.Text(h).Width(cw[i]).FontSize(12).Muted().Ellipsis()
					}
				})
				ui.Divider()
				if len(m.history) == 0 {
					ui.Column().Height(80).FillWidth().Items(ui.Center).Justify(ui.Center).Children(func() {
						ui.Text("没有符合条件的记录").FontSize(12).Muted()
					})
				} else {
					ui.List(&m.histList, len(m.history), func(row ui.ListRow) {
						h := m.history[row.Index]
						bg := m.pal.surface
						if h.ID == m.selectedHistoryID && m.selectedTaskID == "" {
							bg = m.pal.selectedBg
						}
						rowBox := row.Element.Height(38).Gap(8).PadX(10).Items(ui.Center).Background(bg)
						rowBox.Children(func() {
							ui.Text(formatHistoryTime(h.Time)).Mono().FontSize(12).Color(m.pal.muted).Width(cw[0]).Ellipsis()
							ui.Text(h.AppName + " · " + appsvc.HistoryActionLabel(h.Action)).FontSize(12).Width(cw[1]).Ellipsis()
							rText, rTone := historyResultView(h)
							ui.Text(rText).FontSize(12).Color(m.pal.toneColor(rTone)).Width(cw[2]).Ellipsis().OverflowTooltip(h.Message)
							ui.Text(formatDurationMS(h.DurationMS)).FontSize(12).Color(m.pal.muted).Width(cw[3]).Ellipsis()
							ui.Row().Width(cw[4]).Gap(6).Items(ui.Center).Children(func() {
								if ui.Button("查看日志").Small().Shrink(0).Clicked() {
									m.selectedHistoryID = h.ID
									m.selectedTaskID = ""
								}
								if h.Result == "fail" {
									if ui.Button("重试").Small().Shrink(0).Clicked() {
										m.retryHistoryEntry(h)
									}
								}
							})
						})
					}).Height(152).FillWidth()
					if m.histList.Changed() {
						idx := m.histList.Selected()
						if idx >= 0 && idx < len(m.history) {
							m.selectedHistoryID = m.history[idx].ID
							m.selectedTaskID = ""
						}
					}
				}
			})

			// 底部：日志与错误详情面板
			m.renderLogDetailPanel()
		})
	})
}

func (m *Model) refreshHistoryOnlyIfFilterChanged() {
	if m.lastHistFilter != m.historyFilter || m.historyStale || m.history == nil {
		m.refreshHistoryOnly()
	}
}

func historyResultView(h domain.HistoryEntry) (text, tone string) {
	msg := h.Message
	switch h.Result {
	case "ok":
		text = "成功：" + msg
		if h.Action == "install" || h.Action == "update" || h.Action == "reinstall" {
			text = "成功：" + msg
		}
		tone = "success"
	case "fail":
		text = "失败：" + msg
		tone = "danger"
	default:
		text = "已取消：" + msg
		tone = "muted"
	}
	if msg == "" {
		text = map[string]string{"ok": "成功", "fail": "失败", "cancel": "已取消"}[h.Result]
	}
	return text, tone
}

func (m *Model) retryHistoryEntry(h domain.HistoryEntry) {
	if h.AppID == "" {
		m.showToast("info", "无法重试", "原软件条目已不在列表中")
		return
	}
	if h.Action == "check" {
		m.svc.CheckAppAsync(h.AppID, true)
		m.showToast("info", "正在重新检查", "已重新发起更新检查")
		return
	}
	v, ok := m.svc.AppViewByID(h.AppID)
	if !ok {
		m.showToast("warning", "无法重试", "该软件条目已被移除，请先重新添加")
		return
	}
	kind := h.Action
	switch kind {
	case "install", "update", "reinstall":
	default:
		kind = ""
	}
	m.startInstallFlow(v, kind)
}

func (m *Model) renderTaskCard(t appsvc.TaskCardInfo) {
	ui.Column().FillWidth().Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Pad(10).Gap(6).Children(func() {
		ui.Row().Height(28).Gap(8).Items(ui.Center).FillWidth().Children(func() {
			ui.Text(t.Title).Bold().FontSize(13).Grow(1).Ellipsis().OverflowTooltip(t.Title)
			tone := "accent"
			if strings.HasPrefix(t.StatusText, "等待") {
				tone = "warning"
			} else if t.StatusText == "排队中" {
				tone = "muted"
			}
			m.renderStatusBadge(t.StatusText, tone)
			// 右侧操作按状态显示
			if t.Status == "waiting_user" {
				btnLabel := "去处理"
				switch t.WaitKind {
				case "root":
					btnLabel = "去确认根目录"
					if t.Message != "" && strings.Contains(t.Message, "内层") {
						btnLabel = "去选择内层组件"
					}
				case "process":
					btnLabel = "去处理运行占用"
				case "dir_conflict":
					btnLabel = "处理目录冲突"
				}
				if actionButton(btnLabel, true, false).Shrink(0).Clicked() {
					m.openWaitModalForApp(t.AppID, t.WaitKind)
				}
			}
			cancelBtn := ui.Button("取消任务").Small().Shrink(0).Disabled(!t.CanCancel)
			if !t.CanCancel {
				cancelBtn = cancelBtn.Tooltip("正在替换目录，请稍候（此阶段不可取消）")
			}
			if cancelBtn.Clicked() {
				m.svc.CancelTask(t.TaskID)
				m.showToast("info", "已请求取消", "正在取消任务并清理临时文件")
			}
		})

		// 阶段步骤条：下载 → 校验 → 解包 → 确认/替换
		steps := []string{"下载", "校验", "解包", "确认/替换"}
		ui.Row().Height(20).Gap(10).Items(ui.Center).FillWidth().Children(func() {
			for i, s := range steps {
				col := m.pal.muted
				lbl := s
				isCur := false
				if t.Status != "waiting_user" && t.Status != "queued" {
					if i < t.StageIndex {
						lbl = "✓ " + s
						col = m.pal.success
					} else if i == t.StageIndex {
						col = m.pal.accentText
						isCur = true
					}
				} else if i == 0 {
					col = m.pal.accentText
					isCur = true
				}
				tb := ui.Text(lbl).FontSize(12).Color(col).Shrink(0)
				if isCur {
					tb = tb.Bold()
				}
				if i < len(steps)-1 {
					ui.Text("→").FontSize(12).Color(m.pal.muted).Shrink(0)
				}
			}
		})

		// 进度条
		ui.Row().Height(8).FillWidth().Items(ui.Center).Children(func() {
			switch {
			case t.Status == "waiting_user":
				// 等待确认根目录：整条黄色静态进度条
				ui.Column().FillWidth().Height(4).Background(m.pal.warning).Radius(2)
			case t.Percent >= 0:
				frac := float32(t.Percent) / 100.0
				if frac > 1 {
					frac = 1
				}
				ui.Progress(frac).FillWidth().Height(4)
			default:
				ui.Row().FillWidth().Height(4).Background(m.pal.track).Radius(2).Children(func() {
					ui.Column().Width(80).Height(4).Background(m.pal.accentSolid).Radius(2)
				})
			}
		})

		detail := taskDetailLine(t)
		ui.Text(detail).FontSize(12).Color(m.pal.text2).Ellipsis().FillWidth().OverflowTooltip(detail)
	})
}

func taskDetailLine(t appsvc.TaskCardInfo) string {
	if t.Status == "waiting_user" && t.WaitKind == "root" && strings.Contains(t.StatusText, "根目录") {
		return "已下载并安全解包到临时目录，等待你确认程序根目录（当前不占并发名额）"
	}
	if t.Percent >= 0 && t.Stage == domain.StageDownload && t.BytesTotal > 0 {
		speed := appsvc.FormatByteSize(int64(t.SpeedBPS)) + "/s"
		return fmt.Sprintf("正在下载 · %d%% · %s · %s / %s", t.Percent, speed, appsvc.FormatByteSize(t.BytesDone), appsvc.FormatByteSize(t.BytesTotal))
	}
	if t.Message != "" {
		return t.Message
	}
	return t.StatusText
}

func (m *Model) currentLogSelection() (title string, logText string, hPtr *domain.HistoryEntry, taskID string) {
	if m.selectedTaskID != "" {
		for _, t := range m.tasks {
			if t.TaskID == m.selectedTaskID {
				return t.Title + " · 实时日志", m.svc.TaskLogTail(t.TaskID), nil, t.TaskID
			}
		}
	}
	var chosen *domain.HistoryEntry
	if m.selectedHistoryID != "" {
		for i := range m.history {
			if m.history[i].ID == m.selectedHistoryID {
				chosen = &m.history[i]
				break
			}
		}
	}
	if chosen == nil {
		if m.selectedTaskID == "" && m.historyFilter == "all" && m.svc.ActiveTaskIDForApp("") == "" {
			// 默认优先显示正在执行的活动任务日志，其次最近一条历史
			if len(m.tasks) > 0 {
				t := m.tasks[0]
				return t.Title + " · 实时日志", m.svc.TaskLogTail(t.TaskID), nil, t.TaskID
			}
		}
		if len(m.history) > 0 {
			chosen = &m.history[0]
			m.selectedHistoryID = chosen.ID
		}
	}
	if chosen != nil {
		title = fmt.Sprintf("%s · %s · %s", chosen.AppName, appsvc.HistoryActionLabel(chosen.Action), formatHistoryTime(chosen.Time))
		return title, m.svc.HistoryLog(*chosen), chosen, ""
	}
	return "尚未选择记录", "当前没有可显示的任务日志。", nil, ""
}

func (m *Model) renderLogDetailPanel() {
	title, logText, hPtr, taskID := m.currentLogSelection()

	ui.Column().FillWidth().Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Pad(10).Gap(8).Children(func() {
		ui.Row().Height(28).Gap(10).Items(ui.Center).FillWidth().Children(func() {
			ui.Text("日志与错误详情").Bold().FontSize(13).Shrink(0)
			ui.Text(title).Muted().FontSize(12).Grow(1).Ellipsis()
			if ui.Button("复制诊断信息（已脱敏）").Small().Shrink(0).Clicked() {
				diag := m.svc.DiagnosticsText(hPtr, taskID)
				if err := m.svc.CopyText(diag); err != nil {
					m.showToast("warning", "复制失败", err.Error())
				} else {
					m.showToast("success", "已复制诊断信息", "已复制包含版本、代理模式、工具检测与脱敏日志的诊断信息")
				}
			}
			if ui.Button("打开日志目录").Small().Shrink(0).Clicked() {
				_ = m.svc.OpenLogsDir()
			}
		})

		if hPtr != nil && hPtr.ErrorCode != "" {
			ui.Column().FillWidth().Background(m.pal.surf2).Border(1, m.pal.dangerSolid).Radius(3).Pad(7).Gap(3).Children(func() {
				ui.Text(fmt.Sprintf("错误码 %s · 阶段 %s", hPtr.ErrorCode, firstNonEmptyUI(hPtr.Stage, "install"))).FontSize(12).Bold().Color(m.pal.dangerText).Ellipsis().FillWidth()
				ui.Text("建议：" + appsvc.AdviceForCode(hPtr.ErrorCode)).FontSize(12).Color(m.pal.text2).Ellipsis().FillWidth().OverflowTooltip(hPtr.Message)
			})
		}

		if logText != m.logSourceText {
			m.logSourceText = logText
			lines := strings.Split(logText, "\n")
			if len(lines) == 0 {
				lines = []string{""}
			}
			m.logLines = textview.Strings(lines)
			m.logRevision++
		}
		ui.Column().FillWidth().Height(132).Background(m.pal.logBg).Border(1, m.pal.border).Radius(4).Pad(4).Children(func() {
			m.logView.Declare(textview.Spec{
				Label:      "任务日志正文（只读，可选择复制）",
				Source:     m.logLines,
				Font:       gfx.TextStyle{Size: 12, Color: m.pal.logText, Mono: true},
				LineHeight: 18,
				PadX:       6,
				PadY:       4,
				Selection:  m.theme.Selection,
				Scroll:     true,
				Wrap:       true,
				Revision:   m.logRevision,
			}).FillWidth().Grow(1)
		})
	})
}

func firstNonEmptyUI(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
