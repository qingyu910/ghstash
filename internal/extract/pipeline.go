package extract

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/tools"
	"github.com/qingyu910/ghstash/internal/win32"
)

// MaxExtractDepth 解包最大层数硬上限（§9.5.3：普通压缩包 1、Electron 内层/MSI CAB 2、WiX→MSI→CAB 3，绝不超 3）。
const MaxExtractDepth = 3

// OutcomeKind 解包流水线的一次推进结果类型（纯后端状态，不直接弹 UI 模态）。
type OutcomeKind string

const (
	// OutcomeAutoMapped 已按保存的 root_rule 自动匹配到唯一且校验通过的根目录，可直接进入暂存映射（无需弹窗）。
	OutcomeAutoMapped OutcomeKind = "auto_mapped"
	// OutcomeNeedRootConfirm 需要弹出根目录确认窗口（首次安装必弹，或已保存规则匹配失效）。
	OutcomeNeedRootConfirm OutcomeKind = "need_root_confirm"
	// OutcomeNeedPayloadChoice 内层存在 ≥2 个候选载荷或规则歧义，需用户选择一次并记住 payload_rule。
	OutcomeNeedPayloadChoice OutcomeKind = "need_payload_choice"
	// OutcomeNeedArm64X64Confirm arm64 目标无原生 arm64 内层包仅有 x64 内层包，需用户确认兼容模式警告后再解。
	OutcomeNeedArm64X64Confirm OutcomeKind = "need_arm64_x64_confirm"
)

// ToolPaths 传入流水线的已检测工具能力快照（通常来自 tools.StatusCache）。
type ToolPaths struct {
	SevenZipExe   string
	SevenZipReady bool
	InnoUnpExe    string
	InnoUnpReady  bool
	DarkExe       string
	DarkReady     bool
	DarkIsWixCLI  bool
}

// ToolPathsFromStatuses 从 tools 探测状态构造流水线工具快照。
func ToolPathsFromStatuses(list []tools.ToolStatus) ToolPaths {
	var tp ToolPaths
	for _, s := range list {
		switch s.ID {
		case tools.ID7z:
			tp.SevenZipExe, tp.SevenZipReady = s.ExePath, s.Ready
		case tools.IDInnoUnp:
			tp.InnoUnpExe, tp.InnoUnpReady = s.ExePath, s.Ready
		case tools.IDDark:
			tp.DarkExe, tp.DarkReady, tp.DarkIsWixCLI = s.ExePath, s.Ready, s.Kind == tools.KindWixCLI
		}
	}
	return tp
}

// Engine 解包执行引擎接口（生产用 RealEngine 调 7z/innounp/dark；单测用 FakeEngine 模拟多层目录结构）。
type Engine interface {
	ProbeArchive(ctx context.Context, archivePath string) (ArchiveProbe, error)
	Extract7z(ctx context.Context, archivePath, outDir string, onPercent func(int)) error
	Extract7zNSIS(ctx context.Context, archivePath, outDir string, onPercent func(int)) error
	ExtractInno(ctx context.Context, archivePath, outDir string) error
	ExtractDark(ctx context.Context, archivePath, outRoot string, isWixCLI bool) (*DarkExtractResult, error)
}

// RealEngine 生产引擎（全部走非交互外部解包器，绝不启动任何安装包）。
type RealEngine struct {
	Tools  ToolPaths
	Runner Runner
}

func NewRealEngine(tp ToolPaths) *RealEngine {
	return &RealEngine{Tools: tp, Runner: WinRunner{}}
}

func (e *RealEngine) runner() Runner {
	if e.Runner != nil {
		return e.Runner
	}
	return WinRunner{}
}

func (e *RealEngine) ProbeArchive(ctx context.Context, archivePath string) (ArchiveProbe, error) {
	return ProbeArchiveWith7z(ctx, e.runner(), e.Tools.SevenZipExe, archivePath)
}

func (e *RealEngine) Extract7z(ctx context.Context, archivePath, outDir string, onPercent func(int)) error {
	return Extract7zWith(ctx, e.runner(), e.Tools.SevenZipExe, archivePath, outDir, onPercent)
}

func (e *RealEngine) Extract7zNSIS(ctx context.Context, archivePath, outDir string, onPercent func(int)) error {
	return Extract7zNSISWith(ctx, e.runner(), e.Tools.SevenZipExe, archivePath, outDir, onPercent)
}

func (e *RealEngine) ExtractInno(ctx context.Context, archivePath, outDir string) error {
	return ExtractInnoWith(ctx, e.runner(), e.Tools.InnoUnpExe, archivePath, outDir)
}

func (e *RealEngine) ExtractDark(ctx context.Context, archivePath, outRoot string, isWixCLI bool) (*DarkExtractResult, error) {
	return ExtractDarkWith(ctx, e.runner(), e.Tools.DarkExe, archivePath, outRoot, isWixCLI || e.Tools.DarkIsWixCLI)
}

// Request 一次解包推进请求的输入。
type Request struct {
	AppID              string
	PackagePath        string // 已完成下载与校验的安装包本地路径
	AppName            string // 软件名称（主程序名推断用）
	Repo               string // 仓库地址或 owner/repo（主程序名推断用）
	Arch               string // auto / x64 / x86 / arm64
	PackagePref        string
	ExtractorLock      string // "" / "auto" | "7z" | "innounp" | "dark"
	RootRule           *domain.RootRule
	LaunchFile         string            // app.launch_file 显式指定（优先于自动推断）
	WorkRoot           string            // 指定复用解包临时目录 T（如用户选完内层载荷或确认 arm64 兼容后再次推进）；留空自动新建
	SelectedPayloadRel string            // 用户在“选择内层组件”窗口选中的、相对 L1 的相对路径
	AllowX64OnArm64    bool              // 用户已确认 arm64 机器使用 x64 内层包兼容运行
	OnProgress         func(percent int) // 解压阶段参考进度回调
}

// PayloadCandidate 一个供用户选择的内层组件候选。
type PayloadCandidate struct {
	RelPath        string // 相对 L1 的相对路径（统一 '/' 分隔）
	Name           string
	FullPath       string
	Size           int64
	IsRuntimeSetup bool // 是否为运行库/依赖安装包（如 vc_redist、webview2）
}

