package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"

	appsvc "github.com/qingyu910/ghstash/internal/app"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/vivaui/viva/app"
	"github.com/vivaui/viva/ui"
)

func triBoolPtr(sel string) *bool {
	switch sel {
	case "on":
		b := true
		return &b
	case "off":
		b := false
		return &b
	default:
		return nil
	}
}

func triSelFromBool(b *bool) string {
	if b == nil {
		return "inherit"
	}
	if *b {
		return "on"
	}
	return "off"
}

func preSelLabel(sel string, globalPre bool) string {
	switch sel {
	case "on":
		return "包含预览版"
	case "off":
		return "不包含预览版"
	default:
		g := "仅正式版"
		if globalPre {
			g = "包含预览版"
		}
		return "跟随全局（" + g + "）"
	}
}

func installModeLabel(m string, defRoot string) string {
	if m == "override" {
		return "单独指定上级位置"
	}
	return "跟随默认上级位置（" + defRoot + "）"
}

// openAppForm 打开添加（appID==""）或编辑软件对话框。openAdv 展开高级选项。
func (m *Model) openAppForm(appID string, openAdv bool, focusInstallRoot bool) {
	m.formModalOpen = true
	m.formEditID = appID
	m.formAdvOpen = openAdv
	m.formErr = ""
	m.formConflict = false
	m.matchLoading = false
	m.matchDone = false
	m.matchRes = appsvc.MatchPreviewResult{}
	m.matchErrText = ""
	m.matchGen++
	m.selectedCandKw = ""

	gs := m.svc.CurrentSettings()
	if appID != "" {
		a, ok := m.svc.AppByID(appID)
		if !ok {
			m.formModalOpen = false
			m.showToast("warning", "条目不存在", "该软件条目可能已被外部移除")
			return
		}
		m.formDraft = appsvc.AppFormFromEntry(a)
		m.formInstallMode = "default"
		m.formCustomRoot = a.InstallRootOverride
		if a.InstallRootOverride != "" {
			m.formInstallMode = "override"
		}
		if m.formCustomRoot == "" {
			m.formCustomRoot = gs.DefaultInstallRoot
		}
		m.fPreSel = triSelFromBool(a.IncludePrerelease)
		m.fCarrySel = triSelFromBool(a.CarryUserChanges)
		m.fPkgSel = a.PackagePreference
		if m.fPkgSel == "" {
			m.fPkgSel = "inherit"
		}
		m.fArchSel = a.Arch
		if m.fArchSel == "" {
			m.fArchSel = "auto"
		}
		m.fExtSel = a.Extractor
		if m.fExtSel == "" {
			m.fExtSel = "auto"
		}
	} else {
		m.formDraft = appsvc.AppFormInput{Arch: "auto", Extractor: "auto", PackagePreference: ""}
		m.formInstallMode = "default"
		m.formCustomRoot = gs.DefaultInstallRoot
		m.fPreSel = "inherit"
		m.fCarrySel = "inherit"
		m.fPkgSel = "inherit"
		m.fArchSel = "auto"
		m.fExtSel = "auto"
	}
	m.prevFPkgSel = m.fPkgSel
	m.prevFExtSel = m.fExtSel
	m.formBaseHash = m.svc.AppsBaseHash()
	m.prevFormRepo = m.formDraft.Repo
	m.prevFormName = m.formDraft.Name
}

// resetFormProjectName 点击「恢复项目名」：按当前仓库地址取项目名并解除手动锁定。
func (m *Model) resetFormProjectName() {
	canonical, rn, err := appsvc.ParseRepoInputCanonical(m.formDraft.Repo)
	_ = canonical
	if err == nil {
		m.formDraft.Name = rn
	} else {
		m.formDraft.Name = ""
	}
	m.formDraft.NameLocked = false
	// 同步 prev* 快照，避免绘制后 diff 把程序性回填误判为用户输入重新加锁
	m.prevFormName = m.formDraft.Name
	m.prevFormRepo = m.formDraft.Repo
}

