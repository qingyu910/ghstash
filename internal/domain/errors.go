package domain

import (
	"errors"
	"fmt"
)

// 结构化错误码（§12.2）
const (
	ErrRepoURLInvalid      = "E_REPO_URL_INVALID"
	ErrRepoNotFound        = "E_REPO_NOT_FOUND"
	ErrRepoMoved           = "E_REPO_MOVED"
	ErrProxyTimeout        = "E_PROXY_TIMEOUT"
	ErrNetworkUnreachable  = "E_NETWORK_UNREACHABLE"
	ErrTLSCert             = "E_TLS_CERT"
	ErrRateLimit           = "E_RATE_LIMIT"
	ErrSecondaryRateLimit  = "E_SECONDARY_RATE_LIMIT"
	ErrNoRelease           = "E_NO_RELEASE"
	ErrOnlyPrerelease      = "E_ONLY_PRERELEASE"
	ErrNoAsset             = "E_NO_ASSET"
	ErrAssetAmbiguous      = "E_ASSET_AMBIGUOUS"
	ErrAssetDigestMismatch = "E_ASSET_DIGEST_MISMATCH"
	ErrDiskSpace           = "E_DISK_SPACE"
	ErrExtractorMissing    = "E_EXTRACTOR_MISSING"
	ErrExtractTimeout      = "E_EXTRACT_TIMEOUT"
	ErrEncryptedArchive    = "E_ENCRYPTED_ARCHIVE"
	ErrExtractFailed       = "E_EXTRACT_FAILED"
	ErrPayloadAmbiguous    = "E_PAYLOAD_AMBIGUOUS"
	ErrUnsafeArchive       = "E_UNSAFE_ARCHIVE"
	ErrWaitingRootRule     = "E_WAITING_ROOT_RULE"
	ErrTargetDirNonEmpty   = "E_TARGET_DIR_NONEMPTY"
	ErrAppRunning          = "E_APP_RUNNING"
	ErrDirLocked           = "E_DIR_LOCKED"
	ErrRenameFailed        = "E_RENAME_FAILED"
	ErrSwapRollbackFailed  = "E_SWAP_ROLLBACK_FAILED"
	ErrUninstallPartial    = "E_UNINSTALL_PARTIAL"
	ErrRecycleFailed       = "E_RECYCLE_FAILED"
	ErrUninstallCancelled  = "E_UNINSTALL_CANCELLED"
	ErrPermissionDenied    = "E_PERMISSION_DENIED"
	ErrConfigConflict      = "E_CONFIG_CONFLICT"
	ErrConfigParse         = "E_CONFIG_PARSE"
	ErrInstallDriveOffline = "E_INSTALL_DRIVE_OFFLINE"
	ErrUnsupportedVolume   = "E_UNSUPPORTED_VOLUME"
	ErrTaskConflict        = "E_TASK_CONFLICT"
)

// 建议动作标识（§12.1 AppError.Action）
const (
	ActionNone                = "none"
	ActionOpenSettingsNetwork = "open_settings_network"
	ActionOpenAppEditAdvanced = "open_app_edit_advanced"
	ActionOpenAppEdit         = "open_app_edit"
	ActionOpenToolsSettings   = "open_tools_settings"
	ActionConfigureToken      = "configure_token"
	ActionChooseRoot          = "choose_root"
	ActionCloseProcess        = "close_process"
	ActionOpenConfigDir       = "open_config_dir"
	ActionRetry               = "retry"
)

// AppError 是面向用户与日志的统一结构化错误。
type AppError struct {
	Code      string
	Stage     string
	Message   string // 面向用户的中文简述（已脱敏，不含 Token 或带密码代理地址）
	Cause     error  // 底层原因（写日志用）
	Retryable bool
	Action    string
}

func (e *AppError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Stage != "" {
		return fmt.Sprintf("[%s 阶段 %s] %s", e.Code, e.Stage, e.Message)
	}
	return fmt.Sprintf("[%s] %s", e.Code, e.Message)
}

func (e *AppError) Unwrap() error { return e.Cause }

// NewAppError 创建带默认 Retryable / Action 元数据的 AppError（默认值见 §12.2 表）。
func NewAppError(code, stage, message string, cause error) *AppError {
	retryable, action := defaultErrorMeta(code)
	return &AppError{
		Code:      code,
		Stage:     stage,
		Message:   message,
		Cause:     cause,
		Retryable: retryable,
		Action:    action,
	}
}

// AsAppError 从任意 error 提取 *AppError；若底层不是 AppError，用 fallbackCode 包装。
func AsAppError(err error, fallbackCode, stage string) *AppError {
	if err == nil {
		return nil
	}
	var ae *AppError
	if errors.As(err, &ae) {
		return ae
	}
	return NewAppError(fallbackCode, stage, err.Error(), err)
}

func defaultErrorMeta(code string) (retryable bool, action string) {
	switch code {
	case ErrProxyTimeout, ErrNetworkUnreachable:
		return true, ActionOpenSettingsNetwork
	case ErrTLSCert:
		return false, ActionOpenSettingsNetwork
	case ErrRateLimit:
		return true, ActionConfigureToken
	case ErrSecondaryRateLimit:
		return true, ActionRetry
	case ErrAssetDigestMismatch, ErrExtractTimeout, ErrExtractFailed:
		return true, ActionRetry
	case ErrOnlyPrerelease, ErrNoAsset, ErrAssetAmbiguous:
		return false, ActionOpenAppEditAdvanced
	case ErrDiskSpace, ErrPermissionDenied:
		return false, ActionOpenAppEdit
	case ErrExtractorMissing:
		return false, ActionOpenToolsSettings
	case ErrEncryptedArchive, ErrUnsafeArchive, ErrNoRelease, ErrRepoURLInvalid, ErrTargetDirNonEmpty:
		return false, ActionNone
	case ErrAppRunning, ErrDirLocked:
		return true, ActionCloseProcess
	case ErrWaitingRootRule:
		return false, ActionChooseRoot
	case ErrRepoMoved:
		return false, ActionNone // 由专用迁移确认处理
	case ErrRepoNotFound:
		return false, ActionConfigureToken
	case ErrConfigConflict:
		return false, ActionNone
	case ErrConfigParse:
		return false, ActionOpenConfigDir
	case ErrUninstallCancelled:
		return false, ActionNone
	case ErrUninstallPartial, ErrRecycleFailed, ErrTaskConflict, ErrRenameFailed:
		return true, ActionRetry
	case ErrUnsupportedVolume:
		return false, ActionOpenAppEdit
	default:
		return false, ActionNone
	}
}