// Result 解包推进结果（纯数据，由上层应用服务驱动 UI 或继续下一步）。
type Result struct {
	Kind        OutcomeKind
	WorkRoot    string // 解包临时根 T（确认期间保留，安装完成或取消后由 CleanupWorkDir 清理）
	LogicalRoot string // 逻辑根 C（目录确认树根节点或自动映射基准根）
	PackageKind string // zip / 7z / nsis / electron-nsis / inno / exe-7z / msi / msi-cab / wix-bundle / wix-payload / locked-inno
	OuterTool   string // 外层实际使用的解包器标识（7z / innounp / dark），供 root_rule.confirmed_extractor 记录
	Depth       int    // 实际解包层数 1..3

	PayloadUsedRel       string // 本次实际解开的内层载荷（相对 L1 的相对路径）
	PayloadRuleSuggested string // 建议保存到 root_rule.payload_rule 的模式
	PayloadReason        string // 为何进入内层载荷选择/确认

	// 根目录确认参数（OutcomeNeedRootConfirm 及 OutcomeAutoMapped 都给出）
	AppName          string
	Repo             string
	LaunchFile       string
	SuggestedRel     string
	SuggestedIgnores []string
	IgnoreNotes      []string
	BannerTitle      string
	NeedRootReason   string

	// 自动映射成功（OutcomeAutoMapped）的字段
	SelectedRel   string
	RootPattern   string
	TopIgnores    []string
	MainExe       string
	Validation    SelectionValidation
	RuleReuseNote string
	Warnings      []string

	// 内层载荷选择参数（OutcomeNeedPayloadChoice / OutcomeNeedArm64X64Confirm）
	PayloadCandidates []PayloadCandidate
	PayloadSearchRoot string // payload_rule 相对基准（统一为 L1）
}

// Pipeline 编排解包路由、多层载荷策略与根目录规则复用（纯后端，不 import ui）。
type Pipeline struct {
	Engine Engine
	Tools  ToolPaths
}

func NewPipeline(eng Engine, tp ToolPaths) *Pipeline {
	if eng == nil {
		eng = NewRealEngine(tp)
	}
	return &Pipeline{Engine: eng, Tools: tp}
}

// markerFileName 解包临时目录归属标记文件（§9.7.3 跨重启清理需确认归属，防误删用户同名目录）。
const markerFileName = ".ghstash-extract-owned"

// Run 执行“只读探测 → 路由外层解包 → 内层载荷策略 → root_pattern 匹配判定”全流程。
// 首次安装（RootRule == nil）一定返回 OutcomeNeedRootConfirm，绝不跳过人工确认（§9.7.1）。
func (p *Pipeline) Run(ctx context.Context, req Request) (*Result, error) {
	pkgPath := filepath.Clean(req.PackagePath)
	st, err := os.Stat(pkgPath)
	if err != nil || st.IsDir() {
		return nil, domain.NewAppError(domain.ErrNetworkUnreachable, "extract", "待解包的安装包文件不存在："+pkgPath, err)
	}

	workRoot, err := ensureWorkRoot(req.WorkRoot, req.AppID)
	if err != nil {
		return nil, err
	}
	l1 := filepath.Join(workRoot, "layer-1")

	lock := strings.ToLower(strings.TrimSpace(req.ExtractorLock))
	if lock == "" {
		lock = "auto"
	}
	ext := strings.ToLower(filepath.Ext(pkgPath))
	arch := resolveTargetArch(req.Arch)
	appName := resolveAppName(req)

	switch lock {
	case "dark":
		if ext == ".zip" || ext == ".7z" {
			return nil, domain.NewAppError(domain.ErrExtractFailed, "extract", "当前锁定解包器为 dark，不能解压缩包，请改回自动", nil)
		}
		if !p.Tools.DarkReady || p.Tools.DarkExe == "" {
			return nil, domain.NewAppError(domain.ErrExtractorMissing, "extract", "当前条目锁定使用 dark 解包，但未找到可用的 dark.exe / wix.exe，请在设置中指定", nil)
		}
		return p.runDarkRoute(ctx, req, workRoot, l1, arch, appName, true)

	case "innounp":
		if ext != ".exe" {
			return nil, domain.NewAppError(domain.ErrExtractFailed, "extract", "当前锁定解包器为 innounp，仅支持 Inno Setup EXE 安装包", nil)
		}
		if !p.Tools.InnoUnpReady || p.Tools.InnoUnpExe == "" {
			return nil, domain.NewAppError(domain.ErrExtractorMissing, "extract", "当前条目锁定使用 innounp 解包，但未安装 innounp.exe，请在设置 → 解包工具中指定", nil)
		}
		if err := p.Engine.ExtractInno(ctx, pkgPath, l1); err != nil {
			if errors.Is(err, context.Canceled) {
				return nil, err
			}
			// 锁定时不换工具兜底：明确报 innounp 解包失败
			ae := domain.AsAppError(err, domain.ErrExtractFailed, "extract")
			ae.Message = "已锁定仅使用 innounp 解包：" + ae.Message
			return nil, ae
		}
		hint := "{app}"
		if !isDir(filepath.Join(l1, "{app}")) {
			hint = FindBestSuggestedRel(l1)
		}
		return p.finishWithRootRule(ctx, req, workRoot, l1, "locked-inno", "innounp", 1, hint, "", "", appName, []string{"已按锁定设置使用 innounp 解包"})

	case "7z":
		if !p.Tools.SevenZipReady && p.Tools.SevenZipExe == "" {
			return nil, domain.NewAppError(domain.ErrExtractorMissing, "extract", "当前条目锁定使用 7z 解包，但未找到完整 7-Zip", nil)
		}
		if err := p.Engine.Extract7z(ctx, pkgPath, l1, req.OnProgress); err != nil {
			return nil, err
		}
		if ext == ".exe" {
			// 锁定 7z 外层：仍按 §9.2 用 7z 解已定位的内层 Electron .7z/.zip 压缩载荷
			return p.handleAfterNSISOuter(ctx, req, workRoot, l1, arch, appName, "7z")
		}
		if ext == ".msi" {
			return p.handleMSIExtractedAt(ctx, req, workRoot, l1, "msi", "7z", 1, arch, appName)
		}
		return p.finishWithRootRule(ctx, req, workRoot, l1, extNameKind(ext), "7z", 1, FindBestSuggestedRel(l1), "", "", appName, []string{"已按锁定设置仅使用 7z 解包"})

	default: // auto 自动路由
		if !p.Tools.SevenZipReady && p.Tools.SevenZipExe == "" {
			return nil, domain.NewAppError(domain.ErrExtractorMissing, "extract",
				"未找到完整 7-Zip（7z.exe + 7z.dll），安装与更新功能不可用。请在设置 → 解包工具中指定或安装 7zip", nil)
		}

		probe, perr := p.Engine.ProbeArchive(ctx, pkgPath)
		if perr != nil {
			var ae *domain.AppError
			if errors.As(perr, &ae) && (ae.Code == domain.ErrEncryptedArchive || ae.Code == domain.ErrExtractTimeout) {
				return nil, perr
			}
			if errors.Is(perr, context.Canceled) || errors.Is(perr, context.DeadlineExceeded) && ctx.Err() != nil {
				return nil, context.Canceled
			}
			// 其他探测错误（如非归档 PE）不直接失败，继续走 Inno/7z 探测路由
		}

		switch {
		case ext == ".zip" || ext == ".7z":
			if err := p.Engine.Extract7z(ctx, pkgPath, l1, req.OnProgress); err != nil {
				return nil, err
			}
			return p.finishWithRootRule(ctx, req, workRoot, l1, extNameKind(ext), "7z", 1, FindBestSuggestedRel(l1), "", "", appName, nil)

		case ext == ".exe" && strings.EqualFold(strings.TrimSpace(probe.Type), "Nsis"):
			// NSIS 绝不用 innounp 试，外层用 7z -tNsis 强制 NSIS 格式解出（防 PE 模式拆出 $_xx_ 垃圾），再处理内层
			if err := p.Engine.Extract7zNSIS(ctx, pkgPath, l1, req.OnProgress); err != nil {
				return nil, err
			}
			return p.handleAfterNSISOuter(ctx, req, workRoot, l1, arch, appName, "7z")

		case ext == ".exe" && isWiXBundlePackage(probe, pkgPath):
			return p.runDarkRoute(ctx, req, workRoot, l1, arch, appName, false)

		case ext == ".msi":
			if err := p.Engine.Extract7z(ctx, pkgPath, l1, req.OnProgress); err != nil {
				return nil, err
			}
			return p.handleMSIExtractedAt(ctx, req, workRoot, l1, "msi", "7z", 1, arch, appName)

		case ext == ".exe":
			// 疑似 Inno Setup 或其他可解 EXE：① innounp → ② 回退 7z x（§9.2）
			var notes []string
			if p.Tools.InnoUnpReady && p.Tools.InnoUnpExe != "" {
				innoErr := p.Engine.ExtractInno(ctx, pkgPath, l1)
				if innoErr == nil {
					hint := "{app}"
					if !isDir(filepath.Join(l1, "{app}")) {
						hint = FindBestSuggestedRel(l1)
					}
					return p.finishWithRootRule(ctx, req, workRoot, l1, "inno", "innounp", 1, hint, "", "", appName, nil)
				}
				if errors.Is(innoErr, context.Canceled) || ctx.Err() != nil {
					return nil, context.Canceled
				}
				// 加密包不尝试用 7z 绕过解密，直接报加密错误
				if isEncryptedError(innoErr) {
					return nil, innoErr
				}
				notes = append(notes, "innounp 未能识别该 EXE，已按策略回退 7z 尝试")
				_ = removeOwnExtractSubdir(l1)
			} else {
				notes = append(notes, "未安装 innounp，已直接使用 7z 尝试解包该 EXE（若为 Inno 安装包建议安装 innounp）")
			}

			if err := p.Engine.Extract7z(ctx, pkgPath, l1, req.OnProgress); err != nil {
				// 7z 也失败：若因缺 innounp 导致，错误里明确给出工具提示
				ae := domain.AsAppError(err, domain.ErrExtractFailed, "extract")
				if !p.Tools.InnoUnpReady {
					ae.Message += "（提示：该文件可能是 Inno Setup 安装器，安装 innounp 后可正确解包）"
				}
				return nil, ae
			}
			return p.finishWithRootRule(ctx, req, workRoot, l1, "exe-7z", "7z", 1, FindBestSuggestedRel(l1), "", "", appName, notes)

		default:
			// 非标准扩展名兜底尝试 7z（例如重命名后的归档）
			if err := p.Engine.Extract7z(ctx, pkgPath, l1, req.OnProgress); err != nil {
				return nil, domain.NewAppError(domain.ErrExtractFailed, "extract", "无法识别的安装包格式，7z 也无法解包", err)
			}
			return p.finishWithRootRule(ctx, req, workRoot, l1, "other-archive", "7z", 1, FindBestSuggestedRel(l1), "", "", appName, nil)
		}
	}
}

