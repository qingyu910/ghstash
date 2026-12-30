package app

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/qingyu910/ghstash/internal/config"
	"github.com/qingyu910/ghstash/internal/domain"
	"github.com/qingyu910/ghstash/internal/netx"
	"github.com/qingyu910/ghstash/internal/secrets"
)

// SettingsForm 是设置页表单的可编辑副本（只在窗口线程读写；密码与 Token 输入框不回填明文）。
type SettingsForm struct {
	DefaultInstallRoot   string
	MaxParallelInstalls  int
	AutoCheckOnLaunch    bool
	IncludePrerelease    bool
	PackagePreference    string
	AutoCarryUserChanges bool
	KeepBackup           bool
	ExtraExcludeText     string // 逗号分隔多条规则，单条内部 | 为 OR
	ProxyMode            string
	ProxyURL             string
	ProxyPasswordInput   string // 独立代理密码输入框（保存成功后清空；不回显明文）
	TokenInput           string // GitHub Token 输入框（保存成功后清空；不回显明文）
	SevenZip             string
	Innounp              string
	Dark                 string
	LogRetentionDays     int

	BaseHash string          // 进入设置页时磁盘 config.toml 的 SHA-256
	RawBase  domain.Settings // 进入设置页时的原始磁盘设置（用于 Merge 时只写用户改动字段）
}

// SettingsSaveOptions 保存设置选项。
type SettingsSaveOptions struct {
	Merge bool // true：基于最新磁盘文本只写相对 RawBase 用户改过的字段（合并外部修改）
}

// LoadSettingsForm 构造当前设置表单副本（密码与 Token 明文绝不回填）。
func (s *Service) LoadSettingsForm() SettingsForm {
	raw := s.cfg.RawSettings()
	settings := s.cfg.Settings()
	return SettingsForm{
		DefaultInstallRoot:   raw.DefaultInstallRoot, // 表单展示保留用户原写的 %ENV% 形式（未改则不重写）
		MaxParallelInstalls:  settings.MaxParallelInstalls,
		AutoCheckOnLaunch:    settings.AutoCheckOnLaunch,
		IncludePrerelease:    settings.IncludePrerelease,
		PackagePreference:    settings.PackagePreference,
		AutoCarryUserChanges: settings.AutoCarryUserChanges,
		KeepBackup:           settings.KeepBackup,
		ExtraExcludeText:     strings.Join(settings.ExtraExcludeKeywords, ", "),
		ProxyMode:            settings.ProxyMode,
		ProxyURL:             raw.ProxyURL,
		SevenZip:             raw.Tools.SevenZip,
		Innounp:              raw.Tools.Innounp,
		Dark:                 raw.Tools.Dark,
		LogRetentionDays:     settings.LogRetentionDays,
		BaseHash:             s.cfg.SettingsBaseHash(),
		RawBase:              raw,
	}
}

func splitCommaRules(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	if out == nil {
		out = []string{}
	}
	return out
}

func (f SettingsForm) toDomainSettings() domain.Settings {
	return domain.Settings{
		SchemaVersion:        domain.SchemaVersion,
		DefaultInstallRoot:   domain.ExpandEnvString(strings.TrimSpace(f.DefaultInstallRoot)),
		MaxParallelInstalls:  f.MaxParallelInstalls,
		AutoCheckOnLaunch:    f.AutoCheckOnLaunch,
		IncludePrerelease:    f.IncludePrerelease,
		PackagePreference:    f.PackagePreference,
		AutoCarryUserChanges: f.AutoCarryUserChanges,
		KeepBackup:           f.KeepBackup,
		ExtraExcludeKeywords: splitCommaRules(f.ExtraExcludeText),
		ProxyMode:            f.ProxyMode,
		ProxyURL:             strings.TrimSpace(f.ProxyURL),
		Tools: domain.ToolPaths{
			SevenZip: strings.TrimSpace(f.SevenZip),
			Innounp:  strings.TrimSpace(f.Innounp),
			Dark:     strings.TrimSpace(f.Dark),
		},
		LogRetentionDays: f.LogRetentionDays,
	}
}

// HasToken / HasProxyPassword 查询凭据管理器是否已存有对应密钥（只返回布尔，不返回明文）。
func (s *Service) HasToken() bool {
	_, err := s.sec.Get(context.Background(), secrets.AccountGitHubToken)
	return err == nil
}

func (s *Service) HasProxyPassword() bool {
	_, err := s.sec.Get(context.Background(), secrets.AccountProxyPass)
	return err == nil
}

