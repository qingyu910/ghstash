package install

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/win32"
)

// VerifySpaceBudget 按 §9.6 / §10.2 校验目标盘可用空间 >= S*2 + 旧目录大小 + 256MB（不足报 E_DISK_SPACE）。
func VerifySpaceBudget(targetDir string, newBytes, oldDirSize int64) error {
	probeDir := nearestExistingDir(targetDir)
	free, _, err := win32.DiskSpace(probeDir)
	if err != nil {
		return domain.NewAppError(domain.ErrDiskSpace, "precheck", "无法查询目标盘可用磁盘空间："+err.Error(), err)
	}
	const margin = int64(256 * 1024 * 1024)
	need := newBytes*2 + oldDirSize + margin
	if int64(free) < need {
		msg := fmt.Sprintf("磁盘空间不足：本次安装/备份预计需要 %.2f GB，目标盘可用 %.2f GB",
			float64(need)/(1024*1024*1024), float64(free)/(1024*1024*1024))
		return domain.NewAppError(domain.ErrDiskSpace, "precheck", msg, nil)
	}
	return nil
}

func nearestExistingDir(p string) string {
	cur := filepath.Clean(p)
	for {
		if isExistingDir(cur) {
			return cur
		}
		next := filepath.Dir(cur)
		if next == cur {
			return cur
		}
		cur = next
	}
}

// volumeRootOf 返回盘符根目录（如 D:\）；非盘符路径返回空。
func volumeRootOf(p string) string {
	vol := filepath.VolumeName(p)
	if vol == "" || strings.HasPrefix(vol, `\\`) {
		return ""
	}
	return vol + `\`
}