func (p *Pipeline) runDarkRoute(ctx context.Context, req Request, workRoot, l1 string, arch int, appName string, locked bool) (*Result, error) {
	if !p.Tools.DarkReady || p.Tools.DarkExe == "" {
		return nil, domain.NewAppError(domain.ErrExtractorMissing, "extract",
			"该安装包为 WiX Burn Bundle，需要 dark.exe（或 wix.exe）解包外层；请在设置 → 解包工具中安装或指定路径", nil)
	}
	pkgPath := filepath.Clean(req.PackagePath)
	darkRoot := filepath.Join(workRoot, "dark-out")
	dr, err := p.Engine.ExtractDark(ctx, pkgPath, darkRoot, p.Tools.DarkIsWixCLI)
	if err != nil {
		return nil, err
	}
	scanRoot := dr.ScanRoot
	if scanRoot == "" {
		scanRoot = darkRoot
	}

	// L1 语义：外层解包输出总根（用于 payload_rule 相对路径记录与内层组件选择展示）
	l1Base := darkRoot

	// 1) 用户刚在“选择内层组件”窗口点了某一个候选 -> 优先按该选择解它
	if strings.TrimSpace(req.SelectedPayloadRel) != "" {
		chosen, err := resolveRelFileInside(l1Base, req.SelectedPayloadRel)
		if err != nil {
			return nil, err
		}
		return p.unpackInnerPayload(ctx, req, workRoot, l1Base, chosen, arch, appName, "dark", []string{"按用户选择的内层组件继续解包：" + req.SelectedPayloadRel})
	}

	// 2) payload_rule 记忆规则优先
	if req.RootRule != nil && strings.TrimSpace(req.RootRule.PayloadRule) != "" {
		hits, rerr := ResolvePayloadPattern(l1Base, req.RootRule.PayloadRule)
		if rerr == nil && len(hits) > 0 {
			hits = filterArchiveOrMSIPayloads(hits)
			if len(hits) == 1 {
				return p.unpackInnerPayload(ctx, req, workRoot, l1Base, hits[0], arch, appName, "dark", []string{"沿用已保存的内层载荷规则：" + req.RootRule.PayloadRule})
			}
			if len(hits) > 1 {
				return p.buildPayloadChoiceResult(ctx, workRoot, l1Base, "wix-bundle", "dark", 1, l1Base, hits,
					"已保存的内层载荷规则匹配到多个文件，请确认要安装的内层组件", appName), nil
			}
		}
	}

	// 3) 收集内层 .msi 候选（主要在 AttachedContainer 下，兼容递归）
	msis, nonRuntimeMSIs, err := collectMSICandidates(scanRoot)
	if err != nil {
		return nil, err
	}
	if len(msis) == 0 && scanRoot != l1Base {
		msis, nonRuntimeMSIs, err = collectMSICandidates(l1Base)
		if err != nil {
			return nil, err
		}
	}

	if len(nonRuntimeMSIs) == 1 {
		return p.unpackInnerPayload(ctx, req, workRoot, l1Base, nonRuntimeMSIs[0], arch, appName, "dark", dr.Warnings)
	}
	if len(nonRuntimeMSIs) == 0 && len(msis) == 1 {
		return p.unpackInnerPayload(ctx, req, workRoot, l1Base, msis[0], arch, appName, "dark", dr.Warnings)
	}
	if len(nonRuntimeMSIs) >= 2 {
		return p.buildPayloadChoiceResult(ctx, workRoot, l1Base, "wix-bundle", "dark", 1, l1Base, nonRuntimeMSIs,
			"安装包包含多个程序组件（.msi），请选择要安装的内层组件（将记住选择规则）", appName), nil
	}
	if len(msis) >= 2 {
		return p.buildPayloadChoiceResult(ctx, workRoot, l1Base, "wix-bundle", "dark", 1, l1Base, msis,
			"安装包包含多个 .msi 载荷，请选择要安装的内层组件", appName), nil
	}

	// 没有内层 .msi：载荷可能直接以目录/文件平铺在 AttachedContainer 或 UX（自定义 BA Bundle）
	return p.finishWithRootRule(ctx, req, workRoot, scanRoot, "wix-bundle", "dark", 1, FindBestSuggestedRel(scanRoot), "", "", appName, dr.Warnings)
}

