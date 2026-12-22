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
	return value.(int), true
}