// syncFormNameLock 在声明 repo 与 name 两个 TextField 之后调用（此时用户输入已写入 *string）。
// 规则：未锁定且 URL 变化 → 名称自动跟随仓库名；名称被用户直接修改 → 锁定名称；锁定后 URL 变化 → 保持名称。
func (m *Model) syncFormNameLock() {
	repoChanged := m.formDraft.Repo != m.prevFormRepo
	nameBeforeSync := m.formDraft.Name
	prevName := m.prevFormName

	if repoChanged && !m.formDraft.NameLocked {
		if _, rn, err := appsvc.ParseRepoInputCanonical(m.formDraft.Repo); err == nil {
			m.formDraft.Name = rn
		} else {
			m.formDraft.Name = ""
		}
	}
	if m.formDraft.Name != prevName {
		programmaticFollow := repoChanged && m.formDraft.Name != nameBeforeSync
		if !programmaticFollow {
			// 用户在名称框里输入/粘贴/删除了字符 → 锁定
			m.formDraft.NameLocked = true
		}
	}
	m.prevFormRepo = m.formDraft.Repo
	m.prevFormName = m.formDraft.Name
}

// syncPkgExtLinkage 双向联动「包类型优先级」与「解包器」：
// - 包类型选「只选单体 EXE（不解包）」(exe_only) ⇔ 解包器选「不解包（单体 EXE 直通）」(none)；
// - 从直通切回普通选项：包类型回「跟随全局」(inherit)，解包器回「自动识别并允许兜底」(auto)；
// - 用 prev 快照识别本次是哪一侧被用户修改，幂等可在一帧内多次调用。
func (m *Model) syncPkgExtLinkage() {
	pkgChanged := m.fPkgSel != m.prevFPkgSel
	extChanged := m.fExtSel != m.prevFExtSel
	switch {
	case pkgChanged:
		if m.fPkgSel == domain.PkgExeOnly {
			m.fExtSel = domain.ExtractorNone
		} else if m.fExtSel == domain.ExtractorNone {
			m.fExtSel = domain.ExtractorAuto
		}
	case extChanged:
		if m.fExtSel == domain.ExtractorNone {
			m.fPkgSel = domain.PkgExeOnly
		} else if m.fPkgSel == domain.PkgExeOnly {
			m.fPkgSel = "inherit"
		}
	default:
		// 外部脚本或测试直接改了字段但未同步 prev 时按直通不变量兜底归一
		if m.fPkgSel == domain.PkgExeOnly || m.fExtSel == domain.ExtractorNone {
			m.fPkgSel = domain.PkgExeOnly
			m.fExtSel = domain.ExtractorNone
		}
	}
	m.prevFPkgSel = m.fPkgSel
	m.prevFExtSel = m.fExtSel
}

func (m *Model) formDraftToInput() appsvc.AppFormInput {
	m.syncPkgExtLinkage()
	in := m.formDraft
	in.Name = strings.TrimSpace(in.Name)
	if m.formInstallMode == "override" {
		in.InstallRootOverride = strings.TrimSpace(m.formCustomRoot)
	} else {
		in.InstallRootOverride = ""
	}
	if m.fPkgSel == "inherit" {
		in.PackagePreference = ""
	} else {
		in.PackagePreference = m.fPkgSel
	}
	in.IncludePrerelease = triBoolPtr(m.fPreSel)
	in.CarryUserChanges = triBoolPtr(m.fCarrySel)
	in.Arch = m.fArchSel
	if in.Arch == "" {
		in.Arch = domain.ArchAuto
	}
	in.Extractor = m.fExtSel
	if in.Extractor == "" {
		in.Extractor = domain.ExtractorAuto
	}
	return in
}

func (m *Model) renderFormModal() {
	title := "添加软件"
	if m.formEditID != "" {
		name := m.formEditID
		if a, ok := m.svc.AppByID(m.formEditID); ok {
			name = a.Name
		}
		title = "编辑软件 · " + name
	}
	closedByDismiss := ui.Modal(&m.formModalOpen, title, ui.ModalSpec{
		Width: 780, Height: 660,
		Description: "仅带 * 为必填。名称默认取自仓库名，手动修改后会锁定；保存后写入 apps.json。",
	}, func() { m.renderFormModalBody() }, func() { m.renderFormModalFooter() })
	if closedByDismiss {
		// Esc / 遮罩 / 叉号被动关闭：丢弃未保存草稿，已有条目数据不动
		m.matchGen++
		m.formErr = ""
		m.formConflict = false
		m.pendingFormSave = nil
	}
}

