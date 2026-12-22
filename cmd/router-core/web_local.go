package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
)

const webLocalIDPrefix = "本项目-"

var webLocalSelfPath = selfPath

type webLocalPlanState struct {
	root, file, key string
	head            M
	task            M
	dev, review     int
}

func webLocalResult(reason, advice string, actions ...string) M {
	return M{"reason": reason, "advice": advice, "actions": actions}
}

// webLocalInfo only returns fixed, presentation-safe explanations. Stored
// reasons may contain project output or paths, so they are never returned.
func webLocalInfo(j taskRow) M {
	if j.localRoot == "" || !decimalID(j.localKey) {
		return webLocalResult("本机任务信息不可用。", "刷新工作台后重试。")
	}
	root, err := webResolveRoot(j.localRoot)
	if err != nil || root != j.localRoot {
		return webLocalResult("项目目录不可用。", "确认项目仍可访问后刷新工作台。", "inspect")
	}
	file := localProjectPath(root)
	task, err := flowStateTask(file, j.localKey)
	if err != nil {
		return webLocalResult("任务详情暂不可用。", "解锁 vault 后刷新工作台。", "inspect")
	}

	if historyPhase(task) != "" {
		actions := []string{"inspect"}
		if held(webFlowLock(file, j.localKey)) {
			result := webLocalResult("任务已结束，工作区仍被占用。", "请在执行进程退出后刷新。", actions...)
			result["attempts"] = flowAttemptView(task, false)
			return result
		}
		actions = append(actions, "delete")
		advice := "删除只移除任务记录，保留 Git 分支和工作区。"
		if path, _, e := flowTreeInfo(file, j.localKey); e == nil && lexists(path) {
			if _, e = cleanTaskTree(root, file, j.localKey); e == nil {
				actions = append(actions, "cleanup")
				advice = "可先清理干净的工作区。删除记录不会移除工作区或分支。"
			} else {
				advice = "工作区有修改或无法核对，已禁止清理。删除记录仍会保留文件。"
			}
		}
		result := webLocalResult("", advice, actions...)
		result["attempts"] = flowAttemptView(task, false)
		return result
	}
	phase := str(task["phase"])
	if phase == "" {
		phase = "created"
	}
	locked := held(webFlowLock(file, j.localKey))
	orphaned := activePhase(phase) && !locked
	storedError := strings.TrimSpace(str(task["reason"])) != ""
	attempts := flowAttemptView(task, orphaned)

	parts := []string{}
	switch {
	case orphaned && storedError:
		parts = append(parts, "任务没有运行锁；"+webLocalStoredReason(str(task["reason"])))
	case orphaned:
		parts = append(parts, "上次执行中断，任务没有运行锁。")
	case storedError:
		if failure := webTaskFailure(task); failure.summary != "" {
			parts = append(parts, failure.summary+"。")
		} else {
			parts = append(parts, webLocalStoredReason(str(task["reason"])))
		}
	case locked && (activePhases[phase] || phase == "queued"):
		parts = append(parts, "任务当前正在运行。")
	case locked:
		parts = append(parts, "任务工作区操作正在进行。")
	}

	checkpoint, checkErr := flowCheckpoint(root)
	moved := checkErr != nil || task["base"] != checkpoint["base"] || task["branch"] != checkpoint["branch"]
	if moved {
		parts = append(parts, "当前分支或提交已偏离任务检查点。")
	}

	dirty := false
	changeSummary := ""
	worktreeExists := false
	path, _, treeErr := flowTreeInfo(file, j.localKey)
	if treeErr == nil {
		if _, statErr := os.Lstat(path); statErr == nil {
			worktreeExists = true
			checked, checkTreeErr := flowCheckTree(root, file, j.localKey)
			if checkTreeErr != nil || checked != path {
				dirty = true // includes an invalid or foreign worktree
			} else if status, statusErr := flowGit(path, "status", "--porcelain", "--untracked-files=normal"); statusErr != nil {
				dirty = true
			} else if len(status) > 0 {
				dirty = true
				changeSummary = webChangeSummary(status)
			}
		}
	}
	if dirty {
		parts = append(parts, "任务工作区有未核对的变更。")
	}
	verifyRoot, verifyBase := root, str(task["base"])
	if worktreeExists && !dirty {
		verifyRoot = path
		verifyBase = ""
	}
	verifyMissing := !webVerifyAvailable(verifyRoot, verifyBase)
	if verifyMissing {
		parts = append(parts, "任务基准没有可用的 scripts/verify。草稿仍可保存。")
	}
	readyValid := true
	readyCheckpoint := false
	if phase == "ready" {
		if readyErr := flowValidateReviewedTask(root, file, j.localKey, task, checkpoint); readyErr != nil {
			readyValid = false
			parts = append(parts, webLocalReadyStatus(readyErr))
			if !locked && !moved && !verifyMissing {
				state := webLocalPlanState{root: root, file: file, key: j.localKey, head: checkpoint, task: task}
				_, readyErr = webRecoveryChanges(state, false)
				readyCheckpoint = readyErr == nil
			}
		}
	}
	if len(parts) == 0 {
		switch phase {
		case "created":
			parts = append(parts, "任务草稿已保存，尚未执行。")
		case "queued":
			if waiting := webLocalWaitingReason(str(task["waiting_reason"])); waiting != "" {
				parts = append(parts, waiting+"。")
			} else {
				parts = append(parts, "任务已排队，等待本机调度器。")
			}
		case "paused":
			parts = append(parts, "任务已暂停。")
		case "ready":
			parts = append(parts, "任务已通过验收，尚未标记完成。")
		case "done":
			parts = append(parts, "任务已完成。")
		case "cancelled":
			parts = append(parts, "任务已取消。")
		default:
			parts = append(parts, "任务当前阶段："+cleanUI(phase)+"。")
		}
	}

	doneEligible := phase == "ready" && readyValid && !locked && !moved
	actions := webLocalActions(phase, locked, moved, verifyMissing, doneEligible, readyCheckpoint)
	advice := ""
	switch {
	case locked:
		advice = "等待当前操作结束，再刷新任务状态。"
	case moved:
		advice = "请按最新提交创建草稿。原任务和工作区会保留。"
	case verifyMissing:
		advice = "可以保存草稿；执行前先在项目中提供受 Git 管理的可执行 scripts/verify。"
	case phase == "ready" && !readyValid && readyCheckpoint:
		advice = "审查后工作区内容已变化。先检查改动，再核对并接管当前检查点，然后重新验收。"
	case phase == "ready" && !readyValid:
		advice = "审查记录无法与当前工作区核对。检查工作区，必要时按当前提交复制需求。"
	case dirty:
		advice = "先检查工作区变更，再重试或创建新草稿。"
	case orphaned || storedError:
		advice = "核对任务工作区后可重试，或在当前 HEAD 创建新草稿。"
	case phase == "created":
		advice = "可修改草稿、加入队列或启动任务。"
	case phase == "queued":
		advice = "可等待调度器执行，或暂停、取消任务。"
	case phase == "paused" || phase == "blocked":
		advice = "可检查工作区后重试或加入队列。"
	case phase == "ready":
		advice = "检查变更摘要后，可标记完成。"
	default:
		advice = "检查任务工作区，再选择可用操作。"
	}
	result := webLocalResult(strings.Join(parts, " "), advice, actions...)
	result["changes"] = changeSummary
	result["attempts"] = attempts
	if phase == "queued" {
		result["waitingReason"] = webLocalWaitingReason(str(task["waiting_reason"]))
	} else {
		result["waitingReason"] = ""
	}
	if !locked && (moved || phase == "blocked" || phase == "failed" || orphaned || phase == "paused" || verifyMissing) {
		webLocalRecovery(webLocalPlanState{root: root, file: file, key: j.localKey, head: checkpoint, task: task}, result, moved, dirty, worktreeExists, verifyMissing)
	}
	return result
}