// unpackInnerPayload 解开选中的内层文件（.msi 走 MSI 处理；.7z/.zip 走 7z 解到 layer-2），并返回根目录规则结果。
func (p *Pipeline) unpackInnerPayload(ctx context.Context, req Request, workRoot, l1Base, payloadFile string, arch int, appName string, outerTool string, notes []string) (*Result, error) {
	rel, err := filepath.Rel(l1Base, payloadFile)
	if err != nil {
		return nil, err
	}
	relSlash := filepath.ToSlash(rel)
	ruleSuggested := GeneralizePayloadPattern(relSlash)
	// 若沿用旧 rule 且旧 rule 非空，保留用户原样规则字符串
	if req.RootRule != nil && strings.TrimSpace(req.RootRule.PayloadRule) != "" {
		if existing, _ := ResolvePayloadPattern(l1Base, req.RootRule.PayloadRule); containsStringFold(existing, payloadFile) {
			ruleSuggested = req.RootRule.PayloadRule
		}
	}

	ext := strings.ToLower(filepath.Ext(payloadFile))
	if ext == ".msi" {
		l2, lerr := os.MkdirTemp(workRoot, "layer-2-")
		if lerr != nil {
			return nil, domain.NewAppError(domain.ErrPermissionDenied, "extract", "无法创建内层解包目录："+lerr.Error(), lerr)
		}
		if err := p.Engine.Extract7z(ctx, payloadFile, l2, req.OnProgress); err != nil {
			return nil, err
		}
		r, err := p.handleMSIExtractedAt(ctx, req, workRoot, l2, "wix-payload", outerTool, 2, arch, appName)
		if r != nil {
			r.PayloadUsedRel = relSlash
			r.PayloadRuleSuggested = ruleSuggested
			r.Warnings = append(r.Warnings, notes...)
		}
		return r, err
	}

	// 压缩内层载荷（app-64.7z 等）用 7z 解到全新独立目录 layer-2（不覆盖在 L1 或旧 L2 上！）
	l2, lerr := os.MkdirTemp(workRoot, "layer-2-")
	if lerr != nil {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "extract", "无法创建内层解包目录："+lerr.Error(), lerr)
	}
	if err := p.Engine.Extract7z(ctx, payloadFile, l2, req.OnProgress); err != nil {
		return nil, err
	}
	pk := "electron-nsis"
	if outerTool == "dark" {
		pk = "wix-payload"
	}
	return p.finishWithRootRule(ctx, req, workRoot, l2, pk, outerTool, 2, FindBestSuggestedRel(l2), relSlash, ruleSuggested, appName, notes)
}

// handleAfterNSISOuter NSIS 外层已用 7z 解到 L1 后的内层处理（§9.5.1 与 §9.5.2）。
func (p *Pipeline) handleAfterNSISOuter(ctx context.Context, req Request, workRoot, l1 string, arch int, appName string, outerTool string) (*Result, error) {
	// 用户在弹窗中明确选择了某个内层文件
	if strings.TrimSpace(req.SelectedPayloadRel) != "" {
		chosen, err := resolveRelFileInside(l1, req.SelectedPayloadRel)
		if err != nil {
			return nil, err
		}
		return p.unpackInnerPayload(ctx, req, workRoot, l1, chosen, arch, appName, outerTool, []string{"按用户选择的内层包继续解包：" + req.SelectedPayloadRel})
	}

	// payload_rule 记忆规则优先（只在 $PLUGINSDIR 或 L1 下匹配 .7z/.zip 压缩包，绝不执行）
	extraNotes := []string{}
	if req.RootRule != nil && strings.TrimSpace(req.RootRule.PayloadRule) != "" {
		hits, rerr := ResolvePayloadPattern(l1, req.RootRule.PayloadRule)
		if rerr == nil {
			hits = filterArchiveOnlyPayloads(hits)
			if len(hits) == 1 {
				return p.unpackInnerPayload(ctx, req, workRoot, l1, hits[0], arch, appName, outerTool, []string{"沿用已保存的内层载荷规则：" + req.RootRule.PayloadRule})
			}
			if len(hits) > 1 {
				return p.buildPayloadChoiceResult(ctx, workRoot, l1, "electron-nsis", outerTool, 1, l1, hits,
					"已保存的内层载荷规则匹配到多个内层压缩包，请选择一个", appName), nil
			}
			extraNotes = append(extraNotes, "已保存的内层载荷规则（"+req.RootRule.PayloadRule+"）本次未命中，尝试默认架构内层包识别")
		}
	}

	// 查找 $PLUGINSDIR 下的 Electron-builder 内层包（app-64 / app-arm64 / app-32 / app 的 .7z/.zip）
	pluginsDir := findChildDirCI(l1, "$PLUGINSDIR")
	if pluginsDir != "" {
		chosen, candidates, arm64Fallback, err := findElectronInnerArchive(pluginsDir, arch, req.AllowX64OnArm64)
		if err != nil {
			return nil, err
		}
		if arm64Fallback != nil {
			// arm64 机器没有原生 arm64 包：先让用户确认 x64 兼容模式警告（§9.5.1）
			return &Result{
				Kind:              OutcomeNeedArm64X64Confirm,
				WorkRoot:          workRoot,
				LogicalRoot:       l1,
				PackageKind:       "electron-nsis",
				OuterTool:         outerTool,
				Depth:             1,
				PayloadCandidates: []PayloadCandidate{*arm64Fallback},
				PayloadSearchRoot: l1,
				PayloadReason:     "该 Release 仅提供 x64 应用内层包（未找到 arm64 原生包）。确认后将解包 x64 应用包并以 x64 兼容模式运行，性能与兼容性可能受限。",
				AppName:           req.AppName,
				Repo:              req.Repo,
			}, nil
		}
		if chosen != "" {
			notes := append([]string{}, extraNotes...)
			// Electron-builder NSIS 真实应用在内层 7z 中，优先解内层 Electron 应用包到全新 L2
			return p.unpackInnerPayload(ctx, req, workRoot, l1, chosen, arch, appName, outerTool, notes)
		}
		if len(candidates) > 1 {
			return p.buildPayloadChoiceResult(ctx, workRoot, l1, "electron-nsis", outerTool, 1, l1, candidates,
				"检测到多个同优先级内层应用包，请选择要安装的内层包", appName), nil
		}
	}

	// §9.5.2：无内层 app 包（典型 Tauri NSIS：Pot.exe 与 resources 平铺在 L1 根）→ 停止解包，L1 就是逻辑根
	hint := "."
	if scoreCandidateDir(l1) == 0 {
		hint = FindBestSuggestedRel(l1)
	}
	return p.finishWithRootRule(ctx, req, workRoot, l1, "nsis", outerTool, 1, hint, "", "", appName, extraNotes)
}

