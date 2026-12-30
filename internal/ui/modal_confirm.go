package ui

import (
	"fmt"
	"strings"
	"time"

	appsvc "github.com/qingyu910/ghstash/internal/app"
	"github.com/vivaui/viva/ui"
)

// renderConfirmModals 声明所有非树根/非表单的对话框。
// 每个 Modal 使用独立的 *bool 字段（地址不同 → Viva Modal 作用域隔离），title 永远非空，且始终声明不套外层 if。
func (m *Model) renderConfirmModals() {
	m.renderRenameModal()
	m.renderProcessModal()
	m.renderDirConfModal()
	m.renderPayloadModal()
	m.renderArm64Modal()
	m.renderUninstallModal()
	m.renderRollbackModal()
	m.renderUpdateAllModal()
	m.renderUnsavedSettingsModal()
	m.renderExternalConflictModal()
	m.renderCloseConfirmModal()
	m.renderSimpleModal()
	m.renderInfoModal()
}

func radioOptionRow(pal palette, selected bool, body func()) {
	bd := pal.border
	bg := pal.surface
	if selected {
		bd = pal.accentText
		bg = pal.selectedBg
	}
	ui.Column().FillWidth().Pad(8).Gap(4).Items(ui.Start).Background(bg).Border(1, bd).Radius(4).Children(body)
}

func (m *Model) renderRenameModal() {
	closedByDismiss := ui.Modal(&m.renameModalOpen, "安装目录将发生变化", ui.ModalSpec{
		Width: 580, Description: "名称或上级位置的修改会改变已安装软件的目录路径。",
	}, func() {
		ui.Column().FillWidth().Gap(10).Children(func() {
			ui.Column().FillWidth().Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Pad(10).Gap(4).Children(func() {
				ui.Text("当前安装目录").FontSize(12).Color(m.pal.muted)
				ui.Text(m.renameOldDir).Mono().FontSize(12).Ellipsis().FillWidth().OverflowTooltip(m.renameOldDir)
				ui.Text("修改后的目标目录").FontSize(12).Color(m.pal.muted)
				ui.Text(m.renameNewDir).Mono().Bold().FontSize(12).Color(m.pal.text).Ellipsis().FillWidth().OverflowTooltip(m.renameNewDir)
			})
			ui.RadioGroup().FillWidth().Gap(8).Children(func() {
				radioOptionRow(m.pal, m.renameChoice == "move", func() {
					ui.Radio(&m.renameChoice, "move", "移动文件夹到新路径").FillWidth().Justify(ui.Start)
					ui.Wrap("将现有文件夹移动到新路径，并同步更新安装记录与自建快捷方式目标。同盘直接改名；跨磁盘会先复制校验，再把旧目录移入回收站。新目录已存在或程序运行中时不会执行。").FontSize(12).Color(m.pal.muted).FillWidth()
				})
				radioOptionRow(m.pal, m.renameChoice == "keep", func() {
					ui.Radio(&m.renameChoice, "keep", "保留旧文件夹").FillWidth().Justify(ui.Start)
					ui.Wrap("仅更新名称和设置，文件夹位置不变；后续更新仍写入当前目录 " + m.renameOldDir + "，不会在新目录另装一份。").FontSize(12).Color(m.pal.muted).FillWidth()
				})
				radioOptionRow(m.pal, m.renameChoice == "cancel", func() {
					ui.Radio(&m.renameChoice, "cancel", "取消本次路径相关修改").FillWidth().Justify(ui.Start)
					ui.Wrap("放弃本次名称和上级位置的改动，恢复为修改前的值；表单里的其他设置照常保存。").FontSize(12).Color(m.pal.muted).FillWidth()
				})
			})
		})
	}, func() {
		ui.Row().Gap(8).Items(ui.Center).Justify(ui.End).FillWidth().Children(func() {
			ui.Text("请选择一种处理方式").FontSize(12).Color(m.pal.muted).Grow(1).Ellipsis()
			if ui.Button("返回编辑").Small().Clicked() {
				m.renameModalOpen = false
				m.renameChoice = ""
				m.pendingFormSave = nil
				m.formModalOpen = true // 返回原表单草稿继续编辑
			}
			confirmBtn := actionButton("确认", true, m.renameChoice == "")
			if confirmBtn.Clicked() && m.renameChoice != "" {
				m.confirmRenameChoice()
			}
		})
	})
	if closedByDismiss {
		// Esc / 遮罩 / 叉号被动关闭：不保存名称变更，不改磁盘与配置
		m.renameChoice = ""
		m.pendingFormSave = nil
	}
}