func webChangeSummary(status []byte) string {
	var added, deleted, changed int
	for _, line := range strings.Split(string(status), "\n") {
		if len(line) < 3 {
			continue
		}
		switch flags := line[:2]; {
		case flags == "??" || strings.Contains(flags, "A"):
			added++
		case strings.Contains(flags, "D"):
			deleted++
		default:
			changed++
		}
	}
	return fmt.Sprintf("工作区变更 · 新增 %d 项 · 修改 %d 项 · 删除 %d 项", added, changed, deleted)
}

const webUnknownReason = "最近一次操作未通过，详细错误已隐藏。"

func webLocalStoredReason(reason string) string {
	if code := webCodexExit.FindStringSubmatch(strings.TrimSpace(reason)); len(code) > 1 {
		return "上次 Codex 进程异常退出，退出码 " + code[1] + "。没有更具体的错误记录。"
	}
	switch strings.TrimSpace(reason) {
	case "已核对工作区":
		return "已保存工作区检查点，等待继续执行。"
	case "项目目录不可用":
		return "项目目录不可用。"
	case "重复中断，需人工确认工作区":
		return "任务连续中断，需要人工检查工作区。"
	case "请核对基准提交、工作区及账号":
		return "任务启动条件未通过，需要核对工作区和账号。"
	case "任务工作区已变化，核对后可用 tasks checkpoint ID 接管":
		return "任务工作区在上次检查后发生变化。"
	case "任务提交已变化，停止执行", "任务基准提交已变化":
		return "任务工作区提交与保存的检查点不一致。"
	case "验证入口已修改，需人工审查", "任务基准缺少受版本管理的可执行验证入口":
		return "任务验证入口缺失或发生变化。"
	case "工作区未变化，停止重复执行":
		return "上次执行没有产生新的工作区变更。"
	case "没有待交付的变更":
		return "上次执行没有留下可交付变更。"
	case "达到 Token 预算，停止后续调用", "模型未返回用量，暂停后续调用",
		"快速验证改变了工作内容", "验收期间工作内容已变化", "审查期间文件已变化", "工作区已变化",
		"审查格式异常", "审查问题格式异常", "未收到有效的审查报告", "任务启动失败":
		return strings.TrimSpace(reason) + "。"
	default:
		return webUnknownReason
	}
}