func (p *Pipeline) handleMSIExtractedAt(ctx context.Context, req Request, workRoot, mDir, pkgKind, outerTool string, depth int, arch int, appName string) (*Result, error) {
	// §9.5.3：若 M 中已有程序目录树（有 .exe 或 .dll）→ 停止解包
	if dirHasExeOrDLL(mDir) {
		return p.finishWithRootRule(ctx, req, workRoot, mDir, pkgKind, outerTool, depth, FindBestSuggestedRel(mDir), "", "", appName, []string{"MSI 解包文件名可能需人工确认"})
	}
	if depth >= MaxExtractDepth {
		return nil, domain.NewAppError(domain.ErrExtractFailed, "extract",
			fmt.Sprintf("MSI 解包已达到最大层数上限 %d 层且未找到程序目录，停止继续拆包", MaxExtractDepth), nil)
	}

	// 顶层 .cab 介质文件：分别解到独立子目录避免同名覆盖，在目录树窗口并列展示候选
	cabs, err := listTopLevelCABs(mDir)
	if err == nil && len(cabs) > 0 {
		cabParent := filepath.Join(workRoot, "msi-cabs")
		usedNames := map[string]bool{}
		var notes []string
		for _, cab := range cabs {
			stem := strings.TrimSuffix(filepath.Base(cab), filepath.Ext(cab))
			dirName := uniqueName(stem, usedNames)
			outDir := filepath.Join(cabParent, dirName)
			if err := p.Engine.Extract7z(ctx, cab, outDir, req.OnProgress); err != nil {
				return nil, err
			}
		}
		notes = append(notes, "MSI 外层主要为 CAB 介质流，已对顶层 CAB 分别解包到独立子目录，请在确认窗口选择程序所在子目录")
		return p.finishWithRootRule(ctx, req, workRoot, cabParent, pkgKind+"-cab", outerTool, depth+1, FindBestSuggestedRel(cabParent), "", "", appName, notes)
	}

	// 既无 .exe/.dll 也无顶层 .cab（特殊 MSI 流命名）：交人工确认目录树
	return p.finishWithRootRule(ctx, req, workRoot, mDir, pkgKind, outerTool, depth, FindBestSuggestedRel(mDir), "", "", appName, []string{"MSI 解出文件未自动识别出扩展名为 .exe/.dll 的程序，请在目录树中手动确认程序目录"})
}

func (p *Pipeline) finishWithRootRule(ctx context.Context, req Request, workRoot, logicalRoot, pkgKind, outerTool string, depth int, suggestedRel, payloadUsedRel, payloadRuleSuggested, appName string, notes []string) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, context.Canceled
	}
	r := &Result{
		Kind:                 OutcomeNeedRootConfirm,
		WorkRoot:             workRoot,
		LogicalRoot:          logicalRoot,
		PackageKind:          pkgKind,
		OuterTool:            outerTool,
		Depth:                depth,
		PayloadUsedRel:       payloadUsedRel,
		PayloadRuleSuggested: payloadRuleSuggested,
		AppName:              req.AppName,
		Repo:                 req.Repo,
		LaunchFile:           req.LaunchFile,
		Warnings:             append([]string{}, notes...),
	}
	if r.Depth > MaxExtractDepth {
		return nil, domain.NewAppError(domain.ErrExtractFailed, "extract", "解包层数超过硬上限 3 层", nil)
	}
	if suggestedRel == "" {
		suggestedRel = FindBestSuggestedRel(logicalRoot)
	}
	r.SuggestedRel = suggestedRel
	r.BannerTitle = bannerTitleFor(pkgKind)

	suggestedIgn, ignNotes, err := SuggestedTopIgnores(logicalRoot)
	if err == nil {
		r.SuggestedIgnores = suggestedIgn
		r.IgnoreNotes = ignNotes
	}

	// 已保存 root_rule → 尝试自动复用（§9.7.1 / §9.7.3）
	if req.RootRule != nil && strings.TrimSpace(req.RootRule.RootPattern) != "" {
		pattern := req.RootRule.RootPattern
		matches, merr := ResolveRootPattern(logicalRoot, pattern)
		if merr != nil {
			r.NeedRootReason = "已保存的根目录规则格式不安全，请重新选择程序根目录"
			return r, nil
		}
		if len(matches) == 1 {
			rel, relErr := filepath.Rel(logicalRoot, matches[0])
			if relErr == nil {
				relSlash := filepath.ToSlash(rel)
				// 沿用已保存的 top_ignores（若匹配子目录则 Validate 内部自动忽略 top_ignores，这里保留规则字段原样展示）
				val, verr := ValidateMappedSelection(ctx, logicalRoot, relSlash, req.RootRule.TopIgnores, req.LaunchFile, req.AppName, req.Repo)
				if verr == nil && val.OK {
					// 若保存规则的 SelectedRel 对应的是子目录且不需要 top_ignores，保存的 TopIgnores 仍原样保留在 RootRule 结构中（子目录模式不应用）
					ignForRule := append([]string{}, req.RootRule.TopIgnores...)
					if ignForRule == nil {
						ignForRule = []string{}
					}
					effLaunch := val.MainExe
					r.Kind = OutcomeAutoMapped
					r.SelectedRel = relSlash
					r.RootPattern = pattern
					r.TopIgnores = ignForRule
					r.MainExe = val.MainExe
					r.Validation = val
					r.NeedRootReason = ""
					r.RuleReuseNote = "沿用已确认根目录规则：" + pattern
					if relSlash != "." {
						// 子目录模式落地不应用 top_ignores，顶层预览以 Validation.TopLevelItems 为准
						r.TopIgnores = []string{}
					}
					_ = effLaunch
					return r, nil
				}
				r.NeedRootReason = "已保存的根目录规则对应的目录未通过主程序校验，请重新确认"
				r.SuggestedRel = relSlash // 预高亮原规则落点方便用户调整
				return r, nil
			}
		}
		r.NeedRootReason = fmt.Sprintf("已保存的根目录规则（%s）匹配到 %d 个目录，无法唯一确定，请重新确认", pattern, len(matches))
		return r, nil
	}

	r.NeedRootReason = "首次安装需要确认程序根目录"
	return r, nil
}