func (m *Model) confirmRenameChoice() {
	if m.pendingFormSave == nil {
		m.renameModalOpen = false
		m.renameChoice = ""
		return
	}
	ps := *m.pendingFormSave
	choice := m.renameChoice
	m.renameSavedCount++
	m.renameModalOpen = false
	m.renameChoice = ""

	switch choice {
	case "move":
		ps.opts.MoveFolder = true
		ps.opts.MoveOldDir = m.renameOldDir
		ps.opts.MoveNewDir = m.renameNewDir
		m.showToast("info", "正在移动文件夹", "正在将安装文件夹移动到新路径，完成后自动保存名称与设置…")
		m.saveFormEntryNowData(ps, false)
	case "keep":
		// 保留旧文件夹：只更新名称与其他设置，不移动目录（installed_dir 保持原样）
		ps.opts.MoveFolder = false
		m.saveFormEntryNowData(ps, false)
	case "cancel":
		// 取消路径相关修改：恢复修改前名称与上级位置，其他表单字段照常保存，且不自动触发安装
		if before, ok := m.svc.AppByID(ps.in.ID); ok {
			ps.in.Name = before.Name
			ps.in.NameLocked = before.NameLocked
			ps.in.InstallRootOverride = before.InstallRootOverride
		}
		ps.opts.MoveFolder = false
		ps.alsoInstall = false
		m.saveFormEntryNowData(ps, false)
	}
}

func (m *Model) renderProcessModal() {
	closedByDismiss := ui.Modal(&m.procModalOpen, "软件正在运行", ui.ModalSpec{
		Width: 620, Description: "进程检测按可执行文件真实路径匹配，可覆盖多进程与后台子进程。",
	}, func() {
		sess, ok := m.svc.SessionInfoForApp(m.procAppID)
		if !ok || sess.Kind != appsvc.SessionKindProcess {
			ui.Text("该任务已不在等待进程处理状态。").Muted().FontSize(12)
			return
		}
		ui.Column().FillWidth().Gap(10).Children(func() {
			ui.Row().FillWidth().Background(m.pal.surf2).Border(1, m.pal.warning).Radius(4).Pad(8).Gap(8).Items(ui.Center).Children(func() {
				ui.Column().Width(3).Height(24).Background(m.pal.warning).Shrink(0)
				ui.Wrap(fmt.Sprintf("检测到 %d 个进程的可执行文件位于安装目录内。替换目录前需要先退出这些程序。", len(sess.Processes))).FontSize(12).Color(m.pal.text).Grow(1)
			})
			ui.Column().FillWidth().Border(1, m.pal.border).Radius(4).Children(func() {
				ui.Row().Height(28).Gap(8).PadX(10).Items(ui.Center).Background(m.pal.surf2).FillWidth().Children(func() {
					ui.Text("进程名").FontSize(12).Color(m.pal.muted).Width(150)
					ui.Text("PID").FontSize(12).Color(m.pal.muted).Width(72)
					ui.Text("可执行文件路径").FontSize(12).Color(m.pal.muted).Grow(1)
				})
				ui.Scroll().Height(156).FillWidth().Children(func() {
					ui.Column().FillWidth().Children(func() {
						for _, p := range sess.Processes {
							ui.Row().Height(30).Gap(8).PadX(10).Items(ui.Center).FillWidth().Children(func() {
								ui.Text(p.Name).Mono().FontSize(12).Width(150).Ellipsis().OverflowTooltip(p.Name)
								ui.Text(fmt.Sprint(p.PID)).Mono().FontSize(12).Color(m.pal.muted).Width(72)
								ui.Text(p.Path).Mono().FontSize(12).Color(m.pal.text2).Grow(1).Ellipsis().OverflowTooltip(p.Path)
							})
						}
					})
				})
			})

			if m.procConfirmKill {
				ui.Column().FillWidth().Background(m.pal.surface).Border(1, m.pal.dangerSolid).Radius(4).Pad(10).Gap(6).Children(func() {
					ui.Text("确认强制结束以下进程？").Bold().FontSize(12).Color(m.pal.dangerText)
					ui.Wrap("强制结束可能导致未保存的数据丢失。执行前会再次核对每个 PID 对应的程序路径仍位于该安装目录内。").FontSize(12).Color(m.pal.text2).FillWidth()
					var items []string
					for _, p := range sess.Processes {
						items = append(items, fmt.Sprintf("%s (PID %d)", p.Name, p.PID))
					}
					ui.Text(strings.Join(items, "，")).Mono().FontSize(12).Color(m.pal.muted).Ellipsis().FillWidth()
					ui.Checkbox(&m.procKillAck, fmt.Sprintf("我确认结束以上 %d 个进程", len(sess.Processes)))
				})
			} else {
				ui.Text("建议在软件内正常退出后点击「重新检测并继续」；工具默认不会自动结束进程。").FontSize(12).Color(m.pal.muted)
			}
		})
	}, func() {
		appID := m.procAppID
		if m.procConfirmKill {
			ui.Row().Gap(8).Justify(ui.End).FillWidth().Children(func() {
				if ui.Button("返回").Small().Clicked() {
					m.procConfirmKill = false
					m.procKillAck = false
				}
				okBtn := solidDangerButton("确认结束进程并继续", !m.procKillAck)
				if okBtn.Clicked() && m.procKillAck {
					m.procModalOpen = false
					m.svc.ResolveWait(appID, appsvc.WaitDecision{Action: "kill"})
					m.showToast("success", "已确认结束进程", "已结束确认的进程，正在重新检测并继续任务")
				}
			})
			return
		}
		ui.Row().Gap(8).Items(ui.Center).Justify(ui.End).FillWidth().Children(func() {
			if ui.Button("取消本次更新").Small().Clicked() {
				m.procModalOpen = false
				m.svc.ResolveWait(appID, appsvc.WaitDecision{Action: "cancel"})
				m.svc.CancelTaskForApp(appID)
			}
			ui.Spacer()
			if ui.Button("结束列出的进程…").Small().DangerOutline().Clicked() {
				m.procConfirmKill = true
				m.procKillAck = false
			}
			if actionButton("重新检测并继续", true, false).Clicked() {
				m.procModalOpen = false
				m.svc.ResolveWait(appID, appsvc.WaitDecision{Action: "retry"})
			}
		})
	})
	if closedByDismiss {
		// 被动收起不取消任务：任务保持 waiting_process
		m.procConfirmKill = false
		m.procKillAck = false
		m.showToast("info", "已收起运行占用窗口", "任务仍在等待处理（不占并发名额），可随时点「去处理」继续")
	}
}

