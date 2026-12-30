//go:build windows

package extract

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/download"
	"github.com/qingyu910/ghstash/internal/netx"
	"github.com/qingyu910/ghstash/internal/tools"
)

type realSampleSpec struct {
	Key    string
	Label  string
	URL    string
	Size   int64
	Digest string // "sha256:..." 或空
}

// 全部为固定 tag 的真实 Release 资产直链（避免上游发新版漂移；SHA-256/Size 取自官方 API 响应）。
var m2Samples = []realSampleSpec{
	{
		Key: "ripgrep-zip", Label: "BurntSushi/ripgrep Windows msvc zip（平铺多层外壳 zip）",
		URL:  "https://github.com/BurntSushi/ripgrep/releases/download/16.0.0/ripgrep-16.0.0-x86_64-pc-windows-msvc.zip",
		Size: 1782487, Digest: "sha256:f418ae83e63046a94a7b5f3a44bf3a169f66e689164856ecee02547131c73931",
	},
	{
		Key: "tauri-pot-nsis", Label: "pot-app/pot-desktop Tauri NSIS（外层平铺 pot.exe）",
		URL:  "https://github.com/pot-app/pot-desktop/releases/download/3.0.7/pot_3.0.7_x64-setup.exe",
		Size: 34105974,
	},
	{
		Key: "electron-drawio-nsis", Label: "jgraph/drawio-desktop Electron NSIS（app-64.7z 内层包）",
		URL:  "https://github.com/jgraph/drawio-desktop/releases/download/v33.0.9/draw.io-33.0.9-windows-installer.exe",
		Size: 146514816, Digest: "sha256:6f5ade6338226f7d53cf57875b2324db7d603475f069b7529afb08f97267a3fb",
	},
	{
		Key: "inno-mpvnet", Label: "mpvnet-player/mpv.net Inno Setup 6.1.0（{app} 目录）",
		URL:  "https://github.com/mpvnet-player/mpv.net/releases/download/v7.1.2.0/mpv.net-v7.1.2.0-setup-x64.exe",
		Size: 38021649, Digest: "sha256:d9ad12a9bc007576506eb632bef0d79389eb0c25d113ab4e22dcb75e386b81d7",
	},
	{
		Key: "nsis-notepadpp", Label: "notepad-plus-plus 现代签名 NSIS 3（默认 7z 报 PE、需 -tNsis 识别）",
		URL:  "https://github.com/notepad-plus-plus/notepad-plus-plus/releases/download/v8.9.9.1/npp.8.9.9.1.Installer.x64.exe",
		Size: 7048536, Digest: "sha256:ce3267f5c4e7e42f847e00f4b20234da6150647203033cdde34a69593efc3152",
	},
}

type sampleReportItem struct {
	Key              string   `json:"key"`
	Label            string   `json:"label"`
	PackageFile      string   `json:"package_file"`
	Bytes            int64    `json:"bytes"`
	VerifyMethod     string   `json:"verify_method"`
	SHA256           string   `json:"sha256"`
	OuterTool        string   `json:"outer_tool"`
	PackageKind      string   `json:"package_kind"`
	ProbeType        string   `json:"probe_type"`
	Depth            int      `json:"depth"`
	PayloadUsed      string   `json:"payload_used,omitempty"`
	FirstRunKind     string   `json:"first_run_kind"`
	SelectedRel      string   `json:"selected_rel"`
	RootPattern      string   `json:"root_pattern"`
	PayloadRule      string   `json:"payload_rule,omitempty"`
	TopIgnores       []string `json:"top_ignores"`
	MainExe          string   `json:"main_exe"`
	StagingTopLevel  []string `json:"staging_top_level"`
	StagingSubdirs   []string `json:"staging_second_level_sample"`
	UpdateAutoReused bool     `json:"update_auto_reused"`
	ElapsedSec       float64  `json:"elapsed_seconds"`
}

