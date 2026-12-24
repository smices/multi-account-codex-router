package main

import (
	"errors"
	"fmt"
	"strings"
)

// Invoked on the scheduler itself (including from an existing HAPI
// terminal). No project checkout, vault key or new network listener needed.
func (s workflowStore) fleetFinals(args []string) (string, error) {
	if s.pair == nil {
		return "", errors.New("请在常驻调度节点操作")
	}
	if len(args) == 0 {
		all, err := s.list()
		if err != nil {
			return "", err
		}
		var out strings.Builder
		for _, w := range all {
			if p := w.Spec.FinalPolicy; p != nil {
				fmt.Fprintf(&out, "%s · %s · %s · %.12s\n", w.ID, p.Mode, workflowSummaryLabel(w.Phase), w.SHA)
			}
		}
		if out.Len() == 0 {
			return "没有由常驻节点管理终审的任务。\n", nil
		}
		return out.String(), nil
	}
	if !fleetID.MatchString(args[0]) || len(args) != 1 && ((len(args) != 2 && len(args) != 4) || args[1] != "cancel" || len(args) == 4 && args[2] != "--confirm") {
		return "", errors.New("用法 fleet finals [ID [cancel [--confirm VERSION]]]")
	}
	w, err := s.read(args[0])
	if err != nil || w.Spec.FinalPolicy == nil {
		return "", errors.New("找不到常驻调度器管理终审的任务")
	}
	if len(args) == 1 {
		return workflowSummary(w), nil
	}
	if err := workflowTransition(w, "cancel"); err != nil {
		return "", err
	}
	version := workflowControlDigest(w)
	if len(args) == 2 {
		return fmt.Sprintf("%s · %s · %.12s\n本轮结束后取消，不可恢复。保留记录和候选。确认请运行 fleet finals %s cancel --confirm %.16s\n",
			w.ID, workflowSummaryLabel(w.Phase), w.SHA, w.ID, version), nil
	}
	if args[3] != version[:16] {
		return "", errors.New("确认版本不匹配，请重新预览")
	}
	current, err := s.change(w.ID, "cancel", w.identity(), version)
	if err != nil {
		return "", err
	}
	if current.Pending == "cancel" {
		return "已登记取消，当前步骤完成后停止。\n", nil
	}
	return "已取消，控制端重连后同步。\n", nil
}
