package extract

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/win32"
)

func TestClassifyExecErrorAllBranches(t *testing.T) {
	// 取消优先级最高
	if err := classifyExecError("7z", "extract", RunCmdResult{Canceled: true}, context.Canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消应返回 context.Canceled: %v", err)
	}
	// 超时 -> E_EXTRACT_TIMEOUT
	if ae := domain.AsAppError(classifyExecError("7z", "extract", RunCmdResult{TimedOut: true}, win32.ErrProcessTimeout), "", ""); ae == nil || ae.Code != domain.ErrExtractTimeout {
		t.Fatalf("超时应返回 E_EXTRACT_TIMEOUT: %v", ae)
	}
	// 加密关键词（含 ExitCode=2）-> E_ENCRYPTED_ARCHIVE
	if ae := domain.AsAppError(classifyExecError("7z", "extract", RunCmdResult{ExitCode: 2, OutputTail: "Wrong password"}, errors.New("rc2")), "", ""); ae == nil || ae.Code != domain.ErrEncryptedArchive {
		t.Fatalf("密码错误应返回 E_ENCRYPTED_ARCHIVE: %v", ae)
	}
	// 可执行文件不存在（os.ErrNotExist）-> E_EXTRACTOR_MISSING
	if ae := domain.AsAppError(classifyExecError("7z", "extract", RunCmdResult{ExitCode: -1}, os.ErrNotExist), "", ""); ae == nil || ae.Code != domain.ErrExtractorMissing {
		t.Fatalf("可执行文件不存在应返回 E_EXTRACTOR_MISSING: %v", ae)
	}
	// 普通非零退出且输出全是进度百分比 -> 不带进度噪音的 E_EXTRACT_FAILED
	ae := domain.AsAppError(classifyExecError("7z", "extract", RunCmdResult{ExitCode: 2, StdoutTail: " 10%\n 20%\n"}, errors.New("rc2")), "", "")
	if ae == nil || ae.Code != domain.ErrExtractFailed || strings.Contains(ae.Message, "20%") {
		t.Fatalf("普通失败不应把纯进度行当错误详情: %+v", ae)
	}
}

func TestPipelineMSIRoutesAndNonStandardExtAndDefaults(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	tp := testTools()

	// NewPipeline 传 nil Engine -> 内部构造 RealEngine，Tools 快照透传
	pDef := NewPipeline(nil, tp)
	if pDef.Engine == nil || pDef.Tools.SevenZipExe != tp.SevenZipExe {
		t.Fatal("NewPipeline 默认 RealEngine 构造失败")
	}
	if got := ToolPathsFromStatuses(nil); got.SevenZipExe != "" {
		t.Fatal("空状态列表应返回零值 ToolPaths")
	}

	// 锁定 7z 解 .msi -> 走 MSI 分支（PackageKind="msi"，OuterTool="7z"）
	msiPkg := filepath.Join(tmp, "m.msi")
	writeTestFile(t, msiPkg, "msi")
	eng := &fakeEngine{layouts: map[string][]string{"m.msi": {"app.exe"}}}
	r, err := NewPipeline(eng, tp).Run(ctx, Request{AppID: "m", PackagePath: msiPkg, ExtractorLock: "7z"})
	if err != nil || r.OuterTool != "7z" || r.Depth != 1 {
		t.Fatalf("锁定 7z 解 msi 失败: %+v %v", r, err)
	}

	// 非标准扩展名 .bin 兜底 7z 解包
	binPkg := filepath.Join(tmp, "pkg.bin")
	writeTestFile(t, binPkg, "bin")
	engBin := &fakeEngine{probe: ArchiveProbe{Type: "7z"}, layouts: map[string][]string{"pkg.bin": {"inner.exe"}}}
	rb, err := NewPipeline(engBin, tp).Run(ctx, Request{AppID: "b", PackagePath: binPkg, Arch: "x64"})
	if err != nil || rb.Depth != 1 {
		t.Fatalf("非标准扩展名兜底 7z 解包失败: %+v %v", rb, err)
	}

	// 纯辅助函数分支
	if resolveTargetArch("arm64") != archArm64 || resolveTargetArch("x86") != archX86 || resolveTargetArch("amd64") != archX64 {
		t.Fatal("resolveTargetArch 显式值分支错误")
	}
	if uniqueName("a b", map[string]bool{"a-b": true}) != "a-b-2" {
		t.Fatal("uniqueName 去重编号不符")
	}
	if isRuntimeMSIName("vc_redist.msi") != true || isRuntimeMSIName("myapp.msi") != false {
		t.Fatal("isRuntimeMSIName 判断不符")
	}
	if extNameKind(".zip") != "zip" || extNameKind(".7z") != "7z" || extNameKind(".exe") != "archive" {
		t.Fatal("extNameKind 分支不符")
	}

	// 拷贝缓冲 ctx 取消
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := copyBufferCtx(cctx, &strings.Builder{}, strings.NewReader("abc")); !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消 ctx 拷贝应立即返回 context.Canceled: %v", err)
	}
}