func (m *Model) renderDirConfModal() {
	closedByDismiss := ui.Modal(&m.dirConfModalOpen, "目标目录非空", ui.ModalSpec{
		Width: 580, Description: "该文件夹不是由本工具创建的，安装前需要你决定如何处理。",
	}, func() {
		sess, ok := m.svc.SessionInfoForApp(m.dirConfAppID)
		if !ok || sess.Kind != appsvc.SessionKindDirConf {
			ui.Text("该任务已不在目录冲突等待状态。").Muted().FontSize(12)
			return
		}
		ui.Column().FillWidth().Gap(10).Children(func() {
			ui.Column().FillWidth().Background(m.pal.surf2).Border(1, m.pal.dangerSolid).Radius(4).Pad(10).Gap(4).Children(func() {
				ui.Text("目标目录已存在且不属于本工具管理").Bold().FontSize(12).Color(m.pal.dangerText)
				ui.Text(sess.NonEmptySummary).FontSize(12).Color(m.pal.text2)
				ui.Text(sess.NonEmptyDir).Mono().FontSize(12).Ellipsis().FillWidth().OverflowTooltip(sess.NonEmptyDir)
				ui.Text("本工具不会直接把文件混进未知目录。").FontSize(12).Color(m.pal.text2)
			})
			if len(sess.NonEmptyChildren) > 0 {
				ui.Column().FillWidth().Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Pad(8).Gap(4).Children(func() {
					ui.Text("前 20 个子项").FontSize(12).Color(m.pal.muted)
					ui.Text(strings.Join(sess.NonEmptyChildren, "，")).FontSize(12).Color(m.pal.text2).Ellipsis().FillWidth().OverflowTooltip(strings.Join(sess.NonEmptyChildren, "、"))
				})
			}
			ui.RadioGroup().FillWidth().Gap(8).Children(func() {
				radioOptionRow(m.pal, m.dirConfChoice == "backup", func() {
					ui.Radio(&m.dirConfChoice, "backup", "备份该目录后安装").FillWidth().Justify(ui.Start)
					ui.Wrap("先把现有目录改名为原目录名加 .pre-ghstash-backup-时间戳 后缀，完整保留在同级（不删除、不进回收站），再全新安装。安装失败自动恢复原目录名；成功后保留该备份并告知完整路径。").FontSize(12).Color(m.pal.muted).FillWidth()
				})
				radioOptionRow(m.pal, m.dirConfChoice == "other", func() {
					ui.Radio(&m.dirConfChoice, "other", "返回修改安装位置").FillWidth().Justify(ui.Start)
					ui.Wrap("返回软件编辑窗口并定位到安装位置字段，换一个上级目录再安装。").FontSize(12).Color(m.pal.muted).FillWidth()
				})
				radioOptionRow(m.pal, m.dirConfChoice == "cancel", func() {
					ui.Radio(&m.dirConfChoice, "cancel", "取消").FillWidth().Justify(ui.Start)
					ui.Wrap("放弃本次安装，不改动磁盘上的现有文件。").FontSize(12).Color(m.pal.muted).FillWidth()
				})
			})
		})
	}, func() {
		ui.Row().Gap(8).Items(ui.Center).Justify(ui.End).FillWidth().Children(func() {
			ui.Text("请选择处理方式").FontSize(12).Color(m.pal.muted).Grow(1).Ellipsis()
			if ui.Button("关闭").Small().Clicked() {
				// 仅收起窗口，任务继续等待处理
				m.dirConfModalOpen = false
			}
			okBtn := actionButton("确认", true, m.dirConfChoice == "")
			if okBtn.Clicked() && m.dirConfChoice != "" {
				appID := m.dirConfAppID
				ch := m.dirConfChoice
				m.dirConfModalOpen = false
				m.dirConfChoice = ""
				switch ch {
				case "backup":
					m.svc.ResolveWait(appID, appsvc.WaitDecision{Action: "backup_dir"})
				case "other":
					// back_to_form：worker 取消当前任务并发出事件打开编辑软件窗口定位安装位置
					m.svc.ResolveWait(appID, appsvc.WaitDecision{Action: "back_to_form"})
				default:
					m.svc.ResolveWait(appID, appsvc.WaitDecision{Action: "cancel"})
				}
			}
		})
	})
	if closedByDismiss {
		m.dirConfChoice = ""
	}
}

