package main

import (
	"encoding/json"

	"strings"
	"time"
)

const webProgressEventLimit = 20

var webProgressActivities = map[string]bool{
	"准备隔离工作区": true,
	"模型正在处理":  true,
	"运行快速验证":  true,
	"进行独立审查":  true,
	"运行完整验证":  true,
	"等待人工交付":  true,
	"执行受阻":    true,
	"任务已暂停":   true,
	"任务已取消":   true,
	"模型调用完成":  true,
	"运行测试":    true,
	"修改工作区":   true,
	"检查工作区":   true,
	"执行命令":    true,
	"调用工具":    true,
}

// webProgress returns the small, safe telemetry projection shown by the local
// Router UI. Only fixed activity labels and aggregate counters are exposed.
func webProgress(task M) M {
	progress := obj(task["progress"])
	started := num(progress["started"])
	updated := num(progress["updated"])
	elapsed := floatValue(progress["elapsed"])
	activeSince := num(progress["active_since"])
	if activeSince > 0 {
		now := min(time.Now().Unix(), int64(updated)+3)
		if now > int64(activeSince) {
			elapsed += float64(now - int64(activeSince))
		}
	}
	if elapsed < 0 {
		elapsed = 0
	}
	activity := str(progress["activity"])
	if !webProgressActivities[activity] {
		activity = ""
	}
	if activity == "" || finalPhases[str(task["phase"])] || task["phase"] == "paused" {
		activity = webProgressActivityForPhase(str(task["phase"]))
	}
	round := num(progress["round"])
	if round == 0 {
		round = num(task["round"])
	}
	events := make([]any, 0, webProgressEventLimit)
	rawEvents := list(progress["events"])
	start := len(rawEvents) - webProgressEventLimit
	if start < 0 {
		start = 0
	}
	for _, raw := range rawEvents[start:] {
		event := obj(raw)
		text := str(event["text"])
		if !webProgressActivities[text] {
			continue
		}
		events = append(events, M{"at": num(event["at"]), "text": text})
	}
	return M{
		"started":  started,
		"updated":  updated,
		"elapsed":  elapsed,
		"round":    round,
		"tokens":   webProgressCounter(progress, "tokens"),
		"input":    webProgressCounter(progress, "input"),
		"output":   webProgressCounter(progress, "output"),
		"activity": activity,
		"events":   events,
	}
}

func webProgressCounter(progress M, key string) any {
	value, ok := progress[key]
	if !ok || value == nil {
		return nil
	}
	switch n := value.(type) {
	case int:
		if n >= 0 {
			return n
		}
	case int64:
		if n >= 0 {
			return n
		}
	case float64:
		if n >= 0 && n == float64(int(n)) {
			return int(n)
		}
	}
	return nil
}

func webProgressActivityForPhase(phase string) string {
	switch phase {
	case "queued":
		return "等待调度"
	case "starting":
		return "准备隔离工作区"
	case "editing":
		return "模型正在处理"
	case "reviewing":
		return "进行独立审查"
	case "verifying":
		return "运行快速验证"
	case "done":
		return "任务已完成"
	case "ready":
		return "等待人工交付"
	case "cancelled":
		return "任务已取消"
	case "paused":
		return "任务已暂停"
	case "blocked", "failed":
		return "执行受阻"
	default:
		return ""
	}
}

type flowProgressUsageReporter func(M) error

const flowProgressReporterKey = "_flow_progress_reporter"

const flowAttemptLimit = 12

var flowAttemptStages = map[string]bool{
	"starting": true, "editing": true, "verify_quick": true,
	"reviewing": true, "verify_full": true,
}

func flowProgressStage(activity string) string {
	switch activity {
	case "准备隔离工作区":
		return "starting"
	case "模型正在处理":
		return "editing"
	case "运行快速验证":
		return "verify_quick"
	case "进行独立审查":
		return "reviewing"
	case "运行完整验证":
		return "verify_full"
	default:
		return ""
	}
}

func flowAttemptFind(task M, id int) M {
	for _, raw := range list(task["attempts"]) {
		attempt := obj(raw)
		if num(attempt["id"]) == id {
			return attempt
		}
	}
	return nil
}

