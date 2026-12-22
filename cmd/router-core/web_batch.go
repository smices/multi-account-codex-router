package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
)

var webBatchOfflineProjectID = digest("router-offline-synthetic-fixture")[:24]

func webBatchProjectID(root string) string {
	return digest(root)[:24]
}

func webBatchMode(mode string, offline bool) (string, error) {
	if mode == "" && offline {
		return "parallel", nil
	}
	if mode != "parallel" && mode != "serial" && mode != "chain" {
		return "", errors.New("请选择 parallel、serial 或 chain 模式")
	}
	if offline && mode != "parallel" {
		return "", errors.New("离线演练只支持 parallel 模式")
	}
	return mode, nil
}

func webBatchAllPassed(batch M) bool {
	jobs := list(batch["jobs"])
	if len(jobs) == 0 {
		return false
	}
	for _, raw := range jobs {
		job := obj(raw)
		if job == nil || str(job["phase"]) != "passed" {
			return false
		}
	}
	return true
}

func webBatchCurrentBinding(batch M) (string, string, error) {
	if batch["offline"] == true {
		if str(batch["web_project_id"]) != webBatchOfflineProjectID {
			return "", "", errors.New("离线批次绑定无效，请重新演练")
		}
		if !clusterHex40.MatchString(str(batch["base"])) {
			return "", "", errors.New("离线演练基准无效")
		}
		return webBatchOfflineProjectID, str(batch["base"]), nil
	}
	root, err := repoTop()
	if err != nil {
		return "", "", errors.New("请在原项目目录中联合验证")
	}
	head, err := gitAt(root, "rev-parse", "HEAD")
	if err != nil || !clusterHex40.MatchString(head) {
		return "", "", errors.New("无法读取当前项目基准")
	}
	return webBatchProjectID(root), head, nil
}

func webBatchIntegrationReady(batch M, projectID, head string) error {
	if !clusterHex16.MatchString(str(batch["id"])) || len(list(batch["jobs"])) == 0 {
		return errors.New("批次记录无效")
	}
	if str(batch["web_project_id"]) != projectID || str(batch["base"]) != head {
		return errors.New("项目或基准与批次不符，请在原项目和基准中重新预览")
	}
	if !webBatchAllPassed(batch) {
		return errors.New("需要全部任务先通过独立验收")
	}
	return nil
}