func webLocalWaitingReason(reason string) string {
	switch reason {
	case "等待 CPU 负载下降", "等待内存压力下降", "等待可用账号或额度", "等待账号额度恢复", "等待开发账号额度", "等待审查账号额度", "等待可用账号":
		return reason
	default:
		return ""
	}
}

func webLocalActions(phase string, locked, moved, verifyMissing, doneEligible, readyCheckpoint bool) []string {
	if finalPhases[phase] {
		return []string{"inspect"}
	}
	if locked {
		actions := []string{"inspect", "cancel"}
		if activePhases[phase] || phase == "queued" {
			actions = append(actions, "pause")
		}
		return actions
	}
	if moved {
		actions := []string{"inspect", "recreate", "cancel"}
		if activePhase(phase) || phase == "queued" {
			actions = append(actions, "pause")
		}
		return actions
	}
	if phase == "queued" {
		return []string{"inspect", "pause", "cancel"}
	}
	if phase == "created" {
		if verifyMissing {
			return []string{"draft", "inspect", "cancel"}
		}
		return []string{"draft", "queue", "run", "inspect", "cancel"}
	}
	if phase == "ready" {
		actions := []string{"inspect"}
		if readyCheckpoint {
			actions = append(actions, "checkpoint")
		}
		if doneEligible {
			actions = append(actions, "done")
		}
		return append(actions, "cancel")
	}
	if verifyMissing {
		actions := []string{"inspect", "cancel"}
		if activePhase(phase) {
			actions = append(actions, "pause")
		}
		return actions
	}
	actions := []string{"inspect", "cancel"}
	if phase == "paused" || phase == "blocked" {
		actions = append(actions, "retry", "queue")
	} else if phase == "failed" || activePhase(phase) {
		actions = append(actions, "retry")
	}
	if activePhase(phase) {
		actions = append(actions, "pause")
	}
	return actions
}

func webLocalReadyStatus(err error) string {
	if err == nil {
		return ""
	}
	switch err.Error() {
	case "任务工作区已偏离验收记录，核对后可重试":
		return "审查通过后工作区内容已变化，不能直接标记完成。"
	case "任务基准或分支已变化，不能交付", "任务工作区基准已变化，不能交付":
		return "当前任务基准或分支已变化，不能直接标记完成。"
	case "任务工作区不可用，不能交付":
		return "任务工作区无法核对，不能直接标记完成。"
	case "任务缺少匹配的验收记录，不能交付":
		return "任务缺少与当前工作区匹配的验收记录，不能直接标记完成。"
	default:
		return "任务验收记录与当前状态无法核对，不能直接标记完成。"
	}
}

func webResolveRoot(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("invalid project")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", errors.New("invalid project")
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", errors.New("invalid project")
	}
	root, err := gitAt(resolved, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", errors.New("invalid project")
	}
	root, err = filepath.EvalSymlinks(strings.TrimSpace(root))
	if err != nil || filepath.Clean(root) != filepath.Clean(resolved) {
		return "", errors.New("invalid project")
	}
	return root, nil
}

func webFlowLock(file, key string) string {
	return strings.TrimSuffix(file, filepath.Ext(file)) + "." + key + ".lock"
}

func webLocalTaskID(id string) (string, error) {
	key, ok := strings.CutPrefix(id, webLocalIDPrefix)
	if !ok || !decimalID(key) {
		return "", errors.New("任务编号无效")
	}
	return key, nil
}