func flowAttemptChecks(attempt M) M {
	checks := obj(attempt["checks"])
	if checks == nil {
		checks = M{}
		attempt["checks"] = checks
	}
	return checks
}

func flowAttemptEvidence(attempt M, round int, check, outcome string) {
	if round < 1 || round > 100 || !map[string]bool{"quick": true, "review": true, "full": true}[check] || !map[string]bool{"passed": true, "failed": true, "rejected": true}[outcome] {
		return
	}
	rounds := list(attempt["evidence"])
	var current M
	for _, raw := range rounds {
		entry := obj(raw)
		if num(entry["round"]) == round {
			current = entry
			break
		}
	}
	if current == nil {
		current = M{"round": round}
		rounds = append(rounds, current)
	}
	current[check] = outcome
	if len(rounds) > 20 {
		rounds = rounds[len(rounds)-20:]
	}
	attempt["evidence"] = rounds
}

func flowAttemptCompleteInterrupted(task M, now int64) {
	if attempt := flowAttemptFind(task, num(task["current_attempt"])); attempt != nil && attempt["outcome"] == "running" {
		attempt["outcome"], attempt["finished"], attempt["updated"] = "interrupted", now, now
		attempt["failure"] = M{"stage": str(attempt["stage"]), "kind": "interrupted"}
	}
}

func flowAttemptBegin(task M, now int64) {
	flowAttemptCompleteInterrupted(task, now)
	id := num(task["attempt_seq"]) + 1
	if id < 1 {
		id = 1
	}
	attempt := M{
		"id": id, "started": now, "updated": now,
		"stage": "starting", "outcome": "running",
		"developer": num(task["account"]), "reviewer": num(task["review_account"]),
		"checks": M{},
	}
	attempts := append(list(task["attempts"]), attempt)
	if len(attempts) > flowAttemptLimit {
		attempts = attempts[len(attempts)-flowAttemptLimit:]
	}
	task["attempts"], task["attempt_seq"], task["current_attempt"] = attempts, id, id
}

func flowAttemptStage(task M, stage string, round int, now int64) {
	if !flowAttemptStages[stage] {
		return
	}
	attempt := flowAttemptFind(task, num(task["current_attempt"]))
	if attempt == nil || attempt["outcome"] != "running" {
		return
	}
	checks := flowAttemptChecks(attempt)
	previous := str(attempt["stage"])
	if previous == "verify_quick" && stage == "reviewing" {
		checks["quick"] = "passed"
		flowAttemptEvidence(attempt, num(attempt["round"]), "quick", "passed")
	}
	if previous == "reviewing" && stage == "verify_full" {
		checks["review"] = "passed"
		flowAttemptEvidence(attempt, num(attempt["round"]), "review", "passed")
	}
	if stage == "editing" {
		switch previous {
		case "verify_quick":
			checks["quick"] = "failed"
			flowAttemptEvidence(attempt, num(attempt["round"]), "quick", "failed")
		case "reviewing":
			checks["review"] = "rejected"
			flowAttemptEvidence(attempt, num(attempt["round"]), "review", "rejected")
		case "verify_full":
			checks["full"] = "failed"
			flowAttemptEvidence(attempt, num(attempt["round"]), "full", "failed")
		}
	}
	attempt["stage"], attempt["updated"] = stage, now
	if round > 0 {
		attempt["round"] = round
	}
}

func flowAttemptUsage(task M, usage M, now int64) {
	attempt := flowAttemptFind(task, num(task["current_attempt"]))
	if attempt == nil || attempt["outcome"] != "running" || usage["reported"] != true {
		return
	}
	for _, key := range []string{"tokens", "input", "output"} {
		if value := webProgressCounter(usage, key); value != nil {
			attempt[key] = value
		}
	}
	attempt["updated"] = now
}

