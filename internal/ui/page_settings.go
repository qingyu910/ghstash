package ui

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	appsvc "github.com/qingyu910/ghstash/internal/app"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/vivaui/viva/app"
	"github.com/vivaui/viva/gfx"
	"github.com/vivaui/viva/ui"
)

func proxyModeLabel(m string) string {
	switch m {
	case domain.ProxyDirect:
		return "直连（不使用代理）"
	case domain.ProxyCustom:
		return "自定义"
	default:
		return "跟随系统（支持 WinHTTP 静态代理 / PAC / WPAD）"
	}
}

func pkgPrefLabelFull(p string) string {
	switch p {
	case "exe_first":
		return "优先离线 NSIS EXE（仅解包）"
	case "archive_only":
		return "只用 ZIP / 7z 压缩包"
	default:
		return "优先 ZIP / 7z，没有再选离线 NSIS EXE"
	}
}

func settingsFingerprint(f appsvc.SettingsForm, logDays string) string {
	parts := []string{
		f.DefaultInstallRoot,
		strconv.Itoa(f.MaxParallelInstalls),
		strconv.FormatBool(f.AutoCheckOnLaunch),
		strconv.FormatBool(f.IncludePrerelease),
		f.PackagePreference,
		strconv.FormatBool(f.AutoCarryUserChanges),
		strconv.FormatBool(f.KeepBackup),
		f.ExtraExcludeText,
		f.ProxyMode,
		f.ProxyURL,
		f.TokenInput,
		f.ProxyPasswordInput,
		f.SevenZip, f.Innounp, f.Dark,
		logDays,
	}
	return strings.Join(parts, "\x00")
}

func (m *Model) loadSettingsDraft() {
	if m.svc == nil {
		return
	}
	m.settingsForm = m.svc.LoadSettingsForm()
	m.logDaysStr = strconv.Itoa(m.settingsForm.LogRetentionDays)
	m.tokenHasSaved = m.svc.HasToken()
	m.proxyPwHasSaved = m.svc.HasProxyPassword()
	m.settingsLoaded = true
	m.settingsDirty = false
	m.renderedSettingsSnapshot = settingsFingerprint(m.settingsForm, m.logDaysStr)
	m.extReloadDirtyNotice = false
}

func (m *Model) computeSettingsDirty() bool {
	if !m.settingsLoaded {
		return false
	}
	return settingsFingerprint(m.settingsForm, m.logDaysStr) != m.renderedSettingsSnapshot
}

func (m *Model) saveSettingsNow(merge bool) bool {
	f := m.settingsForm
	n, err := strconv.Atoi(strings.TrimSpace(m.logDaysStr))
	if err != nil || n < 1 || n > 365 {
		m.showToast("error", "设置未保存", "日志保留天数须为 1–365 的整数。")
		return false
	}
	f.LogRetentionDays = n
	_, serr := m.svc.SaveSettingsForm(m.ctx, f, appsvc.SettingsSaveOptions{Merge: merge})
	if serr != nil {
		ae := domain.AsAppError(serr, "", "save_config")
		if ae.Code == domain.ErrConfigConflict {
			m.extConflictForSettings = true
			m.extConflictMsg = ae.Message
			m.extConflictModalOpen = true
		} else {
			m.showToast("error", "设置保存失败", ae.Message)
		}
		return false
	}
	m.settingsForm.LogRetentionDays = n
	m.settingsForm.TokenInput = ""
	m.settingsForm.ProxyPasswordInput = ""
	m.loadSettingsDraft()
	m.settingsDirty = false
	return true
}

func settingsCard(title, sub string, highlight bool, pal palette, body func()) {
	bd := pal.border
	if highlight {
		bd = pal.accentText
	}
	ui.Column().FillWidth().Background(pal.surface).Border(1, bd).Radius(4).Pad(14).Gap(10).Children(func() {
		ui.Text(title).Bold().FontSize(14).Color(pal.text)
		ui.Wrap(sub).FontSize(12).Color(pal.muted).FillWidth()
		body()
	})
}

