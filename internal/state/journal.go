package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/qingyu910/ghstash/internal/filex"
)

// 事务步骤常量（§10.6.2 规定顺序：prepared → old_moved → new_placed → done）
const (
	TxStepPrepared  = "prepared"
	TxStepOldMoved  = "old_moved"
	TxStepNewPlaced = "new_placed"
	TxStepDone      = "done"
)

// TxJournal 是 data\state\tx-<id8>.json 的事务日志结构（§10.6.2）。
type TxJournal struct {
	Version            int    `json:"version"`
	AppID              string `json:"app_id"`
	Kind               string `json:"kind"` // install | update | reinstall | rollback
	Target             string `json:"target"`
	Staging            string `json:"staging"`
	Backup             string `json:"backup"`
	PrevBackupToPurge  string `json:"prev_backup_to_purge,omitempty"`
	KeepBackup         bool   `json:"keep_backup"`
	HadPreviousInstall bool   `json:"had_previous_install"`
	TargetTag          string `json:"target_tag,omitempty"` // §10.6.4 用于判断崩在写 state.json 前后
	Step               string `json:"step"`
	RollbackFailed     bool   `json:"rollback_failed,omitempty"`
	UpdatedAt          string `json:"updated_at,omitempty"`
}

var id8Re = regexp.MustCompile(`^[a-zA-Z0-9]{4,16}$`)

func (s *Store) journalPath(id8 string) (string, error) {
	if !id8Re.MatchString(id8) {
		return "", fmt.Errorf("非法的 id8: %q", id8)
	}
	return filepath.Join(s.stateDir, "tx-"+strings.ToLower(id8)+".json"), nil
}

// SaveJournal 原子写入事务 journal（每次目录改名前落盘）。
func (s *Store) SaveJournal(j TxJournal) error {
	if j.Version == 0 {
		j.Version = 1
	}
	if strings.TrimSpace(j.AppID) == "" || strings.TrimSpace(j.Target) == "" {
		return errors.New("TxJournal 缺少 app_id 或 target")
	}
	if j.UpdatedAt == "" {
		j.UpdatedAt = time.Now().Format(time.RFC3339)
	}
	p, err := s.journalPath(appID8Short(j.AppID))
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	return filex.AtomicWriteFile(p, append(b, '\n'), false)
}

// LoadJournal 读取指定 appID（或短哈希）对应的 journal。
func (s *Store) LoadJournal(appID string) (TxJournal, error) {
	var out TxJournal
	p, err := s.journalPath(appID8Short(appID))
	if err != nil {
		return out, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return out, ErrNotFound
		}
		return out, err
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return out, err
	}
	return out, nil
}

// DeleteJournal 删除指定 appID 对应的 journal 文件。
func (s *Store) DeleteJournal(appID string) error {
	p, err := s.journalPath(appID8Short(appID))
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ListJournals 扫描 data\state\tx-*.json，返回（可解析的 journal 列表, 损坏无法解析的 journal 文件路径列表）。
// 损坏文件由上层 M3 恢复逻辑挂横幅提示用户，绝不自动删除或移动相关目录（§10.6.4）。
func (s *Store) ListJournals() (valid []TxJournal, corruptPaths []string, err error) {
	matches, err := filepath.Glob(filepath.Join(s.stateDir, "tx-*.json"))
	if err != nil {
		return nil, nil, err
	}
	for _, p := range matches {
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			corruptPaths = append(corruptPaths, p)
			continue
		}
		var j TxJournal
		if uerr := json.Unmarshal(b, &j); uerr != nil || j.Version != 1 || j.AppID == "" || j.Target == "" {
			corruptPaths = append(corruptPaths, p)
			continue
		}
		valid = append(valid, j)
	}
	return valid, corruptPaths, nil
}

// appID8Short 与 domain.AppID8 同规则的小写 8 位十六进制短标识（state 不反向依赖其他包，保持精简）。
func appID8Short(id string) string {
	s := strings.ToLower(strings.ReplaceAll(id, "-", ""))
	allHex := s != ""
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			allHex = false
			break
		}
	}
	if allHex && len(s) >= 8 {
		return s[:8]
	}
	var h uint32 = 0x811c9dc5
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 0x01000193
	}
	return fmt.Sprintf("%08x", h)
}