func (m *Model) renderFormModalBody() {
	gs := m.svc.CurrentSettings()
	fh := float32(ui.PageBounds().Height) - 230
	if fh > 470 {
		fh = 470
	}
	if fh < 280 {
		fh = 280
	}
	ui.Scroll().FillWidth().Height(fh).Children(func() {
		ui.Column().FillWidth().Gap(10).PadRight(6).Children(func() {
			if m.formErr != "" {
				ui.Column().FillWidth().Background(m.pal.surf2).Border(1, m.pal.dangerSolid).Radius(4).Pad(8).Gap(6).Children(func() {
					ui.Wrap(m.formErr).FontSize(12).Color(m.pal.dangerText).FillWidth()
					if m.formConflict {
						ui.Row().Gap(8).Height(26).Children(func() {
							if actionButton("合并并保存", true, false).Clicked() {
								m.saveFormEntryNow(false, true)
							}
							if ui.Button("重新加载磁盘版本").Small().Clicked() {
								m.reloadAppFormFromDisk()
							}
						})
					}
				})
			}

			// 第一行：仓库地址 + 软件名称（含锁图标与恢复项目名）
			ui.Row().Gap(14).FillWidth().Children(func() {
				ui.Column().Grow(1).Gap(4).Children(func() {
					ui.Text("GitHub 仓库地址 *").FontSize(12).Color(m.pal.text2)
					ui.TextField(&m.formDraft.Repo, "GitHub 仓库地址 *", "https://github.com/owner/repo").FillWidth().Mono()
					hint, tone := repoHintForInput(m.formDraft.Repo)
					col := m.pal.muted
					if tone == "success" {
						col = m.pal.success
					} else if tone == "danger" {
						col = m.pal.dangerText
					}
					ui.Text(hint).FontSize(12).Color(col).Ellipsis().FillWidth()
				})
				ui.Column().Grow(1).Gap(4).Children(func() {
					ui.Text("软件名称 *").FontSize(12).Color(m.pal.text2)
					ui.Row().Gap(6).FillWidth().Items(ui.Center).Children(func() {
						if m.formDraft.NameLocked {
							ui.Icon(iconLock).Width(13).Height(13).Color(m.pal.muted).Shrink(0).OverflowTooltip("名称已手动锁定")
						}
						ui.TextField(&m.formDraft.Name, "软件名称 *", "默认取仓库名").Grow(1)
						if ui.Button("恢复项目名").Small().Shrink(0).Tooltip("使用仓库名并解除手动锁定").Clicked() {
							m.resetFormProjectName()
						}
					})
					hint, tone := nameHintForInput(m.formDraft.Name, m.formDraft.NameLocked)
					col := m.pal.muted
					if tone == "danger" {
						col = m.pal.dangerText
					}
					ui.Text(hint).FontSize(12).Color(col).Ellipsis().FillWidth()
				})
			})
			// 两个输入框声明完成后同步名称跟随/锁定逻辑
			m.syncFormNameLock()

			// 安装位置预览盒
			ui.Column().FillWidth().Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Pad(10).Gap(8).Children(func() {
				ui.Row().Gap(12).FillWidth().Items(ui.Center).Children(func() {
					ui.Column().Grow(1).Gap(4).Children(func() {
						ui.Text("安装位置").FontSize(12).Color(m.pal.muted)
						ui.Select(&m.formInstallMode, []string{"default", "override"}, func(mode string) string { return installModeLabel(mode, gs.DefaultInstallRoot) }).Label("安装位置").FillWidth()
					})
					if m.formInstallMode == "override" {
						ui.Column().Grow(1).Gap(4).Children(func() {
							ui.Text("上级目录").FontSize(12).Color(m.pal.muted)
							ui.Row().Gap(6).FillWidth().Items(ui.Center).Children(func() {
								ui.TextField(&m.formCustomRoot, "上级目录", "例如 D:\\Apps").Grow(1).Mono()
								if ui.Button("浏览…").Small().Shrink(0).Clicked() {
									initDir := m.formCustomRoot
									ui.After(func() {
										picked, err := app.OpenDirectory(app.OpenDirectoryOptions{Title: "选择软件上级目录", InitialDirectory: initDir})
										if err == nil {
											m.postUI(func() { m.formCustomRoot = picked })
										}
									})
								}
							})
						})
					}
				})
				target := computeFinalTargetPreview(gs.DefaultInstallRoot, m.formInstallMode, m.formCustomRoot, m.formDraft.Name)
				ui.Row().Gap(8).FillWidth().Items(ui.Center).Children(func() {
					ui.Text("最终安装目录：").FontSize(12).Color(m.pal.muted).Shrink(0)
					ui.Text(target).Mono().Bold().FontSize(12).Color(m.pal.text).Grow(1).Ellipsis().OverflowTooltip(target)
				})
				ui.Text("会在所选上级目录下新建一层以软件名称命名的文件夹。").FontSize(12).Color(m.pal.muted)
			})

			// 高级选项折叠区
			advBtn := ui.Button("高级选项").Ghost().FillWidth().Justify(ui.Start).Children(func() {
				ic := iconChevronRight
				if m.formAdvOpen {
					ic = iconChevronDown
				}
				ui.Icon(ic).Width(14).Height(14).Color(m.pal.muted)
				ui.Text("高级选项").FontSize(13).Bold().Color(m.pal.text)
				ui.Text("（通常保持默认即可）").FontSize(12).Color(m.pal.muted)
			})
			if advBtn.Clicked() {
				m.formAdvOpen = !m.formAdvOpen
			}
			if m.formAdvOpen {
				m.renderFormAdvanced(gs)
			}

			// 资源匹配预览盒
			m.renderFormMatchBox()
		})
	})
}