func (m *Model) pageSettings() {
	if !m.settingsLoaded {
		m.loadSettingsDraft()
	}
	// 外部编辑冲突提示条（设置页内有未保存改动时外部又改了 config.toml）
	if m.extReloadDirtyNotice {
		ui.Row().FillWidth().Background(m.pal.surface).Border(1, m.pal.warning).Radius(4).Pad(10).Gap(10).Items(ui.Center).Children(func() {
			ui.Column().Grow(1).Gap(3).Children(func() {
				ui.Text("磁盘上的 config.toml 已被外部修改").Bold().FontSize(12).Color(m.pal.warning)
				ui.Wrap("设置页有尚未保存的修改，暂未覆盖你的输入。保存时可选择合并或加载磁盘版本。").FontSize(12).Color(m.pal.text2)
			})
			if ui.Button("保留我的修改").Small().Clicked() {
				m.extReloadDirtyNotice = false
				m.showToast("info", "已保留当前修改", "已保留当前未保存修改，保存冲突时可选择合并")
			}
			if ui.Button("重新加载磁盘版本").Small().Clicked() {
				m.svc.ReloadExternalConfig()
				m.loadSettingsDraft()
				m.showToast("success", "已重新加载", "已加载磁盘上的 config.toml，未保存的修改已放弃")
			}
		})
	}

	// 先声明底部固定保存栏之上的滚动区，将 scroll state 存指针（绝不存 ui.Box）
	ui.Column().Grow(1).FillWidth().Children(func() {
		sc := ui.Scroll().Grow(1).FillWidth()
		m.settingsScroll = sc.ScrollState()
		sc.Children(func() {
			ui.Column().FillWidth().Gap(12).PadRight(4).Children(func() {
				m.renderInstallSettingsCard()
				m.renderNetworkSettingsCard()
				m.renderToolsSettingsCard()
				m.renderStorageSettingsCard()
			})
		})
	})

	// 底部固定保存栏：通栏 1px 顶分隔线（非浮动卡片）
	m.settingsDirty = m.computeSettingsDirty()
	ui.Column().FillWidth().Background(m.pal.surface).Children(func() {
		ui.Divider()
		ui.Row().Height(52).FillWidth().Background(m.pal.surface).PadX(14).Gap(10).Items(ui.Center).Children(func() {
			if m.settingsDirty {
				ui.Column().Width(3).Height(18).Background(m.pal.accentSolid).Shrink(0)
				ui.Text("有未保存更改").FontSize(12).Bold().Color(m.pal.text).Shrink(0)
				ui.Text("· 保存时写入 config.toml，若文件被外部改过会先提示").FontSize(12).Color(m.pal.muted).Ellipsis()
			} else {
				ui.Text("当前设置与 config.toml 一致。").FontSize(12).Color(m.pal.muted)
			}
			ui.Spacer()
			if ui.Button("放弃更改").Small().Disabled(!m.settingsDirty).Clicked() {
				m.loadSettingsDraft()
				m.showToast("info", "已放弃更改", "已放弃未保存的设置更改")
			}
			if actionButton("保存设置", true, !m.settingsDirty).Clicked() {
				m.saveSettingsNow(false)
			}
		})
	})

	// 网络状态胶囊/横幅跳转定位到对应设置卡片（原生 ScrollState.ScrollTo）
	if m.pendingSettingsScrollTo > 0 {
		targetY := m.pendingSettingsScrollTo
		m.pendingSettingsScrollTo = 0
		if m.settingsScroll != nil {
			m.settingsScroll.ScrollTo(targetY)
		}
	} else if m.pendingScrollToNet {
		m.pendingScrollToNet = false
		if m.settingsScroll != nil {
			m.settingsScroll.ScrollTo(280)
		}
	}
}

