package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qingyu910/ghstash/internal/config"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/download"
	"github.com/qingyu910/ghstash/internal/extract"
	"github.com/qingyu910/ghstash/internal/install"
	"github.com/qingyu910/ghstash/internal/tools"
)

// 写任务中需要用户介入的子类型（与 install.WaitKind* 对应）
const (
	SessionKindRoot     = "root"
	SessionKindProcess  = "process"
	SessionKindDirConf  = "dir_conflict"
	SessionKindPayload  = "payload"
	SessionKindArm64X64 = "arm64_fallback"
)

// WaitDecision 用户在等待窗口做出的决策（由 UI 窗口线程通过 ResolveWait 回传给 worker）。
type WaitDecision struct {
	Action      string // confirm | cancel | retry | kill | back_to_form | choose
	SelectedRel string
	TopIgnores  []string
	LaunchFile  string
	PayloadRel  string
	AllowArm64  bool
}

// WaitSession 一个处于 waiting_user 的任务等待会话（worker 阻塞在带缓冲的 channel 上，零 CPU 且已释放并发槽位）。
type WaitSession struct {
	AppID   string
	TaskID  string
	Kind    string
	Message string

	// root：解包结果（含 LogicalRoot / SuggestedRel / SuggestedIgnores / BannerTitle / NeedRootReason 等）
	RootResult *extract.Result
	// process：当前占用目录的进程列表
	Processes []install.ProcessInfo
	// payload：待选内层组件候选
	Candidates []extract.PayloadCandidate
	// dir_conflict：非空目录详情
	NonEmpty install.NonEmptyInfo

	ch chan WaitDecision
}

// ProgressMap 返回指定任务的实时进度快照（含速度/字节数与最近日志尾部）。
func (s *Service) ProgressForTask(taskID string) (TaskProgressInfo, bool) {
	s.progMu.Lock()
	defer s.progMu.Unlock()
	p, ok := s.progMap[taskID]
	return p, ok
}

func (s *Service) putProgress(taskID, appID string, pct int, done, total int64, speed float64, stage, msg string) {
	s.progMu.Lock()
	cur := s.progMap[taskID]
	cur.TaskID = taskID
	cur.AppID = appID
	cur.Percent = pct
	cur.BytesDone = done
	cur.BytesTotal = total
	cur.SpeedBPS = speed
	if stage != "" {
		cur.Stage = stage
	}
	if msg != "" {
		cur.Message = msg
	}
	s.progMap[taskID] = cur
	s.progMu.Unlock()
	s.emitProgress(taskID, appID)
}

func (s *Service) appendTaskLog(taskID, line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	stamped := time.Now().Format("15:04:05") + "  " + line
	s.progMu.Lock()
	arr := append(s.logBufs[taskID], stamped)
	// 限制每任务最多 400 行日志（常数十 KB，绝不无限增长）
	if len(arr) > 400 {
		arr = append([]string(nil), arr[len(arr)-400:]...)
	}
	if _, existed := s.logBufs[taskID]; !existed {
		s.logOrder = append(s.logOrder, taskID)
	}
	s.logBufs[taskID] = arr
	// 限制内存中保留日志的任务总数（最多 64 个最近任务；已完成任务日志已持久化到历史）
	for len(s.logOrder) > 64 {
		oldest := s.logOrder[0]
		s.logOrder = s.logOrder[1:]
		if oldest != taskID {
			delete(s.logBufs, oldest)
		}
	}
	s.progMu.Unlock()
	if s.flog != nil {
		s.flog.LogTask(taskID, line)
	}
}

func (s *Service) registerTaskHandle(h *install.TaskHandle, appID string) {
	s.taskMu.Lock()
	s.taskByID[h.ID()] = &taskRef{handle: h, appID: appID}
	s.taskMu.Unlock()
}

func (s *Service) unregisterTaskHandle(taskID string) {
	s.taskMu.Lock()
	delete(s.taskByID, taskID)
	s.taskMu.Unlock()
	s.progMu.Lock()
	delete(s.progMap, taskID)
	s.progMu.Unlock()
	s.waitMu.Lock()
	// 清理可能残留的等待会话
	for k, ws := range s.waits {
		if ws.TaskID == taskID {
			delete(s.waits, k)
		}
	}
	s.waitMu.Unlock()
	if s.flog != nil {
		// 关闭单任务日志文件句柄，之后该任务日志可参与保留天数清理（§12.3）
		s.flog.CloseTaskLog(taskID)
	}
}

// CancelTask 请求取消指定任务（swap 临界区返回 false；不在活跃列表时也幂等返回 true 表示已结束）。
func (s *Service) CancelTask(taskID string) bool {
	s.taskMu.Lock()
	ref, ok := s.taskByID[taskID]
	s.taskMu.Unlock()
	if !ok || ref == nil || ref.handle == nil {
		return true
	}
	return ref.handle.Cancel()
}

// CancelTaskForApp 按 appID 取消该软件当前活动任务。
func (s *Service) CancelTaskForApp(appID string) {
	for _, t := range s.TaskSnapshots() {
		if t.AppID == appID {
			s.CancelTask(t.TaskID)
		}
	}
}

// ActiveTaskIDForApp 返回某软件当前活动任务 ID（无则空串）。
func (s *Service) ActiveTaskIDForApp(appID string) string {
	for _, t := range s.TaskSnapshots() {
		if t.AppID == appID {
			return t.TaskID
		}
	}
	return ""
}

// WaitingSessionForApp 返回该软件当前等待用户处理的会话副本（无则 ok=false）。
func (s *Service) WaitingSessionForApp(appID string) (WaitSession, bool) {
	s.waitMu.Lock()
	defer s.waitMu.Unlock()
	ws, ok := s.waits[appID]
	if !ok {
		return WaitSession{}, false
	}
	cp := *ws
	return cp, true
}

// WaitingSessionForTask 按 taskID 查找等待会话。
func (s *Service) WaitingSessionForTask(taskID string) (WaitSession, bool) {
	s.waitMu.Lock()
	defer s.waitMu.Unlock()
	for _, ws := range s.waits {
		if ws.TaskID == taskID {
			cp := *ws
			return cp, true
		}
	}
	return WaitSession{}, false
}

// ResolveWait 把用户选择投递给正在等待的 worker（非阻塞：已消费或已取消时安全忽略）。
func (s *Service) ResolveWait(appID string, dec WaitDecision) bool {
	s.waitMu.Lock()
	ws, ok := s.waits[appID]
	s.waitMu.Unlock()
	if !ok {
		return false
	}
	select {
	case ws.ch <- dec:
		return true
	default:
		return false
	}
}