func (m *Model) renderFormAdvanced(gs domain.Settings) {
	ui.Column().FillWidth().Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Pad(10).Gap(10).Children(func() {
		ui.Row().Gap(12).FillWidth().Children(func() {
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("预览版").FontSize(12).Color(m.pal.muted)
				ui.Select(&m.fPreSel, []string{"inherit", "off", "on"}, func(s string) string { return preSelLabel(s, gs.IncludePrerelease) }).Label("预览版").FillWidth()
			})
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("目标架构").FontSize(12).Color(m.pal.muted)
				archLbl := func(s string) string {
					return map[string]string{"auto": "auto（跟随本机）", "x64": "x64 / amd64", "arm64": "arm64 / aarch64", "x86": "x86 / 32 位"}[s]
				}
				ui.Select(&m.fArchSel, []string{"auto", "x64", "arm64", "x86"}, archLbl).Label("目标架构").FillWidth()
			})
		})
		ui.Row().Gap(12).FillWidth().Children(func() {
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("包类型优先级").FontSize(12).Color(m.pal.muted)
				prefLbl := func(s string) string {
					return map[string]string{
						"inherit": "跟随全局", "archive_first": "优先 ZIP / 7z",
						"exe_first": "优先离线 NSIS EXE", "archive_only": "只用 ZIP / 7z",
						domain.PkgExeOnly: "只选单体 EXE（不解包）",
					}[s]
				}
				ui.Select(&m.fPkgSel, []string{"inherit", "archive_first", "exe_first", "archive_only", domain.PkgExeOnly}, prefLbl).Label("包类型优先级").FillWidth()
				m.syncPkgExtLinkage()
			})
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("解包器").FontSize(12).Color(m.pal.muted)
				extLbl := func(s string) string {
					return map[string]string{
						"auto": "自动识别并允许兜底", "7z": "只用 7z",
						"innounp": "只用 innounp", "dark": "只用 dark",
						domain.ExtractorNone: "不解包（单体 EXE 直通）",
					}[s]
				}
				ui.Select(&m.fExtSel, []string{"auto", "7z", "innounp", "dark", domain.ExtractorNone}, extLbl).Label("解包器").FillWidth()
				m.syncPkgExtLinkage()
			})
		})
		if m.fPkgSel == domain.PkgExeOnly || m.fExtSel == domain.ExtractorNone {
			ui.Column().FillWidth().Background(m.pal.surf2).Border(1, m.pal.border).Radius(4).Pad(8).Gap(3).Children(func() {
				ui.Wrap("单体 EXE 直通：只匹配 .exe（排除 ZIP/7z/MSI 与 Web Setup），下载校验后不解包、无需 7-Zip、免根目录确认，原样复制为「软件名称.exe」（可在下方「启动文件」改名）。").FontSize(12).Color(m.pal.text2).FillWidth()
				ui.Wrap("绝不自动运行该 EXE；若它是安装器（setup/installer）而非绿色单体版，点「启动」会打开它自己的安装向导，可用关键词排除 setup。").FontSize(12).Color(m.pal.warning).FillWidth()
			})
		}
		ui.Row().Gap(12).FillWidth().Children(func() {
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("附加包含关键词").FontSize(12).Color(m.pal.muted)
				ui.TextField(&m.formDraft.IncludeKeywordsText, "附加包含关键词", "如 portable, x64|amd64").FillWidth().Mono()
				ui.Text("逗号分隔表示同时满足，竖线 | 表示任一满足").FontSize(12).Color(m.pal.muted).Ellipsis()
			})
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("附加排除关键词").FontSize(12).Color(m.pal.muted)
				ui.TextField(&m.formDraft.ExcludeKeywordsText, "附加排除关键词", "默认已排除 Web Setup、blockmap").FillWidth()
			})
		})
		ui.Row().Gap(12).FillWidth().Children(func() {
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("自动带回用户文件").FontSize(12).Color(m.pal.muted)
				cLbl := func(s string) string {
					return map[string]string{"inherit": "跟随全局", "on": "开启", "off": "关闭"}[s]
				}
				ui.Select(&m.fCarrySel, []string{"inherit", "on", "off"}, cLbl).Label("自动带回用户文件").FillWidth()
			})
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("额外保留路径").FontSize(12).Color(m.pal.muted)
				ui.TextField(&m.formDraft.PreserveExtraPathsText, "额外保留路径", "如 config, data（相对路径，逗号分隔）").FillWidth().Mono()
			})
		})
		ui.Row().Gap(12).FillWidth().Children(func() {
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("启动文件（相对路径，可选）").FontSize(12).Color(m.pal.muted)
				lfHint := "如 bin/tool.exe，留空自动识别"
				if m.fPkgSel == domain.PkgExeOnly || m.fExtSel == domain.ExtractorNone {
					lfHint = "默认 <软件名称>.exe；直通时可填 bin/tool.exe 改名"
				}
				ui.TextField(&m.formDraft.LaunchFile, "启动文件（相对路径，可选）", lfHint).FillWidth().Mono()
			})
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("便携启动").FontSize(12).Color(m.pal.muted)
				ui.Checkbox(&m.formDraft.InjectPortableEnv, "启动时注入 PORTABLE_EXECUTABLE_DIR").Tooltip("开启后软件可能把便携配置写入安装目录，本工具更新时会通过基线对比保留它们").Height(34)
			})
		})
		ui.Row().Gap(18).Height(26).Items(ui.Center).FillWidth().Children(func() {
			ui.Checkbox(&m.formDraft.ShortcutStartMenu, "开始菜单快捷方式").Shrink(0)
			ui.Checkbox(&m.formDraft.ShortcutDesktop, "桌面快捷方式").Shrink(0)
			ui.Text("只管理由本工具创建的快捷方式").FontSize(12).Color(m.pal.muted).Ellipsis()
		})
		ui.Row().Gap(8).Items(ui.Center).FillWidth().Children(func() {
			ui.Text("备注").FontSize(12).Color(m.pal.muted).Shrink(0)
			ui.TextField(&m.formDraft.Note, "备注", "可选").Grow(1)
		})
	})
}