func downloadOrReuseSample(ctx context.Context, t *testing.T, cacheDir string, spec realSampleSpec) (path, method, shaHex string, fromCache bool) {
	t.Helper()
	final := filepath.Join(cacheDir, spec.Key+filepath.Ext(spec.URL))
	if st, err := os.Stat(final); err == nil && !st.IsDir() {
		// 缓存文件先做完整性校验（大小 + 若有 digest 则 sha256），通过则秒级复用不重复下载
		h, hashErr := fileSHA256String(final)
		if hashErr == nil {
			if spec.Digest != "" && strings.EqualFold(h, strings.TrimPrefix(spec.Digest, "sha256:")) {
				return final, "sha256(cached)", h, true
			}
			if spec.Digest == "" && st.Size() == spec.Size {
				return final, "size(cached)", h, true
			}
		}
		_ = os.Remove(final) // 缓存损坏重下
	}

	sc, err := netx.NewSharedClient(netx.ProxyOptions{Mode: "system"}, "", "0.1.0-m2test")
	if err != nil {
		t.Fatalf("构造网络栈失败: %v", err)
	}
	defer sc.CloseIdle()
	dl := download.New(download.Options{HTTPClient: sc.Client(), Redactor: sc.Redactor()})
	assetName := filepath.Base(spec.URL)
	res, err := dl.Download(ctx, spec.Key, download.Item{
		ID: 1, Name: assetName, URL: spec.URL, Size: spec.Size, Digest: spec.Digest,
	}, cacheDir, func(p domain.DownloadProgress) {
		_ = p
	})
	if err != nil {
		t.Fatalf("下载真实样本 %s 失败: %v", spec.Label, err)
	}
	// 将下载产物移动到缓存固定文件名（同卷原子改名）
	if err := os.Rename(res.FinalPath, final); err != nil {
		t.Fatalf("移动下载缓存失败: %v", err)
	}
	_ = os.RemoveAll(res.DLDir)
	return final, res.VerifiedMethod, res.SHA256Hex, false
}

func fileSHA256String(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return hashSHA256HexOfReader(f)
}

func hashSHA256HexOfReader(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func walkHasSuffix(dir, suffix string) (bool, string) {
	found := false
	var sample string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d == nil {
			return nil
		}
		if !d.IsDir() && strings.HasSuffix(strings.ToLower(p), strings.ToLower(suffix)) {
			found = true
			rel, _ := filepath.Rel(dir, p)
			sample = rel
			return filepath.SkipAll
		}
		return nil
	})
	return found, sample
}

func secondLevelSample(dir string, max int) []string {
	out := []string{}
	l1, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e1 := range l1 {
		if !e1.IsDir() {
			continue
		}
		l2, _ := os.ReadDir(filepath.Join(dir, e1.Name()))
		for _, e2 := range l2 {
			out = append(out, e1.Name()+"/"+e2.Name())
			if len(out) >= max {
				return out
			}
		}
	}
	return out
}