func webBatchPlan(action, mode string, goals []string, dev, review, target string) (string, func() (string, error), error) {
	switch action {
	case "collaborate", "parallel-rehearse":
		offline := action == "parallel-rehearse"
		plannedMode, err := webBatchMode(mode, offline)
		if err != nil {
			return "", nil, err
		}
		if offline && len(goals) == 0 {
			goals = []string{"离线演练 A", "离线演练 B"}
		}
		if len(goals) < 2 {
			return "", nil, errors.New("每个协作批次至少需要两个独立目标")
		}
		if target != "" {
			return "", nil, errors.New("批次目标只适用于联合验证")
		}
		var root, head string
		var nodes []string
		if offline {
			nodes, err = clusterNodeNames()
			if err != nil {
				return "", nil, errors.New("无法读取节点登记")
			}
		} else {
			root, head, nodes, err = webFleetContext()
			if err != nil {
				return "", nil, err
			}
		}
		if len(nodes) < 2 {
			return "", nil, errors.New("至少需要两台已登记节点")
		}
		if offline && dev == "" && review == "" {
			dev, review = nodes[0], nodes[1]
		}
		if dev == "" || review == "" || dev == review || !contains(nodes, dev) || !contains(nodes, review) {
			return "", nil, errors.New("请选择两台不同的已登记节点")
		}
		batch, err := clusterPlan(goals, []string{dev, review}, plannedMode, "codex", offline)
		if err != nil {
			return "", nil, err
		}
		projectID := webBatchProjectID(root)
		if offline {
			projectID = webBatchOfflineProjectID
		}
		batch["web_project_id"] = projectID
		if !offline {
			batch["expected_base"] = head
		}
		binding := webFleetBinding{action: action, repo: root, head: head, developer: dev, reviewer: review, nodes: append([]string(nil), nodes...)}
		baseLabel := "离线示例仓库"
		if !offline {
			baseLabel = "项目基准 " + head[:12]
		}
		var lines []string
		for _, raw := range list(batch["jobs"]) {
			job := obj(raw)
			lines = append(lines, fmt.Sprintf("#%s %s · %s → %s", str(job["job"]), webFleetSafeText(str(job["goal"]), 80), str(job["developer"]), str(job["auditor"])))
		}
		summary := fmt.Sprintf("多机协作批次 %s · %s · %s · %d 项\n%s", str(batch["id"]), plannedMode, baseLabel, len(list(batch["jobs"])), strings.Join(lines, "\n"))
		if offline {
			summary += "\n仅使用示例仓库进行并行开发、交叉审核和联合验证，不调用模型。"
		}
		batchID := str(batch["id"])
		execute := func() (string, error) {
			if !offline {
				if err := webFleetCheckBinding(binding); err != nil {
					return "", err
				}
			} else {
				currentNodes, err := clusterNodeNames()
				if err != nil || !sameWebFleetNames(binding.nodes, currentNodes) {
					return "", errors.New("节点登记已变化，请重新预览")
				}
			}
			if err := clusterRun(batch, false); err != nil {
				return "", errors.New("协作批次未全部通过，请在多机队列检查各项进度")
			}
			if offline {
				if err := clusterIntegrate(batchID); err != nil {
					return "", errors.New("离线批次的联合验证未通过")
				}
				return "并行演练批次 " + batchID + " 已通过交叉审核与联合验证", nil
			}
			return "多机协作批次 " + batchID + " 已全部通过独立审核", nil
		}
		return summary, execute, nil
	case "integrate":
		if !clusterHex16.MatchString(target) {
			return "", nil, errors.New("批次编号无效")
		}
		folder := clusterBatchDir(target)
		batch, err := readMap(filepath.Join(folder, "state.json"))
		if err != nil || str(batch["id"]) != target {
			return "", nil, errors.New("批次记录不可用")
		}
		projectID, head, err := webBatchCurrentBinding(batch)
		if err != nil {
			return "", nil, err
		}
		if err = webBatchIntegrationReady(batch, projectID, head); err != nil {
			return "", nil, err
		}
		binding, err := clusterIntegrationBinding(folder, batch)
		if err != nil {
			return "", nil, err
		}
		snapshot := cloneMap(batch)
		bindingSnapshot := cloneMap(binding)
		summary := fmt.Sprintf("联合验证批次 %s · %d 项均已通过独立审核 · 基准 %s · 在临时目录准备依赖并运行完整验证", target, len(list(batch["jobs"])), head[:12])
		if batch["offline"] == true {
			summary = fmt.Sprintf("联合验证离线演练批次 %s · %d 项均已通过独立审核 · 在示例仓库中运行完整验证", target, len(list(batch["jobs"])))
		}
		execute := func() (string, error) {
			current, err := readMap(filepath.Join(folder, "state.json"))
			if err != nil || !reflect.DeepEqual(current, snapshot) {
				err = errors.New("批次进度已变化，请重新预览")
				_ = clusterRecordIntegrationFailure(folder, snapshot, err)
				return "", err
			}
			currentProject, currentHead, err := webBatchCurrentBinding(current)
			if err != nil {
				_ = clusterRecordIntegrationFailure(folder, current, err)
				return "", err
			}
			if err = webBatchIntegrationReady(current, currentProject, currentHead); err != nil {
				_ = clusterRecordIntegrationFailure(folder, current, err)
				return "", err
			}
			currentBinding, err := clusterIntegrationBinding(folder, current)
			if err != nil || !reflect.DeepEqual(currentBinding, bindingSnapshot) {
				err = errors.New("候选包已变化，请重新预览")
				_ = clusterRecordIntegrationFailure(folder, current, err)
				return "", err
			}
			if err = clusterIntegrate(target); err != nil {
				return "", err
			}
			return "联合验证批次 " + target + " 已通过", nil
		}
		return summary, execute, nil
	default:
		return "", nil, errors.New("不支持的多机协作操作")
	}
}