// ConfirmSelection 在用户点击「确认根目录并安装」后调用：
// 校验所选目录 → 复制映射到干净暂存目录 stagingDir → 生成可写回 apps.json 的 RootRule 与推断的 main_exe。
// 注意：不修改 stagingDir 已存在内容（调用方保证 stagingDir 为本次新建空目录，符合 §10.3 步骤 5）。
func (p *Pipeline) ConfirmSelection(ctx context.Context, r *Result, selectedRel string, topIgnores []string, launchFile string, stagingDir string) (*ConfirmedResult, error) {
	if r == nil {
		return nil, domain.NewAppError(domain.ErrWaitingRootRule, "root_rule", "解包结果为空，无法确认根目录", nil)
	}
	selectedRelClean := strings.ReplaceAll(strings.TrimSpace(selectedRel), `\`, "/")
	if selectedRelClean == "" {
		selectedRelClean = "."
	}
	if selectedRelClean != "." {
		// 子目录模式明确不应用 top_ignores（§9.7.2）
		topIgnores = []string{}
	}
	val, err := ValidateMappedSelection(ctx, r.LogicalRoot, selectedRelClean, topIgnores, launchFile, r.AppName, r.Repo)
	if err != nil {
		return nil, err
	}
	if !val.OK {
		msg := "所选目录未通过主程序校验"
		if len(val.Warnings) > 0 {
			msg = val.Warnings[0]
		}
		return nil, domain.NewAppError(domain.ErrWaitingRootRule, "root_rule", msg, nil)
	}

	mr, err := MapRootToStaging(ctx, r.LogicalRoot, val.SelectedRel, topIgnores, stagingDir)
	if err != nil {
		return nil, err
	}
	// 若因文件名清理改写过 staging 名，同步返回实际目录
	val.TopLevelItems = mr.TopLevel

	rule := &domain.RootRule{
		RootPattern:        ToRootPattern(val.SelectedRel),
		PayloadRule:        r.PayloadRuleSuggested,
		TopIgnores:         nonNilStrings(topIgnores),
		ConfirmedExtractor: r.OuterTool,
		RootDirLabel:       rootDirLabelFor(val.SelectedRel),
	}
	if rule.PayloadRule == "" {
		rule.PayloadRule = ""
	}
	return &ConfirmedResult{
		RootRule:    rule,
		MainExe:     val.MainExe,
		SelectedRel: val.SelectedRel,
		Mapping:     mr,
		StagingDir:  mr.StagingDir,
		Validation:  val,
	}, nil
}

// ConfirmedResult 是用户确认根目录后的完整落地产物。
type ConfirmedResult struct {
	RootRule    *domain.RootRule
	MainExe     string // 推断的 installed_main_exe（相对路径，'/' 分隔；未唯一确定为 ""）
	SelectedRel string
	Mapping     MapResult
	StagingDir  string
	Validation  SelectionValidation
}

// CleanupWorkDir 安全清理一次任务的解包临时目录 T（仅当目录内存在本流水线写入的归属标记文件时才删除）。
func CleanupWorkDir(workRoot string) error {
	if strings.TrimSpace(workRoot) == "" {
		return nil
	}
	clean := filepath.Clean(workRoot)
	base := strings.ToLower(filepath.Base(clean))
	if !strings.HasPrefix(base, "ghstash-extract-") {
		return domain.NewAppError(domain.ErrUnsafeArchive, "cleanup", "拒绝清理非 ghstash-extract- 前缀的目录："+clean, nil)
	}
	marker := filepath.Join(clean, markerFileName)
	if !fileExistsNonDir(marker) {
		// 无归属标记绝不强删（防止误删用户恰好同名的目录）
		return domain.NewAppError(domain.ErrUnsafeArchive, "cleanup", "解包目录缺少本工具归属标记文件，拒绝自动删除："+clean, nil)
	}
	return os.RemoveAll(clean)
}

// staleExtractMaxAge 判定解包临时目录为跨会话遗留的最小未活动时间（1 小时），避免并行实例/测试互删活跃目录。
const staleExtractMaxAge = time.Hour

// CleanupStaleExtractDirs 启动与退出时清理遗留的解包临时目录（仅清理系统临时目录下带本工具归属标记、
// 且最近超过 staleExtractMaxAge 未更新的 ghstash-extract-* 目录）。
func CleanupStaleExtractDirs() (removed int, warnings []string) {
	tmpDir := os.TempDir()
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		return 0, nil
	}
	now := time.Now()
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(strings.ToLower(e.Name()), "ghstash-extract-") {
			continue
		}
		full := filepath.Join(tmpDir, e.Name())
		marker := filepath.Join(full, markerFileName)
		if !fileExistsNonDir(marker) {
			warnings = append(warnings, "跳过无归属标记的同名临时目录："+full)
			continue
		}
		fiDir, err1 := e.Info()
		fiMark, err2 := os.Stat(marker)
		if err1 != nil || err2 != nil {
			continue
		}
		lastActive := fiDir.ModTime()
		if fiMark.ModTime().After(lastActive) {
			lastActive = fiMark.ModTime()
		}
		if now.Sub(lastActive) < staleExtractMaxAge {
			continue // 近期仍在活动，绝不触碰
		}
		if err := os.RemoveAll(full); err == nil {
			removed++
		}
	}
	return removed, warnings
}

// ---- 内部辅助函数 ----

func ensureWorkRoot(workRoot, appID string) (string, error) {
	if strings.TrimSpace(workRoot) == "" {
		// 由 os.MkdirTemp 原子创建全新唯一目录（杜绝固定重试次数用完后撞上旧残留目录混入陈旧 layer-1 内容）
		dir, err := os.MkdirTemp(os.TempDir(), "ghstash-extract-"+domain.AppID8(appID)+"-")
		if err != nil {
			return "", domain.NewAppError(domain.ErrPermissionDenied, "extract", "无法创建解包临时目录："+err.Error(), err)
		}
		workRoot = dir
	}
	clean := filepath.Clean(workRoot)
	if err := os.MkdirAll(clean, 0o755); err != nil {
		return "", domain.NewAppError(domain.ErrPermissionDenied, "extract", "无法创建解包临时目录："+err.Error(), err)
	}
	markerContent := fmt.Sprintf("ghstash extract workdir\napp_id=%s\ncreated_by=ghstash\n", appID)
	if err := os.WriteFile(filepath.Join(clean, markerFileName), []byte(markerContent), 0o644); err != nil {
		return "", domain.NewAppError(domain.ErrPermissionDenied, "extract", "无法写入解包目录归属标记："+err.Error(), err)
	}
	return clean, nil
}

func removeOwnExtractSubdir(dir string) error {
	// 仅清理 layer-1 等流水线自建的子目录（调用方已在外层 WorkRoot 内）
	base := strings.ToLower(filepath.Base(filepath.Clean(dir)))
	if base != "layer-1" && base != "layer-2" && base != "layer-3" {
		return nil
	}
	return os.RemoveAll(dir)
}

func buildPayloadChoiceCandidates(l1Base string, paths []string) []PayloadCandidate {
	out := make([]PayloadCandidate, 0, len(paths))
	for _, p := range paths {
		rel, err := filepath.Rel(l1Base, p)
		if err != nil {
			continue
		}
		var size int64
		if st, err := os.Stat(p); err == nil {
			size = st.Size()
		}
		name := filepath.Base(p)
		out = append(out, PayloadCandidate{
			RelPath: filepath.ToSlash(rel), Name: name, FullPath: p, Size: size,
			IsRuntimeSetup: IsRuntimeInstallerName(name) || isRuntimeMSIName(name),
		})
	}
	// 非运行库优先，再按名称排序
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IsRuntimeSetup != out[j].IsRuntimeSetup {
			return !out[i].IsRuntimeSetup
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func (p *Pipeline) buildPayloadChoiceResult(ctx context.Context, workRoot, l1, pkgKind, outerTool string, depth int, payloadSearchRoot string, fullPaths []string, reason, appName string) *Result {
	_ = ctx
	return &Result{
		Kind:              OutcomeNeedPayloadChoice,
		WorkRoot:          workRoot,
		LogicalRoot:       l1,
		PackageKind:       pkgKind,
		OuterTool:         outerTool,
		Depth:             depth,
		PayloadCandidates: buildPayloadChoiceCandidates(l1, fullPaths),
		PayloadSearchRoot: l1,
		PayloadReason:     reason,
	}
}

func isWiXBundleProbe(p ArchiveProbe) bool {
	if p.HasPathContaining("ux/manifest.xml") {
		return true
	}
	if p.HasPathContaining("attachedcontainer") {
		return true
	}
	return false
}

// isWiXBundlePackage 综合判断 .exe 是否为 WiX Burn Bundle：
//  1. 7z l -slt 文件列表中出现 UX/manifest.xml 或 AttachedContainer；
//  2. 文件头 PE 节表中含 `.wixburn` 节名（8 字节固定节名）——真机 wix314.exe 实测 7z 只列出原始流名 0/u0/u1，
//     不会列出字面 UX/manifest.xml，因此 PE 节表 `.wixburn` 识别是必需补充。
func isWiXBundlePackage(p ArchiveProbe, exePath string) bool {
	if isWiXBundleProbe(p) {
		return true
	}
	return hasWixBurnPESection(exePath)
}

// hasWixBurnPESection 只读检查 PE 前 64 KiB（含 DOS 头、PE 头与节表）是否含 8 字节节名 `.wixburn`。
func hasWixBurnPESection(exePath string) bool {
	f, err := os.Open(exePath)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 64*1024)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return false
	}
	head := buf[:n]
	// 先确认 MZ 头（可选增强，但测试用合成 PE 头也走此函数；只要前 64 KiB 含 8 字节 .wixburn 节名特征即判定）
	return bytes.Contains(head, []byte(".wixburn"))
}

func extNameKind(ext string) string {
	switch ext {
	case ".zip":
		return "zip"
	case ".7z":
		return "7z"
	case ".msi":
		return "msi"
	default:
		return "archive"
	}
}

func bannerTitleFor(pkgKind string) string {
	switch pkgKind {
	case "zip", "7z":
		return "标准压缩包 · 请选择包含主程序的目录作为程序根（外层包装目录不会带入安装目录）"
	case "nsis":
		return "NSIS / Tauri 安装包 · 主程序通常平铺在解包输出总根（可勾选忽略 $PLUGINSDIR 等辅助项）"
	case "electron-nsis":
		return "Electron NSIS 安装包 · 已自动解开内层应用包（app-64.7z 等），请确认程序根目录"
	case "inno", "locked-inno":
		return "Inno Setup 安装包 · 通常选择 {app} 目录作为程序根（目录内文件将原样完整保留）"
	case "msi", "msi-cab", "msi-cab-cab":
		return "MSI 安装包 · 请在目录树中选择实际的程序目录（MSI 解包文件名可能需人工确认）"
	case "wix-bundle", "wix-payload":
		return "WiX Bundle 安装包 · 已解出内层载荷，请确认程序所在的根目录"
	case "exe-7z":
		return "普通 EXE 经 7z 解包 · 请从目录树中确认包含主程序 .exe 的目录"
	default:
		return "解包完成 · 请选择程序根目录"
	}
}

func resolveTargetArch(appArch string) int {
	switch strings.ToLower(strings.TrimSpace(appArch)) {
	case domain.ArchX64, "amd64":
		return archX64
	case domain.ArchArm64, "aarch64":
		return archArm64
	case domain.ArchX86, "i386", "386":
		return archX86
	default:
		switch runtime.GOARCH {
		case "arm64":
			return archArm64
		case "386":
			return archX86
		default:
			return archX64
		}
	}
}

const (
	archX64 = iota + 1
	archArm64
	archX86
)

func resolveAppName(req Request) string {
	if strings.TrimSpace(req.AppName) != "" {
		return req.AppName
	}
	r := strings.TrimRight(req.Repo, "/")
	if idx := strings.LastIndexByte(r, '/'); idx >= 0 {
		r = r[idx+1:]
	}
	return r
}

func isEncryptedError(err error) bool {
	var ae *domain.AppError
	return errors.As(err, &ae) && ae.Code == domain.ErrEncryptedArchive
}

func rootDirLabelFor(selectedRel string) string {
	if selectedRel == "." || selectedRel == "" {
		return "解包输出总根"
	}
	return selectedRel
}

func findChildDirCI(parent, name string) string {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.IsDir() && strings.EqualFold(e.Name(), name) {
			return filepath.Join(parent, e.Name())
		}
	}
	return ""
}

// findElectronInnerArchive 按 §9.5.1 精确选择 Electron-builder 内层包：
// x64 选 app-64.7z/app-64.zip（.7z 优先）；arm64 优先 app-arm64.*，无原生时回退 app-64.*（需 AllowX64OnArm64 确认）；
// x86 选 app-32.*；兼容无架构后缀 app.7z/app.zip。绝不同时选 app-32 和 app-64。
func findElectronInnerArchive(pluginsDir string, targetArch int, allowX64OnArm64 bool) (chosen string, allCands []string, arm64Fallback *PayloadCandidate, err error) {
	entries, err := os.ReadDir(pluginsDir)
	if err != nil {
		return "", nil, nil, nil
	}
	type namedFile struct {
		full string
		name string
		size int64
	}
	var files []namedFile
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		low := strings.ToLower(e.Name())
		if low != "app-64.7z" && low != "app-64.zip" &&
			low != "app-arm64.7z" && low != "app-arm64.zip" &&
			low != "app-32.7z" && low != "app-32.zip" &&
			low != "app.7z" && low != "app.zip" {
			continue
		}
		var sz int64
		if st, serr := e.Info(); serr == nil {
			sz = st.Size()
		}
		files = append(files, namedFile{full: filepath.Join(pluginsDir, e.Name()), name: e.Name(), size: sz})
	}
	if len(files) == 0 {
		return "", nil, nil, nil
	}

	pickGroup := func(stems ...string) (string, []string) {
		for _, stem := range stems {
			var sevenZ, zips []string
			for _, f := range files {
				low := strings.ToLower(f.name)
				if low == stem+".7z" {
					sevenZ = append(sevenZ, f.full)
				} else if low == stem+".zip" {
					zips = append(zips, f.full)
				}
			}
			if len(sevenZ) == 1 {
				return sevenZ[0], nil
			}
			if len(sevenZ) > 1 {
				return "", sevenZ
			}
			if len(zips) == 1 {
				return zips[0], nil
			}
			if len(zips) > 1 {
				return "", zips
			}
		}
		return "", nil
	}

	switch targetArch {
	case archX86:
		chosen, allCands = pickGroup("app-32", "app")
	case archArm64:
		chosen, allCands = pickGroup("app-arm64", "app")
		if chosen == "" && len(allCands) == 0 {
			// 检查是否只有 x64 的 app-64.* 可供兼容回退
			xChosen, xCands := pickGroup("app-64")
			if xChosen != "" || len(xCands) > 0 {
				if !allowX64OnArm64 {
					full := xChosen
					if full == "" && len(xCands) > 0 {
						full = xCands[0]
					}
					var sz int64
					if st, serr := os.Stat(full); serr == nil {
						sz = st.Size()
					}
					return "", nil, &PayloadCandidate{
						FullPath: full, Name: filepath.Base(full), RelPath: filepath.ToSlash(filepath.Join("$PLUGINSDIR", filepath.Base(full))),
						Size: sz,
					}, nil
				}
				// 用户已确认兼容运行 x64 包
				c, cs := pickGroup("app-64")
				return c, cs, nil, nil
			}
		}
	default: // x64
		chosen, allCands = pickGroup("app-64", "app")
	}
	return chosen, allCands, nil, nil
}

func filterArchiveOnlyPayloads(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		low := strings.ToLower(p)
		if strings.HasSuffix(low, ".7z") || strings.HasSuffix(low, ".zip") {
			out = append(out, p)
		}
	}
	return out
}

func filterArchiveOrMSIPayloads(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		low := strings.ToLower(p)
		if strings.HasSuffix(low, ".7z") || strings.HasSuffix(low, ".zip") || strings.HasSuffix(low, ".msi") {
			out = append(out, p)
		}
	}
	return out
}

func collectMSICandidates(root string) (all []string, nonRuntime []string, err error) {
	// 优先收集 AttachedContainer 下的 .msi，避免 UX 里的辅助工具 msi 干扰
	var searchRoots []string
	if ac := findChildDirCI(root, "AttachedContainer"); ac != "" {
		searchRoots = append(searchRoots, ac)
	} else {
		searchRoots = append(searchRoots, root)
	}

	scan := func(base string) (msis, nonRt []string) {
		_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || d == nil {
				return nil
			}
			if d.IsDir() {
				if info, ierr := d.Info(); ierr == nil && win32.IsReparsePointInfo(info) {
					return filepath.SkipDir
				}
				rel, _ := filepath.Rel(base, p)
				if rel != "." && strings.Count(rel, string(filepath.Separator)) > 4 {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.EqualFold(filepath.Ext(d.Name()), ".msi") {
				msis = append(msis, p)
				if !isRuntimeMSIName(d.Name()) {
					nonRt = append(nonRt, p)
				}
			}
			return nil
		})
		return msis, nonRt
	}
	for _, sr := range searchRoots {
		m, nr := scan(sr)
		all = append(all, m...)
		nonRuntime = append(nonRuntime, nr...)
	}
	return all, nonRuntime, nil
}

func isRuntimeMSIName(name string) bool {
	low := strings.ToLower(name)
	for _, kw := range []string{"vc_redist", "vcredist", "webview2", "windowsdesktop-runtime", "dotnet-runtime", "aspnetcore"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func dirHasExeOrDLL(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d == nil {
			return nil
		}
		if d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			if rel != "." && strings.Count(rel, string(filepath.Separator)) >= 6 {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext == ".exe" || ext == ".dll" {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func listTopLevelCABs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".cab") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(out)
	return out, nil
}

func resolveRelFileInside(baseDir, rel string) (string, error) {
	c := pathCleanSlash(rel)
	if c == "" || strings.HasPrefix(c, "/") || c == ".." || strings.HasPrefix(c, "../") {
		return "", domain.NewAppError(domain.ErrUnsafeArchive, "payload_rule", "内层载荷相对路径非法", nil)
	}
	full := filepath.Clean(filepath.Join(baseDir, filepath.FromSlash(c)))
	if !domain.IsPathWithinOrEqual(full, baseDir) || !fileExistsNonDir(full) {
		return "", domain.NewAppError(domain.ErrExtractFailed, "payload_rule", "选择的内层载荷文件在解包结果中不存在："+rel, nil)
	}
	return full, nil
}

func pathCleanSlash(s string) string {
	return filepath.ToSlash(filepath.Clean(strings.ReplaceAll(strings.TrimSpace(s), "\\", "/")))
}

func uniqueName(stem string, used map[string]bool) string {
	base := sanitizeASCIIName(stem)
	if base == "" {
		base = "cab"
	}
	cand := base
	for i := 2; used[strings.ToLower(cand)]; i++ {
		cand = fmt.Sprintf("%s-%d", base, i)
	}
	used[strings.ToLower(cand)] = true
	return cand
}

func sanitizeASCIIName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

func containsStringFold(list []string, want string) bool {
	for _, s := range list {
		if strings.EqualFold(s, want) {
			return true
		}
	}
	return false
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