// waitForUserDecision 把任务置为 waiting_user（释放并发槽）、登记会话并发离散事件，然后在后台 worker 上阻塞等待用户回执或 ctx 取消。
func (s *Service) waitForUserDecision(ctx context.Context, h *install.TaskHandle, ws *WaitSession) (WaitDecision, error) {
	ws.ch = make(chan WaitDecision, 1)
	s.waitMu.Lock()
	s.waits[ws.AppID] = ws
	s.waitMu.Unlock()

	waitKind := install.WaitKindRoot
	switch ws.Kind {
	case SessionKindProcess:
		waitKind = install.WaitKindProcess
	case SessionKindDirConf:
		waitKind = install.WaitKindConflict
	case SessionKindPayload, SessionKindArm64X64:
		waitKind = ws.Kind // 保留 payload / arm64_fallback 供 UI 精确区分弹窗
	}
	h.EnterWait(waitKind, ws.Message)
	s.appendTaskLog(h.ID(), "进入等待用户处理（"+ws.Kind+"）："+ws.Message+"（已释放并发槽位）")
	s.emit(ServiceEvent{
		Kind: EvWaitUser, AppID: ws.AppID, TaskID: h.ID(), WaitKind: ws.Kind,
		Title: "等待你的处理", Message: ws.Message, Extra: ws.Kind,
	})

	select {
	case dec := <-ws.ch:
		s.waitMu.Lock()
		if cur, ok := s.waits[ws.AppID]; ok && cur == ws {
			delete(s.waits, ws.AppID)
		}
		s.waitMu.Unlock()
		if dec.Action == "cancel" {
			// back_to_form 也取消当前安装任务（磁盘未做任何改动），由上层事件提示打开编辑框
			return dec, context.Canceled
		}
		// 用户做了继续决定：重新获取并发槽位（Resume 内部先显示排队再占槽）
		if err := h.Resume(); err != nil {
			return dec, context.Canceled
		}
		return dec, nil
	case <-ctx.Done():
		s.waitMu.Lock()
		if cur, ok := s.waits[ws.AppID]; ok && cur == ws {
			delete(s.waits, ws.AppID)
		}
		s.waitMu.Unlock()
		return WaitDecision{}, context.Canceled
	}
}

// ---- 启动写任务 ----

// StartInstallTask 启动安装 / 更新 / 重装任务（kind: install / update / reinstall），在后台持久 worker goroutine 执行。
// 同一软件已有活动任务时立即返回 E_TASK_CONFLICT。
func (s *Service) StartInstallTask(appID, kind string) (string, error) {
	if kind == "" {
		kind = "install"
	}
	h, err := s.tasks.TryStartTask(appID, kind)
	if err != nil {
		return "", err
	}
	s.registerTaskHandle(h, appID)
	s.putProgress(h.ID(), appID, 0, 0, 0, 0, "queued", "排队中")
	s.appendTaskLog(h.ID(), fmt.Sprintf("创建任务：类型=%s，条目 ID=%s", kind, appID))

	go s.runInstallWorker(h, appID, kind)
	return h.ID(), nil
}

// StartRollbackTask 启动手动回滚（后台 goroutine + per-app 写锁；进程占用时通过等待会话弹运行占用对话框）。
func (s *Service) StartRollbackTask(appID string) (string, error) {
	h, err := s.tasks.TryStartTask(appID, "rollback")
	if err != nil {
		return "", err
	}
	s.registerTaskHandle(h, appID)
	go s.runRollbackWorker(h, appID)
	return h.ID(), nil
}

// StartUninstallTask 启动卸载或仅移除条目（后台 goroutine + per-app 写锁；onlyEntry=true 表示仅移除条目）。
func (s *Service) StartUninstallTask(appID string, onlyEntry bool) (string, error) {
	if onlyEntry {
		h, err := s.tasks.TryStartTask(appID, "remove_entry")
		if err != nil {
			return "", err
		}
		s.registerTaskHandle(h, appID)
		go func() {
			defer s.unregisterTaskHandle(h.ID())
			a, ok := s.AppByID(appID)
			if !ok {
				h.Complete(errors.New("条目不存在"))
				return
			}
			h.SetStage("precheck", "移除条目中")
			_, err := install.UninstallRemoveEntryOnly(context.Background(), s.installEnv(), a)
			h.Complete(err)
			s.emit(ServiceEvent{Kind: EvTaskFinished, AppID: appID, TaskID: h.ID(), Level: map[bool]string{true: "error", false: "success"}[err != nil]})
		}()
		return h.ID(), nil
	}

	h, err := s.tasks.TryStartTask(appID, "uninstall")
	if err != nil {
		return "", err
	}
	s.registerTaskHandle(h, appID)
	go s.runUninstallWorker(h, appID)
	return h.ID(), nil
}

// ---- 内部 worker 实现 ----

func (s *Service) buildDLDir(target, appID string) string {
	return filepath.Join(filepath.Dir(target), domain.ManagedTempDirName("dl", domain.AppID8(appID)))
}

