package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// A rule is owned by the controller. Only individual pinned workflows can be
// sent to the fleet. Neither issue credentials nor Git push access leave it.
type monitorSpec struct {
	Branch   string `json:"branch"`
	Minutes  int    `json:"minutes"`
	Goal     string `json:"goal"`
	Executor string `json:"executor"`
	Issues   bool   `json:"issues"`
	Push     bool   `json:"push"`
	Initial  bool   `json:"initial"`
}
type monitorRule struct {
	Spec                            monitorSpec
	ID, Root, OriginDigest, Binding string
	Head                            string
	Issue                           int
	Active, LastRun, Base           string
	PendingIssue                    int
	Paused                          bool
	Next, Checked                   int64
	Status                          string
}

func monitorPath() string { return privatePath("monitors.json") }
func monitorRead() ([]monitorRule, error) {
	if !existsEntry(privatePath("monitors.lock")) {
		return nil, nil
	}
	m, e := vaultRead(monitorPath(), M{"rules": []monitorRule{}})
	if e != nil {
		return nil, e
	}
	var rules []monitorRule
	if unpackRow(m["rules"], &rules) != nil {
		return nil, errors.New("无法读取定时规则")
	}
	return rules, nil
}
func monitorSave(rules []monitorRule) error {
	return vaultWrite(monitorPath(), M{"rules": rules})
}
func monitorLock() (func(), error) {
	done, e := lockFile(privatePath("monitors.lock"), true)
	if e != nil {
		return nil, errors.New("正在检查定时规则，请稍后重试")
	}
	return done, nil
}
func monitorViews(w *workbench) ([]M, error) {
	rows, e := monitorRead()
	if e != nil {
		return nil, e
	}
	out := []M{}
	for _, r := range rows {
		item := M{"id": r.ID, "project": cleanUI(filepath.Base(r.Root)), "spec": r.Spec, "active": r.Active, "lastRun": r.LastRun, "next": r.Next, "checked": r.Checked, "paused": r.Paused, "status": r.Status}
		if w != nil {
			item["projectId"] = w.rememberProject(r.Root)
		}
		out = append(out, item)
	}
	return out, nil
}

func (r *monitorRule) validate() (string, error) {
	spec := &r.Spec
	if spec.Minutes == 0 {
		spec.Minutes = 30
	}
	if spec.Executor == "" {
		spec.Executor = "local"
	}
	if spec.Minutes < 1 || spec.Minutes > 10080 || spec.Executor != "local" && spec.Executor != "fleet" {
		return "", errors.New("请选择本机或双机，并填写 1 到 10080 分钟的间隔")
	}
	spec.Goal = strings.TrimSpace(spec.Goal)
	if !validGoal(spec.Goal) || utf8.RuneCountInString(spec.Goal) > 300 {
		return "", errors.New("填写 1 到 300 字的检查及修复要求")
	}
	if spec.Branch == "" || strings.HasPrefix(spec.Branch, "-") || strings.HasPrefix(spec.Branch, "refs/") || len(spec.Branch) > 200 {
		return "", errors.New("请填写 origin 下的分支名")
	}
	if _, e := nodeGit(r.Root, "check-ref-format", "refs/heads/"+spec.Branch); e != nil {
		return "", errors.New("分支名无效")
	}
	b, e := workflowBinding(workflowSpec{Executor: spec.Executor})
	if e != nil {
		return "", e
	}
	url, e := monitorOrigin(r.Root)
	if e != nil {
		return "", e
	}
	if spec.Issues && monitorRepository(url) == "" {
		return "", errors.New("Issue 监控仅支持 GitHub 仓库")
	}
	if r.OriginDigest != "" && (r.OriginDigest != digest(url) || b != r.Binding) {
		return "", errors.New("仓库地址或节点已变化，已停止，请重新创建规则")
	}
	r.OriginDigest, r.Binding = digest(url), b
	return url, nil
}

