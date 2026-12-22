package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestWebProgressProjectionUsesSafeFieldsAndCounters(t *testing.T) {
	now := time.Now().Unix()
	progress := webProgress(M{
		"phase": "editing",
		"progress": M{
			"started":      now - 12,
			"updated":      now - 1,
			"elapsed":      7.0,
			"active_since": now - 3,
			"round":        4,
			"tokens":       35,
			"input":        20,
			"output":       15,
			"activity":     "运行测试",
			"events": []any{
				M{"at": now - 10, "text": "模型正在处理"},
				M{"at": now - 9, "text": "private filename and secret"},
				M{"at": now - 8, "text": "运行测试", "command": "private raw command"},
			},
		},
	})

	if progress["started"] != int(now-12) || progress["updated"] != int(now-1) || progress["round"] != 4 {
		t.Fatalf("unexpected timestamps or round: %#v", progress)
	}
	if progress["tokens"] != 35 || progress["input"] != 20 || progress["output"] != 15 {
		t.Fatalf("unexpected counters: %#v", progress)
	}
	if progress["activity"] != "运行测试" || floatValue(progress["elapsed"]) < 9 {
		t.Fatalf("unexpected live activity or elapsed time: %#v", progress)
	}
	events := list(progress["events"])
	if len(events) != 2 || obj(events[1])["text"] != "运行测试" {
		t.Fatalf("unsafe events were exposed: %#v", events)
	}
	encoded, err := json.Marshal(progress)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "private") || strings.Contains(string(encoded), "command") {
		t.Fatalf("projection leaked unapproved fields: %s", encoded)
	}
}

func TestWebProgressReportsUnknownUsageAsNull(t *testing.T) {
	progress := webProgress(M{"phase": "reviewing", "round": 2})
	if progress["tokens"] != nil || progress["input"] != nil || progress["output"] != nil {
		t.Fatalf("missing usage should stay unknown: %#v", progress)
	}
	if progress["activity"] != "进行独立审查" || len(list(progress["events"])) != 0 {
		t.Fatalf("unexpected phase fallback: %#v", progress)
	}
}

func TestFlowProgressParsesSafeCategoriesAndPartialUsage(t *testing.T) {
	usage := M{"tokens": 0, "reported": false}
	command := `{"type":"item.started","item":{"type":"command_execution","command":"go test ./pkg -run SecretName"}}`
	if !flowProgressApplyEvent([]byte(command), usage) {
		t.Fatal("test command event was not categorized")
	}
	turn := `{"type":"turn.completed","usage":{"input_tokens":9}}`
	if !flowProgressApplyEvent([]byte(turn), usage) {
		t.Fatal("model turn event was not categorized")
	}
	if !flowProgressApplyUsage([]byte(turn), usage) {
		t.Fatal("partial usage event was not accepted")
	}
	if usage["tokens"] != 9 || usage["input"] != 9 || usage["input_known"] != true || usage["output_known"] == true {
		t.Fatalf("unexpected partial usage: %#v", usage)
	}
	events := list(usage["pending_events"])
	if len(events) != 2 || events[0] != "运行测试" || events[1] != "模型调用完成" {
		t.Fatalf("unexpected safe categories: %#v", events)
	}
	encoded, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "SecretName") || strings.Contains(string(encoded), "go test") {
		t.Fatalf("raw command entered the timeline: %s", encoded)
	}
}

func TestFlowProgressEventsKeepsOnlyRecentTwenty(t *testing.T) {
	var events []any
	for i := int64(1); i <= webProgressEventLimit+5; i++ {
		events = flowProgressEvents(events, "模型正在处理", i, int(i))
	}
	if len(events) != webProgressEventLimit || num(obj(events[0])["at"]) != 6 {
		t.Fatalf("event history did not retain the latest entries: %#v", events)
	}
}
