package config

import (
	"errors"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 目录监听采用函数/接口注入（§3.1 依赖硬规则推荐方式）：
// - 核心防抖、过滤与调度逻辑在纯 Go 中实现，跨平台可测，不 import viva/ui；
// - Windows 生产实现通过 NewVivaWatchBackend() 极薄包装 app.WatchDirectory（见 watch_viva_*.go）。

// WatcherHandle 与 *app.DirectoryWatch 的能力一一对应（由适配器转换 DirectoryChanges）。
type WatcherHandle interface {
	Changes(buf []string) (names []string, resync bool)
	Close()
}

// WatchBackend 启动目录监听。wake 在后台 goroutine 被调用，只可非阻塞唤醒，不可直接读文件或调 Close。
type WatchBackend func(dir string, wake func()) (WatcherHandle, error)

// MonitorEvent 防抖合并后的一次外部文件变更通知。
type MonitorEvent struct {
	// Names 为过滤后命中关注列表的文件名；Resync 为 true 时 Names 为全部关注文件名，调用方需全量重读。
	Names  []string
	Resync bool
}

// DirectoryMonitor 封装目录监听 → 名称过滤 → 防抖合并（timer.Stop + 代次与 atomic.Bool 取消守卫，§5.3）。
// 注意：notify 在定时器回调 goroutine 执行；UI 层应在 notify 内通过窗口 Delivery.Post 回到窗口线程。
// notify 内部可安全调用 m.Stop()（不会等待自身 goroutine，避免重入死锁）。
type DirectoryMonitor struct {
	dir        string
	interested map[string]bool // 小写文件名集合
	debounce   time.Duration
	backend    WatchBackend

	mu      sync.Mutex
	handle  WatcherHandle
	timer   *time.Timer
	gen     uint64 // 防抖代次：每次触发自增，旧回调即使执行也因代次不符被抑制
	pending map[string]bool
	resync  bool
	started bool

	wakeCh   chan struct{}
	doneCh   chan struct{}
	loopWG   sync.WaitGroup
	closed   atomic.Bool
	stopOnce sync.Once
}

// NewDirectoryMonitor 构造监听器（不立即启动）。
// names 为关注的直接子项文件名（如 []string{"config.toml", "apps.json"}）；debounce<=0 时取 300ms。
func NewDirectoryMonitor(dir string, names []string, debounce time.Duration, backend WatchBackend) *DirectoryMonitor {
	if debounce <= 0 {
		debounce = 300 * time.Millisecond
	}
	inter := make(map[string]bool, len(names))
	for _, n := range names {
		inter[strings.ToLower(n)] = true
	}
	return &DirectoryMonitor{
		dir:        dir,
		interested: inter,
		debounce:   debounce,
		backend:    backend,
		pending:    make(map[string]bool),
		wakeCh:     make(chan struct{}, 1),
		doneCh:     make(chan struct{}),
	}
}

// Start 启动监听与后台排空循环；notify 非空时在防抖静默期满后回调。
func (m *DirectoryMonitor) Start(notify func(MonitorEvent)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed.Load() {
		return errors.New("DirectoryMonitor 已关闭")
	}
	if m.started {
		return nil
	}
	if m.backend == nil {
		return errors.New("未提供 WatchBackend")
	}
	handle, err := m.backend(m.dir, m.wake)
	if err != nil {
		return err
	}
	m.handle = handle
	m.started = true
	m.loopWG.Add(1)
	go m.runLoop(notify)
	return nil
}

// wake 严格非阻塞：绝不阻塞在文件系统或 channel 上（满足 app.WatchDirectory 契约）。
func (m *DirectoryMonitor) wake() {
	if m.closed.Load() {
		return
	}
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

func (m *DirectoryMonitor) runLoop(notify func(MonitorEvent)) {
	defer m.loopWG.Done()
	var buf []string
	for {
		select {
		case <-m.doneCh:
			return
		case <-m.wakeCh:
		}

		m.mu.Lock()
		if m.closed.Load() || m.handle == nil {
			m.mu.Unlock()
			return
		}
		// Changes 一次性取出自上次调用以来积攒的全部事件并清空（非阻塞），恰好应对合并后的多次 wake。
		names, resync := m.handle.Changes(buf)
		buf = names[:0]
		hitNames, hitResync := FilterWatchChanges(names, resync, m.interested)
		if len(hitNames) == 0 && !hitResync {
			m.mu.Unlock()
			continue
		}
		for _, n := range hitNames {
			m.pending[strings.ToLower(n)] = true
		}
		if hitResync {
			m.resync = true
		}

		// 防抖：timer.Stop() + 单调递增代次 gen（§5.3）。
		// 注意必须每次新建 AfterFunc 闭包：time.Timer.Reset 不会替换首次创建时捕获 gen 的旧闭包！
		m.gen++
		gen := m.gen
		if m.timer != nil {
			m.timer.Stop()
		}
		m.timer = time.AfterFunc(m.debounce, func() { m.onTimer(gen, notify) })
		m.mu.Unlock()
	}
}

func (m *DirectoryMonitor) onTimer(gen uint64, notify func(MonitorEvent)) {
	if m.closed.Load() { // atomic 取消守卫（先挡一道，再进锁复核）
		return
	}
	m.mu.Lock()
	if m.closed.Load() || m.gen != gen {
		m.mu.Unlock()
		return
	}
	var out []string
	if m.resync {
		for k := range m.interested {
			out = append(out, k)
		}
		sort.Strings(out)
	} else {
		for k := range m.pending {
			out = append(out, k)
		}
		sort.Strings(out)
	}
	isResync := m.resync
	// 清空本轮积攒
	m.pending = make(map[string]bool)
	m.resync = false
	m.mu.Unlock()

	if notify != nil && (len(out) > 0 || isResync) {
		notify(MonitorEvent{Names: out, Resync: isResync})
	}
}

// Stop 停止监听、取消所有未触发防抖任务并等待后台排空循环退出（幂等）。
func (m *DirectoryMonitor) Stop() {
	m.stopOnce.Do(func() {
		m.closed.Store(true)
		m.mu.Lock()
		m.gen++ // 使任何已到期但尚未执行完的回调失效
		if m.timer != nil {
			m.timer.Stop()
			m.timer = nil
		}
		close(m.doneCh)
		if m.handle != nil {
			m.handle.Close()
			m.handle = nil
		}
		m.mu.Unlock()
		m.loopWG.Wait()
	})
}

// FilterWatchChanges 按关注文件名集合过滤 Watch 变更（大小写不敏感）：
// - resync == true 时返回所有关注文件名与 resync=true（§5.3 要求全量重读）；
// - 否则返回 Names 中命中关注集合的文件基名（去重）。
func FilterWatchChanges(names []string, resync bool, interested map[string]bool) (hit []string, hitResync bool) {
	if resync {
		all := make([]string, 0, len(interested))
		for k := range interested {
			all = append(all, k)
		}
		return all, true
	}
	seen := make(map[string]bool, len(names))
	for _, raw := range names {
		base := raw
		for i := len(base) - 1; i >= 0; i-- {
			if base[i] == '\\' || base[i] == '/' {
				base = base[i+1:]
				break
			}
		}
		low := strings.ToLower(base)
		if interested[low] && !seen[low] {
			seen[low] = true
			hit = append(hit, base)
		}
	}
	return hit, false
}
