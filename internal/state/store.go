// Package state 负责 data\state\state.json（安装事实、检查缓存、UI 偏好、历史记录）、
// Release 列表与正文缓存、纯净基线清单以及事务 Journal 的原子持久化。
// 绝不 import ui；绝不修改或删除 data\apps.json（§4.3 硬底线）。
package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/filex"
	"github.com/qingyu910/ghstash/internal/github"
)

// ErrNotFound 表示状态或缓存条目不存在。
var ErrNotFound = errors.New("state: 记录不存在")

// MaxHistoryEntries 历史记录持久化上限（§11.1 / §4.3）。
const MaxHistoryEntries = 200

const maxHistoryMessageChars = 4000

// Store 是 state 目录下所有机器状态文件的线程安全存储。
type Store struct {
	mu       sync.Mutex
	dataDir  string
	stateDir string

	statePath    string
	baselinesDir string
	releasesDir  string
	notesDir     string

	loaded       bool
	state        domain.StateData
	recoverNotes []string // 启动恢复提示（供 UI 顶部横幅展示）
}

// NewStore 打开（或创建）<dataDir>\state 目录并执行真实写权限预检。
func NewStore(dataDir string) (*Store, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return nil, errors.New("dataDir 不能为空")
	}
	stateDir := filepath.Join(dataDir, "state")
	s := &Store{
		dataDir:      dataDir,
		stateDir:     stateDir,
		statePath:    filepath.Join(stateDir, "state.json"),
		baselinesDir: filepath.Join(stateDir, "baselines"),
		releasesDir:  filepath.Join(stateDir, "releases"),
		notesDir:     filepath.Join(stateDir, "release-notes"),
	}
	for _, d := range []string{s.stateDir, s.baselinesDir, s.releasesDir, s.notesDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, fmt.Errorf("创建状态目录 %s 失败：%w", d, err)
		}
	}
	if err := filex.TestDirWritable(s.stateDir); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) StateDir() string      { return s.stateDir }
func (s *Store) StateJSONPath() string { return s.statePath }

// DefaultState 返回符合 §4.3 / §11.1 默认值的全新状态对象（main_view_mode = "list"）。
func DefaultState() domain.StateData {
	return domain.StateData{
		SchemaVersion: domain.SchemaVersion,
		UI: domain.UIState{
			MainViewMode: "list",
			WindowWidth:  1120,
			WindowHeight: 720,
			Theme:        "dark",
		},
		Installs: map[string]domain.InstallState{},
		Checks:   map[string]domain.CheckState{},
		History:  []domain.HistoryEntry{},
	}
}

// Load 加载 state.json 并返回深拷贝快照。
// 若 state.json 损坏：先备份改名为 state.corrupt-<时间戳>.json，尝试从 state.json.bak 恢复；
// 若 .bak 也不可用则重置为默认状态（绝不触碰 apps.json 或任何已安装目录），并记录恢复提示。
func (s *Store) Load() (domain.StateData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return domain.StateData{}, err
	}
	return cloneState(s.state), nil
}