func TestM2RealSamplesEndToEnd(t *testing.T) {
	if os.Getenv("GHSTASH_E2E_SAMPLES") != "1" {
		t.Skip("设置 GHSTASH_E2E_SAMPLES=1 运行真实 GitHub 样本解包回归（会下载共约 230 MiB 真实安装包并缓存）")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	// 1) 真机工具发现与能力检测（来自 internal/tools）
	statuses := tools.DiscoverAndProbe(ctx, tools.DiscoverOptions{}, nil)
	tp := ToolPathsFromStatuses(statuses)
	for _, s := range statuses {
		t.Logf("工具: %s ready=%v path=%s ver=%s", s.ID, s.Ready, s.ExePath, s.Version)
	}
	if !tp.SevenZipReady || tp.SevenZipExe == "" {
		t.Fatalf("真实 7z 未就绪: %+v", statuses)
	}

	cacheDir := filepath.Join(os.TempDir(), "ghstash-m2-samples-cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}

	report := struct {
		GeneratedAt string             `json:"generated_at"`
		SevenZipExe string             `json:"seven_zip_exe"`
		Items       []sampleReportItem `json:"items"`
		ExtraChecks map[string]string  `json:"extra_checks"`
	}{
		GeneratedAt: time.Now().Format(time.RFC3339),
		SevenZipExe: tp.SevenZipExe,
		Items:       []sampleReportItem{},
		ExtraChecks: map[string]string{},
	}

	// ---- §14.2.1 先做 7z 基础类型识别：真实 zip 与真实 7z 压缩包 ----
	{
		srcDir := t.TempDir()
		writeTestFile(t, filepath.Join(srcDir, "hello.txt"), "hello 7z format probe")
		// 真 zip：Go archive/zip 生成标准 zip
		zipPath := filepath.Join(srcDir, "sample.zip")
		zf, err := os.Create(zipPath)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(zf)
		w, _ := zw.Create("dir-in-zip/hello.txt")
		_, _ = w.Write([]byte("zip payload content"))
		_ = zw.Close()
		_ = zf.Close()

		realEng := NewRealEngine(tp)
		pZip, err := realEng.ProbeArchive(ctx, zipPath)
		if err != nil || !strings.EqualFold(pZip.Type, "zip") {
			t.Fatalf("7z l -slt 对 zip 应识别 Type=zip，got %q err=%v", pZip.Type, err)
		}
		report.ExtraChecks["7z_type_zip"] = pZip.Type

		// 真 7z 压缩包：用真实 7z.exe a 创建
		sevenZPath := filepath.Join(srcDir, "sample.7z")
		wr := WinRunner{}
		res7a, err7a := wr.Run(ctx, RunCmdOptions{
			Exe: tp.SevenZipExe, Args: []string{"a", sevenZPath, filepath.Join(srcDir, "hello.txt"), "-bso0", "-bsp0"},
			WorkDir: filepath.Dir(tp.SevenZipExe), Timeout: 30 * time.Second,
		})
		if err7a != nil || res7a.ExitCode != 0 {
			t.Fatalf("创建测试 .7z 失败: %v tail=%s", err7a, res7a.OutputTail)
		}
		p7z, err := realEng.ProbeArchive(ctx, sevenZPath)
		if err != nil || !strings.EqualFold(p7z.Type, "7z") {
			t.Fatalf("7z l -slt 对 .7z 应识别 Type=7z，got %q err=%v", p7z.Type, err)
		}
		report.ExtraChecks["7z_type_7z"] = p7z.Type
	}

	// ---- §14.2.3 WiX Burn Bundle + dark 真机专项检验 + WiX 流水线 dark 外层路由验证 ----
	t.Run("wix-burn-dark-check", func(t *testing.T) {
		wixSpec := realSampleSpec{
			Key:  "wix-burn-wix314",
			URL:  "https://github.com/wixtoolset/wix3/releases/download/wix3141rtm/wix314.exe",
			Size: 32438176,
		}
		pkgFile, vMethod, shaHex, fromCache := downloadOrReuseSample(ctx, t, cacheDir, wixSpec)
		t.Logf("WiX Bundle 安装包就绪: bytes=%d fromCache=%v", specSizeOf(wixSpec), fromCache)
		_ = vMethod
		_ = shaHex

		// 1) PE .wixburn 节识别与 7z 探测 Type 记录
		hasSec := hasWixBurnPESection(pkgFile)
		if !hasSec {
			t.Fatal("wix314.exe 应检出 .wixburn PE 节名")
		}
		pb, _ := ProbeArchiveWith7z(ctx, WinRunner{}, tp.SevenZipExe, pkgFile)
		report.ExtraChecks["wix314_probe_type"] = pb.Type

		// 2) dark 直接解包：验证 .wxs 不泄漏到 outRoot 外 + manifest.xml 映射后找到真实 .msi + 内层 .msi Type=Compound
		darkSandbox := t.TempDir()
		outRoot := filepath.Join(darkSandbox, "dark-out")
		dr, derr := ExtractDarkWith(ctx, WinRunner{}, tp.DarkExe, pkgFile, outRoot, false)
		if derr != nil {
			t.Fatalf("dark 真实解包 wix314.exe 失败: %v", derr)
		}
		t.Logf("dark manifest 映射结果: renames=%d warnings=%v", len(dr.Renames), dr.Warnings)
		for _, e := range mustReadDirT(t, darkSandbox) {
			if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".wxs") {
				t.Fatalf("发现 .wxs 垃圾文件泄漏到 outRoot 外: %s", e.Name())
			}
		}
		report.ExtraChecks["dark_no_wxs_leak_outside_outroot"] = "pass"

		var msiFiles []string
		_ = filepath.WalkDir(outRoot, func(p string, d os.DirEntry, err error) error {
			if err == nil && d != nil && !d.IsDir() && strings.HasSuffix(strings.ToLower(d.Name()), ".msi") {
				msiFiles = append(msiFiles, p)
			}
			return nil
		})
		if len(msiFiles) == 0 {
			t.Fatal("dark 解包后未找到真实 .msi 载荷文件")
		}
		pMsi, mErr := ProbeArchiveWith7z(ctx, WinRunner{}, tp.SevenZipExe, msiFiles[0])
		if mErr != nil || pMsi.Type != "Compound" {
			t.Fatalf("7z 对内层 MSI 应识别 Type=Compound，got %q err=%v", pMsi.Type, mErr)
		}
		report.ExtraChecks["7z_type_msi_compound"] = pMsi.Type
		report.ExtraChecks["dark_msi_files_found"] = strings.Join(shortBasenames(msiFiles), ", ")

		// 3) 完整 Pipeline 对 wix314.exe 的路由：必须走 dark 外层（.wixburn 特征命中），多 .msi 载荷返回内层选择
		pWix := NewPipeline(NewRealEngine(tp), tp)
		rw, werr := pWix.Run(ctx, Request{AppID: "wix-real", PackagePath: pkgFile, Arch: "x64", AppName: "wix", Repo: "wixtoolset/wix3", WorkRoot: filepath.Join(t.TempDir(), "ghstash-extract-wix-real")})
		if werr != nil {
			t.Fatalf("WiX Bundle Pipeline.Run 报错: %v", werr)
		}
		defer func() { _ = CleanupWorkDir(rw.WorkRoot) }()
		t.Logf("WiX Pipeline 路由结果: kind=%s outer=%s packageKind=%s candidates=%d", rw.Kind, rw.OuterTool, rw.PackageKind, len(rw.PayloadCandidates))
		if rw.OuterTool != "dark" {
			t.Fatalf("含 .wixburn 节名的 Bundle 必须路由到 dark 外层，got outer=%s", rw.OuterTool)
		}
		report.ExtraChecks["wix314_pipeline_outer_tool"] = rw.OuterTool
		report.ExtraChecks["wix314_pipeline_kind"] = string(rw.Kind)
	})

	// ---- 跑 5 个真实样本：下载 → 解包 → 确认/规则 → 映射暂存 → 保存 RootRule 二次自动复用 ----
	for _, spec := range m2Samples {
		spec := spec
		t.Run(spec.Key, func(t *testing.T) {
			start := time.Now()
			t.Logf("=== 样本开始: %s (%s) ===", spec.Key, spec.Label)
			pkgFile, vMethod, shaHex, fromCache := downloadOrReuseSample(ctx, t, cacheDir, spec)
			t.Logf("安装包就绪: %s bytes=%d 校验方式=%s fromCache=%v", filepath.Base(pkgFile), spec.Size, vMethod, fromCache)

			p := NewPipeline(NewRealEngine(tp), tp)

			// 探测 Type（记录）
			probeRes, _ := ProbeArchiveWith7z(ctx, WinRunner{}, tp.SevenZipExe, pkgFile)

			// 第一次：RootRule = nil 首次安装
			r1, err := p.Run(ctx, Request{
				AppID: "sample-" + spec.Key, PackagePath: pkgFile,
				AppName: repoAppNameFor(spec.Key), Repo: repoNameFor(spec.Key),
				Arch: "x64", PackagePref: domain.PkgArchiveFirst, ExtractorLock: "auto",
			})
			if err != nil {
				t.Fatalf("真实样本 Pipeline.Run 首次失败: %v", err)
			}
			t.Logf("首次 Run 结果: kind=%s packageKind=%s outer=%s depth=%d logicalRoot=%s suggestedRel=%q payload=%q",
				r1.Kind, r1.PackageKind, r1.OuterTool, r1.Depth, r1.LogicalRoot, r1.SuggestedRel, r1.PayloadUsedRel)

			if r1.Kind == OutcomeNeedPayloadChoice {
				// WiX 可能带多个 .msi 时按规则选主程序 .msi（含 wix 或 msi 最大文件）
				if len(r1.PayloadCandidates) == 0 {
					t.Fatalf("NeedPayloadChoice 但候选为空")
				}
				sel := r1.PayloadCandidates[0].RelPath
				for _, pc := range r1.PayloadCandidates {
					if strings.Contains(strings.ToLower(pc.Name), "wix") && strings.HasSuffix(strings.ToLower(pc.Name), ".msi") {
						sel = pc.RelPath
						break
					}
				}
				t.Logf("样本含多个内层载荷，模拟用户选择: %s", sel)
				r1, err = p.Run(ctx, Request{
					AppID: "sample-" + spec.Key, PackagePath: pkgFile,
					AppName: repoAppNameFor(spec.Key), Repo: repoNameFor(spec.Key),
					Arch: "x64", WorkRoot: r1.WorkRoot, SelectedPayloadRel: sel,
				})
				if err != nil {
					t.Fatalf("选择内层载荷后推进失败: %v", err)
				}
			}
			defer func() {
				if cerr := CleanupWorkDir(r1.WorkRoot); cerr != nil {
					t.Logf("清理解包临时目录提示: %v", cerr)
				}
			}()

			if r1.Kind != OutcomeNeedRootConfirm {
				t.Fatalf("首次安装 RootRule=nil 必须进入根目录确认，got %s", r1.Kind)
			}

			// 检查 -xr!*.nsis 铁律：解包产物里绝不能残留 .nsis 脚本文件
			if hasNsis, samplePath := walkHasSuffix(r1.LogicalRoot, ".nsis"); hasNsis {
				t.Fatalf("7z 解包产物中残留了 .nsis 脚本（-xr!*.nsis 未生效）: %s", samplePath)
			}

			// 模拟用户在确认窗口确认预高亮根（Tauri 为 "."，Electron 为内层根 "."，Inno 为 "{app}"，ripgrep 为外层版本子目录）
			selRel := r1.SuggestedRel
			if selRel == "" {
				selRel = "."
			}
			stagingParent := t.TempDir()
			stagingDir := filepath.Join(stagingParent, ".ghstash-staging-"+spec.Key)
			cr, err := p.ConfirmSelection(ctx, r1, selRel, r1.SuggestedIgnores, "", stagingDir)
			if err != nil {
				t.Fatalf("ConfirmSelection 映射暂存失败: %v", err)
			}
			st := cr.Mapping
			if st.FilesCopied == 0 || cr.MainExe == "" {
				t.Fatalf("映射后文件数或主程序为空: files=%d mainExe=%q warnings=%v", st.FilesCopied, cr.MainExe, cr.Validation.Warnings)
			}
			// 安装目录下直接有主程序（不残留外层版本目录 / $PLUGINSDIR / {app}）
			if isDir(filepath.Join(cr.StagingDir, "$PLUGINSDIR")) {
				t.Fatal("暂存目录中不应残留 $PLUGINSDIR")
			}
			t.Logf("确认映射完成: selectedRel=%q rootPattern=%q payloadRule=%q topIgnores=%v mainExe=%s files=%d bytes=%d 顶层=%v",
				cr.SelectedRel, cr.RootRule.RootPattern, cr.RootRule.PayloadRule, cr.RootRule.TopIgnores, cr.MainExe, st.FilesCopied, st.BytesCopied, st.TopLevel)

			// 结构断言按样本类别核对“不多套一层外层目录”
			switch spec.Key {
			case "ripgrep-zip":
				if !fileExistsNonDir(filepath.Join(cr.StagingDir, "rg.exe")) {
					t.Fatalf("ripgrep 安装目录下应直接是 rg.exe 而不多套一层版本目录，顶层=%v", st.TopLevel)
				}
				if cr.RootRule.RootPattern == "ripgrep-16.0.0-x86_64-pc-windows-msvc" || cr.RootRule.RootPattern == "." {
					t.Fatalf("ripgrep 外层版本目录 root_pattern 应泛化，got %s", cr.RootRule.RootPattern)
				}
			case "tauri-pot-nsis":
				if !fileExistsNonDir(filepath.Join(cr.StagingDir, "pot.exe")) && !fileExistsNonDir(filepath.Join(cr.StagingDir, "Pot.exe")) {
					t.Fatalf("Pot Tauri 安装目录下应直接有 pot.exe，顶层=%v", st.TopLevel)
				}
			case "electron-drawio-nsis":
				if r1.PackageKind != "electron-nsis" || r1.Depth != 2 {
					t.Fatalf("draw.io 应被识别为 Electron NSIS 并解开第 2 层内层包: kind=%s depth=%d", r1.PackageKind, r1.Depth)
				}
				mainRel := strings.ReplaceAll(cr.MainExe, `\`, "/")
				if !fileExistsNonDir(filepath.Join(cr.StagingDir, filepath.FromSlash(mainRel))) {
					t.Fatalf("Electron 主程序不存在于暂存目录: %s", mainRel)
				}
				if !isDir(filepath.Join(cr.StagingDir, "resources")) {
					t.Fatalf("Electron 暂存目录应包含 resources 子目录，顶层=%v", st.TopLevel)
				}
			case "inno-mpvnet":
				if r1.OuterTool != "innounp" || cr.RootRule.RootPattern != "{app}" {
					t.Fatalf("Inno 样本应由 innounp 解包且 root_pattern={app}，实际 outer=%s rule=%s", r1.OuterTool, cr.RootRule.RootPattern)
				}
				mainRel := strings.ReplaceAll(cr.MainExe, `\`, "/")
				if cr.MainExe == "" || !fileExistsNonDir(filepath.Join(cr.StagingDir, filepath.FromSlash(mainRel))) {
					t.Fatalf("Inno {app} 映射后应直接找到主程序且不再多套 {app} 目录: mainExe=%s top=%v", cr.MainExe, st.TopLevel)
				}
			case "nsis-notepadpp":
				if r1.PackageKind != "nsis" || r1.Depth != 1 {
					t.Fatalf("Notepad++ 现代 NSIS 应经 -tNsis 识别为 NSIS 平铺解包: kind=%s depth=%d", r1.PackageKind, r1.Depth)
				}
				if !fileExistsNonDir(filepath.Join(cr.StagingDir, "notepad++.exe")) {
					t.Fatalf("Notepad++ 安装目录下应直接有 notepad++.exe，顶层=%v", st.TopLevel)
				}
			}
			// 通用检查：$INSTDIR 平铺包（zip/draw.io/Pot）不应残留 $_xx_；Notepad++ 的 $_23_ 是包内 $APPDATA 配置目录的真实条目
			// （7z 对非 $INSTDIR 变量目标目录合成 $_NN_ 目录名），由确认窗口按用户勾选忽略处理，不断言消灭。
			if spec.Key != "nsis-notepadpp" {
				for _, topName := range st.TopLevel {
					if strings.HasPrefix(topName, "$_") {
						t.Fatalf("暂存目录出现非预期 $_ 顶层目录: %q", topName)
					}
				}
			}

			// 第二次模拟“更新”：带保存的 RootRule 重新走 Run（全新 WorkRoot，模拟重新下载新版）→ 必须自动复用不再弹窗
			r2, err := p.Run(ctx, Request{
				AppID: "sample-" + spec.Key, PackagePath: pkgFile,
				AppName: repoAppNameFor(spec.Key), Repo: repoNameFor(spec.Key),
				Arch: "x64", PackagePref: domain.PkgArchiveFirst, ExtractorLock: "auto",
				RootRule: cr.RootRule, WorkRoot: filepath.Join(t.TempDir(), "ghstash-extract-update"),
			})
			if err != nil {
				t.Fatalf("第二次携带 RootRule 运行报错: %v", err)
			}
			defer func() { _ = CleanupWorkDir(r2.WorkRoot) }()
			autoReused := r2.Kind == OutcomeAutoMapped
			t.Logf("二次更新模拟: kind=%s reused=%v mainExe=%s reuseNote=%q reason=%q",
				r2.Kind, autoReused, r2.MainExe, r2.RuleReuseNote, r2.NeedRootReason)
			if !autoReused {
				t.Fatalf("保存 RootRule 后更新应自动复用规则（OutcomeAutoMapped），却返回 %s（reason=%s suggestedRel=%s）",
					r2.Kind, r2.NeedRootReason, r2.SuggestedRel)
			}
			// 二次自动映射也做一次 Confirm 映射确认目录结构一致
			cr2, err := p.ConfirmSelection(ctx, r2, r2.SelectedRel, r2.TopIgnores, "", filepath.Join(t.TempDir(), ".ghstash-staging-update"))
			if err != nil || cr2.MainExe != cr.MainExe {
				t.Fatalf("自动复用后的暂存映射结果不一致: %+v err=%v", cr2, err)
			}

			report.Items = append(report.Items, sampleReportItem{
				Key: spec.Key, Label: spec.Label, PackageFile: filepath.Base(pkgFile), Bytes: spec.Size,
				VerifyMethod: vMethod, SHA256: shaHex,
				OuterTool: r1.OuterTool, PackageKind: r1.PackageKind, ProbeType: probeRes.Type,
				Depth: r1.Depth, PayloadUsed: r1.PayloadUsedRel,
				FirstRunKind: string(r1.Kind), SelectedRel: cr.SelectedRel,
				RootPattern: cr.RootRule.RootPattern, PayloadRule: cr.RootRule.PayloadRule,
				TopIgnores: cr.RootRule.TopIgnores, MainExe: cr.MainExe,
				StagingTopLevel: st.TopLevel, StagingSubdirs: secondLevelSample(cr.StagingDir, 25),
				UpdateAutoReused: autoReused,
				ElapsedSec:       time.Since(start).Seconds(),
			})
		})
	}

	// 报告写到 %TEMP%\ghstash-m2-samples-report.json（或指定路径），方便审查快照与归档到 DEVELOPMENT.md
	outPath := os.Getenv("GHSTASH_M2_REPORT")
	if outPath == "" {
		outPath = filepath.Join(os.TempDir(), "ghstash-m2-samples-report.json")
	}
	b, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outPath, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("M2 真实样本结构快照报告已写入: %s", outPath)
}

func shortBasenames(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = filepath.Base(p)
	}
	return out
}

func repoAppNameFor(key string) string {
	switch key {
	case "tauri-pot-nsis":
		return "Pot"
	case "electron-drawio-nsis":
		return "draw.io"
	case "inno-mpvnet":
		return "mpv.net"
	case "nsis-notepadpp":
		return "Notepad++"
	default:
		return "ripgrep"
	}
}

func repoNameFor(key string) string {
	switch key {
	case "tauri-pot-nsis":
		return "pot-app/pot-desktop"
	case "electron-drawio-nsis":
		return "jgraph/drawio-desktop"
	case "inno-mpvnet":
		return "mpvnet-player/mpv.net"
	case "nsis-notepadpp":
		return "notepad-plus-plus/notepad-plus-plus"
	default:
		return "BurntSushi/ripgrep"
	}
}

func specSizeOf(s realSampleSpec) int64 { return s.Size }

func mustReadDirT(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	e, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return e
}