func (m *Model) renderInstallSettingsCard() {
	settingsCard("安装与更新", "仅影响尚未安装的软件。已安装软件继续更新到其实际安装目录；修改名称或上级位置导致目录变化时，会当场询问如何处理。", false, m.pal, func() {
		// 行 1：默认安装位置 + 并发数
		ui.Row().Gap(16).FillWidth().Children(func() {
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("默认安装位置（上级目录）").FontSize(12).Color(m.pal.muted)
				ui.Row().Gap(8).FillWidth().Items(ui.Center).Children(func() {
					ui.TextField(&m.settingsForm.DefaultInstallRoot, "默认安装位置（上级目录）", "例如 D:\\Apps").Grow(1).Mono()
					if ui.Button("浏览…").Small().Shrink(0).Clicked() {
						initDir := strings.TrimSpace(m.settingsForm.DefaultInstallRoot)
						ui.After(func() {
							picked, err := app.OpenDirectory(app.OpenDirectoryOptions{Title: "选择默认安装上级位置", InitialDirectory: initDir})
							if err != nil {
								if errors.Is(err, app.ErrCanceled) {
									return
								}
								m.postUI(func() { m.showToast("warning", "选择目录失败", err.Error()) })
								return
							}
							m.postUI(func() {
								m.settingsForm.DefaultInstallRoot = picked
								m.settingsDirty = m.computeSettingsDirty()
							})
						})
					}
				})
			})
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("同时执行安装/更新任务数").FontSize(12).Color(m.pal.muted)
				ui.Select(&m.settingsForm.MaxParallelInstalls, []int{1, 2, 3}, func(n int) string { return strconv.Itoa(n) }).Label("同时执行安装/更新任务数").FillWidth()
			})
		})

		// 行 2：包优先级 + 预览版/启动自动检查
		ui.Row().Gap(16).FillWidth().Children(func() {
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("默认包类型优先级").FontSize(12).Color(m.pal.muted)
				ui.Select(&m.settingsForm.PackagePreference, []string{"archive_first", "exe_first", "archive_only"}, pkgPrefLabelFull).Label("默认包类型优先级").FillWidth()
			})
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("Release 与检查").FontSize(12).Color(m.pal.muted)
				ui.Row().Gap(20).Height(34).Items(ui.Center).Children(func() {
					ui.Checkbox(&m.settingsForm.IncludePrerelease, "包含预览版").Shrink(0)
					ui.Checkbox(&m.settingsForm.AutoCheckOnLaunch, "启动时自动检查（只检查不下载）").Shrink(0)
				})
			})
		})

		// 行 3：带回与备份
		ui.Row().Gap(16).FillWidth().Children(func() {
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Checkbox(&m.settingsForm.AutoCarryUserChanges, "干净替换时自动带回「安装后新增/修改」的非程序用户文件")
				ui.Wrap("排除 exe / dll / asar 等二进制与缓存日志目录；每次带回列表可在详情中查看。存放于 %APPDATA% 的配置本来就不受影响。").FontSize(12).Color(m.pal.muted).FillWidth()
			})
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Checkbox(&m.settingsForm.KeepBackup, "更新成功后保留最近 1 份上一版目录备份")
				ui.Wrap("用于手动「回滚到上一版本」。备份放在安装目录同级的隐藏目录，不塞进软件目录内部。").FontSize(12).Color(m.pal.muted).FillWidth()
			})
		})
	})
}

