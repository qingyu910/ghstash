package domain

import "time"

// 条目状态枚举（与 §11.1 表格对应）
const (
	StNotInstalled    = "not_installed"
	StUpdateAvailable = "update_available"
	StUpToDate        = "up_to_date"
	StRunning         = "running" // downloading/installing 显示状态细分由任务阶段给
	StQueued          = "queued"
	StWaitingRoot     = "waiting_root"
	StWaitingProcess  = "waiting_process"
	StNeedRule        = "need_rule"
	StCheckFailed     = "check_failed"
)

// 任务阶段与等待类型（§10.1）
const (
	StageQueued        = "queued"
	StagePrecheck      = "precheck"
	StageDownload      = "download"
	StageVerify        = "verify"
	StageExtract       = "extract"
	StageResolveRoot   = "resolve_root"
	StageStageBuild    = "stage_build"
	StageSwap          = "swap"
	StageVerifyInstall = "verify_install"

	StageSuccess  = "success"
	StageFailed   = "failed"
	StageCanceled = "canceled"
)

const (
	WaitKindRoot        = "root"
	WaitKindProcess     = "process"
	WaitKindDirConflict = "dir_conflict"
)

// GroupOfStatus 把条目状态映射到四宫格与状态下拉分组（§11.1）：
// all / update / new / issue / ok；正在执行的任务不落入异常或更新组（仍在总数内）。
func GroupOfStatus(st string) string {
	switch st {
	case StUpdateAvailable:
		return "update"
	case StNotInstalled:
		return "new"
	case StUpToDate:
		return "ok"
	case StNeedRule, StCheckFailed, StWaitingRoot, StWaitingProcess:
		return "issue"
	default:
		return "busy"
	}
}

// HasUpdate 按 §4.3 的“有更新”判定规则（不只看 Tag，防同 Tag 重打包）判断已安装软件是否有可安装的新版本。
// 返回是否有更新，以及给用户看的简短原因（如“版本号未变但 Release 已重新发布”或“资源附件已更新”）。
func HasUpdate(inst InstallState, chk CheckState) (bool, string) {
	if chk.LatestTag == "" && chk.LatestReleaseID == 0 {
		return false, ""
	}
	// 1) Release ID 不同（新 Release，或同名 Tag 被删除重发；作者 Tag 排序更旧也允许更新/重装）
	if chk.LatestReleaseID != inst.InstalledReleaseID {
		if chk.LatestReleaseID != 0 || inst.InstalledReleaseID != 0 {
			if chk.LatestTag != "" && chk.LatestTag == inst.InstalledTag {
				return true, "版本号未变但 Release 已重新发布"
			}
			return true, "有新版本发布"
		}
	}
	if chk.LatestTag != "" && chk.LatestTag != inst.InstalledTag {
		return true, "版本号有变化"
	}

	// 2) 同一个 Release 下，选中的附件与上次安装不同（同 Tag 重打包/替换附件）
	sel := chk.SelectedAsset
	if sel == nil {
		return false, ""
	}
	if sel.ID != 0 && inst.InstalledAssetID != 0 && sel.ID != inst.InstalledAssetID {
		return true, "匹配的安装包附件已更换"
	}
	if sel.Name != "" && inst.InstalledAssetName != "" && sel.Name != inst.InstalledAssetName {
		return true, "匹配的安装包附件名变化"
	}
	if sel.UpdatedAt != "" && inst.InstalledAssetUpdatedAt != "" && newerTimestamp(sel.UpdatedAt, inst.InstalledAssetUpdatedAt) {
		return true, "同一版本的附件已被作者更新"
	}
	if sel.Digest != "" && inst.InstalledDigest != "" && sel.Digest != inst.InstalledDigest {
		return true, "安装包 SHA-256 摘要发生变化"
	}
	if sel.Size > 0 && inst.InstalledSize > 0 && sel.Size != inst.InstalledSize {
		return true, "安装包大小发生变化"
	}
	return false, ""
}

func newerTimestamp(a, b string) bool {
	ta, ea := time.Parse(time.RFC3339, a)
	tb, eb := time.Parse(time.RFC3339, b)
	if ea == nil && eb == nil {
		return ta.After(tb)
	}
	return a > b
}
