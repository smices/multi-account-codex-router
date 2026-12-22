package main

// nodeFailureReason returns a bounded, provider-independent message. It never
// includes subprocess output, paths, credentials, or serialized events.
func nodeFailureReason(kind string, turnFailed bool) string {
	switch kind {
	case "auth":
		return "Codex 请求未获授权，请检查节点授权状态后重试"
	case "quota":
		return "Codex 额度不足或受限，请检查账户额度后重试"
	case "sandbox":
		return "Codex 操作被沙箱拒绝，请检查任务所需的目录和工具权限"
	case "permission":
		return "Codex 请求被拒绝，请核对节点访问权限后重试"
	case "model":
		return "Codex 模型不可用，请核对节点账号可用的模型后重试"
	case "network":
		return "Codex 网络连接失败，请检查网络后重试"
	case "timeout":
		return "Codex 请求超时，请稍后重试"
	default:
		if turnFailed {
			return "Codex 回合失败，请检查授权、额度和网络后重试"
		}
		return "Codex 进程失败，请检查授权、额度和网络后重试"
	}
}