func (m *Model) renderFormMatchBox() {
	ui.Column().FillWidth().Background(m.pal.surface).Border(1, m.pal.border).Radius(4).Pad(10).Gap(8).Children(func() {
		ui.Row().Height(28).Gap(8).Items(ui.Center).FillWidth().Children(func() {
			ui.Text("资源匹配预览").Bold().FontSize(13).Shrink(0)
			ui.Spacer()
			mb := ui.Button("测试匹配").Small().Shrink(0).Disabled(m.matchLoading)
			if m.matchLoading {
				mb = mb.Children(func() { ui.Text("查询中…") })
			}
			if mb.Clicked() && !m.matchLoading {
				m.startMatchPreview(false)
			}
		})

		switch {
		case m.matchLoading:
			ui.Row().Height(28).Gap(8).Items(ui.Center).Children(func() {
				ui.Spinner().Width(14).Height(14)
				ui.Text("正在读取公开 Release 列表与附件信息…").FontSize(12).Color(m.pal.muted)
			})
		case !m.matchDone:
			ui.Text("点击「测试匹配」预览将下载的附件。输入地址时不会自动请求 GitHub。").FontSize(12).Color(m.pal.muted)
		case m.matchErrText != "":
			ui.Wrap("匹配未通过：" + m.matchErrText).FontSize(12).Color(m.pal.warning).FillWidth()
		case m.matchRes.OK:
			r := m.matchRes
			ui.Column().FillWidth().Gap(5).Children(func() {
				ui.Row().Gap(8).Items(ui.Center).FillWidth().Children(func() {
					m.renderStatusBadge("唯一匹配", "success")
					ui.Text(r.SelectedName).Mono().FontSize(12).Bold().Grow(1).Ellipsis().OverflowTooltip(r.SelectedName)
					ui.Text(appsvc.FormatByteSize(r.SelectedSize)).FontSize(12).Color(m.pal.muted).Shrink(0)
				})
				digestNote := "仅大小校验（作者未提供摘要）"
				if r.HasDigest {
					digestNote = "SHA-256 已校验（GitHub 摘要）"
				}
				msg := fmt.Sprintf("目标版本 %s（%s）→ %s。来源：%s", r.Tag, map[bool]string{true: "预览版", false: "正式版"}[r.Prerelease], digestNote, map[bool]string{true: "本地缓存 Release 列表", false: "GitHub API"}[r.FromCache])
				ui.Text(msg).FontSize(12).Color(m.pal.text2).Ellipsis().FillWidth().OverflowTooltip(msg)
				ui.Text("排除统计：" + r.ExcludedSummary).FontSize(12).Color(m.pal.muted).Ellipsis().FillWidth()
				for _, w := range r.Warnings {
					ui.Wrap("提示：" + w).FontSize(12).Color(m.pal.warning).FillWidth()
				}
			})
		case m.matchRes.Status == "ambiguous":
			r := m.matchRes
			ui.Column().FillWidth().Gap(6).Children(func() {
				ui.Text("有多个附件得分相同，无法自动选定").FontSize(12).Bold().Color(m.pal.warning)
				ui.Text("选择其中一个可提取区分关键词填入包含关键词，或直接在高级选项里修改关键词。").FontSize(12).Color(m.pal.muted)
				for i, c := range r.Candidates {
					if i >= 4 {
						break
					}
					ui.Radio(&m.selectedCandKw, c.Name, c.Name).FillWidth().Justify(ui.Start).Tooltip(c.Name)
				}
				if actionButton("生成关键词并重测", true, m.selectedCandKw == "").Clicked() {
					others := []string{}
					for _, c := range r.Candidates {
						if c.Name != m.selectedCandKw {
							others = append(others, c.Name)
						}
					}
					kw := suggestKeywordFromCandidate(m.selectedCandKw, others)
					if kw != "" {
						m.formDraft.IncludeKeywordsText = mergeIncludeKeyword(m.formDraft.IncludeKeywordsText, kw)
						m.formAdvOpen = true
						m.selectedCandKw = ""
						m.showToast("info", "已加入包含关键词", "已加入关键词「"+kw+"」并重新测试匹配")
						m.startMatchPreview(true)
					} else {
						m.showToast("info", "请手动补充关键词", "未能自动提取区分词，请直接在高级选项中填写包含关键词")
					}
				}
			})
		default:
			msg := m.matchRes.Message
			if m.matchRes.Status == "no_asset" || msg == "" {
				msg = "没有匹配的安装包。排除联网下载器（Web Setup）、校验文件和非目标架构附件后没有剩余候选。如果该仓库只发布预览版，可在高级选项中开启「包含预览版」。"
			}
			ui.Wrap(msg).FontSize(12).Color(m.pal.warning).FillWidth()
			if m.matchRes.ExcludedSummary != "" {
				ui.Text("排除统计：" + m.matchRes.ExcludedSummary).FontSize(12).Color(m.pal.muted).Ellipsis()
			}
		}
	})
}

