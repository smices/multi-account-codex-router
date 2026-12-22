package main

import (
	"fmt"
	"strings"
)

// Only translate known fields. Neither arbitrary diagnostic text nor a
// provider's raw error belongs in the workbench response.
type webFailure struct {
	summary, next, action, label string
}

func webTaskFailure(task M) webFailure {
	if task["phase"] != "blocked" && task["phase"] != "failed" {
		return webFailure{}
	}
	f := obj(task["failure"])
	legacy := webCodexExit.FindStringSubmatch(strings.TrimSpace(str(task["reason"])))
	if f == nil && legacy == nil {
		return webFailure{}
	}

	parts := []string{}
	if round := num(task["round"]); round > 0 {
		parts = append(parts, fmt.Sprintf("第 %d 轮", round))
	}
	stage := map[string]string{
		"starting": "启动", "editing": "开发", "reviewing": "审查",
		"verify_quick": "快速验证", "verify_full": "完整验证",
	}[str(f["stage"])]
	if stage != "" {
		parts = append(parts, stage+"阶段")
	}

	var cause string
	out := webFailure{action: "retry", label: "从检查点继续"}
	switch f["kind"] {
	case "auth":
		cause = "账号认证失败"
		out.next = "检查执行账号的登录状态，在本机重新登录后再继续。"
		out.action, out.label = "accounts", "检查账号"
	case "quota":
		cause = "额度不足或请求受限"
		out.next = "检查执行账号的剩余额度和重置时间，限制解除后再继续。"
		out.action, out.label = "accounts", "查看账号"
	case "model":
		cause = "模型不可用"
		out.next = "核对执行账号可用的模型与本机模型配置，修正后再继续。"
	case "network":
		cause = "网络连接失败"
		out.next = "检查执行机器的网络、代理和服务连接，恢复后再继续。"
	case "permission":
		cause = "访问被拒绝"
		out.next = "核对执行账号的服务权限和工作区读写权限，修正后再继续。"
	case "sandbox":
		cause = "操作受到沙箱限制"
		out.next = "检查操作需要访问的目录，在授权范围内调整任务后再继续。"
	case "timeout":
		cause = "执行超时"
		out.next = "检查已完成的改动和耗时步骤，确认可以重试后再继续。"
	case "verify":
		cause = "项目验收未通过"
		out.next = "先查看工作区变更，在任务工作区复现并修复验证失败，再继续。"
	case "review":
		cause = "审查未通过"
		out.next = "先核对待审查的改动，再继续开发和审查。"
	default:
		cause = "未能识别具体原因"
		if f == nil {
			cause = "Codex 退出码 " + legacy[1] + "，旧记录未保存具体原因"
		}
		out.next = "先核对账号登录、模型权限和工作区改动。确认后继续执行会调用模型并重新验收。"
	}
	// A known stop condition is more precise than an inference from the
	// current stage, e.g. reaching the budget while processing a review.
	if f != nil && legacy == nil {
		if known := webLocalStoredReason(str(task["reason"])); known != webUnknownReason {
			cause = strings.TrimSuffix(known, "。")
			switch task["reason"] {
			case "达到 Token 预算，停止后续调用", "模型未返回用量，暂停后续调用":
				out.next = "查看本轮用量与预算，核对剩余工作后再决定是否继续。"
			case "工作区未变化，停止重复执行", "没有待交付的变更":
				out.next = "先查看工作区。如果只需要查询结果，可在 Web 控制台提问，开发任务需要产生文件改动。"
				out.action, out.label = "inspect", "查看工作区"
			}
		}
	}
	if code := num(f["code"]); code > 0 && code <= 255 {
		cause += fmt.Sprintf("（退出码 %d）", code)
	}
	out.summary = strings.Join(append(parts, cause), " · ")
	return out
}