func (m *Model) renderPayloadModal() {
	closedByDismiss := ui.Modal(&m.payloadModalOpen, "选择内层组件", ui.ModalSpec{
		Width: 620, Description: "外层安装包中有多个可解包的内部组件，请选择作为软件本体的组件。",
	}, func() {
		sess, ok := m.svc.SessionInfoForApp(m.payloadAppID)
		if !ok || sess.Kind != appsvc.SessionKindPayload {
			ui.Text("该任务已不在内层组件选择状态。").Muted().FontSize(12)
			return
		}
		ui.Column().FillWidth().Gap(8).Children(func() {
			if sess.PayloadReason != "" {
				ui.Wrap(sess.PayloadReason).FontSize(12).Color(m.pal.text2).FillWidth()
			}
			ui.RadioGroup().FillWidth().Gap(6).Children(func() {
				for _, c := range sess.Candidates {
					c := c
					sel := m.payloadRel == c.RelPath
					radioOptionRow(m.pal, sel, func() {
						lbl := c.RelPath
						if lbl == "" {
							lbl = c.Name
						}
						ui.Row().Gap(10).Items(ui.Center).FillWidth().Children(func() {
							ui.Radio(&m.payloadRel, c.RelPath, lbl).Justify(ui.Start).Grow(1)
							ui.Text(c.SizeText).FontSize(12).Color(m.pal.muted).Shrink(0)
							if c.IsRuntimeSetup {
								ui.Text("运行库/依赖安装器").FontSize(12).Color(m.pal.warning).Shrink(0)
							}
						})
					})
				}
			})
		})
	}, func() {
		appID := m.payloadAppID
		ui.Row().Gap(8).Items(ui.Center).Justify(ui.End).FillWidth().Children(func() {
			if ui.Button("取消任务").Small().Clicked() {
				m.payloadModalOpen = false
				m.svc.ResolveWait(appID, appsvc.WaitDecision{Action: "cancel"})
				m.svc.CancelTaskForApp(appID)
			}
			ui.Spacer()
			okBtn := actionButton("确认选择并继续", true, m.payloadRel == "")
			if okBtn.Clicked() && m.payloadRel != "" {
				rel := m.payloadRel
				m.payloadModalOpen = false
				m.svc.ResolveWait(appID, appsvc.WaitDecision{Action: "choose", PayloadRel: rel})
			}
		})
	})
	if closedByDismiss {
		// 被动关闭保持任务等待
	}
}

func (m *Model) renderArm64Modal() {
	closedByDismiss := ui.Modal(&m.arm64ModalOpen, "使用 x64 版本兼容运行？", ui.ModalSpec{
		Width: 560, Description: "当前设备为 ARM64 架构，但未找到对应的 arm64 内层包。",
	}, func() {
		sess, _ := m.svc.SessionInfoForApp(m.arm64AppID)
		detail := sess.Arm64X64Detail
		if detail == "" {
			detail = "未找到精确匹配 ARM64 的内层包，安装包内提供了 x64 版本。Windows on ARM 可通过系统兼容层运行多数 x64 桌面软件；是否使用 x64 载荷继续安装？"
		}
		ui.Wrap(detail).FontSize(13).Color(m.pal.text).FillWidth()
	}, func() {
		appID := m.arm64AppID
		ui.Row().Gap(8).Justify(ui.End).FillWidth().Children(func() {
			if ui.Button("取消安装").Small().Clicked() {
				m.arm64ModalOpen = false
				m.svc.ResolveWait(appID, appsvc.WaitDecision{Action: "cancel"})
				m.svc.CancelTaskForApp(appID)
			}
			if actionButton("使用 x64 版本继续安装", true, false).Clicked() {
				m.arm64ModalOpen = false
				m.svc.ResolveWait(appID, appsvc.WaitDecision{Action: "confirm_arm64_x64", AllowArm64: true})
			}
		})
	})
	if closedByDismiss {
	}
}

