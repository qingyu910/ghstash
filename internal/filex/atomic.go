// Package filex 提供跨包共用的文件级原子写、.bak 备份轮换、SHA-256 摘要与目录写权限预检。
// 仅操作文件，不做目录级替换（目录交换见 §10.6 install 事务）。不依赖 ui / viva。
package filex

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const renameRetries = 3
const renameRetryInterval = 150 * time.Millisecond

// SHA256Hex 计算字节切片的十六进制小写 SHA-256。
func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// FileSHA256 读取并计算文件 SHA-256；文件不存在时返回 ( "", false, nil )。
func FileSHA256(path string) (sum string, exists bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", false, err
	}
	return hex.EncodeToString(h.Sum(nil)), true, nil
}

// ReadFileWithHash 读取文件并一并返回其 SHA-256；不存在返回 (nil, "", false, nil)。
func ReadFileWithHash(path string) (data []byte, sum string, exists bool, err error) {
	data, err = os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", false, nil
		}
		return nil, "", false, err
	}
	return data, SHA256Hex(data), true, nil
}

// WriteOptions 控制原子写行为。
type WriteOptions struct {
	MakeBak      bool // 写入前把当前磁盘已有文件复制到 <path>.bak
	RequireExist bool // 仅用于期望覆盖已存在文件的场景（可选保护）
}

// AtomicWriteFile 按 §5.2 执行原子写入：
// 1) 在目标同目录写临时文件 .tmp-<pid>-<rand>，Write → Sync → Close；
// 2) 若 MakeBak 且原目标已存在，将原文件原样复制到 .bak.tmp → rename 到 <name>.bak（不破坏原文件）；
// 3) 原子 rename(tmp, target)，遇到 Windows 杀软/句柄瞬时占用重试 3 次（间隔 150ms）；
// 任何步骤失败都会清理本次临时文件，绝不截断或破坏原目标文件。
func AtomicWriteFile(path string, data []byte, makeBak bool) error {
	return AtomicWrite(path, data, WriteOptions{MakeBak: makeBak})
}

// AtomicWrite 是 AtomicWriteFile 的可选参数版本。
func AtomicWrite(path string, data []byte, opts WriteOptions) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("目标路径不能为空")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if opts.RequireExist {
		if _, err := os.Stat(path); err != nil {
			return err
		}
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanupTmp := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}

	if _, err := tmp.Write(data); err != nil {
		cleanupTmp()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanupTmp()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}

	// .bak 备份：先写 .bak.tmp 再原子替换 .bak，避免 .bak 半写
	if opts.MakeBak {
		if oldData, readErr := os.ReadFile(path); readErr == nil {
			bakTmp := filepath.Join(dir, fmt.Sprintf(".%s.bak.tmp-%d-%s", filepath.Base(path), os.Getpid(), shortRand()))
			if err := os.WriteFile(bakTmp, oldData, 0o644); err != nil {
				_ = os.Remove(tmpName)
				return fmt.Errorf("写入备份临时文件失败：%w", err)
			}
			if err := renameWithRetry(bakTmp, path+".bak"); err != nil {
				_ = os.Remove(bakTmp)
				_ = os.Remove(tmpName)
				return fmt.Errorf("更新 .bak 备份失败：%w", err)
			}
		} else if !os.IsNotExist(readErr) {
			_ = os.Remove(tmpName)
			return fmt.Errorf("读取原文件以生成 .bak 失败：%w", readErr)
		}
	}

	if err := renameWithRetry(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// renameWithRetry 对 Windows MoveFileEx 覆盖语义做有限重试（3 次，间隔 150ms）。
func renameWithRetry(from, to string) error {
	var lastErr error
	for i := 0; i < renameRetries; i++ {
		lastErr = moveFileReplace(from, to)
		if lastErr == nil {
			return nil
		}
		// 目标已不存在说明不是“占用”，但仍可能是杀毒刚扫走，重试代价极小
		time.Sleep(renameRetryInterval)
	}
	return lastErr
}

// CopyFileAtomic 把 src 的内容按原子写方式复制到 dst。
func CopyFileAtomic(src, dst string, makeBak bool) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return AtomicWriteFile(dst, b, makeBak)
}

// TestDirWritable 在指定目录执行一次真实写入预检（创建唯一 .write-test-<pid>-<rand> → 写入 → Sync → Close → 删除）。
// 绝不静默退回 %APPDATA%（§3.2）。
// 探针文件名必须带随机后缀，严禁仅用 PID：同一进程内多个并发安装任务共享同一上级目录时，仅按 PID 命名会互删探针误报 E_PERMISSION_DENIED。
func TestDirWritable(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("无法创建目录 %s：%w", dir, err)
	}
	var f *os.File
	var p string
	for attempt := 0; attempt < 4; attempt++ {
		p = filepath.Join(dir, fmt.Sprintf(".write-test-%d-%s", os.Getpid(), shortRand()))
		var err error
		f, err = os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			return finishWriteTest(f, p)
		}
		if !os.IsExist(err) {
			return fmt.Errorf("目录无写入权限（%s）：%w", dir, err)
		}
	}
	return fmt.Errorf("目录无写入权限（%s）：无法分配唯一探针文件名", dir)
}

func finishWriteTest(f *os.File, p string) error {
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(p)
	}
	if _, err := f.Write([]byte("ghstash-write-test\n")); err != nil {
		cleanup()
		return fmt.Errorf("目录写入测试失败（磁盘可能已满或无权限）：%w", err)
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("目录同步写入失败：%w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(p)
		return fmt.Errorf("关闭测试文件失败：%w", err)
	}
	if err := os.Remove(p); err != nil {
		return fmt.Errorf("删除测试文件失败（目录可能被防病毒软件锁定）：%w", err)
	}
	return nil
}

// shortRand 生成 4 字节随机十六进制后缀（用于临时文件名防碰撞）。
func shortRand() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
