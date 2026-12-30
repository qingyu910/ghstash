package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/extract"
)

// directExeLaunchRel 计算单体 EXE 直通模式下落地后的主程序相对路径（正斜杠分隔）：
// - 用户在「启动文件」显式指定了相对 .exe 路径时按用户指定（拒绝绝对路径、盘符、.. 逃逸与非 .exe）；
// - 未指定时固定为 <软件名称清理后的目录名>.exe，避免上游资产名带版本号变化导致更新后快捷方式/启动路径失效。
func directExeLaunchRel(a domain.AppEntry) (string, error) {
	lf := strings.TrimSpace(strings.ReplaceAll(a.LaunchFile, `\`, "/"))
	if lf == "" {
		safeName, err := domain.SanitizeDirName(a.Name)
		if err != nil {
			return "", err
		}
		return safeName + ".exe", nil
	}
	if strings.HasPrefix(lf, "/") || strings.Contains(lf, ":") || filepath.IsAbs(filepath.FromSlash(lf)) {
		return "", domain.NewAppError(domain.ErrRepoURLInvalid, "direct_exe", "单体 EXE 直通模式下「启动文件」必须是安装目录内的相对 .exe 路径（例如 tool.exe），不能是绝对路径", nil)
	}
	rel := filepath.ToSlash(filepath.Clean(filepath.FromSlash(lf)))
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || !strings.EqualFold(filepath.Ext(rel), ".exe") {
		return "", domain.NewAppError(domain.ErrRepoURLInvalid, "direct_exe", "单体 EXE 直通模式下「启动文件」必须是安装目录内的相对 .exe 路径（当前："+a.LaunchFile+"）", nil)
	}
	return rel, nil
}

// stageDirectExeToStaging 把下载并校验通过的 EXE 原样复制进全新干净暂存目录（不执行、不解包、不改字节）。
// 调用方须保证 stagingDir 已清理为不存在的目录；返回值携带与解包映射一致的 ConfirmedResult 结构供后续事务复用。
func stageDirectExeToStaging(ctx context.Context, srcExe, stagingDir, relExe string) (*extract.ConfirmedResult, error) {
	if strings.ToLower(filepath.Ext(srcExe)) != ".exe" {
		return nil, domain.NewAppError(domain.ErrExtractFailed, "direct_exe", "单体 EXE 直通仅支持 .exe 附件，当前文件不是 EXE："+filepath.Base(srcExe), nil)
	}
	info, err := os.Stat(srcExe)
	if err != nil || !info.Mode().IsRegular() {
		return nil, domain.NewAppError(domain.ErrExtractFailed, "direct_exe", "下载后的 EXE 文件不存在或不是普通文件", err)
	}

	dstExe := filepath.Join(stagingDir, filepath.FromSlash(relExe))
	if !domain.IsPathWithinOrEqual(dstExe, stagingDir) || strings.EqualFold(filepath.Clean(dstExe), filepath.Clean(stagingDir)) {
		return nil, domain.NewAppError(domain.ErrUnsafeArchive, "direct_exe", "目标启动文件路径越出安装暂存目录", nil)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(dstExe), 0o755); err != nil {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "direct_exe", "创建暂存目录失败："+err.Error(), err)
	}

	in, err := os.Open(srcExe)
	if err != nil {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "direct_exe", "读取下载的 EXE 失败："+err.Error(), err)
	}
	defer in.Close()

	out, err := os.OpenFile(dstExe, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, domain.NewAppError(domain.ErrPermissionDenied, "direct_exe", "写入暂存 EXE 失败："+err.Error(), err)
	}
	written, copyErr := copyWithContext(ctx, out, in)
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil || written != info.Size() {
		_ = os.Remove(dstExe)
		cause := copyErr
		if cause == nil {
			cause = closeErr
		}
		if cause == nil {
			cause = fmt.Errorf("复制字节数不一致（%d != %d）", written, info.Size())
		}
		if errors.Is(cause, context.Canceled) || ctx.Err() != nil {
			return nil, context.Canceled
		}
		return nil, domain.NewAppError(domain.ErrExtractFailed, "direct_exe", "复制 EXE 到暂存目录失败："+cause.Error(), cause)
	}
	// 保留原 mtime（基线按 mtime+size 比对，稳定基线）并确保非只读
	_ = os.Chtimes(dstExe, info.ModTime(), info.ModTime())
	_ = os.Chmod(dstExe, 0o644)

	topLevel := []string{}
	parts := strings.SplitN(relExe, "/", 2)
	topLevel = append(topLevel, parts[0])

	return &extract.ConfirmedResult{
		RootRule:    nil,
		MainExe:     relExe,
		SelectedRel: ".",
		Mapping: extract.MapResult{
			StagingDir:  filepath.Clean(stagingDir),
			FilesCopied: 1,
			BytesCopied: written,
			TopLevel:    topLevel,
		},
		StagingDir: filepath.Clean(stagingDir),
	}, nil
}

func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 128*1024)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		nr, rerr := src.Read(buf)
		if nr > 0 {
			nw, werr := dst.Write(buf[:nr])
			total += int64(nw)
			if werr != nil {
				return total, werr
			}
			if nw != nr {
				return total, io.ErrShortWrite
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return total, nil
			}
			return total, rerr
		}
	}
}
