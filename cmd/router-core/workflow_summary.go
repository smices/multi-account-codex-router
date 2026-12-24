package main

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Only display known labels. Remote records may contain arbitrary text.
func workflowSummaryLabel(value string) string {
	switch value {
	case "final_pending", "final_running", "final_blocked", "queued", "running", "waiting", "candidate", "passed", "blocked", "skipped",
		"paused", "cancelled", "unconfirmed", "failed", "interrupted":
		return value
	case "develop":
		return "开发 (develop)"
	case "review":
		return "审核 (review)"
	case "audit":
		return "只读审计 (audit)"
	}
	return "未知"
}

func workflowSummaryRole(node string, account int, spec workflowSpec) string {
	if node != "" {
		if clusterNamePattern.MatchString(node) {
			return "节点 " + node
		}
		return "未知"
	}
	if spec.Executor == "fleet" {
		return "待分配"
	}
	if spec.Offline {
		return "本机"
	}
	if account > 0 {
		return fmt.Sprintf("本机 #%d", account)
	}
	return "本机待分配"
}

func workflowSummary(w *workflow) string {
	var out strings.Builder
	realCandidate := !w.Spec.Offline && w.Spec.Mode != "audit"
	kind := "真实工作流"
	if w.Spec.Offline {
		kind = "离线演练（未调用 Codex）"
	}
	fmt.Fprintf(&out, "%s %s · %s · %s\n", kind, w.ID, w.Spec.Executor, workflowSummaryLabel(w.Phase))
	if w.Spec.Joint && w.Spec.Plan != nil {
		if !w.Spec.Offline {
			if w.Imported {
				out.WriteString("联合开发 · 已接收至本地\n")
				if w.Spec.Plan.Tagged && jointID.MatchString(w.ID) {
					fmt.Fprintf(&out, "  本地 Git 标签 · jbot/%s/base · jbot/%s/accepted\n", w.ID, w.ID)
					if !w.Spec.Plan.Aggregate {
						fmt.Fprintf(&out, "  交接标签 · jbot/%s/{source,develop,review,final}\n", w.ID)
					}
				}
			} else {
				out.WriteString("联合开发 · 尚未接收至本地\n")
			}
		}
		for _, repo := range w.Spec.Plan.Repos {
			fmt.Fprintf(&out, "  %s · %.12s · %s\n", webFleetSafeText(repo.Name, 100), repo.Base, webFleetSafeText(repo.Verify, 100))
		}
		if w.Final != nil {
			label := "本机终审"
			if w.Spec.FinalPolicy != nil {
				label = "常驻调度器待分配终审"
				if w.Final.Node != "" {
					label = webFleetSafeText(w.Final.Node, 48) + " 终审"
				}
			}
			fmt.Fprintf(&out, "%s · 第 %d 轮 · %s · %s\n", label, w.Final.Round, workflowSummaryLabel(w.Phase), webFleetSafeText(w.Final.Reason, 140))
			for _, r := range w.Spec.Plan.Repos {
				n := w.Final.Files[r.Name]
				tip := w.Final.Branches[r.Name]
				localCandidate := realCandidate && w.Imported && gitRevision.MatchString(tip)
				if n > 0 || localCandidate {
					fmt.Fprintf(&out, "  %s", webFleetSafeText(r.Name, 100))
					if n > 0 {
						fmt.Fprintf(&out, " · %d 个文件", n)
					}
					if localCandidate {
						fmt.Fprintf(&out, " · 本地候选 SHA %.12s", tip)
					}
					fmt.Fprintln(&out)
				}
			}
			for _, msg := range w.Final.Feedback {
				fmt.Fprintln(&out, "  ", webFleetSafeText(msg, 180))
			}
		}
	}
	for i, j := range w.Jobs {
		dev := workflowSummaryRole(cmp.Or(j.Developer, w.Spec.Developer), cmp.Or(j.Dev, w.Spec.Dev), w.Spec)
		if w.Spec.Mode == "audit" {
			dev = "不适用"
		}
		review := workflowSummaryRole(cmp.Or(j.Reviewer, w.Spec.Reviewer), cmp.Or(j.Review, w.Spec.Review), w.Spec)
		fmt.Fprintf(&out, "步骤 %d · %s · 开发 %s · 审核 %s", i+1, workflowSummaryLabel(j.Phase), dev, review)
		if realCandidate && gitRevision.MatchString(j.SHA) {
			fmt.Fprintf(&out, " · 节点候选 SHA %.12s", j.SHA)
		}
		out.WriteByte('\n')
		if len(j.Attempts) == 0 {
			out.WriteString("  暂无尝试记录\n")
		}
		for n, a := range j.Attempts {
			fmt.Fprintf(&out, "  尝试 %d · %s · %s", n+1, workflowSummaryLabel(a.Stage), workflowSummaryLabel(a.Status))
			if !w.Spec.Offline {
				tokens, elapsed := "未报告", "未报告"
				if a.Tokens > 0 && a.Tokens <= 1<<40 {
					tokens = strconv.Itoa(a.Tokens)
				}
				if start, end := codexInterval(M{"codexStartedMs": a.CodexStartedMs, "codexEndedMs": a.CodexEndedMs}); start != 0 {
					elapsed = (time.Duration(end-start) * time.Millisecond).String()
				}
				fmt.Fprintf(&out, " · 插件报告 Token %s · Codex 耗时 %s", tokens, elapsed)
			}
			out.WriteByte('\n')
		}
	}
	return out.String()
}