func (m *Model) renderNetworkSettingsCard() {
	hl := time.Now().Before(m.highlightNetworkUntil)
	settingsCard("网络与 GitHub", "仅支持公开仓库，使用 GitHub 官方链接与所选代理，不接第三方加速镜像。Token 和代理密码保存在 Windows 凭据管理器，不写入 config.toml；Token 只附加到发往 api.github.com 的请求，日志与诊断信息会自动脱敏。", hl, m.pal, func() {
		ui.Row().Gap(16).FillWidth().Children(func() {
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("代理模式").FontSize(12).Color(m.pal.muted)
				ui.Select(&m.settingsForm.ProxyMode, []string{domain.ProxySystem, domain.ProxyDirect, domain.ProxyCustom}, proxyModeLabel).Label("代理模式").FillWidth()
			})
			ui.Column().Grow(1).Gap(4).Children(func() {
				ui.Text("GitHub Token（可选，用于提升公开仓库请求额度）").FontSize(12).Color(m.pal.muted)
				ui.Row().Gap(8).FillWidth().Items(ui.Center).Children(func() {
					ph := "未设置，输入 Token 可提升公开仓库额度"
					if m.tokenHasSaved {
						ph = "已设置（不回显明文），输入新值则替换"
					}
					ui.TextField(&m.settingsForm.TokenInput, "GitHub Token", ph).Grow(1).Secure()
					clr := ui.Button("清除").Small().Shrink(0).Disabled(!m.tokenHasSaved).Tooltip("清除已保存在 Windows 凭据管理器中的 Token")
					if clr.Clicked() {
						m.simpleTitle = "清除 GitHub Token"
						m.simpleBody = "确定从 Windows 凭据管理器中清除已保存的 GitHub Token？清除后将使用匿名额度访问公开仓库（每小时 60 次）。"
						m.simpleLabel = "确认清除"
						m.simpleDanger = true
						m.simpleAction = func() {
							if err := m.svc.ClearGitHubToken(m.ctx); err != nil {
								m.showToast("error", "清除失败", err.Error())
								return
							}
							m.settingsForm.TokenInput = ""
							m.tokenHasSaved = m.svc.HasToken()
						}
						m.simpleModalOpen = true
					}
				})
				if m.tokenHasSaved {
					ui.Text("当前已在 Windows 凭据管理器中保存 Token（界面不回显明文）").FontSize(12).Color(m.pal.success)
				}
			})
		})

		// 当且仅当选中 custom 时显示代理地址与代理密码
		if m.settingsForm.ProxyMode == domain.ProxyCustom {
			ui.Row().Gap(16).FillWidth().Children(func() {
				ui.Column().Grow(1).Gap(4).Children(func() {
					ui.Text("代理地址").FontSize(12).Color(m.pal.muted)
					ui.TextField(&m.settingsForm.ProxyURL, "代理地址", "http://127.0.0.1:7890 或 socks5://127.0.0.1:7890").FillWidth().Mono()
					ui.Wrap("支持 http://、https://、socks5://；有用户名时可写 http://user@主机:端口").FontSize(12).Color(m.pal.muted).FillWidth()
				})
				ui.Column().Grow(1).Gap(4).Children(func() {
					ui.Text("代理密码（可选）").FontSize(12).Color(m.pal.muted)
					ui.TextField(&m.settingsForm.ProxyPasswordInput, "代理密码（可选）", "留空表示不修改已保存的密码").FillWidth().Secure()
					ui.Row().Gap(10).Items(ui.Center).FillWidth().Children(func() {
						ui.Text("保存时转入 Windows 凭据管理器，输入框自动清空").FontSize(12).Color(m.pal.muted).Grow(1).Ellipsis()
						if m.proxyPwHasSaved {
							if ui.Button("清除密码").Small().Ghost().Shrink(0).Clicked() {
								if err := m.svc.ClearProxyPassword(m.ctx); err != nil {
									m.showToast("warning", "清除失败", err.Error())
								} else {
									m.proxyPwHasSaved = m.svc.HasProxyPassword()
								}
							}
						}
					})
				})
			})
		}

		// 测试连接按钮与三项结果
		ui.Row().Height(30).Gap(10).Items(ui.Center).FillWidth().Children(func() {
			tbLbl := "测试连接"
			if m.probeRunning {
				tbLbl = "正在测试…"
			}
			tb := ui.Button(tbLbl).Small().Disabled(m.probeRunning).Shrink(0)
			if tb.Clicked() && !m.probeRunning {
				m.probeReport = nil
				m.probeRunning = m.svc.TestConnectionFormAsync(m.settingsForm)
			}
			if m.probeRunning {
				ui.Spinner().Width(16).Height(16).Shrink(0)
			}
			ui.Text("检测代理链路、GitHub API 配额与附件 CDN 证书连通性（不下载文件）").FontSize(12).Color(m.pal.muted).Ellipsis()
		})

		if m.probeReport != nil {
			ui.Column().FillWidth().Background(m.pal.surf2).Border(1, m.pal.border).Radius(4).Pad(10).Gap(7).Children(func() {
				for _, r := range m.probeReport.Results {
					r := r
					ui.Row().Gap(10).Items(ui.Center).FillWidth().Children(func() {
						badge := "✓ 通过"
						tone := "success"
						if !r.OK {
							badge = "✗ 未通过"
							tone = "danger"
						}
						m.renderStatusBadge(badge, tone)
						ui.Text(r.Name).FontSize(12).Width(132).Ellipsis().Color(m.pal.text2)
						detail := r.Detail
						if r.LatencyMS > 0 && !strings.Contains(detail, "ms") {
							detail = fmt.Sprintf("%s · %d ms", detail, r.LatencyMS)
						}
						ui.Text(detail).FontSize(12).Color(m.pal.muted).Grow(1).Ellipsis().OverflowTooltip(detail)
					})
				}
			})
		}
	})
}