func (s *Service) runInstallWorker(h *install.TaskHandle, appID, kind string) {
	startedAt := time.Now()
	// 兜底释放任务锁、信号量、临时句柄并发布终态
	var finalErr error
	defer func() {
		// 先投递终态前已完成存储写入
		h.Complete(finalErr)
		s.unregisterTaskHandle(h.ID())

		stData, _ := s.st.Get()
		aName := appID
		for _, a := range s.cfg.Apps() {
			if a.ID == appID {
				aName = a.Name
				break
			}
		}
		histRes := "fail"
		msg := ""
		errCode := ""
		stage := h.Snapshot().Stage
		var ae *domain.AppError
		switch {
		case finalErr == nil:
			histRes = "ok"
			msg = map[string]string{"install": "安装完成", "reinstall": "重新安装完成"}[kind]
			if msg == "" {
				msg = "更新完成"
			}
			if cur, ok := stData.Installs[appID]; ok {
				msg += " · 版本 " + cur.InstalledTag
			}
		case errors.Is(finalErr, context.Canceled):
			histRes = "cancel"
			msg = "任务已取消，原有目录与版本保持不变"
		default:
			ae = domain.AsAppError(finalErr, domain.ErrExtractFailed, stage)
			msg = ae.Message
			errCode = ae.Code
			stage = ae.Stage
		}

		// 若失败或取消，把 LastInstallResult/LastInstallError 写入已安装记录（供详情展示）
		if histRes != "ok" {
			if ins, ok := stData.Installs[appID]; ok {
				if histRes == "fail" {
					ins.LastInstallResult = "failed"
					ins.LastInstallError = msg
				} else {
					ins.LastInstallResult = "canceled"
				}
				_ = s.st.PutInstall(appID, ins)
			}
		}

		// 写一条完整统一历史（install/update/reinstall 无论成败均记录，含脱敏日志尾部与耗时）
		taskLog := s.TaskLogTail(h.ID())
		histStage := ""
		if histRes == "fail" {
			histStage = stage
		}
		_ = s.st.AddHistory(domain.HistoryEntry{
			ID: domain.NewUUIDv4(), Time: time.Now().Format(time.RFC3339),
			AppID: appID, AppName: aName, Action: kind, Result: histRes,
			Message: msg, ErrorCode: errCode, Stage: histStage,
			DurationMS: time.Since(startedAt).Milliseconds(), TaskLog: taskLog, TaskID: h.ID(),
		})
		if s.flog != nil {
			lvl := map[string]string{"ok": "INFO", "cancel": "WARN", "fail": "ERROR"}[histRes]
			s.flog.LogApp(lvl, fmt.Sprintf("任务结束 task=%s app=%s kind=%s result=%s code=%s msg=%s 耗时=%dms", h.ID(), aName, kind, histRes, errCode, msg, time.Since(startedAt).Milliseconds()))
		}

		level := map[string]string{"ok": "success", "cancel": "info", "fail": "error"}[histRes]
		s.emit(ServiceEvent{Kind: EvTaskFinished, AppID: appID, TaskID: h.ID(), Level: level, Title: map[string]string{"ok": "任务完成", "cancel": "已取消", "fail": "任务失败"}[histRes], Message: msg})
	}()

	taskCtx := h.Context()
	cleanupCtx := func(workRoot, target string) {
		if workRoot != "" {
			_ = extract.CleanupWorkDir(workRoot)
		}
		parent := filepath.Dir(target)
		_ = install.CleanupManagedTemp(s.buildDLDir(target, appID), parent, appID, install.TempDL)
	}

	// ---- 1. precheck（拿全局安装槽） ----
	if err := h.AcquireSlot(); err != nil {
		finalErr = err
		return
	}
	h.SetStage(domain.StagePrecheck, "正在检查安装位置与磁盘空间…")
	s.appendTaskLog(h.ID(), "开始预检：软件 ID="+appID+"，任务类型="+kind)

	apps := s.cfg.Apps()
	var app *domain.AppEntry
	for i := range apps {
		if apps[i].ID == appID {
			app = &apps[i]
			break
		}
	}
	if app == nil {
		h.ReleaseSlot()
		finalErr = errors.New("软件条目已被移除，无法继续安装")
		return
	}
	appCopy := *app
	settings := s.CurrentSettings()

	// 全路径兜底清理安全网：无论在哪一阶段 return（含空间超限、进程取消、arm64 取消等分支），
	// 都保证清理 .ghstash-dl-* / .ghstash-staging-* / 解包 workRoot，并在失败/取消时还原预检改名的原目录。
	var cleanupTarget, workRootToClean, preRenamedBackup string
	defer func() {
		if cleanupTarget != "" {
			parentDir := filepath.Dir(cleanupTarget)
			_ = install.CleanupManagedTemp(s.buildDLDir(cleanupTarget, appID), parentDir, appID, install.TempDL)
			_ = install.CleanupManagedTemp(filepath.Join(parentDir, domain.ManagedTempDirName("staging", domain.AppID8(appID))), parentDir, appID, install.TempStaging)
			if preRenamedBackup != "" && finalErr != nil {
				restorePreRenamedDir(preRenamedBackup, cleanupTarget)
			}
		}
		if workRootToClean != "" {
			_ = extract.CleanupWorkDir(workRootToClean)
		}
	}()

	stData, _ := s.st.Get()
	oldIns := stData.Installs[appID]
	target, err := install.ResolveTargetDir(appCopy, settings, oldIns)
	if err != nil {
		h.ReleaseSlot()
		finalErr = err
		return
	}
	cleanupTarget = target
	warns, err := install.ValidateTargetPath(target, install.SafetyContext{AppDir: s.appDir, DataDir: s.dataDir})
	if err != nil {
		h.ReleaseSlot()
		finalErr = err
		return
	}
	if len(warns) > 0 {
		s.appendTaskLog(h.ID(), "目录提示："+strings.Join(warns, "；"))
	}

	// 工具就绪预检（若后台异步检测尚未完成或尚未就绪，先同步做一次有界探测再下结论，避免冷启动秒点安装误报缺 7z）
	directExe := appCopy.EffectiveDirectExe()
	toolsSnap := s.ToolStatuses()
	tp := extract.ToolPathsFromStatuses(toolsSnap)
	needSevenZip := !directExe && appCopy.Extractor != "innounp"
	if needSevenZip && !tp.SevenZipReady {
		probeCtx, cancelProbe := context.WithTimeout(taskCtx, 20*time.Second)
		s.tools.Refresh(probeCtx, tools.DiscoverOptions{Manual: settings.Tools}, s.toolsExec)
		cancelProbe()
		toolsSnap = s.ToolStatuses()
		tp = extract.ToolPathsFromStatuses(toolsSnap)
	}
	if needSevenZip && !tp.SevenZipReady {
		h.ReleaseSlot()
		finalErr = domain.NewAppError(domain.ErrExtractorMissing, "precheck",
			"未找到完整 7-Zip（7z.exe + 7z.dll 支持 Nsis）。请在「设置 → 解包工具」中指定路径，或让工具自动检测。", nil)
		return
	}

	// 非受管非空目录冲突（首次安装目标目录存在且非空且未记录管理）
	managedDir := oldIns.InstalledDir != "" && strings.EqualFold(filepath.Clean(oldIns.InstalledDir), filepath.Clean(target))
	ne := install.InspectNonEmptyDir(target)
	if !managedDir && ne.Exists && !ne.IsEmpty {
		h.ReleaseSlot()
		ws := &WaitSession{
			AppID: appID, TaskID: h.ID(), Kind: SessionKindDirConf, NonEmpty: ne,
			Message: "目标安装目录已存在且不是本工具管理的空目录。为避免把新文件混进未知目录，请选择处理方式。",
		}
		dec, werr := s.waitForUserDecision(taskCtx, h, ws)
		if werr != nil {
			finalErr = werr
			return
		}
		switch dec.Action {
		case "backup_dir":
			// 把现有目录改名为 <target>.pre-ghstash-backup-<时间戳> 保留（绝不混写）
			preDir := fmt.Sprintf("%s.pre-ghstash-backup-%s", target, time.Now().Format("20060102-150405"))
			if rerr := os.Rename(target, preDir); rerr != nil {
				finalErr = domain.NewAppError(domain.ErrDirLocked, "precheck", "现有目录改名备份失败（可能被资源管理器或程序占用）："+rerr.Error(), rerr)
				return
			}
			preRenamedBackup = preDir
			s.appendTaskLog(h.ID(), "已将原非空目录改名为保留备份："+preDir)
		case "back_to_form":
			// 返回修改安装位置：取消当前任务（清理临时），并发出事件让 UI 打开编辑框定位安装位置
			h.ReleaseSlot()
			s.emit(ServiceEvent{Kind: EvToast, Level: "info", Title: "已取消本次安装", Message: "已取消安装，正在为你打开安装位置修改", Extra: "edit_install_root:" + appID})
			finalErr = context.Canceled
			return
		default:
			h.ReleaseSlot()
			finalErr = context.Canceled
			return
		}
	}

	// ---- 2. 获取目标 Release 与选中附件（走 CheckRelease 支持 ETag 304 与缓存） ----
	h.SetStage(domain.StageDownload, "正在获取 Release 信息并准备下载…")
	s.appendTaskLog(h.ID(), "检查最新 Release 与匹配附件…")

	// 安装/更新优先用最新 Release 匹配结果；若检查失败但已有可用 SelectedAsset 缓存也可尝试
	chkErr := s.CheckApp(taskCtx, appID, false)
	if taskCtx.Err() != nil {
		cleanupCtx("", target)
		finalErr = taskCtx.Err()
		return
	}
	stData, _ = s.st.Get()
	chk := stData.Checks[appID]
	if chk.SelectedAsset == nil || strings.TrimSpace(chk.SelectedAsset.BrowserDownloadURL) == "" {
		if chkErr != nil {
			finalErr = chkErr
		} else {
			finalErr = domain.NewAppError(domain.ErrNoAsset, "select_asset", "该 Release 未匹配到可自动安装的附件，请在「编辑软件 → 高级选项」调整包偏好或关键词", nil)
		}
		cleanupCtx("", target)
		// 若已因目录改名备份，安装未开始前把原目录改回去恢复用户现场
		restorePreRenamedDir(preRenamedBackup, target)
		return
	}

	selAsset := *chk.SelectedAsset
	selTag := chk.LatestTag
	selReleaseID := chk.LatestReleaseID

	// ---- 3. download（流式下载到同级 .ghstash-dl-<id8>） ----
	h.SetStage(domain.StageDownload, "正在下载："+selAsset.Name)
	dlDir := s.buildDLDir(target, appID)
	parent := filepath.Dir(target)
	dlClient := download.New(download.Options{
		HTTPClient:  s.netClient(),
		RetryDelays: nil,
	})
	resDL, dlErr := dlClient.Download(taskCtx, appID, download.Item{
		ID: selAsset.ID, Name: selAsset.Name, URL: selAsset.BrowserDownloadURL,
		Size: selAsset.Size, Digest: selAsset.Digest,
	}, parent, func(p domain.DownloadProgress) {
		h.UpdateProgress(p.Percent, fmt.Sprintf("正在下载 %s", selAsset.Name))
		s.putProgress(h.ID(), appID, p.Percent, p.BytesDone, p.BytesTotal, p.SpeedBPS, p.Stage, p.Message)
	})
	if dlErr != nil {
		_ = install.CleanupManagedTemp(dlDir, parent, appID, install.TempDL)
		restorePreRenamedDir(preRenamedBackup, target)
		finalErr = dlErr
		return
	}
	s.appendTaskLog(h.ID(), fmt.Sprintf("下载完成并校验通过：%s（%s）", filepath.Base(resDL.FinalPath), resDL.VerifiedLabel))

	// ---- 4. extract / 单体 EXE 直通 ----
	var exRes *extract.Result
	var confirmed *extract.ConfirmedResult
	var pureBaseline domain.Baseline
	var directRelExe string
	var pipeline *extract.Pipeline

	if directExe {
		// 单体 EXE 直通：不解包、不运行、免确认程序根目录；直接复制进干净 staging 并复用带回/swap/基线链路。
		var lerr error
		directRelExe, lerr = directExeLaunchRel(appCopy)
		if lerr != nil {
			cleanupCtx("", target)
			restorePreRenamedDir(preRenamedBackup, target)
			finalErr = lerr
			return
		}
		h.SetStage(domain.StageExtract, "单体 EXE 直通（不解包）：准备直接复制…")
		stagingPath := filepath.Join(parent, domain.ManagedTempDirName("staging", domain.AppID8(appID)))
		_ = install.CleanupManagedTemp(stagingPath, parent, appID, install.TempStaging)
		s.putProgress(h.ID(), appID, 100, 0, 0, 0, domain.StageExtract, "单体 EXE 直通（不解包）")
		confirmed, err = stageDirectExeToStaging(taskCtx, resDL.FinalPath, stagingPath, directRelExe)
		if err != nil {
			_ = install.CleanupManagedTemp(stagingPath, parent, appID, install.TempStaging)
			cleanupCtx("", target)
			restorePreRenamedDir(preRenamedBackup, target)
			finalErr = err
			return
		}
		s.appendTaskLog(h.ID(), "单体 EXE 直通模式：已跳过解包与根目录确认，原样复制为 "+directRelExe+"（安装阶段绝不执行该文件）")
	} else {
		h.SetStage(domain.StageExtract, "正在解包安装包…")
		eng := extract.NewRealEngine(tp)
		// 包装 Runner 记录外部解包器真实命令行、退出码与输出尾部到任务日志（参数回调原样透传，不影响进度解析）
		eng.Runner = loggingRunner{base: eng.Runner, log: func(line string) { s.appendTaskLog(h.ID(), line) }}
		pipeline = extract.NewPipeline(eng, tp)

		var rootRulePtr *domain.RootRule
		if appCopy.RootRule != nil {
			cp := *appCopy.RootRule
			cp.TopIgnores = append([]string(nil), appCopy.RootRule.TopIgnores...)
			rootRulePtr = &cp
		}
		extractReq := extract.Request{
			AppID: appID, PackagePath: resDL.FinalPath, AppName: appCopy.Name, Repo: appCopy.Repo,
			Arch: appCopy.Arch, PackagePref: appCopy.EffectivePackagePreference(settings.PackagePreference),
			ExtractorLock: appCopy.Extractor, RootRule: rootRulePtr, LaunchFile: appCopy.LaunchFile,
			OnProgress: func(pct int) {
				h.UpdateProgress(pct, "正在解包安装包…")
				s.putProgress(h.ID(), appID, pct, 0, 0, 0, domain.StageExtract, "正在解包安装包…")
			},
		}

		// 循环处理解包中的内层组件选择 / arm64 兼容确认 / 根目录确认
		for round := 0; round < 8; round++ {
			if taskCtx.Err() != nil {
				finalErr = taskCtx.Err()
				cleanupCtx("", target)
				restorePreRenamedDir(preRenamedBackup, target)
				return
			}
			h.SetStage(domain.StageExtract, "正在解包与匹配程序目录…")
			exRes, err = pipeline.Run(taskCtx, extractReq)
			if exRes != nil && exRes.WorkRoot != "" {
				workRootToClean = exRes.WorkRoot
			}
			if err != nil {
				cleanupCtx("", target)
				restorePreRenamedDir(preRenamedBackup, target)
				finalErr = err
				return
			}

			switch exRes.Kind {
			case extract.OutcomeNeedPayloadChoice:
				h.SetStage(domain.StageResolveRoot, "等待选择内层组件")
				ws := &WaitSession{
					AppID: appID, TaskID: h.ID(), Kind: SessionKindPayload,
					Candidates: exRes.PayloadCandidates, Message: exRes.PayloadReason,
				}
				dec, werr := s.waitForUserDecision(taskCtx, h, ws)
				if werr != nil {
					_ = extract.CleanupWorkDir(exRes.WorkRoot)
					cleanupCtx("", target)
					restorePreRenamedDir(preRenamedBackup, target)
					finalErr = werr
					return
				}
				extractReq.WorkRoot = exRes.WorkRoot
				extractReq.SelectedPayloadRel = dec.PayloadRel
				continue

			case extract.OutcomeNeedArm64X64Confirm:
				ws := &WaitSession{
					AppID: appID, TaskID: h.ID(), Kind: SessionKindArm64X64,
					Message: exRes.PayloadReason, Candidates: exRes.PayloadCandidates,
				}
				dec, werr := s.waitForUserDecision(taskCtx, h, ws)
				if werr != nil {
					_ = extract.CleanupWorkDir(exRes.WorkRoot)
					cleanupCtx("", target)
					restorePreRenamedDir(preRenamedBackup, target)
					finalErr = werr
					return
				}
				if dec.Action != "confirm_arm64_x64" && dec.Action != "confirm" {
					finalErr = context.Canceled
					_ = extract.CleanupWorkDir(exRes.WorkRoot)
					return
				}
				extractReq.WorkRoot = exRes.WorkRoot
				extractReq.AllowX64OnArm64 = true
				continue

			case extract.OutcomeNeedRootConfirm:
				h.SetStage(domain.StageResolveRoot, "等待确认程序根目录")
				ws := &WaitSession{
					AppID: appID, TaskID: h.ID(), Kind: SessionKindRoot,
					RootResult: exRes, Message: exRes.NeedRootReason,
				}
				dec, werr := s.waitForUserDecision(taskCtx, h, ws)
				if werr != nil {
					_ = extract.CleanupWorkDir(exRes.WorkRoot)
					cleanupCtx("", target)
					restorePreRenamedDir(preRenamedBackup, target)
					finalErr = werr
					return
				}
				// 确认前清理旧的同名 staging 残留，确保全新干净暂存目录
				stagingPath := filepath.Join(parent, domain.ManagedTempDirName("staging", domain.AppID8(appID)))
				_ = install.CleanupManagedTemp(stagingPath, parent, appID, install.TempStaging)
				confirmed, err = pipeline.ConfirmSelection(taskCtx, exRes, dec.SelectedRel, dec.TopIgnores, dec.LaunchFile, stagingPath)
				if err != nil {
					// 用户选的有问题让重新选（例如文件在校验后被删）：循环再弹
					s.appendTaskLog(h.ID(), "根目录确认未通过："+err.Error())
					continue
				}
				// 把新确认规则写回 apps.json（Merge 按 id 合并，不覆盖外部其他改动）
				s.persistAppRootRule(taskCtx, appID, confirmed.RootRule)
				break

			case extract.OutcomeAutoMapped:
				// 已保存规则自动复用：把结果映射到干净暂存目录
				stagingPath := filepath.Join(parent, domain.ManagedTempDirName("staging", domain.AppID8(appID)))
				_ = install.CleanupManagedTemp(stagingPath, parent, appID, install.TempStaging)
				confirmed, err = pipeline.ConfirmSelection(taskCtx, exRes, exRes.SelectedRel, exRes.TopIgnores, appCopy.LaunchFile, stagingPath)
				if err != nil {
					s.appendTaskLog(h.ID(), "自动规则映射校验未通过，转为人工确认："+err.Error())
					extractReq.RootRule = nil // 清掉失效规则下一轮走人工根确认（不写回配置）
					continue
				}
				s.appendTaskLog(h.ID(), exRes.RuleReuseNote)
				break
			}
			if confirmed != nil {
				break
			}
		}
		if confirmed == nil {
			_ = extract.CleanupWorkDir(workRootToClean)
			cleanupCtx("", target)
			restorePreRenamedDir(preRenamedBackup, target)
			finalErr = domain.NewAppError(domain.ErrWaitingRootRule, "resolve_root", "未能确认有效的程序根目录，已清理临时文件", nil)
			return
		}
	}

	// ---- 5–7. stage_build 带回 + 进程占用检查循环（重新检测时重建 staging 确保带回最新用户配置，§10.3 步骤 7） ----
	carriedFinal := []string{}
	for {
		if taskCtx.Err() != nil {
			finalErr = taskCtx.Err()
			cleanupCtx(workRootToClean, target)
			restorePreRenamedDir(preRenamedBackup, target)
			return
		}
		h.SetStage(domain.StageStageBuild, "正在构建干净暂存并对比带回用户文件…")

		// 每次重建 staging（进程等待期间用户若改了配置也能带上最新修改）
		stgPath := confirmed.StagingDir
		if isDirExists(stgPath) {
			_ = install.CleanupManagedTemp(stgPath, parent, appID, install.TempStaging)
		}
		var crFresh *extract.ConfirmedResult
		var cErr error
		if directExe {
			crFresh, cErr = stageDirectExeToStaging(taskCtx, resDL.FinalPath, stgPath, directRelExe)
		} else {
			crFresh, cErr = pipeline.ConfirmSelection(taskCtx, exRes, confirmed.SelectedRel, confirmed.RootRule.TopIgnores, appCopy.LaunchFile, stgPath)
		}
		if cErr != nil {
			finalErr = cErr
			cleanupCtx(workRootToClean, target)
			restorePreRenamedDir(preRenamedBackup, target)
			return
		}

		// 纯净基线在复制任何带回用户文件之前生成（§10.3 步骤 6）
		pureBaseline, err = BuildPureBaselineSafely(crFresh.StagingDir, appID, s)
		if err != nil {
			s.appendTaskLog(h.ID(), "基线生成警告："+err.Error()+"（本次仅保留显式保留路径）")
			pureBaseline = domain.Baseline{SchemaVersion: domain.SchemaVersion, AppID: appID, InstalledDir: target}
		}

		oldBase, oldBaseErr := s.st.LoadBaseline(appID)
		if oldBaseErr != nil {
			oldBase = nil
		}
		effectiveCarry := appCopy.EffectiveCarry(settings.AutoCarryUserChanges)
		isUpdateLike := kind != "install" || oldIns.InstalledDir != ""
		plan, planErr := install.ComputeCarryPlan(target, oldBase, effectiveCarry && isUpdateLike, appCopy.PreserveExtraPaths)
		if planErr != nil {
			finalErr = planErr
			cleanupCtx(workRootToClean, target)
			return
		}
		for _, w := range plan.Warnings {
			s.appendTaskLog(h.ID(), "带回提示："+w)
		}
		copiedFiles := []string{}
		if len(plan.Selected) > 0 {
			copiedFiles, err = install.CopyCarriedFilesToStaging(taskCtx, target, crFresh.StagingDir, plan.Selected)
			if err != nil {
				_ = install.CleanupManagedTemp(stgPath, parent, appID, install.TempStaging)
				cleanupCtx(workRootToClean, target)
				finalErr = err
				return
			}
		}
		carriedFinal = copiedFiles
		s.appendTaskLog(h.ID(), fmt.Sprintf("暂存构建完成（文件 %d 个），自动/显式带回用户文件 %d 个", crFresh.Mapping.FilesCopied, len(copiedFiles)))

		// 空间预算预检（target 同级盘）
		if verr := s.spaceBudgetFn(target, crFresh.Mapping.BytesCopied, dirSizeLocal(target)); verr != nil {
			_ = install.CleanupManagedTemp(stgPath, parent, appID, install.TempStaging)
			cleanupCtx(workRootToClean, target)
			finalErr = verr
			return
		}

		// 运行进程检查（即将进入 swap 前）
		var procs []install.ProcessInfo
		if isDirExists(target) {
			procs, _ = envProcessFinderSafe(target)
		}
		if len(procs) == 0 {
			confirmed = crFresh
			break // 无运行占用，进入替换
		}

		// 有运行占用：释放并发槽进入 waiting_process
		ws := &WaitSession{
			AppID: appID, TaskID: h.ID(), Kind: SessionKindProcess, Processes: procs,
			Message: "检测到软件正在运行。请先关闭程序，或在二次确认后仅结束这些列出的进程。",
		}
		dec, werr := s.waitForUserDecision(taskCtx, h, ws)
		if werr != nil {
			_ = install.CleanupManagedTemp(stgPath, parent, appID, install.TempStaging)
			finalErr = werr
			return
		}
		switch dec.Action {
		case "kill":
			// 用户在 UI 已二次确认：由进程终止接口再次核对 exe 路径仍在 target 内才终止
			pids := make([]uint32, 0, len(procs))
			for _, p := range procs {
				pids = append(pids, p.PID)
			}
			_, kErr := install.TerminateVerifiedProcesses(pids, target)
			s.appendTaskLog(h.ID(), fmt.Sprintf("已按用户确认结束 %d 个经路径复核的进程", len(pids)))
			_ = kErr
			time.Sleep(300 * time.Millisecond)
			continue // 回到 staging 重建与再次检测循环
		case "retry":
			continue // 重新拿槽（Resume 已做）并重建 staging 后再次检测
		default:
			_ = install.CleanupManagedTemp(stgPath, parent, appID, install.TempStaging)
			finalErr = context.Canceled
			return
		}
	}

	// ---- 8–11. swap 不可取消临界区 ----
	h.SetStage(domain.StageSwap, "正在替换目录（此阶段不可取消）…")
	h.SetCanCancel(false)
	s.appendTaskLog(h.ID(), "进入目录交换临界区（不可取消）")

	mainExeForState := confirmed.MainExe
	launchOverride := appCopy.LaunchFile
	if directExe {
		launchOverride = directRelExe
	} else if launchOverride != "" {
		launchForCheck := strings.ReplaceAll(launchOverride, `\`, "/")
		if !fileExistsAt(filepath.Join(confirmed.StagingDir, filepath.FromSlash(launchForCheck))) {
			launchOverride = ""
		}
	}
	expectedExeForSwap := mainExeForState
	if launchOverride != "" {
		expectedExeForSwap = launchOverride
	}

	// 每次目录改名 / 落盘 journal 关键节点写入任务日志（同时镜像进 app-*.log 的交换轨迹）
	taskLogHook := func(msg string) func() error {
		return func() error {
			s.appendTaskLog(h.ID(), msg)
			return nil
		}
	}
	swapRes, swapErr := install.ExecuteInstallSwap(context.Background(), s.installEnv(), install.SwapRequest{
		AppID: appID, Kind: kind, TargetDir: target, StagingDir: confirmed.StagingDir,
		AppName: appCopy.Name, Repo: appCopy.Repo, TargetTag: selTag,
		ExpectedMainExe: expectedExeForSwap, LaunchFile: expectedExeForSwap,
		KeepBackup: settings.KeepBackup, OldInstall: oldIns,
		ManagedShortcuts: stInstallShortcuts(stData, appID),
		PureBaseline:     pureBaseline, CarriedFiles: carriedFinal,
		SkipHistory: true,
		Meta: install.NewInstallMeta{
			Tag: selTag, ReleaseID: selReleaseID, AssetID: selAsset.ID, AssetName: selAsset.Name,
			AssetUpdatedAt: selAsset.UpdatedAt, Digest: selAsset.Digest, Size: selAsset.Size,
		},
		Hooks: install.SwapHooks{
			BeforeStepA:       taskLogHook(fmt.Sprintf("swap 步骤A前：journal=prepared，准备改名 %s → %s", target, filepath.Join(parent, domain.ManagedTempDirName("backup", domain.AppID8(appID))))),
			AfterStepA:        taskLogHook("swap 步骤A后：旧目录已改名备份，journal=old_moved"),
			BeforeStepB:       taskLogHook(fmt.Sprintf("swap 步骤B前：journal 写入，准备改名 %s → %s", confirmed.StagingDir, target)),
			AfterStepB:        taskLogHook("swap 步骤B后：新版暂存已就位到安装目录，journal=new_placed"),
			BeforeStateCommit: taskLogHook("swap 步骤C/D前：主程序校验完成，即将原子写基线与 state.json"),
			AfterStateCommit:  taskLogHook("swap 状态提交后：基线与 state.json 已落盘，journal 标记 done"),
			BeforeCleanup:     taskLogHook("swap 收尾清理：清理临时中间目录"),
		},
	})
	h.SetCanCancel(true)

	if swapErr != nil {
		cleanupCtx(workRootToClean, target)
		// ExecuteInstallSwap 内部失败大多已自行恢复旧目录，保留 journal 的现场不要强清
		finalErr = swapErr
		return
	}

	// 同步快捷方式（开启的确保存在与目标正确，关闭的若在我们 managed 列表中则移回收站）
	targetExeAbs := ""
	if mainExeForState != "" {
		targetExeAbs = filepath.Join(swapRes.TargetDir, filepath.FromSlash(mainExeForState))
	}
	managedFinal, scWarns, _ := install.SyncShortcuts(appCopy, swapRes.Inst.ManagedShortcuts, targetExeAbs, install.ShortcutDirs{}, nil)
	for _, w := range scWarns {
		s.appendTaskLog(h.ID(), "快捷方式："+w)
	}
	if len(scWarns) > 0 {
		s.toast("warning", "快捷方式提示", strings.Join(scWarns, "；"))
	}
	insUpdated := swapRes.Inst
	insUpdated.ManagedShortcuts = managedFinal
	_ = s.st.PutInstall(appID, insUpdated)

	// 更新完成后重算 check_state 使列表立即显示“已是最新”，不再显示“有更新”
	chkNow := stData.Checks[appID]
	if chkNow.LatestTag != "" {
		if hasU, _ := domain.HasUpdate(insUpdated, chkNow); !hasU && chkNow.SelectedAsset != nil {
			chkNow.CheckState = domain.StUpToDate
			chkNow.CheckErrorCode = ""
		}
		_ = s.st.PutCheck(appID, chkNow)
	}

	// 清理下载目录与解包临时目录
	_ = install.CleanupManagedTemp(dlDir, parent, appID, install.TempDL)
	_ = extract.CleanupWorkDir(workRootToClean)
	if preRenamedBackup != "" {
		s.appendTaskLog(h.ID(), "原非空目录保留备份位于："+preRenamedBackup)
		s.toast("info", "原目录备份保留提示", "原安装目录已保留在 "+preRenamedBackup+"，确认无误后可自行清理")
	}
	s.appendTaskLog(h.ID(), fmt.Sprintf("安装成功：版本 %s，安装目录 %s", selTag, target))
	if s.flog != nil {
		s.flog.LogApp("INFO", fmt.Sprintf("任务成功 task=%s app=%s kind=%s tag=%s dir=%s 带回=%d个", h.ID(), appCopy.Name, kind, selTag, target, len(carriedFinal)))
	}
	finalErr = nil
}

func BuildPureBaselineSafely(dir, appID string, s *Service) (domain.Baseline, error) {
	b, err := install.BuildBaselineFromDir(dir, appID)
	if err != nil {
		return domain.Baseline{}, err
	}
	return b, nil
}

func (s *Service) persistAppRootRule(ctx context.Context, appID string, rule *domain.RootRule) {
	if rule == nil {
		return
	}
	// 用 Merge 按 id 合并方式只改该条目的 root_rule：把当前条目副本更新 root_rule 后用 EditedApps 合并
	for attempt := 0; attempt < 3; attempt++ {
		apps := s.cfg.Apps()
		var edited *domain.AppEntry
		for i := range apps {
			if apps[i].ID == appID {
				cp := apps[i]
				cp.RootRule = cloneRootRule(rule)
				cp.UpdatedAt = time.Now().Format(time.RFC3339)
				edited = &cp
				break
			}
		}
		if edited == nil {
			return // 条目已被外部移除则不写回
		}
		_, err := s.cfg.SaveApps(ctx, nil, s.cfg.AppsBaseHash(), config.SaveAppsOptions{
			Merge: true, EditedApps: []domain.AppEntry{*edited},
		})
		if err == nil {
			return
		}
		if domain.AsAppError(err, "", "").Code != domain.ErrConfigConflict {
			s.appendTaskLog(appID, "保存根目录规则提示："+err.Error())
			return
		}
	}
}

func restorePreRenamedDir(preRenamedBackup, target string) {
	if strings.TrimSpace(preRenamedBackup) == "" {
		return
	}
	if isDirExists(preRenamedBackup) && !pathStillExistsLocal(target) {
		_ = os.Rename(preRenamedBackup, target)
	}
}

func pathStillExistsLocal(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func stInstallShortcuts(stData domain.StateData, appID string) []string {
	if ins, ok := stData.Installs[appID]; ok {
		return append([]string(nil), ins.ManagedShortcuts...)
	}
	return nil
}

func dirSizeLocal(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if fi, ierr := d.Info(); ierr == nil && fi.Mode().IsRegular() {
			total += fi.Size()
		}
		return nil
	})
	return total
}

func envProcessFinderSafe(target string) ([]install.ProcessInfo, error) {
	return install.FindProcessesInDir(target)
}

func (s *Service) runRollbackWorker(h *install.TaskHandle, appID string) {
	start := time.Now()
	var finalErr error
	defer func() {
		h.Complete(finalErr)
		s.unregisterTaskHandle(h.ID())
		aName := appID
		if a, ok := s.AppByID(appID); ok {
			aName = a.Name
		}
		res := "ok"
		if finalErr != nil {
			if errors.Is(finalErr, context.Canceled) {
				res = "cancel"
			} else {
				res = "fail"
			}
		}
		// rollback 成功历史已由 install.ExecuteRollback 写过，这里只在失败/取消时补写避免重复
		if res != "ok" {
			msg := "已取消回滚"
			code := ""
			if finalErr != nil {
				ae := domain.AsAppError(finalErr, domain.ErrRenameFailed, "rollback")
				msg, code = ae.Message, ae.Code
			}
			_ = s.st.AddHistory(domain.HistoryEntry{
				AppID: appID, AppName: aName, Action: "rollback", Result: res, Message: msg,
				ErrorCode: code, DurationMS: time.Since(start).Milliseconds(),
				TaskLog: s.TaskLogTail(h.ID()), TaskID: h.ID(),
			})
		}
		if s.flog != nil {
			s.flog.LogApp(map[string]string{"ok": "INFO", "cancel": "WARN", "fail": "ERROR"}[res], fmt.Sprintf("回滚任务 task=%s app=%s result=%s", h.ID(), aName, res))
		}
		level := map[string]string{"ok": "success", "cancel": "info", "fail": "error"}[res]
		msg := "已回滚到上一版本（仅恢复安装目录文件）"
		if finalErr != nil {
			msg = domain.AsAppError(finalErr, domain.ErrRenameFailed, "rollback").Message
		}
		s.emit(ServiceEvent{Kind: EvTaskFinished, AppID: appID, TaskID: h.ID(), Level: level, Title: "回滚结果", Message: msg})
	}()

	if err := h.AcquireSlot(); err != nil {
		finalErr = err
		return
	}
	defer h.ReleaseSlot()
	h.SetStage("swap", "正在回滚目录与基线…")

	// 循环处理运行占用（回滚弹窗里也有运行检测需求：占用时进入等待会话让用户关闭或取消）
	for {
		a, ok := s.AppByID(appID)
		if !ok {
			finalErr = errors.New("条目不存在")
			return
		}
		res, err := install.ExecuteRollback(h.Context(), s.installEnv(), appID, a.Name, s.CurrentSettings().KeepBackup)
		if err == nil {
			s.appendTaskLog(h.ID(), fmt.Sprintf("已回滚到 %s（仅恢复安装目录文件）", res.ToTag))
			finalErr = nil
			return
		}
		var rae *install.RunningAppsError
		if errors.As(err, &rae) && taskCanContinue(h.Context()) {
			h.SetCanCancel(true)
			h.ReleaseSlot()
			ws := &WaitSession{
				AppID: appID, TaskID: h.ID(), Kind: SessionKindProcess, Processes: rae.Processes,
				Message: "回滚前需要先关闭正在运行的软件。关闭后点「重新检测并继续」。",
			}
			dec, werr := s.waitForUserDecision(h.Context(), h, ws)
			if werr != nil {
				finalErr = werr
				return
			}
			if dec.Action == "kill" {
				pids := make([]uint32, 0, len(rae.Processes))
				for _, p := range rae.Processes {
					pids = append(pids, p.PID)
				}
				insD, _ := s.st.Get()
				targetDir := insD.Installs[appID].InstalledDir
				_, _ = install.TerminateVerifiedProcesses(pids, targetDir)
				time.Sleep(300 * time.Millisecond)
			}
			continue
		}
		finalErr = err
		return
	}
}

func taskCanContinue(ctx context.Context) bool { return ctx.Err() == nil }

func (s *Service) runUninstallWorker(h *install.TaskHandle, appID string) {
	var finalErr error
	s.appendTaskLog(h.ID(), "创建卸载任务：条目 ID="+appID)
	defer func() {
		if s.flog != nil {
			lvl := "INFO"
			if finalErr != nil {
				lvl = map[bool]string{true: "WARN", false: "ERROR"}[errors.Is(finalErr, context.Canceled)]
			}
			s.flog.LogApp(lvl, fmt.Sprintf("卸载任务结束 task=%s app=%s err=%v", h.ID(), appID, finalErr))
		}
		h.Complete(finalErr)
		s.unregisterTaskHandle(h.ID())
		if finalErr != nil {
			if errors.Is(finalErr, context.Canceled) {
				s.emit(ServiceEvent{Kind: EvTaskFinished, AppID: appID, TaskID: h.ID(), Level: "info", Title: "已取消卸载", Message: "已取消卸载，本地文件与列表条目保持不变"})
				return
			}
			msg := domain.AsAppError(finalErr, domain.ErrUninstallPartial, "uninstall").Message
			s.emit(ServiceEvent{Kind: EvTaskFinished, AppID: appID, TaskID: h.ID(), Level: "warning", Title: "卸载未完成", Message: msg})
		} else {
			s.emit(ServiceEvent{Kind: EvTaskFinished, AppID: appID, TaskID: h.ID(), Level: "success", Title: "卸载完成", Message: "已卸载并移除条目"})
		}
	}()

	if err := h.AcquireSlot(); err != nil {
		finalErr = err
		return
	}
	h.SetStage("uninstall", "正在将安装目录与备份移入回收站…")

	for {
		a, ok := s.AppByID(appID)
		if !ok {
			finalErr = nil // 条目已不在列表中视为已完成
			return
		}
		res, err := install.UninstallRecycle(h.Context(), s.installEnv(), a, s.cfg.Apps())
		if err == nil {
			s.appendTaskLog(h.ID(), "已移入回收站："+strings.Join(res.RemovedPaths, "；"))
			finalErr = nil
			return
		}
		if domain.AsAppError(err, "", "").Code == domain.ErrUninstallCancelled {
			finalErr = context.Canceled // 用户在原生框点“否”视作取消，不报红错
			return
		}
		var rae *install.RunningAppsError
		if errors.As(err, &rae) {
			// 有运行进程：进入等待会话让用户处理（不默认强杀）
			h.ReleaseSlot()
			ws := &WaitSession{
				AppID: appID, TaskID: h.ID(), Kind: SessionKindProcess, Processes: rae.Processes,
				Message: "软件正在运行，请先关闭后再卸载（也可在二次确认后结束列出的进程）。",
			}
			dec, werr := s.waitForUserDecision(h.Context(), h, ws)
			if werr != nil {
				finalErr = werr
				return
			}
			if dec.Action == "kill" {
				pids := make([]uint32, 0, len(rae.Processes))
				for _, p := range rae.Processes {
					pids = append(pids, p.PID)
				}
				stData, _ := s.st.Get()
				_, _ = install.TerminateVerifiedProcesses(pids, stData.Installs[appID].InstalledDir)
				time.Sleep(300 * time.Millisecond)
			}
			continue
		}
		finalErr = err
		return
	}
}
