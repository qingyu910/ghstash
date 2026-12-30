package install

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
)

// DynamicSemaphore 支持运行时动态调整上限（1–3）的全局安装并发信号量（§10.1）：
// - 调大立即生效（广播唤醒排队任务）；
// - 调小已有运行中任务不中断（active 可暂时大于 limit），后续任务按新上限放行（直到 active < 新 limit）；
// - 排队等待支持 ctx 取消，不会死锁或泄漏名额。
type DynamicSemaphore struct {
	mu     sync.Mutex
	limit  int
	active int
	notify chan struct{} // 每次状态变化关闭并新建，实现广播唤醒
}

func NewDynamicSemaphore(limit int) *DynamicSemaphore {
	if limit < 1 {
		limit = 1
	}
	if limit > 3 {
		limit = 3
	}
	return &DynamicSemaphore{limit: limit, notify: make(chan struct{})}
}

func (s *DynamicSemaphore) broadcastLocked() {
	close(s.notify)
	s.notify = make(chan struct{})
}

// SetLimit 动态调整并发上限（限制在 1–3）。
func (s *DynamicSemaphore) SetLimit(n int) {
	if n < 1 {
		n = 1
	}
	if n > 3 {
		n = 3
	}
	s.mu.Lock()
	s.limit = n
	s.broadcastLocked()
	s.mu.Unlock()
}

func (s *DynamicSemaphore) Stats() (active, limit int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active, s.limit
}