// SaveSettingsForm 保存全局设置（凭据先写凭据管理器，全部成功后才写 config.toml；写配置失败原文件不动）。
// 若返回 E_CONFIG_CONFLICT，UI 弹出「重新加载外部版本 / 合并并保存 / 取消」三选。
func (s *Service) SaveSettingsForm(ctx context.Context, form SettingsForm, opts SettingsSaveOptions) (SaveSettingsOutcome, error) {
	out := SaveSettingsOutcome{}

	// 1) 先持久化新输入的 Token 与代理密码（失败则立即返回，绝不写 config.toml）
	if tok := strings.TrimSpace(form.TokenInput); tok != "" {
		if err := s.sec.Set(ctx, secrets.AccountGitHubToken, []byte(tok)); err != nil {
			return out, domain.NewAppError(domain.ErrPermissionDenied, "save_config", "保存 GitHub Token 到系统凭据管理器失败："+err.Error(), err)
		}
		out.TokenUpdated = true
	}
	if pw := form.ProxyPasswordInput; pw != "" {
		if err := s.sec.Set(ctx, secrets.AccountProxyPass, []byte(pw)); err != nil {
			return out, domain.NewAppError(domain.ErrPermissionDenied, "save_config", "保存代理密码到系统凭据管理器失败："+err.Error(), err)
		}
		out.ProxyPasswordUpdated = true
	}

	// 若代理地址本身夹带了密码且独立密码框为空，config 的 ProxySecretSink 也会转存并剥离
	next := form.toDomainSettings()
	_, err := s.cfg.SaveSettings(ctx, next, form.BaseHash, config.SaveSettingsOptions{Merge: opts.Merge, Base: &form.RawBase})
	if err != nil {
		return out, err
	}

	// 2) 热重载代理 Transport、Token、下载器与并发信号量
	token := s.loadSecretString(ctx, secrets.AccountGitHubToken)
	proxyPw := s.loadSecretString(ctx, secrets.AccountProxyPass)
	s.applySettingsAndNetwork(s.cfg.Settings(), token, proxyPw)
	// 立即按新保留天数清理一次旧日志（不受 30 分钟节流限制）
	if s.flog != nil {
		if n := s.flog.CleanExpired(); n > 0 {
			s.flog.LogApp("INFO", fmt.Sprintf("设置保存后立即清理超期日志 %d 个", n))
		}
	}
	s.RefreshToolsAsync()

	s.toast("success", "设置已保存", "设置已保存到 config.toml（注释已保留）")
	s.emit(ServiceEvent{Kind: EvSettingsSaved})
	return out, nil
}

type SaveSettingsOutcome struct {
	TokenUpdated         bool
	ProxyPasswordUpdated bool
}

// ClearGitHubToken 清除已保存的 GitHub Token（UI 二次确认后调用），并热更新客户端。
func (s *Service) ClearGitHubToken(ctx context.Context) error {
	if err := s.sec.Delete(ctx, secrets.AccountGitHubToken); err != nil {
		return domain.NewAppError(domain.ErrPermissionDenied, "save_config", "清除 Token 失败："+err.Error(), err)
	}
	proxyPw := s.loadSecretString(ctx, secrets.AccountProxyPass)
	s.applySettingsAndNetwork(s.cfg.Settings(), "", proxyPw)
	s.toast("info", "Token 已清除", "已清除 GitHub Token，后续使用匿名额度访问公开仓库")
	return nil
}

// ClearProxyPassword 清除已保存的代理密码并热更新 Transport。
func (s *Service) ClearProxyPassword(ctx context.Context) error {
	if err := s.sec.Delete(ctx, secrets.AccountProxyPass); err != nil {
		return domain.NewAppError(domain.ErrPermissionDenied, "save_config", "清除代理密码失败："+err.Error(), err)
	}
	token := s.loadSecretString(ctx, secrets.AccountGitHubToken)
	s.applySettingsAndNetwork(s.cfg.Settings(), token, "")
	s.toast("info", "代理密码已清除", "已清除代理密码")
	return nil
}

var probeRunning atomic.Bool

// ProbeReport 设置页「测试连接」三项探测报告。
type ProbeReport struct {
	Results [3]netx.ProbeResult
}

// TestConnectionFormAsync 按表单当前输入（即使尚未点保存）在后台 goroutine 执行三项连接探测，完成后发 EvProbeDone。
func (s *Service) TestConnectionFormAsync(form SettingsForm) bool {
	if !probeRunning.CompareAndSwap(false, true) {
		return false // 已在测试连接中，不重复发起
	}
	// 在窗口线程调用处先把字符串拷为普通值
	proxyMode := form.ProxyMode
	proxyURL := form.ProxyURL
	proxyPwInput := form.ProxyPasswordInput
	tokenInput := strings.TrimSpace(form.TokenInput)

	go func() {
		defer probeRunning.Store(false)
		proxyPw := proxyPwInput
		if proxyPw == "" {
			proxyPw = s.loadSecretString(context.Background(), secrets.AccountProxyPass)
		}
		token := tokenInput
		if token == "" {
			token = s.loadSecretString(context.Background(), secrets.AccountGitHubToken)
		}
		cleanURL, inlinePw, _ := config.SanitizeProxyURL(proxyURL)
		if proxyPw == "" && inlinePw != "" {
			proxyPw = inlinePw
		}
		// 用独立临时 SharedClient 测表单参数，避免影响正在运行的下载任务
		tr, err := netx.BuildTransport(netx.ProxyOptions{Mode: proxyMode, CustomURL: cleanURL, ProxyPassword: proxyPw}, nil)
		if err != nil {
			r := netx.ProbeResult{Name: "代理配置", OK: false, ErrCode: domain.ErrProxyTimeout, Detail: err.Error()}
			s.emit(ServiceEvent{Kind: EvProbeDone, Extra: ProbeReport{Results: [3]netx.ProbeResult{r,
				{Name: "GitHub API 与配额", OK: false, Detail: "前置代理配置无效，未执行"},
				{Name: "附件 CDN TLS", OK: false, Detail: "前置代理配置无效，未执行"},
			}}})
			return
		}
		defer tr.CloseIdleConnections()
		hc := &http.Client{Transport: tr, Timeout: 0, CheckRedirect: netx.CheckRedirect}
		pctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		results := netx.ProbeThreeWayWithClientContext(pctx, hc, token, "0.1.0-probe")
		s.emit(ServiceEvent{Kind: EvProbeDone, Extra: ProbeReport{Results: results}})
	}()
	return true
}