func (s *Store) loadLocked() error {
	if s.loaded {
		return nil
	}
	data, err := os.ReadFile(s.statePath)
	if err != nil {
		if os.IsNotExist(err) {
			s.state = DefaultState()
			s.loaded = true
			// 首次创建落盘一份默认 state.json，方便用户查看结构
			b, mErr := marshalState(s.state)
			if mErr == nil {
				_ = filex.AtomicWriteFile(s.statePath, b, false)
			}
			return nil
		}
		return err
	}

	st, parseErr := parseStateBytes(data)
	if parseErr == nil {
		s.state = st
		s.loaded = true
		return nil
	}

	// 若是更高 schema_version：拒绝覆盖更新的文件，不把它当“损坏”改名（§4.1 同类保护）
	var schemaOnly struct {
		SchemaVersion int `json:"schema_version"`
	}
	if json.Unmarshal(data, &schemaOnly) == nil && schemaOnly.SchemaVersion > domain.SchemaVersion {
		s.state = DefaultState()
		s.loaded = true
		s.recoverNotes = append(s.recoverNotes, fmt.Sprintf("state.json 由更新版本生成（schema_version=%d），已保留原文件不覆盖，本次以内存默认状态运行", schemaOnly.SchemaVersion))
		return nil
	}

	// state.json 已损坏：改名保留现场 state.corrupt-<时间戳>.json
	now := time.Now()
	corruptName := fmt.Sprintf("state.corrupt-%s.json", now.Format("20060102-150405"))
	corruptPath := filepath.Join(s.stateDir, corruptName)
	for i := 1; ; i++ {
		if _, err := os.Stat(corruptPath); os.IsNotExist(err) {
			break
		}
		corruptPath = filepath.Join(s.stateDir, fmt.Sprintf("state.corrupt-%s-%d.json", now.Format("20060102-150405"), i))
	}
	if err := os.Rename(s.statePath, corruptPath); err != nil {
		return fmt.Errorf("备份损坏的 state.json 失败：%w（原始解析错误：%v）", err, parseErr)
	}
	s.recoverNotes = append(s.recoverNotes, fmt.Sprintf(
		"运行状态缓存 state.json 已损坏（已备份为 state\\%s）。软件条目 apps.json 与已安装文件不受影响。", corruptName))

	// 尝试从 .bak 恢复上一次有效状态
	if bakData, berr := os.ReadFile(s.statePath + ".bak"); berr == nil {
		if bakState, berr2 := parseStateBytes(bakData); berr2 == nil {
			s.state = bakState
			s.loaded = true
			s.recoverNotes = append(s.recoverNotes, "已自动从 state.json.bak 恢复上次正常状态。")
			b, mErr := marshalState(s.state)
			if mErr == nil {
				_ = filex.AtomicWriteFile(s.statePath, b, false)
			}
			return nil
		}
	}

	// .bak 也不可用：重置为全新默认状态，保留 corrupt 备份供人工查看
	s.state = DefaultState()
	s.loaded = true
	b, mErr := marshalState(s.state)
	if mErr != nil {
		return mErr
	}
	if err := filex.AtomicWriteFile(s.statePath, b, false); err != nil {
		return fmt.Errorf("重置默认 state.json 失败：%w", err)
	}
	return nil
}

// RecoveryNotes 返回启动时状态恢复产生的提示文本（只读副本）。
func (s *Store) RecoveryNotes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.recoverNotes...)
}

// Get 返回当前状态深拷贝。
func (s *Store) Get() (domain.StateData, error) { return s.Load() }

// Save 全量原子写入状态（自动规范化、截断 history 最近 200 条、生成 .bak）。
func (s *Store) Save(st domain.StateData) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st = normalizeState(st)
	b, err := marshalState(st)
	if err != nil {
		return err
	}
	// 写前自检
	if _, err := parseStateBytes(b); err != nil {
		return err
	}
	if err := filex.AtomicWriteFile(s.statePath, b, true); err != nil {
		return err
	}
	s.state = st
	s.loaded = true
	return nil
}

func (s *Store) mutate(fn func(*domain.StateData)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return err
	}
	st := cloneState(s.state)
	fn(&st)
	st = normalizeState(st)
	b, err := marshalState(st)
	if err != nil {
		return err
	}
	if err := filex.AtomicWriteFile(s.statePath, b, true); err != nil {
		return err
	}
	s.state = st
	return nil
}

func (s *Store) SetUI(ui domain.UIState) error {
	return s.mutate(func(st *domain.StateData) { st.UI = ui })
}

func (s *Store) PutInstall(appID string, ins domain.InstallState) error {
	if strings.TrimSpace(appID) == "" {
		return errors.New("appID 不能为空")
	}
	return s.mutate(func(st *domain.StateData) {
		if st.Installs == nil {
			st.Installs = map[string]domain.InstallState{}
		}
		st.Installs[appID] = ins
	})
}

func (s *Store) RemoveInstall(appID string) error {
	return s.mutate(func(st *domain.StateData) { delete(st.Installs, appID) })
}