func (m *Model) renderFormModalFooter() {
	primaryLbl := "保存并安装"
	if m.formEditID != "" {
		primaryLbl = "保存并更新"
	}
	ui.Row().Gap(8).Justify(ui.End).Items(ui.Center).FillWidth().Children(func() {
		if ui.Button("取消").Small().Clicked() {
			m.formModalOpen = false
			m.matchGen++
			m.pendingFormSave = nil
		}
		if ui.Button("仅保存").Small().Clicked() {
			m.commitFormModal(false)
		}
		if actionButton(primaryLbl, true, false).Clicked() {
			m.commitFormModal(true)
		}
	})
}

func (m *Model) reloadAppFormFromDisk() {
	m.svc.ReloadExternalConfig()
	m.formConflict = false
	m.formErr = ""
	m.formBaseHash = m.svc.AppsBaseHash()
	if m.formEditID != "" {
		if a, ok := m.svc.AppByID(m.formEditID); ok {
			curRepo, curName, curLocked := m.formDraft.Repo, m.formDraft.Name, m.formDraft.NameLocked
			m.openAppForm(a.ID, m.formAdvOpen, false)
			// 保留用户当前输入的仓库与名称便于对照，其余以磁盘最新为准
			m.formDraft.Repo = curRepo
			m.formDraft.Name = curName
			m.formDraft.NameLocked = curLocked
			m.prevFormRepo = curRepo
			m.prevFormName = curName
			return
		}
	}
	m.formModalOpen = false
}