func flowAttemptFinish(task M, activity string, now int64) {
	attempt := flowAttemptFind(task, num(task["current_attempt"]))
	if attempt == nil || attempt["outcome"] != "running" {
		return
	}
	outcome := "failed"
	switch str(task["phase"]) {
	case "ready":
		outcome = "passed"
	case "paused":
		outcome = "paused"
	case "cancelled":
		outcome = "cancelled"
	}
	checks := flowAttemptChecks(attempt)
	if outcome == "passed" {
		checks["quick"], checks["review"], checks["full"] = "passed", "passed", "passed"
		round := num(attempt["round"])
		flowAttemptEvidence(attempt, round, "quick", "passed")
		flowAttemptEvidence(attempt, round, "review", "passed")
		flowAttemptEvidence(attempt, round, "full", "passed")
	} else if outcome == "failed" {
		failure := obj(task["failure"])
		stage, kind := str(failure["stage"]), str(failure["kind"])
		switch stage {
		case "verify_quick":
			checks["quick"] = "failed"
			flowAttemptEvidence(attempt, num(attempt["round"]), "quick", "failed")
		case "verify_full":
			checks["full"] = "failed"
			flowAttemptEvidence(attempt, num(attempt["round"]), "full", "failed")
		case "reviewing":
			if kind == "review" {
				checks["review"] = "rejected"
				flowAttemptEvidence(attempt, num(attempt["round"]), "review", "rejected")
			} else {
				checks["review"] = "failed"
				flowAttemptEvidence(attempt, num(attempt["round"]), "review", "failed")
			}
		}
		if flowAttemptStages[stage] && kind != "" {
			safe := M{"stage": stage, "kind": kind}
			if code := num(failure["code"]); code >= 0 && failure["code"] != nil {
				safe["code"] = code
			}
			attempt["failure"] = safe
		}
	}
	if activity == "等待人工交付" {
		checks["full"] = "passed"
	}
	attempt["outcome"], attempt["finished"], attempt["updated"] = outcome, now, now
}

func flowAttemptChanges(task M, status []byte, now int64) {
	attempt := flowAttemptFind(task, num(task["current_attempt"]))
	if attempt == nil {
		return
	}
	var added, changed, deleted int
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
	attempt["changes"] = M{"files": added + changed + deleted, "added": added, "changed": changed, "deleted": deleted}
	attempt["updated"] = now
}

func flowAttemptView(task M, interrupted bool) []any {
	attempts := list(task["attempts"])
	if len(attempts) > flowAttemptLimit {
		attempts = attempts[len(attempts)-flowAttemptLimit:]
	}
	out := make([]any, 0, len(attempts))
	for _, raw := range attempts {
		attempt := obj(raw)
		stage := str(attempt["stage"])
		if !flowAttemptStages[stage] {
			stage = ""
		}
		outcome := str(attempt["outcome"])
		if outcome == "running" && interrupted && num(attempt["id"]) == num(task["current_attempt"]) {
			outcome = "interrupted"
		}
		if outcome != "running" && outcome != "passed" && outcome != "failed" && outcome != "paused" && outcome != "cancelled" && outcome != "interrupted" {
			outcome = ""
		}
		view := M{
			"id": max(0, num(attempt["id"])), "started": max(0, num(attempt["started"])), "updated": max(0, num(attempt["updated"])),
			"finished": max(0, num(attempt["finished"])), "stage": stage, "outcome": outcome,
			"developer": max(0, num(attempt["developer"])), "reviewer": max(0, num(attempt["reviewer"])),
		}
		for _, key := range []string{"tokens", "input", "output", "round"} {
			if value := webProgressCounter(attempt, key); value != nil {
				view[key] = value
			}
		}
		checks := M{}
		for _, key := range []string{"quick", "review", "full"} {
			value := str(obj(attempt["checks"])[key])
			if value == "passed" || value == "failed" || value == "rejected" {
				checks[key] = value
			}
		}
		view["checks"] = checks
		evidence := make([]any, 0, min(20, len(list(attempt["evidence"]))))
		rawEvidence := list(attempt["evidence"])
		if len(rawEvidence) > 20 {
			rawEvidence = rawEvidence[len(rawEvidence)-20:]
		}
		for _, raw := range rawEvidence {
			entry := obj(raw)
			clean := M{"round": max(0, num(entry["round"]))}
			for _, key := range []string{"quick", "review", "full"} {
				value := str(entry[key])
				if value == "passed" || value == "failed" || value == "rejected" {
					clean[key] = value
				}
			}
			evidence = append(evidence, clean)
		}
		view["evidence"] = evidence
		changes := obj(attempt["changes"])
		if changes != nil {
			view["changes"] = M{"files": max(0, num(changes["files"])), "added": max(0, num(changes["added"])), "changed": max(0, num(changes["changed"])), "deleted": max(0, num(changes["deleted"]))}
		}
		failure := obj(attempt["failure"])
		if failure != nil {
			kind, failureStage := str(failure["kind"]), str(failure["stage"])
			if flowAttemptStages[failureStage] && map[string]bool{"auth": true, "quota": true, "model": true, "network": true, "permission": true, "sandbox": true, "timeout": true, "verify": true, "review": true, "unknown": true, "interrupted": true}[kind] {
				safe := M{"stage": failureStage, "kind": kind}
				if failure["code"] != nil && num(failure["code"]) >= 0 {
					safe["code"] = num(failure["code"])
				}
				view["failure"] = safe
			}
		}
		out = append(out, view)
	}
	return out
}