func toolColWidths(w float32) [5]float32 {
	// w 为去掉内边距后的可用宽度
	avail := w - 4*10
	const tW, vW, oW = 134.0, 136.0, 108.0
	rem := avail - tW - vW - oW
	pW := float32(rem) * 0.52
	mW := float32(rem) - pW
	if mW < 150 {
		mW = 150
		pW = float32(rem) - mW
	}
	return [5]float32{tW, pW, vW, mW, oW}
}

func (m *Model) renderToolsSettingsCard() {
	settingsCard("解包工具", "只调用 7z、innounp、dark 三个外部工具提取文件，不运行安装程序。查找顺序：手动指定 → PATH（自动解析 Scoop .shim）→ SCOOP 环境变量 → 注册表 PATH 补充。7z 需同目录含 7z.dll 且支持 Nsis。", false, m.pal, func() {
		// 标题行右侧放重新检测按钮：用单独一行或在标题下？为遵循 settingsCard 结构，放在顶部说明之后首行
		ui.Row().Height(30).Gap(10).Items(ui.Center).FillWidth().Children(func() {
			lbl := "上次检测结果已缓存，安装时直接复用能力结果"
			if m.toolsRefreshing {
				lbl = "正在扫描 PATH、.shim 与目录权限，并校验 7z.dll 和 Nsis 支持…"
			} else if !m.lastToolsRefreshAt.IsZero() {
				lbl = "上次手动重新检测：" + m.lastToolsRefreshAt.Local().Format("15:04:05")
			}
			ui.Text(lbl).FontSize(12).Color(m.pal.muted).Grow(1).Ellipsis()
			rb := ui.Button("重新检测").Small().Shrink(0).Disabled(m.toolsRefreshing)
			if m.toolsRefreshing {
				rb = rb.Children(func() { ui.Text("检测中…") })
			}
			if rb.Clicked() && !m.toolsRefreshing {
				m.toolsRefreshing = true
				m.svc.RefreshToolsAsync()
			}
		})

		availW := ui.PageBounds().Width - 92
		cw := toolColWidths(availW)
		ui.Column().FillWidth().Border(1, m.pal.border).Radius(4).Children(func() {
			ui.Row().Height(32).Gap(10).PadX(10).Items(ui.Center).FillWidth().Background(m.pal.surf2).Children(func() {
				for i, h := range []string{"工具 / 状态", "当前生效路径（点击复制）", "版本与能力", "手动覆盖路径（可选）", "操作"} {
					ui.Text(h).Width(cw[i]).FontSize(12).Color(m.pal.muted).Ellipsis()
				}
			})
			for idx, t := range m.tools {
				t := t
				if idx > 0 {
					ui.Divider()
				}
				ui.Key(t.ID)
				ui.Row().Gap(10).PadX(10).PadY(8).Items(ui.Center).FillWidth().Children(func() {
					// 工具 / 状态
					ui.Column().Width(cw[0]).Gap(3).Children(func() {
						ui.Text(t.Name).FontSize(12).Bold().Ellipsis().FillWidth().OverflowTooltip(t.RequiredLabel + " · " + t.Role)
						if t.Ready {
							ui.Text("已就绪").FontSize(12).Color(m.pal.success)
						} else if t.Found {
							ui.Text("存在但不可用").FontSize(12).Color(m.pal.warning)
						} else {
							ui.Text("未找到").FontSize(12).Color(m.pal.dangerText)
						}
					})
					// 当前生效路径
					ui.Column().Width(cw[1]).Gap(3).Children(func() {
						p := t.ExePath
						if strings.TrimSpace(p) == "" {
							p = "—"
						}
						rowP := ui.Row().FillWidth().Items(ui.Center).Children(func() {
							ui.Text(p).Mono().FontSize(12).Color(m.pal.accentText).Ellipsis().Grow(1)
						})
						rowP.Hit(toolPathHitID(idx), "复制 "+t.Name+" 路径")
						if rowP.Clicked() && p != "—" {
							if err := m.svc.CopyText(p); err == nil {
								m.showToast("info", "已复制工具路径", p)
							}
						}
						src := "来源：" + t.SourceLabel
						if t.ManualOverride != "" {
							src = "手动指定（config.toml）"
						}
						ui.Text(src).FontSize(12).Color(m.pal.muted).Ellipsis().FillWidth()
						if !t.Ready && t.ID == "7z" {
							msg := t.Problem
							if msg == "" {
								msg = "需同目录含 7z.dll 且支持 Nsis"
							}
							ui.Text(msg).FontSize(12).Color(m.pal.warning).Ellipsis().FillWidth().OverflowTooltip(msg)
						}
					})
					// 版本与能力
					ui.Column().Width(cw[2]).Gap(3).Children(func() {
						ver := t.Version
						if ver == "" {
							ver = "—"
						}
						ui.Text(ver).FontSize(12).Ellipsis().FillWidth().OverflowTooltip(ver)
						capText := t.CapSummary
						if capText == "" {
							capText = t.FormatsText
						}
						ui.Text(capText).FontSize(12).Color(m.pal.muted).Ellipsis().FillWidth().OverflowTooltip(capText)
					})
					// 手动覆盖输入框（指针指向固定结构体字段，地址跨帧稳定）
					ptr := m.toolOverridePtr(t.ID)
					ui.TextField(ptr, t.Name+" 手动覆盖路径", "留空自动检测").Width(cw[3]).Mono()
					// 操作：浏览 .exe / 清除
					ui.Row().Width(cw[4]).Gap(6).Items(ui.Center).Children(func() {
						if ui.Button("浏览…").Small().Shrink(0).Clicked() {
							tid := t.ID
							tname := t.Name
							ui.After(func() {
								files, err := app.OpenFiles(app.OpenFileOptions{
									Title:   "选择 " + tname + " 可执行文件（绕过 shim 选真实 exe）",
									Filters: []app.FileFilter{{Name: "可执行文件 (*.exe)", Pattern: "*.exe"}},
								})
								if err != nil || len(files) == 0 {
									return // 用户取消静默返回
								}
								picked := files[0]
								m.postUI(func() {
									p2 := m.toolOverridePtr(tid)
									*p2 = picked
									m.settingsDirty = m.computeSettingsDirty()
								})
							})
						}
						if ui.Button("清除").Small().Ghost().Shrink(0).Disabled(strings.TrimSpace(*ptr) == "").Tooltip("清除手动指定，恢复自动检测").Clicked() {
							*ptr = ""
							m.settingsDirty = m.computeSettingsDirty()
						}
					})
				})
			}
		})
	})
}

