package install

import (
	"context"
	"time"

	"github.com/qingyu910/ghstash/internal/config"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/state"
	"github.com/qingyu910/ghstash/internal/win32"
)

// AppRepository 安装/卸载/迁移对 apps.json 的最小依赖接口（*config.Store 天然实现；测试可注入 fake）。
type AppRepository interface {
	Apps() []domain.AppEntry
	AppsBaseHash() string
	SaveApps(ctx context.Context, apps []domain.AppEntry, baseHash string, opts config.SaveAppsOptions) (config.SaveResult, error)
}

// Env 安装事务核心依赖环境（默认全部走真实系统能力，测试可注入假实现模拟取消、部分删除、并发进程占用等）。
type Env struct {
	Safety    SafetyContext
	State     *state.Store
	Config    AppRepository
	Recycle   RecycleFunc
	Shortcuts ShortcutDirs
	Now       func() time.Time

	ProcessFinder func(targetDir string) ([]ProcessInfo, error)
	ProcessKiller func(pids []uint32, targetDir string) ([]uint32, error)
}

func (e Env) normalized() Env {
	out := e
	if out.Recycle == nil {
		out.Recycle = win32.RecyclePaths
	}
	if out.Now == nil {
		out.Now = time.Now
	}
	if out.ProcessFinder == nil {
		out.ProcessFinder = FindProcessesInDir
	}
	if out.ProcessKiller == nil {
		out.ProcessKiller = TerminateVerifiedProcesses
	}
	return out
}