func flowProgressStart(file, key string, task M) (M, error) {
	var baseline M
	err := withConfigLock(func() error {
		data, err := flowProjectState(file)
		if err != nil {
			return err
		}
		item, err := flowGetTask(data, key)
		if err != nil {
			return err
		}
		progress := obj(item["progress"])
		if progress == nil {
			progress = M{}
		}
		now := time.Now().Unix()
		flowAttemptBegin(item, now)
		if activeSince := num(progress["active_since"]); activeSince > 0 {
			progress["elapsed"] = floatValue(progress["elapsed"]) + float64(max(0, num(progress["updated"])-activeSince))
		}
		if num(progress["started"]) == 0 {
			progress["started"] = now
		}
		progress["active_since"] = now
		progress["round"] = num(item["round"])
		baseline = M{"tokens": webProgressCounter(progress, "tokens"), "input": webProgressCounter(progress, "input"), "output": webProgressCounter(progress, "output")}
		if baseline["tokens"] == nil && num(task["tokens"]) > 0 {
			baseline["tokens"] = webProgressCounter(task, "tokens")
		}
		progress["activity"] = "准备隔离工作区"
		progress["events"] = flowProgressEvents(list(progress["events"]), "准备隔离工作区", now, num(progress["round"]))
		progress["updated"] = now
		item["progress"] = progress
		item["updated"] = now
		return flowSave(file, data)
	})
	return baseline, err
}

func flowProgressActivity(file, key, activity string, round int, usage, baseline M) error {
	if !webProgressActivities[activity] {
		return nil
	}
	return flowProgressWrite(file, key, activity, round, usage, baseline, true, false)
}

func flowProgressTouch(file, key string, usage, baseline M) error {
	return flowProgressWrite(file, key, "", 0, usage, baseline, false, false)
}

func flowProgressFinish(file, key, activity string, usage, baseline M) error {
	return flowProgressWrite(file, key, activity, 0, usage, baseline, true, true)
}

func flowProgressWrite(file, key, activity string, round int, usage, baseline M, record, finish bool) error {
	var attemptStatus []byte
	if finish {
		if root, rootErr := repoTop(); rootErr == nil {
			if path, pathErr := flowCheckTree(root, file, key); pathErr == nil {
				attemptStatus, _ = flowGit(path, "status", "--porcelain", "--untracked-files=all")
			}
		}
	}
	return withConfigLock(func() error {
		data, err := flowProjectState(file)
		if err != nil {
			return err
		}
		item, err := flowGetTask(data, key)
		if err != nil {
			return err
		}
		progress := obj(item["progress"])
		if progress == nil {
			progress = M{}
		}
		now := time.Now().Unix()
		if usage != nil && usage["reported"] == true {
			progress["tokens"] = flowProgressSumCounter(baseline["tokens"], usage["tokens"])
			if usage["input_known"] == true {
				progress["input"] = flowProgressSumCounter(baseline["input"], usage["input"])
			}
			if usage["output_known"] == true {
				progress["output"] = flowProgressSumCounter(baseline["output"], usage["output"])
			}
		}
		for _, raw := range list(usage["pending_events"]) {
			text := str(raw)
			if webProgressActivities[text] {
				progress["activity"] = text
				progress["events"] = flowProgressEvents(list(progress["events"]), text, now, num(progress["round"]))
			}
		}
		if activity != "" {
			flowAttemptStage(item, flowProgressStage(activity), round, now)
		}
		flowAttemptUsage(item, usage, now)
		if activity != "" && webProgressActivities[activity] {
			progress["activity"] = activity
			if round > 0 {
				progress["round"] = round
			}
			if record {
				progress["events"] = flowProgressEvents(list(progress["events"]), activity, now, num(progress["round"]))
			}
		}
		if finish {
			if attemptStatus != nil {
				flowAttemptChanges(item, attemptStatus, now)
			}
			flowAttemptFinish(item, activity, now)
			if activeSince := num(progress["active_since"]); activeSince > 0 {
				progress["elapsed"] = floatValue(progress["elapsed"]) + float64(max(int64(0), now-int64(activeSince)))
			}
			delete(progress, "active_since")
		}
		progress["updated"] = now
		item["progress"] = progress
		item["updated"] = now
		return flowSave(file, data)
	})
}

