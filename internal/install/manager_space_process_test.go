package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
)

func isWindowsOS() bool { return runtimeGOOS() == "windows" }

func TestIsExePathInsideDirSiblingSafety(t *testing.T) {
	cases := []struct {
		exe, dir string
		want     bool
	}{
		{`D:\Apps\Pot\a.exe`, `D:\Apps\Pot`, true},
		{`D:\Apps\Pot\sub\deep.exe`, `d:\apps\pot\`, true},
		{`\\?\D:\Apps\Pot\a.exe`, `D:\Apps\Pot`, true},
		{`D:\Apps\Pot-2\b.exe`, `D:\Apps\Pot`, false},
		{`D:\Apps\Potx.exe`, `D:\Apps\Pot`, false},
		{`D:\Apps\Pot.exe`, `D:\Apps\Pot`, false},
		{`D:\Apps\Pot`, `D:\Apps\Pot`, false}, // exe 路径恰好等于目录本身不算内部进程
	}
	for _, tc := range cases {
		if got := IsExePathInsideDir(tc.exe, tc.dir); got != tc.want {
			t.Errorf("IsExePathInsideDir(%q, %q) = %v, want %v", tc.exe, tc.dir, got, tc.want)
		}
	}
}

func TestDynamicSemaphoreResizeAndQueueCancel(t *testing.T) {
	sem := NewDynamicSemaphore(2)
	ctx := context.Background()
	// 占满 2 个槽
	if err := sem.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	if err := sem.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	if a, l := sem.Stats(); a != 2 || l != 2 {
		t.Fatalf("槽位统计错误: %d/%d", a, l)
	}

	// 第 3 个 Acquire 在 ctx 取消时干净退出不占槽
	qctx, qcancel := context.WithCancel(ctx)
	done3 := make(chan error, 1)
	go func() { done3 <- sem.Acquire(qctx) }()
	time.Sleep(40 * time.Millisecond)
	qcancel()
	if err := <-done3; !errors.Is(err, context.Canceled) {
		t.Fatalf("排队任务取消应返回 context.Canceled: %v", err)
	}
	if a, _ := sem.Stats(); a != 2 {
		t.Fatalf("排队取消不应占用槽位: active=%d", a)
	}

	// 调小为 1：已有 2 个运行不中断（active 仍为 2），后续仍被阻塞直到 active 回落到 < 1
	sem.SetLimit(1)
	if _, l := sem.Stats(); l != 1 {
		t.Fatal("SetLimit(1) 未生效")
	}
	sem.Release() // active -> 1（仍不小于 limit=1，排队者不能放行）
	q2ctx, q2cancel := context.WithCancel(ctx)
	defer q2cancel()
	res2 := make(chan error, 1)
	go func() { res2 <- sem.Acquire(q2ctx) }()
	time.Sleep(40 * time.Millisecond)
	select {
	case <-res2:
		t.Fatal("调小上限后 active 仍等于 limit 时不应放行新任务")
	case <-time.After(20 * time.Millisecond):
	}
	sem.Release() // active -> 0 < 1，排队者应放行
	select {
	case err := <-res2:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		q2cancel()
		t.Fatal("active 回落到 limit 以下后应放行排队任务")
	}

	// 调大为 3：立即生效放行新任务
	sem.SetLimit(3)
	if err := sem.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	sem.Release()
	sem.Release()
	sem.Release()
	if a, _ := sem.Stats(); a != 0 {
		t.Fatalf("释放后 active 应为 0，got %d", a)
	}
}

func TestManagerPerAppLockWaitSlotReleaseAndEvents(t *testing.T) {
	m := NewManager(1) // 并发槽只有 1 个
	var evMu sync.Mutex
	var discreteTypes []string
	var progressCount atomic.Int32
	m.OnEvent = func(ev TaskEvent) {
		evMu.Lock()
		discreteTypes = append(discreteTypes, ev.Type)
		evMu.Unlock()
	}
	m.OnProgress = func(snap TaskSnapshot) {
		progressCount.Add(1)
	}

	h1, err := m.TryStartTask("app-1", "update")
	if err != nil {
		t.Fatal(err)
	}
	// 同一软件第二个写任务立即拒绝 E_TASK_CONFLICT
	if _, err2 := m.TryStartTask("app-1", "uninstall"); domain.AsAppError(err2, "", "").Code != domain.ErrTaskConflict {
		t.Fatalf("同一 app 并发写任务应返回 E_TASK_CONFLICT: %v", err2)
	}
	// 另一个软件可启动，但 AcquireSlot 受全局信号量 1 限制需排队
	h2, err := m.TryStartTask("app-2", "update")
	if err != nil {
		t.Fatal(err)
	}
	if err := h1.AcquireSlot(); err != nil {
		t.Fatal(err)
	}
	h1.UpdateProgress(45, "下载中 45%")
	h1.UpdateProgress(88, "下载中 88%")
	if progressCount.Load() != 2 {
		t.Fatal("高频进度更新应走 OnProgress 通道")
	}

	// h1 进入 waiting_root：必须释放全局并发槽位，让 h2 能立刻 AcquireSlot 执行！
	h1.EnterWait(WaitKindRoot, "等待确认根目录")
	if m.ActiveSlots() != 0 || h1.Snapshot().Status != TaskStatusWaiting || h1.Snapshot().WaitKind != WaitKindRoot {
		t.Fatalf("EnterWait 后状态或槽位未释放: snap=%+v active=%d", h1.Snapshot(), m.ActiveSlots())
	}
	h2ctx, cancelH2 := context.WithTimeout(context.Background(), time.Second)
	defer cancelH2()
	_ = h2ctx
	if err := h2.AcquireSlot(); err != nil {
		t.Fatalf("h1 进入等待后 h2 应能拿到并发槽位执行: %v", err)
	}
	if m.ActiveSlots() != 1 {
		t.Fatalf("h2 拿到槽后 ActiveSlots 应为 1: %d", m.ActiveSlots())
	}
	h2.Complete(nil)

	// h1 从等待恢复重新拿槽
	if err := h1.Resume(); err != nil {
		t.Fatal(err)
	}
	if m.ActiveSlots() != 1 {
		t.Fatal("Resume 后应重新持有 1 个槽位")
	}

	// swap 临界区 SetCanCancel(false) 时 Cancel 拒绝
	h1.SetCanCancel(false)
	if h1.Cancel() {
		t.Fatal("CanCancel=false 时 Cancel 必须返回 false 不取消任务")
	}
	if h1.Context().Err() != nil {
		t.Fatal("CanCancel=false 的取消请求不得关闭任务 ctx")
	}
	h1.SetCanCancel(true)
	h1.Complete(errors.New("模拟其他失败"))
	// h1 已释放 per-app 锁与槽位，现在可以立刻为 app-1 再开新任务
	h1b, err := m.TryStartTask("app-1", "install")
	if err != nil {
		t.Fatalf("Complete 后未释放 per-app 互斥锁: %v", err)
	}
	h1b.Complete(nil)

	if m.ActiveTaskCount() != 0 || m.ActiveSlots() != 0 {
		t.Fatalf("所有任务结束后不应有活动任务或槽位占用: n=%d slots=%d", m.ActiveTaskCount(), m.ActiveSlots())
	}

	evMu.Lock()
	joined := map[string]bool{}
	for _, e := range discreteTypes {
		joined[e] = true
	}
	evMu.Unlock()
	for _, need := range []string{"task_created", "task_waiting_user", "task_resumed", "task_finished"} {
		if !joined[need] {
			t.Fatalf("离散事件缺少 %s（%v）", need, discreteTypes)
		}
	}
}

func TestPrecheckTargetSafetyAndTempDirGuards(t *testing.T) {
	base := t.TempDir()
	appDir := filepath.Join(base, "ghstash-tool")
	mkF(t, filepath.Join(appDir, "ghstash.exe"), "tool")
	sc := SafetyContext{AppDir: appDir, DataDir: filepath.Join(appDir, "data")}

	// 盘符根目录拒绝
	vroot := volumeRootOf(base)
	if _, err := ValidateTargetPath(vroot, sc); err == nil {
		t.Fatal("target 为盘符根目录必须拒绝")
	}
	// WINDIR 内拒绝
	winDir := os.Getenv("WINDIR")
	if winDir != "" {
		if _, err := ValidateTargetPath(filepath.Join(winDir, "ghstash-test-sub"), sc); err == nil {
			t.Fatal("target 在 WINDIR 内必须拒绝")
		}
	}
	// AppDir 三种重叠关系（等于 / 位于其内 / 为其父目录）全拒绝
	for _, bad := range []string{appDir, filepath.Join(appDir, "sub"), base, filepath.Join(appDir, "data", "deep")} {
		if _, err := ValidateTargetPath(bad, sc); err == nil {
			t.Fatalf("与 AppDir 重叠的路径必须拒绝: %s", bad)
		}
	}
	// UNC 网络路径拒绝
	if _, err := ValidateTargetPath(`\\nas\share\Pot`, sc); err == nil || domain.AsAppError(err, "", "").Code != domain.ErrUnsupportedVolume {
		t.Fatalf("UNC 路径应返回 E_UNSUPPORTED_VOLUME: %v", err)
	}
	// 合法普通目录通过
	okDir := filepath.Join(base, "Apps", "Pot")
	warns, err := ValidateTargetPath(okDir, sc)
	if err != nil || len(warns) != 0 {
		t.Fatalf("合法安装目录应通过检查: %v %v", warns, err)
	}
	// 写权限预检测试文件未残留
	if entries, _ := os.ReadDir(filepath.Dir(okDir)); len(entries) != 0 {
		t.Fatalf("写权限预检后上级目录不应残留临时文件: %v", entries)
	}

	// ResolveTargetDir：更新永远写回已记录 installed_dir 而不是新名称推导目录
	app := domain.AppEntry{ID: "1", Name: "NewName", Repo: "o/r", InstallRootOverride: filepath.Join(base, "Override")}
	st := domain.InstallState{InstalledDir: okDir}
	settings := domain.DefaultSettings()
	gotTarget, err := ResolveTargetDir(app, settings, st)
	if err != nil || gotTarget != okDir {
		t.Fatalf("已安装记录存在时必须沿用旧 installed_dir: got=%s want=%s", gotTarget, okDir)
	}
	// 从未安装时用 override + SanitizeDirName
	gotNew, err := ResolveTargetDir(app, settings, domain.InstallState{})
	if err != nil || gotNew != filepath.Join(filepath.Clean(app.InstallRootOverride), "NewName") {
		t.Fatalf("新装目标目录推导不符: %s", gotNew)
	}

	// InspectNonEmptyDir：前 20 子项限制
	for i := 0; i < 25; i++ {
		mkF(t, filepath.Join(okDir, string(rune('a'+i%26))+"-file.txt"), "x")
	}
	ne := InspectNonEmptyDir(okDir)
	if !ne.Exists || ne.IsEmpty || len(ne.TopChildren) != 20 {
		t.Fatalf("非空目录预览应返回最多 20 个子项: %+v", ne)
	}

	// removeOwnTempDir 护栏：错误父目录或错误命名拒绝删除
	appID := "temp-guard-id-12345678"
	id8 := domain.AppID8(appID)
	realStg := filepath.Join(base, ".ghstash-staging-"+id8)
	mkF(t, filepath.Join(realStg, "keep.txt"), "important")
	// 父目录传错
	if err := removeOwnTempDir(realStg, filepath.Join(base, "other"), appID, TempStaging); err == nil || !isExistingDir(realStg) {
		t.Fatal("父目录不匹配时 removeOwnTempDir 必须拒绝且不删目录")
	}
	// 名字不是精确 .ghstash-staging-<id8>
	otherDir := filepath.Join(base, "user-data")
	mkF(t, filepath.Join(otherDir, "keep.txt"), "important")
	if err := removeOwnTempDir(otherDir, base, appID, TempStaging); err == nil || !isExistingDir(otherDir) {
		t.Fatal("目录名不匹配时 removeOwnTempDir 必须拒绝")
	}
	// 正确参数删除
	if err := removeOwnTempDir(realStg, base, appID, TempStaging); err != nil || isExistingDir(realStg) {
		t.Fatalf("正确的受管 staging 应被删除: %v", err)
	}
}