func (m *Model) toolOverridePtr(id string) *string {
	switch id {
	case "7z":
		return &m.settingsForm.SevenZip
	case "innounp":
		return &m.settingsForm.Innounp
	default:
		return &m.settingsForm.Dark
	}
}

func (m *Model) renderStorageSettingsCard() {
	st := m.svc.StorageSummary()
	settingsCard("存储与日志", "配置文件和状态保存在程序 exe 同级的 data\\ 目录，不写注册表或 %APPDATA%。启动时已验证目录可写。", false, m.pal, func() {
		// 只读数据目录输入框（绑定 Model 固定字段）
		if m.dataDirDisplay != st.DataDir {
			m.dataDirDisplay = st.DataDir
		}
		ui.Column().FillWidth().Gap(4).Children(func() {
			ui.Text("数据目录（data\\）").FontSize(12).Color(m.pal.muted)
			ui.Row().Gap(8).FillWidth().Items(ui.Center).Children(func() {
				ui.TextField(&m.dataDirDisplay, "数据目录", "").Grow(1).ReadOnly(true).Mono()
				if ui.Button("复制路径").Small().Shrink(0).Clicked() {
					if err := m.svc.CopyText(st.DataDir); err == nil {
						m.showToast("info", "已复制数据目录路径", st.DataDir)
					}
				}
			})
		})

		ui.Row().Gap(14).FillWidth().Children(func() {
			ui.Column().Grow(1).Gap(6).Background(m.pal.surf2).Border(1, m.pal.border).Radius(4).Pad(10).Children(func() {
				rows := [][3]string{
					{"config.toml", "全局设置，可手改并保留注释", appsvc.FormatByteSize(st.ConfigSize)},
					{"apps.json", "软件条目与匹配规则", appsvc.FormatByteSize(st.AppsSize)},
					{"state\\state.json", "安装事实与界面偏好", appsvc.FormatByteSize(st.StateSize)},
					{"state\\baselines\\", fmt.Sprintf("干净基线（%d 份）", st.BaselineCount), appsvc.FormatByteSize(st.BaselineBytes)},
				}
				for _, r := range rows {
					ui.Row().Gap(8).Items(ui.Center).FillWidth().Children(func() {
						ui.Text(r[0]).Mono().FontSize(12).Shrink(0)
						ui.Text(r[1]).FontSize(12).Color(m.pal.muted).Grow(1).Ellipsis()
						ui.Text(r[2]).Mono().FontSize(12).Color(m.pal.muted).Shrink(0)
					})
				}
			})
			ui.Column().Grow(1).Gap(8).Justify(ui.Center).Children(func() {
				ui.Row().Gap(6).Items(ui.Center).FillWidth().Children(func() {
					if ui.Button("打开配置目录").Small().Shrink(0).Clicked() {
						_ = m.svc.OpenDataDir()
					}
					if ui.Button("用记事本打开 config.toml").Small().Shrink(0).Clicked() {
						_ = m.svc.OpenConfigInNotepad("config")
					}
					if ui.Button("用记事本打开 apps.json").Small().Shrink(0).Clicked() {
						_ = m.svc.OpenConfigInNotepad("apps")
					}
				})
				ui.Row().Gap(8).Items(ui.Center).FillWidth().Children(func() {
					ui.Text("日志保留").FontSize(12).Color(m.pal.muted).Shrink(0)
					ui.TextField(&m.logDaysStr, "日志保留天数", "30").Width(68).Shrink(0)
					ui.Text("天（1–365）").FontSize(12).Color(m.pal.muted).Shrink(0)
					ui.Spacer()
					cacheBtn := ui.Button("清理下载与检查缓存（" + appsvc.FormatByteSize(st.CacheBytes) + "）").Small().Shrink(0)
					if cacheBtn.Clicked() {
						m.simpleTitle = "清理下载与检查缓存"
						m.simpleBody = "确定清理 Release 缓存与说明缓存？仅删除缓存文件，绝不触碰安装目录、备份目录或干净基线。"
						m.simpleLabel = "确认清理"
						m.simpleDanger = false
						m.simpleAction = func() {
							go func() {
								_, err := m.svc.CleanupCaches()
								if err != nil {
									m.postUI(func() { m.showToast("warning", "清理缓存失败", err.Error()) })
								}
							}()
						}
						m.simpleModalOpen = true
					}
				})
				ui.Wrap("缓存清理只删除 Release 缓存与说明缓存，不触碰安装目录、备份或基线。").FontSize(12).Color(m.pal.muted).FillWidth()
			})
		})
	})
}

func toolPathHitID(idx int) gfx.ID { return gfx.Item(7000 + idx) }
