package extract

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
)

type fakeRunner struct {
	calls []RunCmdOptions
	res   RunCmdResult
	err   error
	onRun func(opts RunCmdOptions)
}

func (f *fakeRunner) Run(_ context.Context, opts RunCmdOptions) (RunCmdResult, error) {
	f.calls = append(f.calls, opts)
	if opts.StdoutLine != nil && f.res.StdoutTail != "" {
		for _, ln := range strings.Split(f.res.StdoutTail, "\n") {
			opts.StdoutLine(ln)
		}
	}
	if f.onRun != nil {
		f.onRun(opts)
	}
	return f.res, f.err
}

func TestSevenZipCommandArgsAndSLTParser(t *testing.T) {
	// 1) l -slt 绝不带 -ba
	largs := Build7zListArgs(`D:\pkg\setup.exe`)
	if strings.Join(largs, " ") != "l -slt "+`D:\pkg\setup.exe` {
		t.Fatalf("7z l 参数错误（禁止 -ba）: %v", largs)
	}
	for _, a := range largs {
		if a == "-ba" {
			t.Fatal("严禁给 7z l 加 -ba，会丢失 Type 头部")
		}
	}

	// 2) 7z x 参数：x 不用 e、-o 无空格且去末尾反斜杠、-xr!*.nsis、-bso0 -bsp1
	xargs := Build7zExtractArgs(`D:\pkg\pkg.zip`, `D:\out\dir\`)
	want := []string{"x", `D:\pkg\pkg.zip`, `-o` + `D:\out\dir`, "-y", "-aoa", "-xr!*.nsis", "-bso0", "-bsp1"}
	if strings.Join(xargs, "|") != strings.Join(want, "|") {
		t.Fatalf("7z x 参数不符:\ngot  %v\nwant %v", xargs, want)
	}
	for _, a := range xargs {
		if a == "e" || a == "-e" || strings.HasSuffix(a, `\`) {
			t.Fatalf("7z x 参数含禁用项或末尾反斜杠（可能转义闭引号）: %q", a)
		}
	}

	// 3) innounp 参数：-x -b -y -o -u -q -d<dir>，绝不加 -h 或 -c{app}
	iargs := BuildInnoExtractArgs(`D:\pkg\npp.exe`, `D:\out\inno\`)
	iwant := []string{"-x", "-b", "-y", "-o", "-u", "-q", `-d` + `D:\out\inno`, `D:\pkg\npp.exe`}
	if strings.Join(iargs, "|") != strings.Join(iwant, "|") {
		t.Fatalf("innounp 参数不符:\ngot  %v\nwant %v", iargs, iwant)
	}
	joinedI := strings.Join(iargs, " ")
	if strings.Contains(joinedI, "-h") || strings.Contains(joinedI, "-c{app}") || strings.Contains(joinedI, "-e") {
		t.Fatalf("innounp 参数包含禁用选项: %v", iargs)
	}

	// 4) 7z l -slt 解析：只取第一个 ---------- 之前的 Type，Path 只取分隔线之后
	slt := strings.Join([]string{
		"7-Zip 26.03 (x64) : Copyright (c) Igor Pavlov",
		"",
		"Scanning the drive for archives:",
		"1 file, 12345 bytes (13 KiB)",
		"",
		"Listing archive: D:\\downloads\\pot-setup.exe",
		"",
		"--",
		"Path = D:\\downloads\\pot-setup.exe",
		"Type = Nsis",
		"Physical Size = 12345",
		"Method = Deflate64",
		"Solid = -",
		"Headers Size = 500",
		"Embedded Stub Size = 123",
		"----------",
		"Path = $PLUGINSDIR",
		"Size = 0",
		"",
		"Path = $PLUGINSDIR\\app-64.7z",
		"Size = 987654",
		"",
		"Path = $PLUGINSDIR\\[NSIS].nsis",
		"Size = 4096",
		"",
		"Path = Pot.exe",
		"Size = 12345",
	}, "\r\n")
	p := Parse7zSLT(slt)
	if p.Type != "Nsis" {
		t.Fatalf("归档 Type 应为 Nsis，got %q", p.Type)
	}
	// 归档自身 Path 在分隔线之前，绝不能进 Files
	if len(p.Files) != 4 {
		t.Fatalf("Files 应只含分隔线之后的 4 个条目，got %d: %v", len(p.Files), p.Files)
	}
	if !p.HasPathContaining("$PLUGINSDIR/app-64.7z") || !p.HasPathContaining("[NSIS].nsis") {
		t.Fatalf("路径分隔符应统一转换为 '/': %v", p.Files)
	}

	// 5) Compound MSI 与加密归档识别
	pMsi := Parse7zSLT("Path = x.msi\nType = Compound\n----------\nPath = stream1\n")
	if pMsi.Type != "Compound" {
		t.Fatalf("MSI Type 应为 Compound，got %q", pMsi.Type)
	}
	pEnc := Parse7zSLT("Path = enc.7z\nType = 7z\nEncrypted = +\n----------\n")
	if !pEnc.Encrypted {
		t.Fatal("Encrypted = + 应识别为加密归档")
	}
}

func TestProbeAndExtractWithRunnerBehavior(t *testing.T) {
	fr := &fakeRunner{res: RunCmdResult{ExitCode: 0, StdoutTail: "Path = a.exe\r\nType = zip\r\n----------\r\nPath = inner\\a.exe\r\n"}}
	probe, err := ProbeArchiveWith7z(context.Background(), fr, `D:\tools\7z\7z.exe`, `D:\dl\pkg.zip`)
	if err != nil || probe.Type != "zip" || len(probe.Files) != 1 || probe.Files[0] != "inner/a.exe" {
		t.Fatalf("ProbeArchiveWith7z 失败: %+v err=%v", probe, err)
	}
	// WorkDir 必须设为 7z.exe 所在目录（确保 7z.dll 加载）
	if fr.calls[0].WorkDir != `D:\tools\7z` {
		t.Fatalf("7z 探测 WorkDir 应为 exe 目录，got %s", fr.calls[0].WorkDir)
	}

	// 加密输出直接报 E_ENCRYPTED_ARCHIVE（即使退出码非 0）
	frEnc := &fakeRunner{res: RunCmdResult{ExitCode: 2, StdoutTail: "ERROR: Cannot open encrypted archive. Wrong password?"}, err: errors.New("exit status 2")}
	_, errEnc := ProbeArchiveWith7z(context.Background(), frEnc, `D:\7z\7z.exe`, `D:\dl\enc.7z`)
	if domain.AsAppError(errEnc, "", "").Code != domain.ErrEncryptedArchive {
		t.Fatalf("加密归档必须报 E_ENCRYPTED_ARCHIVE: %v", errEnc)
	}

	// 解压进度百分比回调去重与提取
	frX := &fakeRunner{res: RunCmdResult{ExitCode: 0, StdoutTail: "  0%\n 12%\n 12%\n 57%\n 100%\n"}}
	var gotPcts []int
	err = Extract7zWith(context.Background(), frX, `D:\tools\7z\7z.exe`, `D:\pkg\pkg.7z`, t.TempDir(), func(p int) {
		gotPcts = append(gotPcts, p)
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(intsToStrs(gotPcts), ",") != "0,12,57,100" {
		t.Fatalf("解压进度回调不符: %v", gotPcts)
	}

	// innounp 非 Inno 错误包装 ErrNotInnoArchive 供上层回退 7z
	frInno := &fakeRunner{res: RunCmdResult{ExitCode: 1, StdoutTail: "Error: setup.exe is not a valid Inno Setup 2.x-6.x installation file!"}, err: errors.New("exit 1")}
	iOut := t.TempDir()
	errInno := ExtractInnoWith(context.Background(), frInno, `D:\inno\innounp.exe`, `D:\pkg\other.exe`, iOut)
	if !errors.Is(errInno, ErrNotInnoArchive) {
		t.Fatalf("非 Inno 错误应可被识别回退（ErrNotInnoArchive）: %v", errInno)
	}

	// 密码保护错误绝不当作“回退 7z”理由
	frPwd := &fakeRunner{res: RunCmdResult{ExitCode: 1, StdoutTail: "Password is required for encrypted setup."}, err: errors.New("exit 1")}
	errPwd := ExtractInnoWith(context.Background(), frPwd, `D:\inno\innounp.exe`, `D:\pkg\enc.exe`, t.TempDir())
	if domain.AsAppError(errPwd, "", "").Code != domain.ErrEncryptedArchive || errors.Is(errPwd, ErrNotInnoArchive) {
		t.Fatalf("加密 Inno 包应报 E_ENCRYPTED_ARCHIVE 而非触发兜底: %v", errPwd)
	}
}

func intsToStrs(in []int) []string {
	out := make([]string, len(in))
	for i, n := range in {
		out[i] = itoaStr(n)
	}
	return out
}

func TestWiXDarkArgsAndManifestMappingRealFiles(t *testing.T) {
	// 1) 参数与工作目录隔离：所有输出都在 outRoot 下（绝不写进 exe 目录或 CWD）
	outRoot := filepath.Join(t.TempDir(), "dark-out")
	args, workDir, wxsFile, extractTo := BuildDarkArgs(`D:\dl\bundle.exe`, outRoot)
	if workDir != filepath.Clean(outRoot) {
		t.Fatalf("dark 工作目录必须设为 outRoot，got %s", workDir)
	}
	if wxsFile != filepath.Join(workDir, "bundle.wxs") || extractTo != filepath.Join(workDir, "bin") {
		t.Fatalf("dark -out / -x 路径不在 outRoot 内: %s %s", wxsFile, extractTo)
	}
	if strings.Join(args, "|") != "-nologo|-out|"+wxsFile+"|-x|"+extractTo+"|"+`D:\dl\bundle.exe` {
		t.Fatalf("dark 参数序列不符: %v", args)
	}
	wixArgs := BuildWixCLIExtractArgs(`D:\dl\b.exe`, `D:\out\wix\`)
	if wixArgs[0] != "burn" || wixArgs[1] != "extract" || wixArgs[3] != "-out" || wixArgs[5] != "-outba" {
		t.Fatalf("wix CLI 参数不符: %v", wixArgs)
	}

	// 2) 构造真实目录与 manifest.xml 测试匿名载荷映射（带 Burn xmlns 命名空间）
	root := t.TempDir()
	wixAc := filepath.Join(root, "WixAttachedContainer")
	uxDir := filepath.Join(root, "UX")
	writeTestFile(t, filepath.Join(wixAc, "a0"), "MSI-PAYLOAD-0-CONTENT")
	writeTestFile(t, filepath.Join(wixAc, "a1"), "AUX-PAYLOAD-CONTENT")
	writeTestFile(t, filepath.Join(uxDir, "a0"), "UX-PAYLOAD-CONTENT")
	writeTestFile(t, filepath.Join(wixAc, "keep.msi"), "ALREADY-NAMED") // 同名冲突目标不应被覆盖

	manifest := `<?xml version="1.0" encoding="utf-8"?>
<BurnManifest xmlns="http://schemas.microsoft.com/wix/2008/Burn">
  <Payload SourcePath="a0" FilePath="data\main-installer.msi" Container="WixAttachedContainer" Packaging="embedded" />
  <Payload SourcePath="a1" FilePath="keep.msi" Packaging="embedded" />
  <Payload SourcePath="redist\ndp.exe" FilePath="redist\ndp.exe" Packaging="external" />
  <Payload SourcePath="..\evil.exe" FilePath="evil.exe" Packaging="embedded" />
  <Payload SourcePath="a4" FilePath="C:/abs/hack.msi" Packaging="embedded" />
  <UX>
    <Payload SourcePath="u0" FilePath="BootstrapperUX.exe" Packaging="embedded" />
  </UX>
</BurnManifest>`
	_ = os.WriteFile(filepath.Join(uxDir, "u0"), []byte("UX-PAYLOAD-CONTENT"), 0o644)
	_ = os.Remove(filepath.Join(uxDir, "a0"))
	writeTestFile(t, filepath.Join(wixAc, "a4"), "SHOULD-NOT-MOVE")
	writeTestFile(t, filepath.Join(root, "outside-sentinel.txt"), "MUST-NOT-TOUCH")
	writeTestFile(t, filepath.Join(uxDir, "manifest.xml"), manifest)

	renames, warns, err := MapWiXPayloadNames(root)
	if err != nil {
		t.Fatalf("MapWiXPayloadNames 失败: %v warns=%v", err, warns)
	}
	if len(renames) != 2 {
		t.Fatalf("应恰好执行 2 个合法映射（其余因已存在/外部/逃逸跳过），got %d: %+v warns=%v", len(renames), renames, warns)
	}
	acDir := filepath.Join(root, "AttachedContainer")
	b, rerr := os.ReadFile(filepath.Join(acDir, "data", "main-installer.msi"))
	if rerr != nil || string(b) != "MSI-PAYLOAD-0-CONTENT" {
		t.Fatalf("带子目录的 FilePath 映射未生成 data\\main-installer.msi 或内容错: %q err=%v", b, rerr)
	}
	// 幂等性：再跑一次应 0 重命名、0 新增警告（a1 冲突警告不再重复因为 a1 未被改名？a1 仍在且目标仍冲突 -> 冲突警告可重复，但重命名必须为 0）
	renames2, _, err2 := MapWiXPayloadNames(root)
	if err2 != nil || len(renames2) != 0 {
		t.Fatalf("映射重复执行应保持幂等（第二次 0 重命名）: %+v err=%v", renames2, err2)
	}

	keepB, _ := os.ReadFile(filepath.Join(acDir, "keep.msi"))
	if string(keepB) != "ALREADY-NAMED" {
		t.Fatalf("已存在目标文件被覆盖了: %q", keepB)
	}
	// a4 因目标绝对路径非法被拒绝重命名，原文件仍在原地
	if !fileExistsNonDir(filepath.Join(acDir, "a4")) {
		t.Fatal("非法 FilePath 的匿名源文件 a4 不应被移动")
	}
	uxExe, uerr := os.ReadFile(filepath.Join(uxDir, "BootstrapperUX.exe"))
	if uerr != nil || string(uxExe) != "UX-PAYLOAD-CONTENT" {
		t.Fatalf("UX 匿名载荷未正确映射: %q %v", uxExe, uerr)
	}
	outB, _ := os.ReadFile(filepath.Join(root, "outside-sentinel.txt"))
	if string(outB) != "MUST-NOT-TOUCH" {
		t.Fatal("外部文件被动了！路径逃逸防御失败")
	}
	// 警告只应来自：目标已存在（keep.msi）+ 2 个非法路径（..\evil 与 C:/abs） = 3 条，绝不应因 external 或 data\ 子路径产生误报警告
	if len(warns) != 3 {
		t.Fatalf("预期恰好 3 条合理警告（1 冲突 + 2 非法路径），实际 %d: %v", len(warns), warns)
	}
}

func mustReadDir(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	e, _ := os.ReadDir(dir)
	return e
}

func TestSevenZipSLTNestedCABTypeLockAndWixBurnSignature(t *testing.T) {
	// 真机 wix314.exe 实测结构：外层 Type = PE，内部 ---- 子块里又有 Type = Cab，之后 ---------- 文件列表是原始流 0/u0
	realLike := strings.Join([]string{
		"Path = D:////dl////wix314.exe",
		"Type = PE",
		"Physical Size = 32438176",
		"----",
		"Path = [0]",
		"Type = Cab",
		"----------",
		"Path = 0",
		"Size = 1234",
		"Path = u0",
		"Size = 56",
	}, "\n")
	p := Parse7zSLT(realLike)
	if p.Type != "PE" {
		t.Fatalf("内嵌 CAB 的 Type = Cab 绝不能覆盖外层 Type = PE！got %q", p.Type)
	}
	if len(p.Files) != 2 || p.Files[0] != "0" || p.Files[1] != "u0" {
		t.Fatalf("文件列表应只收集 ---------- 之后的条目: %v", p.Files)
	}
	// 测试文件路径里不应把 [0] 当成外层列表项（[0] 在 ---- 之后但在 ---------- 之前）
	for _, f := range p.Files {
		if f == "[0]" {
			t.Fatalf("嵌套块中的 Path = [0] 被误当文件列表项: %v", p.Files)
		}
	}

	// .wixburn PE 节名二进制识别
	tmp := t.TempDir()
	wixLike := filepath.Join(tmp, "burn.exe")
	buf := make([]byte, 2048)
	copy(buf[0:], "MZ")
	copy(buf[640:], ".wixburn")
	writeTestFile(t, wixLike, string(buf))
	if !hasWixBurnPESection(wixLike) || !isWiXBundlePackage(ArchiveProbe{Type: "PE"}, wixLike) {
		t.Fatal("含 .wixburn 节名的 PE 必须被识别为 WiX Burn Bundle")
	}
	// 普通 exe 不含 .wixburn 且探测列表无 manifest -> 不误判
	plainExe := filepath.Join(tmp, "plain.exe")
	buf2 := make([]byte, 2048)
	copy(buf2[0:], "MZ")
	copy(buf2[640:], ".text\x00\x00\x00")
	writeTestFile(t, plainExe, string(buf2))
	if hasWixBurnPESection(plainExe) || isWiXBundlePackage(ArchiveProbe{Type: "PE"}, plainExe) {
		t.Fatal("普通 EXE 不应误判为 WiX Bundle")
	}
}

func TestProbeArchiveSecondaryNsisProbeForSignedPE(t *testing.T) {
	// 模拟真机 draw.io / npp：默认 7z l -slt 返回 Type=PE（ExitCode=0），带 -tNsis 时返回 Type=Nsis + $PLUGINSDIR/app-64.7z
	nsisAwareRunner := &switchRunner{}
	p, err := ProbeArchiveWith7z(context.Background(), nsisAwareRunner, `D:/tools/7z/7z.exe`, `D:/dl/drawio-setup.exe`)
	if err != nil || p.Type != "Nsis" {
		t.Fatalf("Type=PE 的 .exe 二次 -tNsis 探测应识别为 Nsis: type=%q err=%v", p.Type, err)
	}
	if !p.HasPathContaining("$PLUGINSDIR/app-64.7z") {
		t.Fatalf("-tNsis 探测应返回干净的 NSIS 文件列表: %v", p.Files)
	}
	if len(nsisAwareRunner.argsSeen) != 2 {
		t.Fatalf("应执行 2 次只读探测（默认 + -tNsis），got %v", nsisAwareRunner.argsSeen)
	}

	// 同时验证 rc=1（Authenticode 尾部签名警告）但 Type 有效的包不被标为 OpenFailed
	p2, err := ProbeArchiveWith7z(context.Background(), &warn1Runner{}, `D:/tools/7z/7z.exe`, `D:/dl/warn1.exe`)
	if err != nil || p2.Type != "Nsis" || p2.OpenFailed {
		t.Fatalf("rc=1 警告且 Type=Nsis 时不得误判 OpenFailed: %+v err=%v", p2, err)
	}
}

type switchRunner struct{ argsSeen [][]string }

func (s *switchRunner) Run(_ context.Context, opts RunCmdOptions) (RunCmdResult, error) {
	s.argsSeen = append(s.argsSeen, append([]string(nil), opts.Args...))
	isNsisFlag := false
	for _, a := range opts.Args {
		if a == "-tNsis" {
			isNsisFlag = true
		}
	}
	var out string
	if isNsisFlag {
		out = "Path = drawio.exe\nType = Nsis\nSubType = NSIS-3 Unicode\n----------\nPath = $PLUGINSDIR\\app-64.7z\nSize = 100\n"
	} else {
		out = "Path = drawio.exe\nType = PE\n----------\nPath = [0]\nSize = 200\n"
	}
	if opts.StdoutLine != nil {
		for _, ln := range strings.Split(out, "\n") {
			opts.StdoutLine(ln)
		}
	}
	return RunCmdResult{ExitCode: 0, StdoutTail: out}, nil
}

type warn1Runner struct{}

func (w *warn1Runner) Run(_ context.Context, opts RunCmdOptions) (RunCmdResult, error) {
	out := "Path = a.exe\nType = Nsis\n----------\nPath = app.exe\n"
	if opts.StdoutLine != nil {
		for _, ln := range strings.Split(out, "\n") {
			opts.StdoutLine(ln)
		}
	}
	// 模拟 7z l 对尾部签名数据给出 rc=1 警告但 Type 有效
	return RunCmdResult{ExitCode: 1, StdoutTail: out, OutputTail: "Warnings: There are data after the end of archive"}, errors.New("exit status 1")
}
