package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConsoleCleanEventAllowlistRedactionAndLimit(t *testing.T) {
	clean := consoleCleanEvent(M{
		"kind":    "output",
		"text":    "token=synthetic-secret-value\nBearer synthetic-bearer-value\n/Users/alice/private.txt\x00",
		"model":   "model-secret",
		"private": "should be dropped",
	})
	if clean == nil || clean["kind"] != "output" || clean["private"] != nil {
		t.Fatalf("unexpected clean event: %#v", clean)
	}
	text := str(clean["text"])
	for _, private := range []string{"synthetic-secret-value", "synthetic-bearer-value", "/Users/alice", "\x00"} {
		if strings.Contains(text, private) {
			t.Fatalf("private text leaked: %q", text)
		}
	}
	if clean["model"] != "model-secret" {
		t.Fatalf("model field was not preserved: %#v", clean)
	}

	large := consoleCleanEvent(M{"kind": "diff", "text": strings.Repeat("x", consoleEventTextLimit+100)})
	if large == nil || large["truncated"] != true || len(str(large["text"])) > consoleEventTextLimit {
		t.Fatalf("oversized text was not explicitly bounded: len=%d event=%#v", len(str(large["text"])), large)
	}
	if consoleCleanEvent(M{"kind": "user", "text": "rejected kind"}) != nil || consoleCleanEvent(M{"kind": "status"}) != nil {
		t.Fatal("invalid console event was accepted")
	}
}

func TestConsoleJSONLinePublicEventsAndUsage(t *testing.T) {
	var events []M
	emit := consoleEmit(func(event M) { events = append(events, event) })
	lines := []string{
		`{"type":"turn.started","model":"fixture-model","reasoning_effort":"high","speed":"fast"}`,
		`{"type":"item.started","item":{"type":"commandExecution","command":"printf safe"}}`,
		`{"type":"item.completed","item":{"type":"command_execution","aggregated_output":"token=synthetic-output-secret\n/private/private.txt","exit_code":0}}`,
		`{"type":"item.completed","item":{"type":"agentMessage","text":"Public answer"}}`,
		`{"type":"item.completed","item":{"type":"reasoning","text":"private reasoning marker"}}`,
		`{"type":"user_message","text":"private prompt marker"}`,
		`{"type":"turn.failed","error":{"message":"private failure marker"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":17,"output_tokens":5,"total_tokens":22}}`,
	}
	for _, line := range lines {
		consoleJSONLine(emit, []byte(line))
	}
	joined, _ := json.Marshal(events)
	all := string(joined)
	for _, private := range []string{"synthetic-output-secret", "private reasoning marker", "private prompt marker", "private failure marker"} {
		if strings.Contains(all, private) {
			t.Fatalf("private JSONL content leaked: %s", all)
		}
	}
	if !strings.Contains(all, "Public answer") || !strings.Contains(all, "Command started") || !strings.Contains(all, "status 0") || !strings.Contains(all, "fixture-model") {
		t.Fatalf("expected public events are missing: %s", all)
	}
	usageSeen := false
	for _, event := range events {
		if event["kind"] == "usage" && num(event["tokens"]) == 22 && num(event["input"]) == 17 && num(event["output"]) == 5 {
			usageSeen = true
		}
	}
	if !usageSeen {
		t.Fatalf("usage was not captured: %#v", events)
	}
}

