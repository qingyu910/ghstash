package app

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/qingyu910/ghstash/internal/netx"
)

// 本文件实现 DEVELOPMENT.md §12.3 定义的双日志落盘规范：
//   - 应用运行日志：data\state\logs\app-YYYY-MM-DD.log（INFO/WARN/ERROR，按天切换）
//   - 单任务日志：  data\state\logs\task-<taskid>.log（任务阶段、外部解包器参数、输出尾部、带回与目录改名步骤）
// 纪律：
//   - 绝不启动常驻后台 goroutine 或 time.Ticker（保证 Shutdown 后 goroutine 数严格回落，不破坏 M5 稳定性收敛）；
//   - 短开短关（每次追加写完立即 Close 句柄），不长期独占文件，杀毒扫描、记事本打开或调用方直接清理临时目录均不受阻；
//   - 写前统一脱敏（当前 Token / 代理密码 + URL userinfo + 签名 query + Authorization），含时间戳前缀整行 ≤ 2 KB；
//   - 清理按 mtime 超 log_retention_days 的旧 app-*.log / task-*.log 执行，绝不删除当前活跃任务（未调用 CloseTaskLog）的日志；
//   - 日志写入失败静默降级（绝不因磁盘满或权限问题影响安装主流程）。

const maxLogLineBytes = 2048 // §12.3 单行长度上限 2 KB

var unsafeTaskFileRe = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// fileLogger 线程安全的同步落盘日志器（短开短关模式，零常驻句柄）。
type fileLogger struct {
	mu           sync.Mutex
	dir          string
	retentionDay int
	nowFn        func() time.Time

	red *netx.Redactor

	// activeTasks 记录当前正在写入的任务 taskID：这些任务对应的 task-*.log 绝不参与超期清理
	activeTasks map[string]bool

	lastClean time.Time
	closed    bool
}

func newFileLogger(dir string, retentionDays int) *fileLogger {
	if retentionDays < 1 {
		retentionDays = 30
	}
	return &fileLogger{
		dir:          filepath.Clean(dir),
		retentionDay: retentionDays,
		nowFn:        time.Now,
		red:          netx.NewRedactor("", ""),
		activeTasks:  make(map[string]bool),
	}
}

// setSecrets 热更新脱敏器中的 Token 与代理密码（长度 <8 的 Token 不替换规则由 netx.Redactor 保证）。
func (l *fileLogger) setSecrets(token, proxyPassword string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.red = netx.NewRedactor(token, proxyPassword)
}

func (l *fileLogger) setRetentionDays(days int) {
	if days < 1 {
		return
	}
	l.mu.Lock()
	l.retentionDay = days
	l.mu.Unlock()
}

// sanitizeLogLine 压平换行/控制字符、脱敏、限长（保留 UTF-8 完整字符边界）。
func sanitizeLogLine(raw string, red *netx.Redactor, maxBodyBytes int) string {
	if maxBodyBytes <= 8 {
		maxBodyBytes = maxLogLineBytes
	}
	s := red.Redact(raw)
	s = strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\n', '\t':
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > maxBodyBytes {
		cut := maxBodyBytes - 3 // 预留省略号 3 字节
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "..."
	}
	return s
}

// LogApp 写一行应用运行日志到 app-YYYY-MM-DD.log（level: INFO / WARN / ERROR）。
func (l *fileLogger) LogApp(level, msg string) {
	now := l.nowFn()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	prefix := now.Format("2006-01-02 15:04:05.000") + " [" + strings.ToUpper(level) + "] "
	line := sanitizeLogLine(msg, l.red, maxLogLineBytes-len(prefix))
	l.appendLineLocked("app-"+now.Format("2006-01-02")+".log", prefix+line+"\n")
}

func safeTaskLogName(taskID string) string {
	clean := unsafeTaskFileRe.ReplaceAllString(taskID, "_")
	if clean == "" {
		return ""
	}
	return "task-" + clean + ".log"
}

// LogTask 写一行到单任务日志 task-<taskid>.log（首次写入自动登记为活跃任务）。
func (l *fileLogger) LogTask(taskID, line string) {
	name := safeTaskLogName(taskID)
	if name == "" || strings.TrimSpace(line) == "" {
		return
	}
	now := l.nowFn()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	prefix := now.Format("2006-01-02 15:04:05") + "  "
	clean := sanitizeLogLine(line, l.red, maxLogLineBytes-len(prefix))
	l.activeTasks[taskID] = true
	l.appendLineLocked(name, prefix+clean+"\n")
}

func (l *fileLogger) appendLineLocked(fileName, content string) {
	// 每次写入短开短关，Windows 下删除/改名/外部清理均不会被未释放句柄阻塞（少量瞬态重试抵御 Defender 扫描锁）
	p := filepath.Join(l.dir, fileName)
	var f *os.File
	var err error
	for i := 0; i < 3; i++ {
		if err = os.MkdirAll(l.dir, 0o755); err == nil {
			f, err = os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		}
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || f == nil {
		return
	}
	_, _ = f.WriteString(content)
	_ = f.Close()
}

// CloseTaskLog 任务完全结束后取消活跃登记，之后该 taskID 对应的旧日志可参与保留天数清理。
func (l *fileLogger) CloseTaskLog(taskID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.activeTasks, taskID)
}

// CleanExpired 强制立即删除 mtime 早于 retentionDays 的 app-*.log / task-*.log（跳过活跃任务日志）。
// 供用户显式修改日志保留天数保存、或单元测试立即调用。
func (l *fileLogger) CleanExpired() int {
	return l.cleanExpired(true)
}

// maybeCleanExpired 带 30 分钟节流窗口的自动清理（用于启动等非显式时机，避免频繁扫描磁盘）。
func (l *fileLogger) maybeCleanExpired() int {
	return l.cleanExpired(false)
}

func (l *fileLogger) cleanExpired(force bool) int {
	now := l.nowFn()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return 0
	}
	if !force && !l.lastClean.IsZero() && now.Sub(l.lastClean) < 30*time.Minute {
		return 0
	}
	l.lastClean = now
	days := l.retentionDay
	if days < 1 {
		days = 30
	}
	cutoff := now.AddDate(0, 0, -days)
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		isApp := strings.HasPrefix(name, "app-") && strings.HasSuffix(name, ".log")
		isTask := strings.HasPrefix(name, "task-") && strings.HasSuffix(name, ".log")
		if !isApp && !isTask {
			continue
		}
		if isTask {
			busy := false
			for tid := range l.activeTasks {
				if safeTaskLogName(tid) == name {
					busy = true
					break
				}
			}
			if busy {
				continue
			}
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			full := filepath.Join(l.dir, name)
			if err := os.Remove(full); err != nil {
				time.Sleep(20 * time.Millisecond)
				err = os.Remove(full)
			}
			if err == nil {
				removed++
			}
		}
	}
	return removed
}

// Close 标记日志器关闭（Shutdown 时调用；关闭后再调用 Log* 静默忽略）。采用短开短关，无常驻句柄需要释放。
func (l *fileLogger) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	l.activeTasks = make(map[string]bool)
}
