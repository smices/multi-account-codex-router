package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebCodexConsoleProjectsVisibleActivitySafely(t *testing.T) {
	fixture := newWebCodexFixture(t)
	const thread = "77777777-7777-4777-8777-777777777777"
	path := fixture.add(t, 1, thread, "console.jsonl", "cli", 1_800_000_000, 0)
	content := strings.Join([]string{
		`{"type":"event_msg","timestamp":"2026-12-22T01:02:03Z","payload":{"type":"user_message","message":"Check /home/sample-user/project; api_key=synthetic-secret-value"}}`,
		`{"type":"event_msg","timestamp":"2026-12-22T01:02:04Z","payload":{"type":"agent_message","phase":"analysis","message":"private thought"}}`,
		`{"type":"response_item","timestamp":"2026-12-22T01:02:05Z","payload":{"type":"function_call","call_id":"call-1","name":"functions.exec","arguments":"const r = await tools.exec_command({cmd:\"git status --short\"})"}}`,
		`{"type":"response_item","timestamp":"2026-12-22T01:02:06Z","payload":{"type":"custom_tool_call_output","call_id":"call-1","output":"working tree clean at /home/sample-user/project; token=synthetic-output-secret"}}`,
		`{"type":"response_item","timestamp":"2026-12-22T01:02:07Z","payload":{"type":"message","role":"assistant","channel":"final_answer","content":[{"type":"output_text","text":"Files are clean."}]}}`,
		`{"type":"event_msg","timestamp":"2026-12-22T01:02:08Z","payload":{"type":"agent_message","phase":"final_answer","message":"Files are clean."}}`,
		`{"type":"event_msg","timestamp":"2026-12-22T01:02:09Z","payload":{"type":"task_complete"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	target := webCodexOpaqueID(fixture.homes[1], thread)
	result, err := webCodexConsole(target, "")
	if err != nil {
		t.Fatal(err)
	}
	if result["reset"] != true {
		t.Fatalf("first read should reset transcript: %#v", result["reset"])
	}
	entries, ok := result["entries"].([]M)
	if !ok {
		t.Fatalf("unexpected entries type: %T", result["entries"])
	}
	var kinds []string
	var allText strings.Builder
	assistantCount := 0
	for _, entry := range entries {
		kind := str(entry["kind"])
		kinds = append(kinds, kind)
		allText.WriteString(str(entry["text"]))
		allText.WriteByte('\n')
		if kind == "assistant" {
			assistantCount++
		}
		if _, ok := entry["at"].(int64); !ok {
			t.Fatalf("entry timestamp must be unix seconds: %#v", entry["at"])
		}
	}
	text := allText.String()
	for _, expected := range []string{"user", "tool", "output", "assistant", "status"} {
		found := false
		for _, kind := range kinds {
			if kind == expected {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing %q entry in %#v", expected, entries)
		}
	}
	if assistantCount != 1 || !strings.Contains(text, "Files are clean.") || strings.Contains(text, "private thought") {
		t.Fatalf("assistant output filtering or deduplication failed: %#v", entries)
	}
	if !strings.Contains(text, "调用 functions.exec（exec_command）") || !strings.Contains(text, "working tree clean") {
		t.Fatalf("wrapped tool summary or result missing: %#v", entries)
	}
	for _, private := range []string{"synthetic-secret-value", "synthetic-output-secret", "/home/sample-user/project"} {
		if strings.Contains(text, private) {
			t.Fatalf("sensitive fixture value leaked (%q): %#v", private, entries)
		}
	}

	cursor, ok := result["cursor"].(string)
	if !ok || cursor == "" || len(cursor) > webCodexConsoleCursorLimit {
		t.Fatalf("invalid bounded cursor: %v", result["cursor"])
	}
}

func TestWebCodexConsoleIncrementalLinesAndRotation(t *testing.T) {
	fixture := newWebCodexFixture(t)
	const thread = "88888888-8888-4888-8888-888888888888"
	path := fixture.add(t, 1, thread, "incremental.jsonl", "cli", 1_800_000_000, 0)
	if err := os.WriteFile(path, []byte(`{"type":"event_msg","payload":{"type":"user_message","message":"first"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	target := webCodexOpaqueID(fixture.homes[1], thread)
	first, err := webCodexConsole(target, "")
	if err != nil {
		t.Fatal(err)
	}
	cursor := str(first["cursor"])
	if cursor == "" {
		t.Fatal("missing first cursor")
	}
	partial := `{"type":"event_msg","payload":{"type":"user_message","message":"second"}}`
	if err := os.WriteFile(path, append([]byte(`{"type":"event_msg","payload":{"type":"user_message","message":"first"}}`+"\n"), []byte(partial)...), 0600); err != nil {
		t.Fatal(err)
	}
	openLine, err := webCodexConsole(target, cursor)
	if err != nil {
		t.Fatal(err)
	}
	if len(openLine["entries"].([]M)) != 0 {
		t.Fatalf("partial JSONL row was emitted: %#v", openLine["entries"])
	}
	cursor = str(openLine["cursor"])
	if err := os.WriteFile(path, append([]byte(`{"type":"event_msg","payload":{"type":"user_message","message":"first"}}`+"\n"+partial), '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	completed, err := webCodexConsole(target, cursor)
	if err != nil {
		t.Fatal(err)
	}
	entries := completed["entries"].([]M)
	if len(entries) != 1 || str(entries[0]["text"]) != "second" {
		t.Fatalf("completed row was not emitted exactly once: %#v", entries)
	}

	replacement := path + ".new"
	if err := os.WriteFile(replacement, []byte(`{"type":"event_msg","payload":{"type":"user_message","message":"after rotation"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	rotated, err := webCodexConsole(target, str(completed["cursor"]))
	if err != nil {
		t.Fatal(err)
	}
	if rotated["reset"] != true || len(rotated["entries"].([]M)) != 1 || str(rotated["entries"].([]M)[0]["text"]) != "after rotation" {
		t.Fatalf("rotation should reset and return replacement transcript: %#v", rotated)
	}

	stable, err := webCodexConsole(target, "")
	if err != nil {
		t.Fatal(err)
	}
	previousInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	rewritten := `{"type":"event_msg","payload":{"type":"user_message","message":"same inode rewrite with a longer replacement row that grows past the previous cursor size"}}` + "\n"
	if err := os.WriteFile(path, []byte(rewritten), 0600); err != nil {
		t.Fatal(err)
	}
	currentInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(previousInfo, currentInfo) || currentInfo.Size() < previousInfo.Size() {
		t.Fatalf("test rewrite must preserve file identity and grow the file: old=%d new=%d", previousInfo.Size(), currentInfo.Size())
	}
	shrunkAndGrown, err := webCodexConsole(target, str(stable["cursor"]))
	if err != nil {
		t.Fatal(err)
	}
	if shrunkAndGrown["reset"] != true || len(shrunkAndGrown["entries"].([]M)) != 1 || !strings.Contains(str(shrunkAndGrown["entries"].([]M)[0]["text"]), "same inode rewrite") {
		t.Fatalf("same-inode rewrite should reset cursor: %#v", shrunkAndGrown)
	}
}

func TestWebCodexConsoleRejectsOutsideAndSymlinkRollouts(t *testing.T) {
	fixture := newWebCodexFixture(t)
	const thread = "99999999-9999-4999-8999-999999999999"
	path := fixture.add(t, 1, thread, "symlink.jsonl", "cli", 1_800_000_000, 0)
	outside := filepath.Join(t.TempDir(), "outside.jsonl")
	if err := os.WriteFile(outside, []byte(`{"type":"event_msg","payload":{"type":"user_message","message":"must not display"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	target := webCodexOpaqueID(fixture.homes[1], thread)
	if _, err := webCodexConsole(target, ""); err == nil || err.Error() != "Codex 会话记录不可用" {
		t.Fatalf("symlink rollout should be rejected with generic error, got %v", err)
	}
}

func TestWebCodexConsoleBoundsLongLinesAndSanitizesControls(t *testing.T) {
	fixture := newWebCodexFixture(t)
	const thread = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	path := fixture.add(t, 1, thread, "bounded.jsonl", "cli", 1_800_000_000, 0)
	long := strings.Repeat("x", webCodexConsoleTextLimit+100)
	line, err := json.Marshal(M{"type": "event_msg", "payload": M{"type": "user_message", "message": long + "\x1b[31m"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(line, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := webCodexConsole(webCodexOpaqueID(fixture.homes[1], thread), "")
	if err != nil {
		t.Fatal(err)
	}
	entries := result["entries"].([]M)
	if len(entries) != 1 || len(str(entries[0]["text"])) > webCodexConsoleTextLimit+4 || strings.Contains(str(entries[0]["text"]), "\x1b") {
		t.Fatalf("line output exceeded bounds or retained control codes: %#v", entries)
	}
}

func TestWebCodexConsoleRedactsCredentialFormsAndQuotedPaths(t *testing.T) {
	input := `login https://sample-user:sample-password@example.test/path "/home/sample-user/Private Project/file.txt" token=synthetic-token-value github_pat_abcdefghijklmnopqrstuvwxyz0123456789 Bearer synthetic-bearer-value`
	got := webCodexConsoleSanitize(input)
	for _, secret := range []string{"sample-user", "sample-password", "Private Project", "synthetic-token-value", "synthetic-bearer-value", "github_pat_abcdefghijklmnopqrstuvwxyz0123456789"} {
		if strings.Contains(got, secret) {
			t.Fatalf("sanitizer leaked %q in %q", secret, got)
		}
	}
	if !strings.Contains(got, "[path]") || !strings.Contains(got, "[redacted]") || !strings.Contains(got, "[redacted token]") {
		t.Fatalf("sanitizer did not mark redacted values: %q", got)
	}
}

func TestWebCodexConsoleUsesLastAgentMessageFallback(t *testing.T) {
	fixture := newWebCodexFixture(t)
	const thread = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	path := fixture.add(t, 1, thread, "fallback.jsonl", "cli", 1_800_000_000, 0)
	if err := os.WriteFile(path, []byte(`{"type":"event_msg","timestamp":"2026-12-22T02:00:00Z","payload":{"type":"task_complete","last_agent_message":"The requested work is complete."}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := webCodexConsole(webCodexOpaqueID(fixture.homes[1], thread), "")
	if err != nil {
		t.Fatal(err)
	}
	entries := result["entries"].([]M)
	if len(entries) != 2 || str(entries[0]["kind"]) != "assistant" || str(entries[0]["phase"]) != "final_answer" || str(entries[0]["text"]) != "The requested work is complete." || str(entries[1]["phase"]) != "complete" {
		t.Fatalf("last_agent_message fallback missing or out of order: %#v", entries)
	}
}

func TestWebCodexConsolePagesWithoutDroppingEntries(t *testing.T) {
	fixture := newWebCodexFixture(t)
	const thread = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	path := fixture.add(t, 1, thread, "paged.jsonl", "cli", 1_800_000_000, 0)
	var lines []string
	for i := 0; i < webCodexConsoleEntryLimit+1; i++ {
		line, err := json.Marshal(M{"type": "event_msg", "payload": M{"type": "user_message", "message": fmt.Sprintf("entry-%03d", i)}})
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(line))
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	target := webCodexOpaqueID(fixture.homes[1], thread)
	first, err := webCodexConsole(target, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(first["entries"].([]M)) != webCodexConsoleEntryLimit || first["truncated"] != true {
		t.Fatalf("first page should be capped and marked truncated: %#v", first)
	}
	second, err := webCodexConsole(target, str(first["cursor"]))
	if err != nil {
		t.Fatal(err)
	}
	entries := second["entries"].([]M)
	if len(entries) != 1 || str(entries[0]["text"]) != fmt.Sprintf("entry-%03d", webCodexConsoleEntryLimit) {
		t.Fatalf("entry after page boundary was dropped: %#v", entries)
	}
}

func TestWebCodexConsoleCodeModeAndFinalEvent(t *testing.T) {
	p := &webCodexConsoleParser{pending: map[string]string{}}
	for _, row := range []M{
		{"type": "event_msg", "payload": M{"type": "agent_message", "message": "prior answer"}},
		{"type": "event_msg", "payload": M{"type": "task_started"}},
		{"type": "response_item", "payload": M{"type": "custom_tool_call", "name": "exec", "call_id": "1", "input": `const neverExpose = "wrapper data"; text(await tools.exec_command({cmd:"git log -1 --stat", workdir:"."}))`}},
		{"type": "response_item", "payload": M{"type": "custom_tool_call_output", "call_id": "1", "output": []M{{"type": "input_text", "text": "report.txt | 1 +"}, {"type": "reasoning_text", "text": "hidden detail"}}}},
		{"type": "event_msg", "payload": M{"type": "task_complete", "last_agent_message": "One file changed."}},
	} {
		data, _ := json.Marshal(row)
		webCodexConsoleParseLine(data, p)
	}
	data, _ := json.Marshal(p.entries)
	text := string(data)
	for _, want := range []string{"git log -1 --stat", "report.txt", "One file changed."} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q", want)
		}
	}
	for _, avoid := range []string{"hidden detail", "wrapper data", "neverExpose"} {
		if strings.Contains(text, avoid) {
			t.Fatalf("leaked %q", avoid)
		}
	}
}

func TestWebCodexCursorIntegrityAndRedaction(t *testing.T) {
	raw := webCodexConsoleEncodeCursor(webCodexConsoleCursor{Version: 1, Target: "a", FileID: "f", Offset: 7})
	if _, ok := webCodexConsoleDecodeCursor(raw, "a"); !ok {
		t.Fatal("valid cursor rejected")
	}
	alt := "a"
	if raw[0] == 'a' {
		alt = "b"
	}
	if _, ok := webCodexConsoleDecodeCursor(alt+raw[1:], "a"); ok {
		t.Fatal("modified cursor accepted")
	}
	if _, ok := webCodexConsoleDecodeCursor(raw, "b"); ok {
		t.Fatal("cursor reused across targets")
	}
	out := webCodexConsoleSanitize(`{"password":"example-hidden"} 密码：example-hidden`)
	if strings.Contains(out, "example-hidden") {
		t.Fatal("credential in output")
	}
}
