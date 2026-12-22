package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func webCodexUsageProgress(t *testing.T, events ...string) M {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	data := strings.Join(events, "\n") + "\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	summary, err := webCodexReadRolloutTail(path, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	return summary.progress
}

func TestWebCodexTurnUsageUsesLatestMatchingRecord(t *testing.T) {
	progress := webCodexUsageProgress(t,
		`{"type":"event_msg","timestamp":"2026-04-05T10:00:00Z","payload":{"type":"task_started","turn_id":"turn-a"}}`,
		`{"type":"turn_context","payload":{"turn_id":"turn-a","model":"gpt-5.4-codex","effort":"high","service_tier":"fast"}}`,
		`{"type":"token_usage_record","payload":{"turn_id":"turn-a","response_id":"response-1","model":"gpt-5.4-codex","turn_token_usage":{"total_tokens":10,"input_tokens":7,"cached_input_tokens":2,"output_tokens":3,"reasoning_output_tokens":1},"thread_token_usage":{"total_tokens":100,"input_tokens":70,"output_tokens":30}}}`,
		`{"type":"token_usage_record","payload":{"turn_id":"turn-old","response_id":"old-response","model":"gpt-4.1","turn_token_usage":{"total_tokens":999,"input_tokens":800,"output_tokens":199},"thread_token_usage":{"total_tokens":150,"input_tokens":100,"output_tokens":50}}}`,
		`{"type":"token_usage_record","payload":{"turn_id":"turn-a","response_id":"response-2","model":"gpt-5.4-codex","turn_token_usage":{"total_tokens":16,"input_tokens":11,"cached_input_tokens":3,"output_tokens":5,"reasoning_output_tokens":2},"thread_token_usage":{"total_tokens":200,"input_tokens":150,"output_tokens":50}}}`,
		`{"type":"token_usage_record","payload":{"turn_id":"turn-a","response_id":"response-2","turn_token_usage":{"total_tokens":16,"input_tokens":11,"cached_input_tokens":3,"output_tokens":5,"reasoning_output_tokens":2}}}`,
		`{"type":"event_msg","timestamp":"2026-04-05T10:00:20Z","payload":{"type":"task_complete","duration_ms":12500}}`,
	)

	turn := obj(progress["turn"])
	for key, want := range map[string]any{
		"tokens":    int64(16),
		"input":     int64(11),
		"cached":    int64(3),
		"output":    int64(5),
		"reasoning": int64(2),
		"model":     "gpt-5.4-codex",
		"effort":    "high",
		"speed":     "fast",
		"requests":  2,
		"elapsed":   12.5,
	} {
		if got := turn[key]; got != want {
			t.Errorf("turn.%s = %#v, want %#v", key, got, want)
		}
	}
	if progress["tokens"] != int64(200) || progress["input"] != int64(150) || progress["output"] != int64(50) {
		t.Fatalf("session cumulative usage was not kept separate from turn usage: %#v", progress)
	}
}

func TestWebCodexTaskStartedResetsTurnUsageAndContext(t *testing.T) {
	progress := webCodexUsageProgress(t,
		`{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-a"}}`,
		`{"type":"turn_context","payload":{"turn_id":"turn-a","model":"gpt-5-a","effort":"low","service_tier":"standard"}}`,
		`{"type":"token_usage_record","payload":{"turn_id":"turn-a","response_id":"response-a","model":"gpt-5-a","turn_token_usage":{"total_tokens":40,"input_tokens":30,"output_tokens":10}}}`,
		`{"type":"event_msg","timestamp":"2026-04-05T10:00:10Z","payload":{"type":"task_started","turn_id":"turn-b"}}`,
		`{"type":"token_usage_record","payload":{"turn_id":"turn-a","response_id":"old-after-start","model":"gpt-5-a","turn_token_usage":{"total_tokens":900,"input_tokens":800,"output_tokens":100}}}`,
		`{"type":"turn_context","payload":{"turn_id":"turn-b","model":"gpt-5-b","effort":"medium","service_tier":"fast"}}`,
		`{"type":"token_usage_record","payload":{"turn_id":"turn-b","response_id":"response-b","model":"gpt-5-b","turn_token_usage":{"total_tokens":12,"input_tokens":9,"output_tokens":3}}}`,
		`{"type":"event_msg","timestamp":"2026-04-05T10:00:18Z","payload":{"type":"task_complete","duration_ms":8000}}`,
	)

	turn := obj(progress["turn"])
	if turn["tokens"] != int64(12) || turn["input"] != int64(9) || turn["output"] != int64(3) {
		t.Fatalf("turn usage leaked across task_started or mismatched turn IDs: %#v", turn)
	}
	if turn["model"] != "gpt-5-b" || turn["effort"] != "medium" || turn["speed"] != "fast" || turn["requests"] != 1 {
		t.Fatalf("turn context or request count leaked across task_started: %#v", turn)
	}
}

func TestWebCodexLegacyTurnUsageRequiresPreStartBaseline(t *testing.T) {
	withBaseline := webCodexUsageProgress(t,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":100,"input_tokens":70,"cached_input_tokens":10,"output_tokens":30,"reasoning_output_tokens":2}}}}`,
		`{"type":"event_msg","payload":{"type":"task_started","turn_id":"legacy-turn"}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":128,"input_tokens":90,"cached_input_tokens":14,"output_tokens":38,"reasoning_output_tokens":4}}}}`,
	)
	turn := obj(withBaseline["turn"])
	for key, want := range map[string]any{
		"tokens":    int64(28),
		"input":     int64(20),
		"cached":    int64(4),
		"output":    int64(8),
		"reasoning": int64(2),
	} {
		if got := turn[key]; got != want {
			t.Errorf("legacy turn.%s = %#v, want %#v", key, got, want)
		}
	}
	if withBaseline["tokens"] != int64(128) {
		t.Fatalf("session token total should remain cumulative: %#v", withBaseline)
	}

	withoutBaseline := webCodexUsageProgress(t,
		`{"type":"event_msg","payload":{"type":"task_started","turn_id":"unknown-baseline"}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":300,"input_tokens":250,"output_tokens":50},"last_token_usage":{"total_tokens":40,"input_tokens":30,"output_tokens":10}}}}`,
	)
	unknownTurn := obj(withoutBaseline["turn"])
	for _, key := range []string{"tokens", "input", "output"} {
		if _, ok := unknownTurn[key]; ok {
			t.Errorf("turn.%s was inferred without a reliable pre-start baseline: %#v", key, unknownTurn)
		}
	}
	if withoutBaseline["tokens"] != int64(300) {
		t.Fatalf("session cumulative token total should still be available: %#v", withoutBaseline)
	}
}