func webVerifyAvailable(root, base string) bool {
	if base == "" {
		entry := filepath.Join(root, "scripts", "verify")
		info, err := os.Lstat(entry)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0111 == 0 {
			return false
		}
		tracked, err := flowGit(root, "ls-files", "--error-unmatch", "--", "scripts/verify")
		return err == nil && strings.TrimSpace(string(tracked)) == "scripts/verify"
	}
	entry, err := flowGit(root, "ls-tree", base, "--", "scripts/verify")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(strings.TrimSpace(string(entry)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 4 && fields[0] == "100755" && fields[3] == "scripts/verify" {
			return true
		}
	}
	return false
}

func webLocalPlan(action, id, title, accept string, dev, review int) (string, func() (string, error), error) {
	allowed := map[string]bool{"draft": true, "queue": true, "run": true, "pause": true, "cancel": true, "retry": true, "recreate": true, "carry": true, "checkpoint": true, "inspect": true, "done": true}
	if !allowed[action] {
		return "", nil, errors.New("不支持的本机任务操作")
	}
	root, err := repoTop()
	if err != nil {
		return "", nil, errors.New("当前目录不是可用的本机 Git 项目")
	}
	root, err = webResolveRoot(root)
	if err != nil {
		return "", nil, errors.New("当前项目目录不可用")
	}
	file := localProjectPath(root)
	checkpoint, err := flowCheckpoint(root)
	if err != nil {
		return "", nil, errors.New("无法读取当前项目检查点")
	}
	if action != "inspect" && !isUnlocked() {
		return "", nil, errLocked
	}
	key := ""
	var task M
	if id != "" {
		key, err = webLocalTaskID(id)
		if err != nil {
			return "", nil, err
		}
		task, err = flowStateTask(file, key)
		if err != nil {
			return "", nil, errors.New("本机任务不可用")
		}
	}
	if id == "" && action != "draft" && action != "queue" && action != "run" {
		return "", nil, errors.New("此操作需要现有任务")
	}
	if id != "" && (action == "queue" || action == "run" || action == "retry") && held(webFlowLock(file, key)) {
		return "", nil, errors.New("任务当前正在运行")
	}

	state := webLocalPlanState{root: root, file: file, key: key, head: webCopyMap(checkpoint), task: webCopyMap(task)}
	phase := str(task["phase"])
	if phase == "" && task != nil {
		phase = "created"
	}
	if id != "" && (task["done"] == true || finalPhases[phase]) && action != "inspect" {
		return "", nil, errors.New("任务已结束")
	}

	label, acceptance := strings.TrimSpace(title), strings.TrimSpace(accept)
	if action == "draft" || id == "" {
		if !flowLabelValid(label) {
			return "", nil, errors.New("请填写 1 到 500 个可打印字符的任务描述")
		}
		if acceptance != "" && !flowLabelValid(acceptance) {
			return "", nil, errors.New("验收条件无效")
		}
	}

	switch action {
	case "draft":
		if id != "" {
			if phase != "created" || held(webFlowLock(file, key)) {
				return "", nil, errors.New("仅可编辑尚未运行的草稿")
			}
			if path, _, treeErr := flowTreeInfo(file, key); treeErr == nil && lexists(path) {
				return "", nil, errors.New("任务已有工作区，不能改写草稿")
			}
			if task["base"] != checkpoint["base"] || task["branch"] != checkpoint["branch"] {
				return "", nil, errors.New("任务检查点已变化，请重新创建草稿")
			}
			state.key = key
			return webLocalPlanSummary(action, state), webLocalExecuteDraft(state, label, acceptance), nil
		}
		return webLocalPlanSummary(action, state), webLocalExecuteNew(state, label, acceptance, false, 0, 0), nil

	case "queue", "run":
		if id != "" {
			if task["base"] != checkpoint["base"] || task["branch"] != checkpoint["branch"] {
				return "", nil, errors.New("任务检查点已变化，请复制要求到当前 HEAD")
			}
			if action == "queue" && phase != "created" && phase != "paused" && phase != "blocked" {
				return "", nil, errors.New("仅可排队新建、暂停或阻塞的任务")
			}
			if action == "run" && phase != "created" {
				return "", nil, errors.New("已有任务请使用 retry 或 queue")
			}
		} else if phase != "" {
			return "", nil, errors.New("任务状态异常")
		}
		if !webVerifyAvailable(root, str(checkpoint["base"])) {
			return "", nil, errors.New("当前 HEAD 缺少受 Git 管理的可执行 scripts/verify；草稿仍可保存")
		}
		if action == "queue" {
			state.dev, state.review, err = webLocalQueueAccounts(task, dev, review)
		} else {
			state.dev, state.review, err = webLocalAccounts(task, dev, review)
		}
		if err != nil {
			return "", nil, err
		}
		if id == "" {
			return webLocalPlanSummary(action, state), webLocalExecuteNew(state, label, acceptance, action == "queue", state.dev, state.review), nil
		}
		if action == "queue" {
			return webLocalPlanSummary(action, state), webLocalExecuteQueue(state), nil
		}
		return webLocalPlanSummary(action, state), webLocalExecuteRun(state, false), nil

	case "retry":
		if !map[string]bool{"blocked": true, "paused": true, "failed": true, "starting": true, "editing": true, "verifying": true, "reviewing": true}[phase] {
			return "", nil, errors.New("此任务当前不需要重试")
		}
		if task["base"] != checkpoint["base"] || task["branch"] != checkpoint["branch"] {
			return "", nil, errors.New("任务检查点已变化，请复制要求到当前 HEAD")
		}
		if !webVerifyAvailable(root, str(checkpoint["base"])) {
			return "", nil, errors.New("当前 HEAD 缺少受 Git 管理的可执行 scripts/verify")
		}
		state.dev, state.review, err = webLocalAccounts(task, dev, review)
		if err != nil {
			return "", nil, err
		}
		return webLocalPlanSummary(action, state), webLocalExecuteRun(state, true), nil

	case "carry", "checkpoint":
		if action == "checkpoint" && phase == "ready" {
			if task["base"] != checkpoint["base"] || task["branch"] != checkpoint["branch"] {
				return "", nil, errors.New("任务基准已变化，不能接管检查点")
			}
			if flowValidateReviewedTask(root, file, key, task, checkpoint) == nil {
				return "", nil, errors.New("已通过验收的任务不需要接管检查点")
			}
			return webLocalReadyCheckpointPlan(state)
		}
		return webRecoveryPlan(state, action == "carry")
	case "recreate":
		if id == "" {
			return "", nil, errors.New("复制草稿需要现有任务")
		}
		if held(webFlowLock(file, key)) {
			return "", nil, errors.New("任务当前正在运行")
		}
		if task["base"] == checkpoint["base"] && task["branch"] == checkpoint["branch"] {
			return "", nil, errors.New("任务仍基于当前 HEAD，无需重建")
		}
		label = strings.TrimSpace(str(task["label"]))
		acceptance = strings.TrimSpace(str(task["accept"]))
		if !flowLabelValid(label) || acceptance != "" && !flowLabelValid(acceptance) {
			return "", nil, errors.New("原任务内容不可安全复制")
		}
		return fmt.Sprintf("复制基准 %s 的任务要求到当前 HEAD %s 的新草稿；旧任务不变。", shortString(str(task["base"]), 12), shortString(str(checkpoint["base"]), 12)), webLocalExecuteNew(state, label, acceptance, false, 0, 0), nil

	case "pause", "cancel", "done":
		if id == "" {
			return "", nil, errors.New("此操作需要现有任务")
		}
		if action == "done" && phase != "ready" {
			return "", nil, errors.New("仅可完成已通过验收的任务")
		}
		if action == "done" {
			if err = flowValidateReviewedTask(root, file, key, task, checkpoint); err != nil {
				return "", nil, err
			}
		}
		return webLocalPlanSummary(action, state), webLocalExecuteStateChange(state, action), nil

	case "inspect":
		if id == "" {
			return "", nil, errors.New("inspect 需要现有任务")
		}
		summary := webLocalPlanSummary(action, state)
		if path, err := flowCheckTree(state.root, state.file, state.key); err == nil {
			if status, err := flowGit(path, "status", "--porcelain", "--untracked-files=all"); err == nil && len(status) > 0 {
				summary += "\n" + webRecoverySummary(status)
			}
		}
		return summary, webLocalExecuteInspect(state), nil
	}
	return "", nil, errors.New("不支持的本机任务操作")
}

func webCopyMap(in M) M {
	if in == nil {
		return nil
	}
	out := M{}
	for key, value := range in {
		out[key] = value
	}
	return out
}

func webLocalPlanSummary(action string, state webLocalPlanState) string {
	base := shortString(str(state.head["base"]), 12)
	if action == "queue" || action == "run" || action == "retry" {
		when := "启动时"
		if action == "queue" {
			when = "调度器执行时"
		}
		return fmt.Sprintf("开发账号 %s，审查账号 %s；基准 %s。%s会向选定模型提供方发送任务要求和工作区上下文，运行项目 scripts/verify，并调用审查账号执行只读审查。", accountLabel(state.dev), accountLabel(state.review), base, when)
	}
	if action == "draft" {
		return fmt.Sprintf("只在本机加密任务库保存草稿；基准 %s。不调用模型或项目脚本。", base)
	}
	return fmt.Sprintf("基准 %s。此操作只更新或读取本机任务数据。", base)
}

func webLocalAccounts(task M, dev, review int) (int, int, error) {
	storedDev, storedReview := num(task["account"]), num(task["review_account"])
	if storedDev > 0 && dev > 0 && storedDev != dev {
		return 0, 0, errors.New("请使用任务原开发账号")
	}
	if storedReview > 0 && review > 0 && storedReview != review {
		return 0, 0, errors.New("请使用任务原审查账号")
	}
	if storedDev > 0 {
		dev = storedDev
	}
	chosenDev, err := flowChooseAccount(dev)
	if err != nil {
		return 0, 0, errors.New("开发账号不可用")
	}
	if storedReview > 0 {
		review = storedReview
	} else if review == 0 {
		// Use the same distinct-account preference as the local wizard, resolving
		// the selection without an online quota request during preview.
		all, e := accountCapacities(false, true)
		if e != nil {
			return 0, 0, errors.New("无法核对本机账号")
		}
		_, review, _ = rolePair(all, chosenDev, 0)
		if review == 0 {
			return 0, 0, errors.New("没有可用的审核账号")
		}
	}
	chosenReview, err := flowChooseAccount(review)
	if err != nil {
		return 0, 0, errors.New("审查账号不可用")
	}
	return chosenDev, chosenReview, nil
}

// Queue previews keep automatic roles unresolved. localTick selects from live
// quota data when the task is dispatched, while explicit pins remain encrypted
// with the task.
func webLocalQueueAccounts(task M, dev, review int) (int, int, error) {
	storedDev, storedReview := num(task["account"]), num(task["review_account"])
	if storedDev > 0 && dev > 0 && storedDev != dev {
		return 0, 0, errors.New("请使用任务原开发账号")
	}
	if storedReview > 0 && review > 0 && storedReview != review {
		return 0, 0, errors.New("请使用任务原审查账号")
	}
	if storedDev > 0 {
		dev = storedDev
	}
	if storedReview > 0 {
		review = storedReview
	}
	all, err := accountCapacities(false, false)
	if err != nil {
		return 0, 0, errors.New("无法核对本机账号")
	}
	if dev == 0 && review == 0 {
		return 0, 0, nil
	}
	if _, _, ok := rolePair(all, dev, review); !ok {
		return 0, 0, errors.New("请检查可用账号")
	}
	return dev, review, nil
}

func webLocalRevalidate(state webLocalPlanState, requireUnlocked, allowBusy bool) (M, error) {
	root, err := repoTop()
	if err != nil || filepath.Clean(root) != filepath.Clean(state.root) {
		return nil, errors.New("当前项目已变化，请重新预览")
	}
	checkpoint, err := flowCheckpoint(root)
	if err != nil || !reflect.DeepEqual(checkpoint, state.head) {
		return nil, errors.New("项目分支或 HEAD 已变化，请重新预览")
	}
	if (requireUnlocked || protected()) && !isUnlocked() {
		return nil, errLocked
	}
	if state.key == "" {
		return nil, nil
	}
	if !allowBusy && held(webFlowLock(state.file, state.key)) {
		return nil, errors.New("任务当前正在运行")
	}
	current, err := flowStateTask(state.file, state.key)
	if err != nil || !reflect.DeepEqual(current, state.task) {
		return nil, errors.New("任务状态已变化，请重新预览")
	}
	return current, nil
}

func webLocalWriteNew(state webLocalPlanState, label, accept string, queued bool, dev, review int) (string, error) {
	if !isUnlocked() {
		return "", errLocked
	}
	key := ""
	err := withConfigLock(func() error {
		currentRoot, e := repoTop()
		if e != nil || filepath.Clean(currentRoot) != filepath.Clean(state.root) {
			return errors.New("当前项目已变化")
		}
		checkpoint, e := flowCheckpoint(currentRoot)
		if e != nil || !reflect.DeepEqual(checkpoint, state.head) {
			return errors.New("项目分支或 HEAD 已变化")
		}
		data, e := flowProjectState(state.file)
		if e != nil {
			return e
		}
		tasks := obj(data["tasks"])
		key, e = flowNextID(data)
		if e != nil {
			return e
		}
		item := M{"done": false, "label": label, "phase": "created"}
		for k, v := range checkpoint {
			item[k] = v
		}
		if accept != "" {
			item["accept"] = accept
		}
		if protected() {
			item["project"] = state.root
		}
		if dev > 0 {
			item["account"] = dev
		}
		if review > 0 {
			item["review_account"] = review
		}
		if queued {
			chosenDev, chosenReview, accountErr := webLocalQueueAccounts(nil, dev, review)
			if accountErr != nil || chosenDev != dev || chosenReview != review {
				return errors.New("选定账号状态已变化")
			}
			item["background"], item["phase"], item["queued_at"], item["reason"], item["recoveries"] = true, "queued", nowSecs(), "", 0
			item["waiting_reason"] = ""
		}
		tasks[key] = item
		return flowSave(state.file, data)
	})
	if err != nil {
		return "", webSafeLocalError(err)
	}
	return key, nil
}

func webLocalExecuteNew(state webLocalPlanState, label, accept string, queued bool, dev, review int) func() (string, error) {
	return func() (string, error) {
		if _, err := webLocalRevalidate(state, true, false); err != nil {
			return "", webSafeLocalError(err)
		}
		key, err := webLocalWriteNew(state, label, accept, queued, dev, review)
		if err != nil {
			return "", err
		}
		if queued {
			return webQueueResult(key), nil
		}
		if state.key != "" { // recreate makes a new draft and never mutates the source.
			return "已在当前提交创建新草稿 #" + key + "，原任务保持不变。", nil
		}
		if state.dev > 0 {
			state.key = key
			state.task, err = flowStateTask(state.file, key)
			if err != nil || num(state.task["account"]) != dev || num(state.task["review_account"]) != review {
				return "新任务已保存；启动未完成，请检查任务状态。", errors.New("新任务状态校验失败")
			}
			if out, runErr := webLocalExecuteRun(state, false)(); runErr != nil {
				return "新任务 #" + key + " 已保存；启动未完成，请检查任务状态。", runErr
			} else {
				return "新任务 #" + key + " 已建立并执行。 " + out, nil
			}
		}
		return "本机草稿 #" + key + " 已创建。", nil
	}
}

func webLocalExecuteDraft(state webLocalPlanState, label, accept string) func() (string, error) {
	return func() (string, error) {
		if _, err := webLocalRevalidate(state, true, false); err != nil {
			return "", webSafeLocalError(err)
		}
		err := withConfigLock(func() error {
			data, e := flowProjectState(state.file)
			if e != nil {
				return e
			}
			current, e := flowGetTask(data, state.key)
			if e != nil || !reflect.DeepEqual(current, state.task) {
				return errors.New("任务状态已变化")
			}
			current["label"], current["phase"], current["review"] = label, "created", nil
			if accept == "" {
				delete(current, "accept")
			} else {
				current["accept"] = accept
			}
			current["reason"] = ""
			return flowSave(state.file, data)
		})
		if err != nil {
			return "", webSafeLocalError(err)
		}
		return "本机草稿已更新。", nil
	}
}

func webQueueResult(key string) string {
	msg := "本机任务 #" + key + " 已排队。"
	if !held(privatePath("scheduler.lock")) {
		msg += "调度器未运行，请先启动本机调度服务。"
	}
	return msg
}

func webLocalExecuteQueue(state webLocalPlanState) func() (string, error) {
	return func() (string, error) {
		if _, err := webLocalRevalidate(state, true, false); err != nil {
			return "", webSafeLocalError(err)
		}
		err := withConfigLock(func() error {
			data, e := flowProjectState(state.file)
			if e != nil {
				return e
			}
			current, e := flowGetTask(data, state.key)
			if e != nil || !reflect.DeepEqual(current, state.task) {
				return errors.New("任务状态已变化")
			}
			if current["base"] != state.head["base"] || current["done"] == true || current["phase"] != "created" && current["phase"] != "paused" && current["phase"] != "blocked" {
				return errors.New("任务不再符合排队条件")
			}
			current["background"], current["phase"], current["queued_at"], current["reason"], current["recoveries"] = true, "queued", nowSecs(), "", 0
			chosenDev, chosenReview, accountErr := webLocalQueueAccounts(current, state.dev, state.review)
			if accountErr != nil || chosenDev != state.dev || chosenReview != state.review {
				return errors.New("选定账号状态已变化")
			}
			if state.dev > 0 {
				current["account"] = state.dev
			} else {
				delete(current, "account")
			}
			if state.review > 0 {
				current["review_account"] = state.review
			} else {
				delete(current, "review_account")
			}
			current["waiting_reason"] = ""
			return flowSave(state.file, data)
		})
		if err != nil {
			return "", webSafeLocalError(err)
		}
		return webQueueResult(state.key), nil
	}
}

func webLocalExecuteRun(state webLocalPlanState, retry bool) func() (string, error) {
	return func() (string, error) {
		if _, err := webLocalRevalidate(state, true, false); err != nil {
			return "", webSafeLocalError(err)
		}
		if d, r, err := webLocalAccounts(state.task, state.dev, state.review); err != nil || d != state.dev || r != state.review {
			return "", errors.New("选定账号状态已变化，请重新预览")
		}
		verb := "run"
		if retry {
			verb = "retry"
		}
		command := exec.Command(webLocalSelfPath(), "-a", strconv.Itoa(state.dev), verb, state.key, "--review-account", strconv.Itoa(state.review), "--execute")
		command.Dir = state.root
		command.Env = os.Environ()
		if err := command.Run(); err != nil {
			if current, e := flowStateTask(state.file, state.key); e == nil && str(current["reason"]) != "" {
				return "", errors.New(webLocalStoredReason(str(current["reason"])) + " 请查看任务详情中的处理建议。")
			}
			return "", errors.New("本机任务未启动，请在任务详情核对基准、改动和账号")
		}
		return "本机任务执行已结束，请查看任务状态。", nil
	}
}

func webLocalExecuteStateChange(state webLocalPlanState, action string) func() (string, error) {
	return func() (string, error) {
		// Pause and cancel are allowed while a worker owns its lock. State identity
		// still has to match, so a stale confirmation cannot affect a later task.
		root, err := repoTop()
		if err != nil || filepath.Clean(root) != filepath.Clean(state.root) {
			return "", errors.New("当前项目已变化，请重新预览")
		}
		checkpoint, err := flowCheckpoint(root)
		if err != nil || !reflect.DeepEqual(checkpoint, state.head) {
			return "", errors.New("项目分支或 HEAD 已变化，请重新预览")
		}
		if !isUnlocked() {
			return "", errLocked
		}
		err = withConfigLock(func() error {
			data, e := flowProjectState(state.file)
			if e != nil {
				return e
			}
			current, e := flowGetTask(data, state.key)
			if e != nil || !reflect.DeepEqual(current, state.task) {
				return errors.New("任务状态已变化")
			}
			if finalPhases[str(current["phase"])] || current["done"] == true {
				return errors.New("任务已结束")
			}
			switch action {
			case "pause":
				delete(current, "background")
				current["phase"], current["done"], current["review"] = "paused", false, nil
			case "cancel":
				delete(current, "background")
				current["phase"], current["done"], current["review"] = "cancelled", true, nil
				delete(current, "label")
				delete(current, "accept")
			case "done":
				if current["phase"] != "ready" {
					return errors.New("任务尚未通过验收")
				}
				checkpoint, checkpointErr := flowCheckpoint(state.root)
				if checkpointErr != nil {
					return checkpointErr
				}
				if checkpointErr = flowValidateReviewedTask(state.root, state.file, state.key, current, checkpoint); checkpointErr != nil {
					return checkpointErr
				}
				current["phase"], current["done"] = "done", true
				delete(current, "label")
				delete(current, "accept")
			}
			return flowSave(state.file, data)
		})
		if err != nil {
			return "", webSafeLocalError(err)
		}
		return map[string]string{"pause": "本机任务已暂停。", "cancel": "本机任务已取消。", "done": "本机任务已完成。"}[action], nil
	}
}

func webLocalReadyCheckpointPlan(state webLocalPlanState) (string, func() (string, error), error) {
	preview, err := webRecoveryChanges(state, false)
	if err != nil {
		return "", nil, err
	}
	return "审查通过后工作区内容已变化；检查当前变更并将其记录为新检查点。不会提交代码或调用模型。\n" + preview.summary, func() (string, error) {
		if _, err := webLocalRevalidate(state, true, false); err != nil {
			return "", webSafeLocalError(err)
		}
		err := withConfigLock(func() error {
			root, e := repoTop()
			if e != nil || filepath.Clean(root) != filepath.Clean(state.root) {
				return errors.New("当前项目已变化，请重新预览")
			}
			checkpoint, e := flowCheckpoint(root)
			if e != nil || !reflect.DeepEqual(checkpoint, state.head) {
				return errors.New("项目分支或 HEAD 已变化，请重新预览")
			}
			data, e := flowProjectState(state.file)
			if e != nil {
				return e
			}
			current, e := flowGetTask(data, state.key)
			if e != nil || !reflect.DeepEqual(current, state.task) || str(current["phase"]) != "ready" {
				return errors.New("任务状态已变化，请重新预览")
			}
			checked, e := webRecoveryChanges(state, false)
			if e != nil {
				return e
			}
			if checked.fingerprint != preview.fingerprint {
				return errors.New("工作区在预览后已变化，请重新预览")
			}
			current["phase"], current["done"], current["snapshot"], current["review"], current["reason"] = "paused", false, checked.fingerprint, nil, "已核对工作区"
			delete(current, "failure")
			return flowSave(state.file, data)
		})
		if err != nil {
			return "", webSafeLocalError(err)
		}
		return "已记录当前工作区检查点，可重新验收。", nil
	}, nil
}

func webLocalExecuteInspect(state webLocalPlanState) func() (string, error) {
	return func() (string, error) {
		current, err := webLocalRevalidate(state, false, true)
		if err != nil {
			return "", webSafeLocalError(err)
		}
		path, _, err := flowTreeInfo(state.file, state.key)
		if err != nil {
			return "", errors.New("任务工作区信息不可用")
		}
		if _, err = os.Lstat(path); os.IsNotExist(err) {
			return "任务尚无独立工作区。", nil
		} else if err != nil {
			return "", errors.New("任务工作区不可用")
		}
		checked, err := flowCheckTree(state.root, state.file, state.key)
		if err != nil || checked != path {
			return "", errors.New("任务工作区校验失败")
		}
		stat, err := flowGit(path, "diff", "--numstat", "HEAD")
		if err != nil {
			return "", errors.New("无法统计任务变更")
		}
		files, added, deleted := 0, 0, 0
		for _, line := range strings.Split(strings.TrimSpace(string(stat)), "\n") {
			fields := strings.SplitN(line, "\t", 3)
			if len(fields) != 3 || line == "" {
				continue
			}
			files++
			if n, parseErr := strconv.Atoi(fields[0]); parseErr == nil {
				added += n
			}
			if n, parseErr := strconv.Atoi(fields[1]); parseErr == nil {
				deleted += n
			}
		}
		untracked, err := flowGit(path, "ls-files", "--others", "--exclude-standard", "-z")
		if err != nil {
			return "", errors.New("无法统计任务变更")
		}
		for _, name := range bytes.Split(untracked, []byte{0}) {
			if len(name) != 0 {
				files++
			}
		}
		fingerprint, err := flowFingerprint(path)
		if err != nil {
			return "", errors.New("无法核对任务工作区")
		}
		latest, err := flowStateTask(state.file, state.key)
		if err != nil || !reflect.DeepEqual(latest, state.task) {
			return "", errors.New("任务状态已变化，请刷新工作台")
		}
		review := "没有可验证的通过记录"
		if current["phase"] == "ready" && str(current["review"]) != "" && str(current["review"]) == fingerprint && str(current["snapshot"]) == fingerprint {
			review = "已验收，保存的审查证据与当前工作区一致"
		} else if str(current["review"]) != "" {
			review = "保存的审查证据与当前工作区不一致"
		}
		return fmt.Sprintf("工作区变更：%d 个文件，+%d/-%d 行。审查：%s。", files, added, deleted, review), nil
	}
}

func webSafeLocalError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, errLocked) {
		return errLocked
	}
	if webSafeLocalMessages[err.Error()] {
		return err
	}
	return errors.New("本机任务操作未完成；原始错误已隐藏")
}

var webSafeLocalMessages = map[string]bool{
	"当前项目已变化，请重新预览":        true,
	"项目分支或 HEAD 已变化，请重新预览": true,
	"任务状态已变化，请重新预览":        true,
	"任务基准或分支已变化，不能交付":      true,
	"任务工作区不可用，不能交付":        true,
	"任务工作区基准已变化，不能交付":      true,
	"任务缺少匹配的验收记录，不能交付":     true,
	"任务工作区已偏离验收记录，核对后可重试":  true,
	"任务当前正在运行":             true,
	"当前项目已变化":              true,
	"项目分支或 HEAD 已变化":       true,
	"任务状态已变化":              true,
	"任务不再符合排队条件":           true,
	"任务已结束":                true,
	"任务尚未通过验收":             true,
	"本机任务执行未完成；原始日志已隐藏":    true,
}