// commitFormModal 校验表单并按需衔接「改名三选一」或直接保存。
func (m *Model) commitFormModal(alsoInstall bool) {
	in := m.formDraftToInput()

	_, repoName, err := appsvc.ParseRepoInputCanonical(in.Repo)
	if err != nil {
		m.formErr = "请填写 https://github.com/所有者/仓库名，或直接粘贴 所有者/仓库名（仅支持公开仓库）。"
		m.formModalOpen = true
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = repoName
		in.Name = name
	}
	if _, serr := domain.SanitizeDirName(name); serr != nil {
		m.formErr = domain.AsAppError(serr, domain.ErrRepoURLInvalid, "name").Message
		m.formModalOpen = true
		return
	}

	effRoot := m.svc.CurrentSettings().DefaultInstallRoot
	if in.InstallRootOverride != "" {
		r, rerr := appsvc.ValidateTargetRootInput(in.InstallRootOverride)
		if rerr != nil {
			m.formErr = rerr.Error()
			m.formModalOpen = true
			return
		}
		effRoot = r
	} else {
		effRoot = domain.ExpandEnvString(effRoot)
	}
	safeName, _ := domain.SanitizeDirName(name)
	targetDir := filepath.Clean(filepath.Join(effRoot, safeName))

	// 同名与目标目录冲突预检（与服务层双重校验一致，提前给出表单内提示）
	for _, other := range m.svc.SnapshotApps() {
		if other.ID == m.formEditID {
			continue
		}
		if strings.EqualFold(other.Name, name) {
			m.formErr = fmt.Sprintf("已存在同名软件「%s」，请换一个名称避免目录冲突。", other.Name)
			m.formModalOpen = true
			return
		}
		if strings.EqualFold(filepath.Clean(other.InstallDir), targetDir) {
			m.formErr = fmt.Sprintf("该安装目录已被条目「%s」使用，请修改软件名称或上级位置。", other.Name)
			m.formModalOpen = true
			return
		}
	}

	opts := appsvc.SaveAppFormOptions{BaseHash: m.formBaseHash}
	ps := pendingFormSaveData{in: in, opts: opts, alsoInstall: alsoInstall}

	if m.formEditID != "" {
		if before, ok := m.svc.AppByID(m.formEditID); ok {
			if need, expected := m.svc.NeedsRenameDecision(before, in); need {
				oldDir := ""
				if v, ok := m.svc.AppViewByID(m.formEditID); ok {
					oldDir = v.InstallDir
				}
				m.renameOldDir = oldDir
				m.renameNewDir = expected
				m.renameChoice = ""
				m.pendingFormSave = &ps
				m.formModalOpen = false // 切到改名三选一弹窗；返回编辑可回到原草稿
				m.renameModalOpen = true
				return
			}
		}
	}
	m.saveFormEntryNowData(ps, false)
}

func (m *Model) saveFormEntryNow(fromConflictButton bool, merge bool) {
	_ = fromConflictButton
	in := m.formDraftToInput()
	ps := pendingFormSaveData{
		in:          in,
		opts:        appsvc.SaveAppFormOptions{BaseHash: m.formBaseHash, Merge: merge},
		alsoInstall: false,
	}
	m.saveFormEntryNowData(ps, merge)
}

func (m *Model) saveFormEntryNowData(ps pendingFormSaveData, merge bool) {
	opts := ps.opts
	opts.Merge = merge
	if opts.BaseHash == "" {
		opts.BaseHash = m.svc.AppsBaseHash()
	}
	in := ps.in
	applyResult := func(entry domain.AppEntry, err error) {
		if err != nil {
			ae := domain.AsAppError(err, "", "save_app")
			if ae.Code == domain.ErrConfigConflict {
				// 保持/打开表单并显示冲突三选（合并保存 / 重新加载磁盘版本）
				m.formConflict = true
				m.formErr = ae.Message
				m.formModalOpen = true
				return
			}
			m.formErr = ae.Message
			if m.formEditID == "" || !m.renameModalOpen {
				m.formModalOpen = true
			}
			m.showToast("error", "保存失败", ae.Message)
			return
		}
		m.formModalOpen = false
		m.renameModalOpen = false
		m.formConflict = false
		m.formErr = ""
		m.pendingFormSave = nil
		m.lastSavedName = entry.Name
		m.lastSavedNameLocked = entry.NameLocked
		m.selectedID = entry.ID
		m.refreshSnapshots()
		if !ps.alsoInstall && !opts.MoveFolder {
			m.showToast("success", "已保存", "已保存「"+entry.Name+"」的设置到 apps.json")
		}
		if ps.alsoInstall {
			if v, ok := m.svc.AppViewByID(entry.ID); ok {
				m.startInstallFlow(v, "")
			}
		}
	}

	if opts.MoveFolder && opts.MoveOldDir != "" && opts.MoveNewDir != "" {
		// 跨卷迁移可能复制大量文件：后台 worker 执行，完成后投递回窗口线程
		go func() {
			entry, err := m.svc.SaveAppForm(context.Background(), in, opts)
			m.postUI(func() { applyResult(entry, err) })
		}()
		return
	}
	entry, err := m.svc.SaveAppForm(context.Background(), in, opts)
	applyResult(entry, err)
}