// Acquire 获取一个执行名额（排队时阻塞并响应 ctx 取消）。
func (s *DynamicSemaphore) Acquire(ctx context.Context) error {
	for {
		s.mu.Lock()
		if s.active < s.limit {
			s.active++
			s.mu.Unlock()
			return nil
		}
		ch := s.notify
		s.mu.Unlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

func (s *DynamicSemaphore) Release() {
	s.mu.Lock()
	if s.active > 0 {
		s.active--
	}
	s.broadcastLocked()
	s.mu.Unlock()
}

// ---- 任务句柄与任务管理器（§10.1） ----

// 任务运行状态（非 stage 字段）：queued / running / waiting_user / success / failed / canceled
const (
	TaskStatusQueued   = "queued"
	TaskStatusRunning  = "running"
	TaskStatusWaiting  = "waiting_user"
	TaskStatusSuccess  = "success"
	TaskStatusFailed   = "failed"
	TaskStatusCanceled = "canceled"
)

// 等待子类型 wait_kind（§10.1 / §9.7.3）
const (
	WaitKindRoot     = "root"
	WaitKindProcess  = "process"
	WaitKindConflict = "dir_conflict"
	WaitKindPayload  = "payload"
)

// TaskSnapshot 任务状态快照（不可变副本，UI 直接绑定渲染）。
type TaskSnapshot struct {
	TaskID    string
	AppID     string
	Kind      string // install / update / reinstall / rollback / uninstall / move
	Stage     string // queued | precheck | download | verify | extract | resolve_root | stage_build | swap | verify_install ...
	Status    string // queued | running | waiting_user | success | failed | canceled
	WaitKind  string // root | process | dir_conflict | payload（仅 waiting_user 时有值）
	CanCancel bool
	Percent   int
	Message   string
	ErrorCode string
	StartedAt time.Time
	UpdatedAt time.Time
}

// TaskEvent 离散任务事件（必须走 Delivery.Post，绝不走 PostLatest 被进度顶掉，§10.1）。
type TaskEvent struct {
	Type     string // task_created | task_stage_changed | task_waiting_user | task_resumed | task_finished
	Snapshot TaskSnapshot
}

type taskEntry struct {
	mu       sync.Mutex
	snap     TaskSnapshot
	ctx      context.Context
	cancel   context.CancelFunc
	slotHeld bool // 当前是否持有全局安装并发信号量名额
}

// Manager 管理全局安装/更新并发名额、per-app 写互斥锁与任务生命周期（不依赖 UI 是否在某页面）。
type Manager struct {
	sem *DynamicSemaphore

	mu        sync.Mutex
	appLocks  map[string]*sync.Mutex // per-app 非阻塞写互斥（TryLock）
	tasks     map[string]*taskEntry
	taskOrder []string

	// 事件回调（生产由 app 服务层注入 Delivery.Post / PostLatest；nil 则不发布）
	OnEvent    func(ev TaskEvent)      // 离散状态迁移/终态：100% 送达
	OnProgress func(snap TaskSnapshot) // 高频进度快照：调用方用 PostLatest 合并
}

func NewManager(maxParallel int) *Manager {
	return &Manager{
		sem:      NewDynamicSemaphore(maxParallel),
		appLocks: make(map[string]*sync.Mutex),
		tasks:    make(map[string]*taskEntry),
	}
}

// SetMaxParallel 调整最大并发安装数（1–3）。
func (m *Manager) SetMaxParallel(n int) { m.sem.SetLimit(n) }

// ActiveSlots 返回当前已占用的安装信号量名额（供测试与 UI 诊断断言释放是否正确）。
func (m *Manager) ActiveSlots() int { a, _ := m.sem.Stats(); return a }

// TryStartTask 创建并启动一个写任务（同一 appID 已有活动写任务时立即拒绝返回 E_TASK_CONFLICT，不排队互等）。
func (m *Manager) TryStartTask(appID, kind string) (*TaskHandle, error) {
	m.mu.Lock()
	lk, ok := m.appLocks[appID]
	if !ok {
		lk = &sync.Mutex{}
		m.appLocks[appID] = lk
	}
	m.mu.Unlock()

	if !lk.TryLock() {
		return nil, domain.NewAppError(domain.ErrTaskConflict, "task_queue",
			"该软件已有正在执行或等待处理的任务，请先完成或取消该任务后再试", nil)
	}

	ctx, cancel := context.WithCancel(context.Background())
	tid := domain.NewUUIDv4()
	now := time.Now()
	entry := &taskEntry{
		snap: TaskSnapshot{
			TaskID: tid, AppID: appID, Kind: kind,
			Stage: TaskStatusQueued, Status: TaskStatusQueued,
			CanCancel: true, Percent: 0, StartedAt: now, UpdatedAt: now,
		},
		ctx:    ctx,
		cancel: cancel,
	}
	m.mu.Lock()
	m.tasks[tid] = entry
	m.taskOrder = append(m.taskOrder, tid)
	m.mu.Unlock()

	h := &TaskHandle{mgr: m, entry: entry, appLock: lk, appID: appID}
	h.emitEvent("task_created")
	return h, nil
}

func (e *taskEntry) snapshot() TaskSnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snap
}

func (h *TaskHandle) emitEvent(evType string) {
	snap := h.entry.snapshot()
	if h.mgr.OnEvent != nil {
		h.mgr.OnEvent(TaskEvent{Type: evType, Snapshot: snap})
	}
}

func (h *TaskHandle) emitProgress() {
	if h.mgr.OnProgress != nil {
		h.mgr.OnProgress(h.entry.snapshot())
	}
}

// TaskHandle 对单个任务的操作句柄（应用服务层持有并在后台 worker goroutine 驱动）。
type TaskHandle struct {
	mgr       *Manager
	entry     *taskEntry
	appLock   *sync.Mutex
	appID     string
	closeOnce sync.Once
}

func (h *TaskHandle) ID() string               { return h.entry.snap.TaskID }
func (h *TaskHandle) Context() context.Context { return h.entry.ctx }
func (h *TaskHandle) Snapshot() TaskSnapshot   { return h.entry.snapshot() }

// AcquireSlot 获取全局并发信号量（从排队进入运行；若在 waiting_user 恢复也会先重拿槽位）。
func (h *TaskHandle) AcquireSlot() error {
	h.entry.mu.Lock()
	h.entry.snap.Status = TaskStatusQueued
	h.entry.snap.Stage = "queued"
	h.entry.snap.UpdatedAt = time.Now()
	h.entry.mu.Unlock()
	h.emitEvent("task_stage_changed")

	if err := h.mgr.sem.Acquire(h.entry.ctx); err != nil {
		return err // ctx 取消时由 Complete 归类终态
	}
	h.entry.mu.Lock()
	if h.entry.ctx.Err() != nil {
		h.entry.mu.Unlock()
		h.mgr.sem.Release() // 获取后才发现已取消：立刻归还名额
		return context.Canceled
	}
	h.entry.slotHeld = true
	h.entry.snap.Status = TaskStatusRunning
	h.entry.snap.WaitKind = ""
	h.entry.snap.UpdatedAt = time.Now()
	h.entry.mu.Unlock()
	return nil
}

// ReleaseSlot 归还全局并发槽位（进入 waiting_user 或结束收尾时调用；重复调用安全）。
func (h *TaskHandle) ReleaseSlot() {
	h.entry.mu.Lock()
	held := h.entry.slotHeld
	h.entry.slotHeld = false
	h.entry.mu.Unlock()
	if held {
		h.mgr.sem.Release()
	}
}

// EnterWait 进入 waiting_user（释放并发槽位、置 CanCancel=true 并发送离散事件，§9.7.3 / §10.1）。
// 任务可挂起数小时而不会占用并发名额。
func (h *TaskHandle) EnterWait(waitKind, message string) {
	h.ReleaseSlot()
	h.entry.mu.Lock()
	h.entry.snap.Status = TaskStatusWaiting
	h.entry.snap.WaitKind = waitKind
	h.entry.snap.CanCancel = true
	if message != "" {
		h.entry.snap.Message = message
	}
	h.entry.snap.UpdatedAt = time.Now()
	h.entry.mu.Unlock()
	h.emitEvent("task_waiting_user")
}

// Resume 从 waiting_user 恢复：重新获取并发槽位（可能短暂显示排队中），成功后由调用方继续流程。
func (h *TaskHandle) Resume() error {
	h.entry.mu.Lock()
	h.entry.snap.Status = TaskStatusQueued
	h.entry.snap.Stage = "queued"
	h.entry.snap.WaitKind = ""
	h.entry.snap.UpdatedAt = time.Now()
	h.entry.mu.Unlock()
	h.emitEvent("task_resumed")
	return h.AcquireSlot()
}

// SetStage 更新当前阶段与消息（阶段迁移属离散事件走 OnEvent；百分比与字节速度走 UpdateProgress 走 OnProgress）。
func (h *TaskHandle) SetStage(stage string, message string) {
	h.entry.mu.Lock()
	h.entry.snap.Stage = stage
	h.entry.snap.Status = TaskStatusRunning
	if message != "" {
		h.entry.snap.Message = message
	}
	h.entry.snap.UpdatedAt = time.Now()
	h.entry.mu.Unlock()
	h.emitEvent("task_stage_changed")
}

// UpdateProgress 高频进度快照更新（走 OnProgress 供 PostLatest 合并）。
func (h *TaskHandle) UpdateProgress(percent int, message string) {
	h.entry.mu.Lock()
	h.entry.snap.Percent = percent
	if message != "" {
		h.entry.snap.Message = message
	}
	h.entry.snap.UpdatedAt = time.Now()
	h.entry.mu.Unlock()
	h.emitProgress()
}

// SetCanCancel 进入 swap 不可取消临界区前设 false，完成后恢复 true（§10.3 步骤 8）。
func (h *TaskHandle) SetCanCancel(can bool) {
	h.entry.mu.Lock()
	h.entry.snap.CanCancel = can
	h.entry.mu.Unlock()
}

// Cancel 请求取消任务；若当前处于 swap 不可取消临界区返回 false（不取消，UI 提示“正在替换目录，请稍候”）。
func (h *TaskHandle) Cancel() bool {
	h.entry.mu.Lock()
	if !h.entry.snap.CanCancel {
		h.entry.mu.Unlock()
		return false
	}
	h.entry.mu.Unlock()
	h.entry.cancel()
	return true
}

// Complete 收尾任务：释放信号量名额与 per-app 写锁（仅一次生效），发布离散终态事件。
func (h *TaskHandle) Complete(err error) {
	h.closeOnce.Do(func() {
		h.ReleaseSlot()
		h.entry.cancel()

		h.entry.mu.Lock()
		snap := h.entry.snap
		switch {
		case err == nil:
			snap.Status = TaskStatusSuccess
			snap.Stage = "success"
			snap.Percent = 100
			snap.ErrorCode = ""
		case errors.Is(err, context.Canceled):
			snap.Status = TaskStatusCanceled
			snap.Stage = "canceled"
			snap.ErrorCode = ""
		default:
			ae := domain.AsAppError(err, domain.ErrExtractFailed, snap.Stage)
			snap.Status = TaskStatusFailed
			snap.Stage = "failed"
			snap.ErrorCode = ae.Code
			snap.Message = ae.Message
		}
		snap.WaitKind = ""
		snap.CanCancel = false
		snap.UpdatedAt = time.Now()
		h.entry.snap = snap
		h.entry.mu.Unlock()

		h.appLock.Unlock() // 释放 per-app 写互斥
		if h.mgr.OnEvent != nil {
			h.mgr.OnEvent(TaskEvent{Type: "task_finished", Snapshot: snap})
		}
	})
}

// ActiveTasksForApp 返回某软件当前仍活跃（未达终态）的任务数（用于测试与服务层校验）。
func (m *Manager) ActiveTaskCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, t := range m.tasks {
		st := t.snapshot().Status
		if st == TaskStatusQueued || st == TaskStatusRunning || st == TaskStatusWaiting {
			n++
		}
	}
	return n
}