func (m *Model) renderUninstallModal() {
	closedByDismiss := ui.Modal(&m.uninstallModalOpen, "卸载软件", ui.ModalSpec{
		Width: 580, Description: "执行前会先检查安装目录内是否有正在运行的程序。",
	}, func() {
		p := m.uninstallPreview
		ui.Column().FillWidth().Gap(10).Children(func() {
			if m.uninstallPrevErr != "" {
				ui.Wrap(m.uninstallPrevErr).FontSize(12).Color(m.pal.dangerText).FillWidth()
			}
			ui.Row().FillWidth().Background(m.pal.surf2).Border(1, m.pal.warning).Radius(4).Pad(8).Gap(8).Items(ui.Center).Children(func() {
				ui.Column().Width(3).Height(28).Background(m.pal.warning).Shrink(0)
				ui.Wrap("确认卸载 " + p.AppName + "？以下由本工具管理的文件将移入 Windows 回收站（可在回收站还原），随后从列表移除条目。").FontSize(12).Color(m.pal.text).Grow(1)
			})
			ui.Column().FillWidth().Border(1, m.pal.border).Radius(4).Children(func() {
				if len(p.Items) == 0 {
					ui.Row().Height(36).PadX(10).Items(ui.Center).Children(func() {
						ui.Text("未检测到残留的本地安装目录或自建快捷方式（仍将清理列表记录与状态）。").FontSize(12).Color(m.pal.muted)
					})
				}
				for i, it := range p.Items {
					if i > 0 {
						ui.Divider()
					}
					ui.Column().FillWidth().PadX(10).PadY(6).Gap(2).Children(func() {
						ui.Row().Gap(8).Items(ui.Center).FillWidth().Children(func() {
							ui.Text(it.Label).FontSize(12).Color(m.pal.muted).Grow(1).Ellipsis()
							ui.Text(it.Size).Mono().FontSize(12).Color(m.pal.muted).Shrink(0)
						})
						ui.Text(it.Path).Mono().FontSize(12).Color(m.pal.text2).Ellipsis().FillWidth().OverflowTooltip(it.Path)
					})
				}
			})
			ui.Wrap("不会删除 %APPDATA%、%LOCALAPPDATA% 中的个人配置与数据，也不会动非本工具创建的同名快捷方式。若体积超出回收站容量，Windows 会询问是否永久删除，点「否」即可取消卸载。").FontSize(12).Color(m.pal.muted).FillWidth()
			if p.LargeVolumeWarning != "" {
				ui.Wrap(p.LargeVolumeWarning).FontSize(12).Color(m.pal.warning).FillWidth()
			}
			if m.uninstallConfirmOnly {
				ui.Row().FillWidth().Background(m.pal.surf2).Border(1, m.pal.warning).Radius(4).Pad(8).Gap(8).Children(func() {
					ui.Column().Width(3).Height(34).Background(m.pal.warning).Shrink(0)
					ui.Wrap("仅移除条目，保留文件：将仅从列表删除此条目，保留磁盘上的安装目录、备份和快捷方式。确定？").FontSize(12).Color(m.pal.text).Grow(1)
				})
			}
		})
	}, func() {
		appID := m.uninstallAppID
		name := m.uninstallPreview.AppName
		if m.uninstallConfirmOnly {
			ui.Row().Gap(8).Justify(ui.End).FillWidth().Children(func() {
				if ui.Button("返回").Small().Clicked() {
					m.uninstallConfirmOnly = false
				}
				if solidDangerButton("确定移除条目（保留文件）", false).Clicked() {
					_, err := m.svc.StartUninstallTask(appID, true)
					m.uninstallModalOpen = false
					if err != nil {
						m.showToast("warning", "无法移除条目", err.Error())
						return
					}
					m.showToast("success", "已提交移除条目", "已仅从列表提交移除条目「"+name+"」，磁盘文件保留不动")
				}
			})
			return
		}
		ui.Row().Gap(8).Items(ui.Center).Justify(ui.End).FillWidth().Children(func() {
			if ui.Button("仅移除条目（保留文件）").Small().Link().Clicked() {
				m.uninstallConfirmOnly = true
			}
			ui.Spacer()
			if ui.Button("取消").Small().Clicked() {
				m.uninstallModalOpen = false
			}
			if solidDangerButton("移入回收站并移除条目", false).Clicked() {
				_, err := m.svc.StartUninstallTask(appID, false)
				m.uninstallModalOpen = false
				if err != nil {
					m.showToast("warning", "无法启动卸载", err.Error())
					return
				}
				m.showToast("info", "已开始卸载", "卸载任务已在后台执行，进度与结果见任务页通知")
			}
		})
	})
	if closedByDismiss {
		m.uninstallConfirmOnly = false
	}
}