func flowProgressEvents(events []any, activity string, at int64, round int) []any {
	last := obj(nil)
	if len(events) > 0 {
		last = obj(events[len(events)-1])
	}
	if str(last["text"]) != activity || num(last["round"]) != round {
		events = append(events, M{"at": at, "text": activity, "round": round})
	}
	if len(events) > webProgressEventLimit {
		events = events[len(events)-webProgressEventLimit:]
	}
	return events
}

func flowProgressSumCounter(base, delta any) any {
	added := webProgressCounter(M{"value": delta}, "value")
	if added == nil {
		return webProgressCounter(M{"value": base}, "value")
	}
	previous := webProgressCounter(M{"value": base}, "value")
	if previous == nil {
		return added
	}
	return previous.(int) + added.(int)
}

func flowProgressApplyEvent(line []byte, usage M) bool {
	var event M
	if json.Unmarshal(line, &event) != nil {
		return false
	}
	text := ""
	switch str(event["type"]) {
	case "turn.completed":
		text = "模型调用完成"
	case "item.started", "item.completed":
		item := obj(event["item"])
		switch str(item["type"]) {
		case "file_change", "patch_apply":
			text = "修改工作区"
		case "command_execution":
			text = flowProgressCommandCategory(item["command"])
		case "mcp_tool_call":
			text = "调用工具"
		}
	}
	if text == "" || !webProgressActivities[text] {
		return false
	}
	events, _ := usage["pending_events"].([]any)
	usage["pending_events"] = append(events[max(0, len(events)-webProgressEventLimit+1):], text)
	return true
}

func flowProgressCommandCategory(value any) string {
	var command string
	switch value := value.(type) {
	case string:
		command = value
	case []any:
		for _, part := range value {
			if text, ok := part.(string); ok {
				command += " " + text
			}
		}
	}
	command = " " + strings.ToLower(command) + " "
	for _, pattern := range []string{" go test ", " cargo test ", " pytest ", " python -m unittest", " npm test ", " pnpm test ", " yarn test ", " make test "} {
		if strings.Contains(command, pattern) {
			return "运行测试"
		}
	}
	for _, pattern := range []string{" git diff ", " git status ", " git ls-files "} {
		if strings.Contains(command, pattern) {
			return "检查工作区"
		}
	}
	return "执行命令"
}

func flowProgressApplyUsage(line []byte, usage M) bool {
	var event M
	if json.Unmarshal(line, &event) != nil || event["type"] != "turn.completed" {
		return false
	}
	counts := obj(event["usage"])
	if counts == nil {
		return false
	}
	input, inputOK := webProgressInteger(counts["input_tokens"])
	output, outputOK := webProgressInteger(counts["output_tokens"])
	total, totalOK := webProgressInteger(counts["total_tokens"])
	if !totalOK {
		if !inputOK && !outputOK {
			return false
		}
		total = input + output
	}
	usage["tokens"] = num(usage["tokens"]) + total
	if inputOK {
		usage["input"] = num(usage["input"]) + input
		usage["input_known"] = true
	}
	if outputOK {
		usage["output"] = num(usage["output"]) + output
		usage["output_known"] = true
	}
	usage["reported"] = true
	return true
}

func webProgressInteger(value any) (int, bool) {
	valueMap := M{"value": value}
	value = webProgressCounter(valueMap, "value")
	if value == nil {
		return 0, false
	}
	if n, ok := value.(int64); ok {
		return int(n), int64(int(n)) == n
	}
	return value.(int), true
}