func (s *Store) PutCheck(appID string, ck domain.CheckState) error {
	if strings.TrimSpace(appID) == "" {
		return errors.New("appID 不能为空")
	}
	return s.mutate(func(st *domain.StateData) {
		if st.Checks == nil {
			st.Checks = map[string]domain.CheckState{}
		}
		st.Checks[appID] = ck
	})
}

func (s *Store) RemoveCheck(appID string) error {
	return s.mutate(func(st *domain.StateData) { delete(st.Checks, appID) })
}

// AddHistory 追加一条历史记录（补齐 ID / 时间，限制 Message 长度，持久化最近 200 条）。
func (s *Store) AddHistory(h domain.HistoryEntry) error {
	if h.ID == "" {
		h.ID = domain.NewUUIDv4()
	}
	if h.Time == "" {
		h.Time = time.Now().Format(time.RFC3339)
	}
	if len([]rune(h.Message)) > maxHistoryMessageChars {
		r := []rune(h.Message)
		h.Message = string(r[:maxHistoryMessageChars]) + "…"
	}
	return s.mutate(func(st *domain.StateData) {
		st.History = append(st.History, h)
	})
}

// RecentHistory 返回最近 N 条历史（N<=0 取全部 200 条），按时间倒序（最新在前），可选按 result（ok/fail/cancel）过滤。
func (s *Store) RecentHistory(limit int, resultFilter string) ([]domain.HistoryEntry, error) {
	st, err := s.Load()
	if err != nil {
		return nil, err
	}
	out := make([]domain.HistoryEntry, 0, len(st.History))
	for i := len(st.History) - 1; i >= 0; i-- {
		h := st.History[i]
		if resultFilter != "" && resultFilter != "all" && h.Result != resultFilter {
			continue
		}
		out = append(out, h)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// RemoveAppData 删除某条目相关的机器状态与缓存（remove_entry / 卸载仅移除条目场景）：
// 只删 state.json 中对应 map 键及 releases / release-notes / baselines 下属于该 id 的文件，
// 绝不删除已安装目录或 apps.json。
func (s *Store) RemoveAppData(appID string) error {
	if _, err := safeSegment(appID); err != nil {
		return err
	}
	err := s.mutate(func(st *domain.StateData) {
		delete(st.Installs, appID)
		delete(st.Checks, appID)
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range []string{
		s.releaseListPath(appID),
		s.releaseBodyPath(appID),
		s.baselinePath(appID),
		s.backupBaselinePath(appID),
	} {
		if e := os.Remove(p); e != nil && !os.IsNotExist(e) {
			return fmt.Errorf("删除缓存文件 %s 失败：%w", p, e)
		}
	}
	return nil
}

// ---- Release 列表与正文缓存（§4.3 / §6.3 ETag 304 复用） ----

// SaveReleaseList 缓存 ListReleases 返回的 Release 列表（供下次 If-None-Match 304 时复用）。
func (s *Store) SaveReleaseList(appID string, rels []github.Release) error {
	if _, err := safeSegment(appID); err != nil {
		return err
	}
	if rels == nil {
		rels = []github.Release{}
	}
	b, err := json.Marshal(rels)
	if err != nil {
		return err
	}
	return filex.AtomicWriteFile(s.releaseListPath(appID), b, false)
}

// LoadReleaseList 读取缓存的 Release 列表；无缓存返回 ErrNotFound（上层据此决定是否可带 If-None-Match）。
func (s *Store) LoadReleaseList(appID string) ([]github.Release, error) {
	if _, err := safeSegment(appID); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(s.releaseListPath(appID))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var rels []github.Release
	if err := json.Unmarshal(b, &rels); err != nil {
		return nil, fmt.Errorf("Release 列表缓存损坏: %w", err)
	}
	return rels, nil
}

// SaveReleaseBody 把 Release body 写入 release-notes/<appid>.md，返回相对路径（正斜杠）与字节长度。
func (s *Store) SaveReleaseBody(appID, body string) (relPath string, n int, err error) {
	if _, err := safeSegment(appID); err != nil {
		return "", 0, err
	}
	if err := filex.AtomicWriteFile(s.releaseBodyPath(appID), []byte(body), false); err != nil {
		return "", 0, err
	}
	return "release-notes/" + appID + ".md", len(body), nil
}

// LoadReleaseBody 读取缓存的 Release 说明正文（relPath 非空时优先按 state.json 记录的相对路径读取并做白名单校验）。
func (s *Store) LoadReleaseBody(appID, relPath string) (string, error) {
	full := s.releaseBodyPath(appID)
	if strings.TrimSpace(relPath) != "" {
		cand, err := s.resolveStateSubPath(relPath)
		if err != nil {
			return "", err
		}
		// 限制必须位于 release-notes 子目录内且扩展名为 .md
		if !strings.HasPrefix(strings.ToLower(filepath.Dir(cand)), strings.ToLower(s.notesDir)) || !strings.HasSuffix(strings.ToLower(cand), ".md") {
			return "", errors.New("Release 正文缓存路径非法")
		}
		full = cand
	}
	b, err := os.ReadFile(full)
	if err != nil {
		if os.IsNotExist(err) {
			return "", ErrNotFound
		}
		return "", err
	}
	return string(b), nil
}

// ---- 基线清单（§10.4 / §10.7） ----

func (s *Store) baselinePath(appID string) string {
	return filepath.Join(s.baselinesDir, appID+".json")
}

func (s *Store) backupBaselinePath(appID string) string {
	return filepath.Join(s.baselinesDir, appID+".backup.json")
}

func normalizeBaseline(appID string, b domain.Baseline) (domain.Baseline, error) {
	for _, f := range b.Files {
		p := filepath.ToSlash(f.P)
		if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, ":") {
			return domain.Baseline{}, fmt.Errorf("基线包含非法路径: %q", f.P)
		}
		clean := filepath.ToSlash(filepath.Clean(p))
		if clean == ".." || strings.HasPrefix(clean, "../") {
			return domain.Baseline{}, fmt.Errorf("基线路径逃逸: %q", f.P)
		}
	}
	b.SchemaVersion = domain.SchemaVersion
	b.AppID = appID
	if b.CreatedAt == "" {
		b.CreatedAt = time.Now().Format(time.RFC3339)
	}
	if b.Files == nil {
		b.Files = []domain.BaselineFileInfo{}
	}
	return b, nil
}

// SaveBaseline 原子写入纯净基线 baselines/<appid>.json（写前强制归属当前 appID 并校验路径无逃逸）。
func (s *Store) SaveBaseline(appID string, b domain.Baseline) error {
	if _, err := safeSegment(appID); err != nil {
		return err
	}
	nb, err := normalizeBaseline(appID, b)
	if err != nil {
		return err
	}
	data, err := json.Marshal(nb)
	if err != nil {
		return err
	}
	return filex.AtomicWriteFile(s.baselinePath(appID), data, false)
}

// LoadBaseline 读取并校验归属当前 appID 的纯净基线；不存在返回 ErrNotFound，归属不符或损坏返回错误。
func (s *Store) LoadBaseline(appID string) (*domain.Baseline, error) {
	if _, err := safeSegment(appID); err != nil {
		return nil, err
	}
	return loadBaselineFile(s.baselinePath(appID), appID)
}

// SaveBackupBaseline 保存与隐藏备份目录配对的基线快照 baselines/<appid>.backup.json（回滚成对交换用）。
func (s *Store) SaveBackupBaseline(appID string, b domain.Baseline) error {
	if _, err := safeSegment(appID); err != nil {
		return err
	}
	nb, err := normalizeBaseline(appID, b)
	if err != nil {
		return err
	}
	data, err := json.Marshal(nb)
	if err != nil {
		return err
	}
	return filex.AtomicWriteFile(s.backupBaselinePath(appID), data, false)
}

// LoadBackupBaseline 读取配对备份基线。
func (s *Store) LoadBackupBaseline(appID string) (*domain.Baseline, error) {
	if _, err := safeSegment(appID); err != nil {
		return nil, err
	}
	return loadBaselineFile(s.backupBaselinePath(appID), appID)
}

// SwapRollbackBaselines 在手动回滚时交换当前基线与备份基线（§10.4：保证回滚后基线对应当前回滚版本，不污染下次带回判断）。
// 返回交换后的新当前基线。若任一文件不存在或失败，尽量不破坏现有文件。
func (s *Store) SwapRollbackBaselines(appID string) (*domain.Baseline, error) {
	if _, err := safeSegment(appID); err != nil {
		return nil, err
	}
	cur, err := s.LoadBaseline(appID)
	if err != nil {
		return nil, err
	}
	bak, err := s.LoadBackupBaseline(appID)
	if err != nil {
		return nil, err
	}
	if err := s.SaveBaseline(appID, *bak); err != nil {
		return nil, err
	}
	if err := s.SaveBackupBaseline(appID, *cur); err != nil {
		// 补偿恢复原当前基线
		_ = s.SaveBaseline(appID, *cur)
		return nil, err
	}
	return s.LoadBaseline(appID)
}

func loadBaselineFile(path, appID string) (*domain.Baseline, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var b domain.Baseline
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("基线文件损坏 (%s): %w", filepath.Base(path), err)
	}
	if b.AppID != appID {
		return nil, fmt.Errorf("基线归属不符：文件内 app_id=%s，期望 %s", b.AppID, appID)
	}
	nb, err := normalizeBaseline(appID, b)
	if err != nil {
		return nil, err
	}
	return &nb, nil
}

// ---- 内部工具 ----

func (s *Store) releaseListPath(appID string) string {
	return filepath.Join(s.releasesDir, appID+".json")
}
func (s *Store) releaseBodyPath(appID string) string {
	return filepath.Join(s.notesDir, appID+".md")
}

func (s *Store) resolveStateSubPath(rel string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(rel))
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("相对路径非法逃逸")
	}
	full := filepath.Clean(filepath.Join(s.stateDir, clean))
	if !domain.IsPathWithinOrEqual(full, s.stateDir) || strings.EqualFold(full, s.stateDir) {
		return "", errors.New("路径不在 state 目录内")
	}
	return full, nil
}