func (m *Model) renderRollbackModal() {
	closedByDismiss := ui.Modal(&m.rollbackModalOpen, "回滚到上一版本", ui.ModalSpec{
		Width: 480, Description: "软件：" + m.rollbackPreview.AppName + " · 无需重新下载或解包",
	}, func() {
		p := m.rollbackPreview
		ui.Column().FillWidth().Gap(10).Children(func() {
			if m.rollbackPrevErr != "" {
				ui.Wrap(m.rollbackPrevErr).FontSize(12).Color(m.pal.dangerText)
			}
			ui.Row().Gap(10).FillWidth().Children(func() {
				ui.Column().Grow(1).Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Pad(10).Gap(4).Children(func() {
					ui.Text("当前版本").FontSize(12).Color(m.pal.muted)
					ui.Text(p.CurTag).Mono().Bold().FontSize(17).Color(m.pal.text).Ellipsis()
				})
				ui.Column().Grow(1).Background(m.pal.surf2).Border(1, m.pal.accentText).Radius(4).Pad(10).Gap(4).Children(func() {
					ui.Text("恢复为备份版本").FontSize(12).Color(m.pal.muted)
					ui.Text(p.BackupTag).Mono().Bold().FontSize(17).Color(m.pal.accentText).Ellipsis()
				})
			})
			ui.Column().FillWidth().Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Pad(10).Gap(4).Children(func() {
				ui.Row().Items(ui.Center).Justify(ui.Between).FillWidth().Children(func() {
					ui.Text("备份目录").FontSize(12).Color(m.pal.muted)
					ui.Text(p.BackupSize).Mono().FontSize(12).Color(m.pal.muted)
				})
				ui.Text(p.BackupDir).Mono().FontSize(12).Ellipsis().FillWidth().OverflowTooltip(p.BackupDir)
			})
			if p.Unavailable != "" {
				ui.Wrap(p.Unavailable).FontSize(12).Color(m.pal.dangerText).FillWidth()
			}
			ui.Wrap("仅恢复安装目录内的程序文件；存放在 %APPDATA%、%LOCALAPPDATA% 中的软件配置与登录数据不会回滚。若新版软件升级过外部配置格式，回滚后可能需要手动调整配置。").FontSize(12).Color(m.pal.warning).FillWidth()
			ui.Text("当前版本会与备份互换位置，回滚后如需撤销可再次执行回滚。").FontSize(12).Color(m.pal.muted)
		})
	}, func() {
		appID := m.rollbackAppID
		tag := m.rollbackPreview.BackupTag
		ui.Row().Gap(8).Justify(ui.End).FillWidth().Children(func() {
			if ui.Button("取消").Small().Clicked() {
				m.rollbackModalOpen = false
			}
			btn := actionButton("确认回滚到 "+tag, true, !m.rollbackPreview.HasBackup)
			if btn.Clicked() && m.rollbackPreview.HasBackup {
				_, err := m.svc.StartRollbackTask(appID)
				m.rollbackModalOpen = false
				if err != nil {
					m.showToast("warning", "无法回滚", err.Error())
					return
				}
				m.showToast("info", "正在回滚", "正在将当前目录与备份目录互换，无需重新下载")
			}
		})
	})
	if closedByDismiss {
	}
}

