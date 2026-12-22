package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

// History is project-local. A successful review ("ready") still needs a human
// decision, so only explicitly cancelled and completed tasks can be removed.
func historyPhase(item M) string {
	phase := str(item["phase"])
	if phase == "" && item["done"] == true {
		return "done"
	}
	if finalPhases[phase] {
		return phase
	}
	return ""
}

func cleanTaskTree(root, file, key string) (string, error) {
	path, err := flowCheckTree(root, file, key)
	if err != nil {
		return "", err
	}
	status, e := flowGit(path, "status", "--porcelain", "--ignored", "--untracked-files=all")
	if e != nil {
		return "", e
	}
	if len(status) > 0 {
		return "", errors.New("工作区含修改、未跟踪或忽略的文件，拒绝清理")
	}
	return path, nil
}

func taskHistoryPlan(action, id, phase string) (string, func() (string, error), error) {
	single := action == "delete" || action == "cleanup"
	if single && (!decimalID(id) || phase != "") || !single && (action != "purge" || id != "" || phase != "all" && !finalPhases[phase]) {
		return "", nil, errors.New("请选择任务编号或明确的历史清理范围")
	}
	root, file, e := flowProject()
	if e != nil {
		return "", nil, e
	}
	data, e := flowProjectState(file)
	if e != nil {
		return "", nil, e
	}
	items := obj(data["tasks"])
	var ids []string
	var pendingTrees int
	saved := M{}
	for _, key := range sortedTaskKeys(items) {
		if !decimalID(key) || single && key != id {
			continue
		}
		item := obj(items[key])
		status := historyPhase(item)
		if status == "" || !single && phase != "all" && phase != status {
			continue
		}
		if item["background"] == true || held(webFlowLock(file, key)) {
			return "", nil, errors.New("任务仍在退出或工作区正被占用，请稍后刷新")
		}
		ids = append(ids, key)
		saved[key] = item
		if p, _, err := flowTreeInfo(file, key); err != nil || lexists(p) {
			pendingTrees++
		}
	}
	if len(ids) == 0 {
		return "", nil, errors.New("没有可清理的记录，只能删除已取消或已完成的任务")
	}
	var identity os.FileInfo
	var head string
	summary := fmt.Sprintf("永久删除 %d 条任务记录（#%s）。此操作不可撤销，不删除工作区、Git 分支或 Codex 会话。", len(ids), strings.Join(ids, "、#"))
	if pendingTrees > 0 {
		summary += fmt.Sprintf("发现 %d 个关联工作区或需检查的目录。若要由工作台清理，请先单独清理工作区。", pendingTrees)
	}
	if action == "cleanup" {
		path, err := cleanTaskTree(root, file, id)
		if err != nil {
			return "", nil, err
		}
		identity, e = os.Lstat(path)
		if e != nil {
			return "", nil, errors.New("无法核对任务工作区")
		}
		head, e = gitAt(path, "rev-parse", "HEAD")
		if e != nil {
			return "", nil, errors.New("无法核对工作区提交")
		}
		summary = fmt.Sprintf("移除任务 #%s 的干净工作区（提交 %s）。保留任务记录和 Git 分支。", id, shortString(head, 12))
	}
	return summary, func() (string, error) {
		current, where, err := flowProject()
		if err != nil || current != root || where != file {
			return "", errors.New("项目已变化，请重新预览")
		}
		for _, key := range ids {
			release, err := flowExclusive(file, key)
			if err != nil {
				return "", errors.New("任务正被占用，请稍后刷新")
			}
			defer release()
		}
		// Only remove the exact previewed records, even if another task finishes
		// during the confirmation dialog. Never replay a phase-wide query here.
		err = withConfigLock(func() error {
			fresh, err := flowProjectState(file)
			if err != nil {
				return err
			}
			for _, key := range ids {
				if !reflect.DeepEqual(obj(fresh["tasks"])[key], saved[key]) {
					return errors.New("任务记录已变化，请重新预览")
				}
			}
			if action == "cleanup" {
				path, err := cleanTaskTree(root, file, id)
				if err != nil {
					return err
				}
				st, err := os.Lstat(path)
				sha, headErr := gitAt(path, "rev-parse", "HEAD")
				if err != nil || !os.SameFile(st, identity) || headErr != nil || sha != head {
					return errors.New("工作区已变化，请重新预览")
				}
				_, err = flowGit(root, "worktree", "remove", path)
				return err
			}
			return saveTaskDeletion(file, fresh, ids)
		})
		if err != nil {
			return "", err
		}
		if action == "cleanup" {
			return "已移除干净的任务工作区，任务记录和分支已保留。", nil
		}
		return fmt.Sprintf("已删除 %d 条任务记录，工作区和分支未改动。", len(ids)), nil
	}, nil
}

func taskHistoryCommand(action string, args []string) error {
	if action == "history" {
		if len(args) != 0 {
			return errors.New("tasks history 不接受额外参数")
		}
		_, file, err := flowProject()
		if err != nil {
			return err
		}
		data, err := flowProjectState(file)
		if err != nil {
			return err
		}
		tasks := obj(data["tasks"])
		for _, id := range sortedTaskKeys(tasks) {
			item := obj(tasks[id])
			if status := historyPhase(item); status != "" {
				fmt.Printf("#%s · %s · %s\n", id, stageText(status), shortString(str(item["base"]), 12))
			}
		}
		return nil
	}
	if len(args) < 1 || len(args) > 2 || len(args) == 2 && args[1] != "--confirm" {
		return errors.New("用法：tasks delete ID [--confirm] 或 tasks purge cancelled|done|all [--confirm]")
	}
	id, phase := args[0], ""
	if action == "purge" {
		id, phase = "", args[0]
	}
	summary, execute, err := taskHistoryPlan(action, id, phase)
	if err != nil {
		return err
	}
	if len(args) == 1 {
		root, _ := repoTop()
		fmt.Println("仅预览 ·", filepath.Base(root), summary, "添加 --confirm 才执行。")
		return nil
	}
	message, err := execute()
	if err == nil {
		fmt.Println(message)
	}
	return err
}