// suggestKeywordFromCandidate 从候选文件名中提取与其他候选不同的有辨识度关键词（纯函数，便于测试）。
func suggestKeywordFromCandidate(picked string, others []string) string {
	splitTokens := func(s string) []string {
		return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
			return !(unicode.IsLetter(r) || unicode.IsDigit(r))
		})
	}
	otherTokens := map[string]int{}
	for _, o := range others {
		for _, t := range splitTokens(o) {
			otherTokens[t]++
		}
	}
	generic := map[string]bool{
		"win": true, "windows": true, "win64": true, "x64": true, "amd64": true, "x86_64": true,
		"x86": true, "32": true, "64": true, "setup": true, "installer": true, "exe": true, "zip": true,
		"7z": true, "msi": true, "app": true, "pc": true,
	}
	cands := splitTokens(picked)
	// 优先语义明确的发行变体词
	preferred := []string{"portable", "full", "lite", "minimal", "standard", "offline", "online", "stable", "beta", "cli", "gui"}
	for _, want := range preferred {
		for _, t := range cands {
			if t == want && otherTokens[t] == 0 {
				return want
			}
		}
	}
	for _, t := range cands {
		if len(t) >= 3 && otherTokens[t] == 0 && !generic[t] {
			// 排除纯数字与版本号段
			allDigit := true
			for _, r := range t {
				if r < '0' || r > '9' {
					allDigit = false
					break
				}
			}
			if !allDigit && !strings.HasPrefix(t, "v20") {
				return t
			}
		}
	}
	return ""
}

func mergeIncludeKeyword(cur, kw string) string {
	cur = strings.TrimSpace(cur)
	if cur == "" {
		return kw
	}
	for _, part := range strings.Split(cur, ",") {
		if strings.EqualFold(strings.TrimSpace(part), kw) {
			return cur // 已包含该关键词不重复追加
		}
	}
	return cur + ", " + kw
}

// startMatchPreview 点击「测试匹配」后启动异步匹配预览（输入地址本身不自动请求 GitHub，§11.1）。
func (m *Model) startMatchPreview(forceFetch bool) {
	m.syncPkgExtLinkage()
	repo := strings.TrimSpace(m.formDraft.Repo)
	if _, _, err := appsvc.ParseRepoInputCanonical(repo); err != nil {
		m.formErr = "请先输入合法的 GitHub 仓库地址（https://github.com/所有者/仓库名 或 所有者/仓库名）。"
		m.matchLoading = false
		return
	}
	m.formErr = ""

	gs := m.svc.CurrentSettings()
	pre := gs.IncludePrerelease
	switch m.fPreSel {
	case "on":
		pre = true
	case "off":
		pre = false
	}
	pref := m.fPkgSel
	if pref == "inherit" {
		pref = ""
	}
	arch := m.fArchSel
	if arch == "" {
		arch = domain.ArchAuto
	}

	req := appsvc.MatchPreviewRequest{
		Repo: repo, Arch: arch, PackagePreference: pref, IncludePrerelease: pre,
		IncludeKeywords: m.formDraft.IncludeKeywordsText, ExcludeKeywords: m.formDraft.ExcludeKeywordsText,
	}
	m.matchGen++
	gen := m.matchGen
	m.matchLoading = true
	m.matchDone = false
	m.matchErrText = ""

	go func() {
		res, err := m.svc.MatchPreview(context.Background(), req, forceFetch)
		m.postUI(func() {
			if gen != m.matchGen || !m.formModalOpen {
				return // 已关闭弹窗或又发起了新一次测试，忽略慢响应
			}
			m.matchLoading = false
			m.matchDone = true
			m.matchRes = res
			if err != nil {
				msg := res.Message
				if msg == "" {
					msg = domain.AsAppError(err, domain.ErrNetworkUnreachable, "test_match").Message
				}
				m.matchErrText = msg
			} else {
				m.matchErrText = ""
			}
		})
	}()
}