func monitorPlan(action, id string, spec monitorSpec) (string, func() (string, error), error) {
	if !isUnlocked() {
		return "", nil, errLocked
	}
	if action == "pause" || action == "delete" {
		// These operations only remove permissions. Allow an orphaned
		// rule to be stopped by its exact ID even if the checkout is gone.
		return monitorManage(action, id, "")
	}
	root, e := repoTop()
	if e != nil {
		return "", nil, errors.New("选择 Git 项目")
	}
	if action == "add" {
		r := monitorRule{ID: randomHex(8), Root: root, Spec: spec}
		if _, e = r.validate(); e != nil {
			return "", nil, e
		}
		headline := fmt.Sprintf("每 %d 分钟检查 origin 的 %s 分支。默认无变化跳过。", r.Spec.Minutes, r.Spec.Branch)
		if spec.Issues {
			headline += " 同时检查 GitHub 新增 Issue。"
		}
		if spec.Initial {
			headline += " 首轮立即检查当前版本。"
		} else {
			headline += " 创建时仅记录当前基准。"
		}
		headline += "\n" + r.Spec.Goal + "\n在独立副本运行仓库准备及验证脚本，向模型发送任务和相关代码，可能消耗额度。"
		if spec.Executor == "fleet" {
			headline += " 任务和提交历史将传至双机，巡检与回推仍需控制端在线。"
		}
		if spec.Push {
			headline += "\n自动推送已通过审核和联合验收的修复到 origin 的 " + spec.Branch + " 分支。"
		} else {
			headline += "\n只生成候选，不推送。"
		}
		return headline, func() (string, error) {
			if !isUnlocked() {
				return "", errLocked
			}
			url, e := r.validate()
			if e != nil {
				return "", e
			}
			head, e := monitorTip(r.Root, url, r.Spec.Branch)
			if e != nil {
				return "", e
			}
			if r.Spec.Issues {
				latest, err := monitorIssues(url, 0, true)
				if err != nil {
					return "", err
				}
				r.Issue = latest.Number
			}
			now := time.Now().Unix()
			r.Head, r.Checked, r.Next, r.Status = head, now, now+int64(r.Spec.Minutes*60), "已记录基准，等待新提交或 Issue"
			if r.Spec.Initial {
				r.Head = ""
				r.Next = now
				r.Status = "等待首次检查"
			}
			release, err := monitorLock()
			if err != nil {
				return "", err
			}
			defer release()
			rules, err := monitorRead()
			if err != nil {
				return "", err
			}
			for _, other := range rules {
				if other.OriginDigest == r.OriginDigest && other.Spec.Branch == r.Spec.Branch {
					return "", errors.New("已有相同仓库和分支的规则，请先核对")
				}
			}
			if err = monitorSave(append(rules, r)); err != nil {
				return "", err
			}
			return "已创建巡检 " + r.ID + "，本机调度器在线且任务库解锁时执行", nil
		}, nil
	}
	return monitorManage(action, id, root)
}

func monitorManage(action, id, root string) (string, func() (string, error), error) {
	if !isUnlocked() {
		return "", nil, errLocked
	}
	actions := map[string]string{"pause": "暂停自动巡检和回推", "resume": "恢复巡检和已授权的回推", "check": "立即检查是否有更新", "delete": "删除巡检规则，保留已有工作流并停止自动回推"}
	if actions[action] == "" || !fleetID.MatchString(id) {
		return "", nil, errors.New("无效的定时巡检操作")
	}
	rules, e := monitorRead()
	if e != nil {
		return "", nil, e
	}
	for _, r := range rules {
		if r.ID != id || (r.Root != root && (root != "" || action != "delete" && action != "pause")) {
			continue
		}
		if (action == "pause" || action == "check") && r.Paused || action == "resume" && !r.Paused {
			return "", nil, errors.New("请先刷新巡检状态")
		}
		summary := actions[action] + " · " + cleanUI(filepath.Base(r.Root)) + " · origin " + r.Spec.Branch + " · " + r.ID
		if r.Spec.Push {
			summary += " · 已配置自动推送"
		}
		return summary, func() (string, error) {
			release, e := monitorLock()
			if e != nil {
				return "", e
			}
			defer release()
			all, e := monitorRead()
			if e != nil {
				return "", e
			}
			for i := range all {
				if all[i] != r {
					continue
				}
				switch action {
				case "pause":
					all[i].Paused = true
				case "resume", "check":
					all[i].Paused = false
					all[i].Next = time.Now().Unix()
				case "delete":
					all = append(all[:i], all[i+1:]...)
				}
				return actions[action], monitorSave(all)
			}
			return "", errors.New("巡检状态已变化，请重新预览")
		}, nil
	}
	return "", nil, errors.New("项目中没有这条规则")
}

func monitorCommand(args []string) error {
	if len(args) == 0 || len(args) == 1 && args[0] == "list" {
		items, e := monitorViews(nil)
		if e != nil {
			return e
		}
		return json.NewEncoder(os.Stdout).Encode(items)
	}
	execute := args[len(args)-1] == "--execute"
	if execute {
		args = args[:len(args)-1]
	}
	if len(args) != 2 {
		return errors.New("用法：workflow schedule add PLAN.json 或 pause、resume、check、delete ID，加 --execute 确认")
	}
	var spec monitorSpec
	if args[0] == "add" {
		raw, e := os.ReadFile(args[1])
		if e != nil || len(raw) > 8192 || !parseTerminalJSON(raw, &spec) {
			return errors.New("巡检文件无效")
		}
	}
	preview, apply, e := monitorPlan(args[0], args[1], spec)
	if e != nil {
		return e
	}
	if !execute {
		fmt.Println(preview)
		return nil
	}
	result, e := apply()
	if e == nil {
		fmt.Println(result)
	}
	return e
}