func TestNodeUsageWriterEmitsIncrementallyAndPreservesCounters(t *testing.T) {
	var events []M
	writer := &nodeUsageWriter{emit: consoleEmit(func(event M) { events = append(events, event) })}
	if _, err := writer.Write([]byte(`{"type":"item.started","item":{"type":"command_execution","command":"go test ./..."}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0]["kind"] != "command" {
		t.Fatalf("JSONL event was not delivered before the stream completed: %#v", events)
	}
	if _, err := writer.Write([]byte(`{"type":"turn.completed","usage":{"input_tokens":9,"output_tokens":4}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	counts := writer.result()
	if num(counts["tokens"]) != 13 || num(counts["input"]) != 9 || num(counts["output"]) != 4 {
		t.Fatalf("capture changed existing usage counts: %#v", counts)
	}
	if len(events) != 3 || events[1]["kind"] != "status" || events[2]["kind"] != "usage" {
		t.Fatalf("stream result events missing: %#v", events)
	}
}

func TestNodeVerifyStreamsBoundedScrubbedOutput(t *testing.T) {
	repo := t.TempDir()
	if _, err := nodeGit(repo, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nset -eu\nprintf '%s\\n' 'verification line'\nprintf '%s\\n' 'token=synthetic-script-secret'\nprintf '%s\\n' 'local /Users/alice/private.txt'\nprintf '%012000d\\n' 1\n"
	if err := os.WriteFile(filepath.Join(repo, "scripts", "verify"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(repo, "add", "scripts/verify"); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(repo, "commit", "-qm", "fixture"); err != nil {
		t.Fatal(err)
	}
	var events []M
	emit := consoleEmit(func(event M) { events = append(events, event) })
	if err := nodeVerifyStage(repo, "quick", false, emit); err != nil {
		t.Fatalf("synthetic verify failed: %v", err)
	}
	var start, passed, public, secretOmitted, truncated bool
	for _, event := range events {
		text := str(event["text"])
		if event["kind"] == "check" && strings.Contains(text, "started") {
			start = true
		}
		if event["kind"] == "check" && strings.Contains(text, "passed") {
			passed = true
		}
		if event["kind"] == "output" && strings.Contains(text, "verification line") {
			public = true
		}
		if event["kind"] == "output" && strings.Contains(text, "sensitive output omitted") {
			secretOmitted = true
		}
		if event["truncated"] == true {
			truncated = true
		}
		if strings.Contains(text, "synthetic-script-secret") || strings.Contains(text, "/Users/alice") {
			t.Fatalf("verify output leaked private text: %#v", event)
		}
		if len(text) > consoleEventTextLimit {
			t.Fatalf("verify output exceeded event limit: %d", len(text))
		}
	}
	if !start || !passed || !public || !secretOmitted || !truncated {
		t.Fatalf("incomplete verify console events: %#v", events)
	}
}

func TestNodeConsoleCandidateReportsChangedPathsAndSanitizedDiff(t *testing.T) {
	repo := t.TempDir()
	if _, err := nodeGit(repo, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "note.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(repo, "add", "note.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(repo, "commit", "-qm", "base"); err != nil {
		t.Fatal(err)
	}
	base, err := nodeGitText(repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(repo, "note.txt"), []byte("token=synthetic-diff-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = nodeGit(repo, "add", "note.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err = nodeGit(repo, "commit", "-qm", "candidate"); err != nil {
		t.Fatal(err)
	}
	candidate, err := nodeGitText(repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	var events []M
	nodeConsoleCandidate(repo, base, candidate, consoleEmit(func(event M) { events = append(events, event) }))
	var fileSeen, diffSeen bool
	for _, event := range events {
		if event["kind"] == "file" && event["text"] == "note.txt" {
			fileSeen = true
		}
		if event["kind"] == "diff" {
			diffSeen = true
			if strings.Contains(str(event["text"]), "synthetic-diff-secret") {
				t.Fatal("candidate diff leaked credential text")
			}
		}
	}
	if !fileSeen || !diffSeen {
		t.Fatalf("candidate path/diff missing: %#v", events)
	}
}

func TestNodeJobAllowNoChangeCreatesEmptyCandidateOnlyWhenOptedIn(t *testing.T) {
	base, bundle, err := clusterFixtureWithState("ready")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nprintf '%s\\n' '{\"type\":\"turn.completed\"}'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	workspace := t.TempDir()
	info, candidateBundle, err := nodeJobAt(M{"job": "1111111111111111", "op": "develop", "sha": base, "base": base, "goal": "synthetic", "allowNoChange": true}, bundle, workspace)
	if err != nil {
		t.Fatalf("opted-in empty candidate failed: %v", err)
	}
	candidate := str(info["sha"])
	if candidate == "" || candidate == base || len(candidateBundle) == 0 {
		t.Fatalf("empty candidate commit was not created: %#v", info)
	}
	tree, err := nodeGitText(filepath.Join(workspace, "RouterTasks", "1111111111111111-develop"), "rev-parse", "HEAD^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(workspace, "RouterTasks", "1111111111111111-develop")
	baseTree, err := nodeGitText(repo, "rev-parse", base+"^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	candidateTree, err := nodeGitText(repo, "rev-parse", candidate+"^{tree}")
	if err != nil || tree != baseTree || candidateTree != baseTree {
		t.Fatalf("empty candidate changed its tree: current=%s candidate=%s base=%s err=%v", tree, candidateTree, baseTree, err)
	}
	if _, _, err = nodeJobAt(M{"job": "2222222222222222", "op": "develop", "sha": base, "base": base, "goal": "synthetic"}, bundle, t.TempDir()); err == nil || !strings.Contains(err.Error(), "未生成改动") {
		t.Fatalf("empty candidate was accepted without opt-in: %v", err)
	}
}

func TestNodeRunModelStreamsBeforeCompletionAndKeepsFailureSafe(t *testing.T) {
	bin := t.TempDir()
	code := "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"item.started\",\"item\":{\"type\":\"command_execution\",\"command\":\"printf hello\"}}'\nsleep 0.15\nprintf '%s\\n' '{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":4,\"output_tokens\":2}}'\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(code), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	started := make(chan struct{}, 1)
	var events []M
	emit := consoleEmit(func(event M) {
		events = append(events, event)
		if event["kind"] == "command" {
			select {
			case started <- struct{}{}:
			default:
			}
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := nodeRunModelCriteria(t.TempDir(), "synthetic prompt", false, time.Now().Add(5*time.Second), "", nil, emit)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("command start was not streamed")
	}
	select {
	case err := <-done:
		t.Fatalf("model call completed before streaming assertion: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	if err := <-done; err != nil {
		t.Fatalf("synthetic model call failed: %v", err)
	}
	if len(events) < 3 {
		t.Fatalf("model usage/status events missing: %#v", events)
	}
}