func (m *Model) renderUpdateAllModal() {
	updatable := make([]appsvc.AppViewItem, 0)
	for _, v := range m.apps {
		if v.StatusKey == appsvc.VSUpdate && v.PrimaryEnabled {
			updatable = append(updatable, v)
		}
	}
	closedByDismiss := ui.Modal(&m.updateAllModalOpen, "确认批量更新", ui.ModalSpec{
		Width: 480, Description: "批量更新在这里统一确认一次列表",
	}, func() {
		if len(updatable) == 0 {
			ui.Text("当前没有可更新的软件。").Muted().FontSize(12)
			return
		}
		ui.Column().FillWidth().Gap(8).Children(func() {
			ui.Text(fmt.Sprintf("以下 %d 个软件有可用更新，确认后按并发上限依次执行：", len(updatable))).FontSize(12).Color(m.pal.text2).FillWidth()
			ui.Column().FillWidth().Border(1, m.pal.border).Radius(4).Children(func() {
				limit := len(updatable)
				if limit > 8 {
					limit = 8
				}
				for i := 0; i < limit; i++ {
					v := updatable[i]
					if i > 0 {
						ui.Divider()
					}
					ui.Row().Height(30).PadX(10).Gap(8).Items(ui.Center).FillWidth().Children(func() {
						ui.Text(v.Name).FontSize(12).Grow(1).Ellipsis()
						ui.Text(v.VersionDisplay).Mono().FontSize(12).Color(m.pal.muted).Shrink(0)
					})
				}
				if len(updatable) > limit {
					ui.Row().Height(26).PadX(10).Items(ui.Center).Children(func() {
						ui.Text(fmt.Sprintf("… 其余 %d 项同样执行更新", len(updatable)-limit)).FontSize(12).Color(m.pal.muted)
					})
				}
			})
			ui.Wrap("需要重新确认程序根目录或遇到目录占用的软件会单独暂停等待处理，不影响其他软件。").FontSize(12).Color(m.pal.muted).FillWidth()
		})
	}, func() {
		ui.Row().Gap(8).Justify(ui.End).FillWidth().Children(func() {
			if ui.Button("取消").Small().Clicked() {
				m.updateAllModalOpen = false
			}
			btn := actionButton(fmt.Sprintf("开始更新 %d 项", len(updatable)), true, len(updatable) == 0)
			if btn.Clicked() && len(updatable) > 0 {
				m.updateAllModalOpen = false
				started := 0
				for _, v := range updatable {
					if _, err := m.svc.StartInstallTask(v.ID, "update"); err == nil {
						started++
						m.lastActionCallbackCount++
					}
				}
				m.getOrCreateSlotsForCurrentTasks()
				m.refreshSnapshots()
				m.showToast("info", "批量更新已开始", fmt.Sprintf("已提交 %d 个更新任务，将按并发上限依次执行", started))
			}
		})
	})
	if closedByDismiss {
	}
}

func (m *Model) getOrCreateSlotsForCurrentTasks() {
	for _, t := range m.svc.ActiveTaskCards() {
		m.getOrCreateSlot(t.TaskID)
	}
}

func (m *Model) renderUnsavedSettingsModal() {
	closedByDismiss := ui.Modal(&m.unsavedModalOpen, "设置尚未保存", ui.ModalSpec{Width: 460}, func() {
		ui.Text("设置页有尚未保存的修改。离开设置页之前，你想保存这些修改吗？").FontSize(13).Color(m.pal.text)
	}, func() {
		ui.Row().Gap(8).Justify(ui.End).FillWidth().Children(func() {
			if ui.Button("继续编辑").Small().Clicked() {
				m.unsavedModalOpen = false
				m.pendingTab = ""
			}
			if ui.Button("放弃更改").Small().Clicked() {
				target := m.pendingTab
				m.unsavedModalOpen = false
				m.pendingTab = ""
				m.settingsDirty = false
				m.loadSettingsDraft()
				if target != "" {
					m.doSwitchTab(target)
				}
			}
			if actionButton("保存更改", true, false).Clicked() {
				if m.saveSettingsNow(false) {
					target := m.pendingTab
					m.unsavedModalOpen = false
					m.pendingTab = ""
					if target != "" {
						m.doSwitchTab(target)
					}
				}
			}
		})
	})
	if closedByDismiss {
		m.pendingTab = ""
	}
}

func (m *Model) renderExternalConflictModal() {
	closedByDismiss := ui.Modal(&m.extConflictModalOpen, "配置文件已被外部修改", ui.ModalSpec{
		Width: 560, Description: "检测到磁盘文件与进入设置页时的内容不一致",
	}, func() {
		ui.Column().FillWidth().Gap(10).Children(func() {
			msg := m.extConflictMsg
			if msg == "" {
				msg = "磁盘上的 config.toml 已被外部修改。你在设置页编辑期间，文件内容被外部程序改动了。保存前请确认处理方式。"
			}
			ui.Wrap(msg).FontSize(12).Color(m.pal.warning).FillWidth()
			ui.Wrap("「合并并保存」会以磁盘最新文件为基础，只写入你在设置页修改的键值，外部新加的注释和无关段落都会保留（写入前自动备份 .bak）。").FontSize(12).Color(m.pal.muted).FillWidth()
		})
	}, func() {
		ui.Row().Gap(8).Justify(ui.End).FillWidth().Children(func() {
			if ui.Button("取消").Small().Clicked() {
				m.extConflictModalOpen = false
			}
			if ui.Button("重新加载外部版本").Small().Clicked() {
				m.svc.ReloadExternalConfig()
				m.loadSettingsDraft()
				m.extConflictModalOpen = false
				m.showToast("success", "已重新加载", "已放弃当前未保存修改，重新加载了磁盘上的 config.toml")
			}
			if actionButton("合并并保存", true, false).Clicked() {
				if m.saveSettingsNow(true) {
					m.extConflictModalOpen = false
				}
			}
		})
	})
	if closedByDismiss {
	}
}