func safeSegment(id string) (string, error) {
	s := strings.TrimSpace(id)
	if s == "" || s == "." || s == ".." || strings.ContainsAny(s, `\/:*?"<>|`+"\x00") {
		return "", fmt.Errorf("非法的条目 ID（不可作为文件名）: %q", id)
	}
	return s, nil
}

func normalizeState(st domain.StateData) domain.StateData {
	st.SchemaVersion = domain.SchemaVersion
	if st.UI.MainViewMode == "" {
		st.UI.MainViewMode = "list"
	}
	if st.UI.WindowWidth <= 0 {
		st.UI.WindowWidth = 1120
	}
	if st.UI.WindowHeight <= 0 {
		st.UI.WindowHeight = 720
	}
	if st.UI.Theme == "" {
		st.UI.Theme = "dark"
	}
	if st.Installs == nil {
		st.Installs = map[string]domain.InstallState{}
	}
	if st.Checks == nil {
		st.Checks = map[string]domain.CheckState{}
	}
	if st.History == nil {
		st.History = []domain.HistoryEntry{}
	}
	if len(st.History) > MaxHistoryEntries {
		st.History = append([]domain.HistoryEntry(nil), st.History[len(st.History)-MaxHistoryEntries:]...)
	}
	return st
}

func parseStateBytes(b []byte) (domain.StateData, error) {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return domain.StateData{}, errors.New("state.json 不是有效的 JSON 对象")
	}
	var st domain.StateData
	if err := json.Unmarshal(trimmed, &st); err != nil {
		return domain.StateData{}, err
	}
	return normalizeState(st), nil
}

func marshalState(st domain.StateData) ([]byte, error) {
	st = normalizeState(st)
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func cloneState(st domain.StateData) domain.StateData {
	b, err := json.Marshal(st)
	if err != nil {
		return normalizeState(st)
	}
	var out domain.StateData
	if err := json.Unmarshal(b, &out); err != nil {
		return normalizeState(st)
	}
	return normalizeState(out)
}