func (m *Model) renderCloseConfirmModal() {
	runCnt, waitCnt := 0, 0
	for _, t := range m.tasks {
		if t.Status == "waiting_user" {
			waitCnt++
		} else {
			runCnt++
		}
	}
	closedByDismiss := ui.Modal(&m.closeConfirmModalOpen, "仍有任务正在执行或等待处理", ui.ModalSpec{Width: 520}, func() {
		ui.Column().FillWidth().Gap(8).Children(func() {
			ui.Wrap(fmt.Sprintf("当前有 %d 个任务正在执行（含排队），%d 个任务正在等待你的确认。最小化到托盘可让任务继续在后台运行。", runCnt, waitCnt)).FontSize(13).Color(m.pal.text).FillWidth()
			if m.exitWaiting {
				ui.Row().Height(26).Gap(8).Items(ui.Center).Children(func() {
					ui.Spinner().Width(16).Height(16)
					ui.Text("正在取消任务并等待临时目录清理，请稍候…").FontSize(12).Color(m.pal.muted)
				})
			}
		})
	}, func() {
		ui.Row().Gap(8).Items(ui.Center).Justify(ui.End).FillWidth().Children(func() {
			if ui.Button("继续留在本工具").Small().Disabled(m.exitWaiting).Clicked() {
				m.closeConfirmModalOpen = false
			}
			if ui.Button("取消任务并退出").Small().DangerOutline().Disabled(m.exitWaiting).Clicked() {
				m.beginCancelAndExit()
			}
			if actionButton("最小化到托盘继续", true, m.exitWaiting).Clicked() {
				m.minimizeToTray()
			}
		})
	})
	if closedByDismiss {
		// Esc / 点遮罩等同于继续留在本工具
	}
}

func (m *Model) minimizeToTray() {
	m.closeConfirmModalOpen = false
	m.hiddenToTray = true
	if m.win != nil {
		m.win.Hide()
	}
	m.updateTrayTooltip()
	m.showToast("info", "已最小化到系统托盘", "任务继续在后台运行；单击托盘图标可随时恢复主窗口")
}

// beginCancelAndExit 先取消全部可取消任务并由服务层限时等待收尾（swap 阶段不被打断），完成后回到窗口线程调 a.Quit 退出。
func (m *Model) beginCancelAndExit() {
	m.exitWaiting = true
	m.showToast("info", "正在退出", "正在取消任务并等待目录清理，交换中的任务会先完成或回滚…")
	go func() {
		m.svc.Shutdown(8 * time.Second)
		m.postUI(func() {
			m.allowCloseNow = true
			if m.quitApp != nil {
				m.quitApp()
			}
		})
	}()
}

func (m *Model) renderSimpleModal() {
	title := m.simpleTitle
	if strings.TrimSpace(title) == "" {
		title = "确认操作"
	}
	closedByDismiss := ui.Modal(&m.simpleModalOpen, title, ui.ModalSpec{Width: 460}, func() {
		ui.Wrap(m.simpleBody).FontSize(13).Color(m.pal.text).FillWidth()
	}, func() {
		lbl := m.simpleLabel
		if strings.TrimSpace(lbl) == "" {
			lbl = "确认"
		}
		ui.Row().Gap(8).Justify(ui.End).FillWidth().Children(func() {
			if ui.Button("取消").Small().Clicked() {
				m.simpleModalOpen = false
				m.simpleAction = nil
			}
			btn := actionButton(lbl, true, false)
			if m.simpleDanger {
				btn = solidDangerButton(lbl, false)
			}
			if btn.Clicked() {
				fn := m.simpleAction
				m.simpleModalOpen = false
				m.simpleAction = nil
				if fn != nil {
					fn()
				}
			}
		})
	})
	if closedByDismiss {
		m.simpleAction = nil
	}
}

func (m *Model) renderInfoModal() {
	title := m.infoTitle
	if strings.TrimSpace(title) == "" {
		title = "详情"
	}
	ui.Modal(&m.infoModalOpen, title, ui.ModalSpec{Width: 640, Height: 480}, func() {
		lines := strings.Split(m.infoBody, "\n")
		if m.infoLinesCache == m.infoBody && m.infoLines != nil {
			// 复用已拆分切片
		} else {
			m.infoLinesCache = m.infoBody
			m.infoLines = lines
		}
		ui.Column().FillWidth().Height(350).Background(m.pal.logBg).Border(1, m.pal.border).Radius(4).Pad(6).Children(func() {
			m.infoLogView.Declare(textviewSpecForInfo(m.infoLines, m.pal, m.theme.Selection)).FillWidth().Grow(1)
		})
	}, func() {
		ui.Row().Gap(8).Justify(ui.End).FillWidth().Children(func() {
			if ui.Button("复制全部").Small().Clicked() {
				_ = m.svc.CopyText(m.infoBody)
			}
			if actionButton("关闭", true, false).Clicked() {
				m.infoModalOpen = false
			}
		})
	})
}
