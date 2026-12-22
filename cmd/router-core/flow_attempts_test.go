package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func newAttemptProject(t *testing.T, mode string) (string, string, string) {
	t.Helper()
	root, _ := newFlowTestProject(t)
	home, err := os.MkdirTemp("/tmp", "rat-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	file := localProjectPath(root)
	webLocalUnlockTest(t)
	verify := filepath.Join(root, "scripts", "verify")
	if err := os.MkdirAll(filepath.Dir(verify), 0700); err != nil {
		t.Fatal(err)
	}
	verifyScript := `#!/bin/sh
level="$1"
state="$ATTEMPT_STATE/$level"
count=0
if [ -f "$state" ]; then count=$(cat "$state"); fi
count=$((count + 1))
printf '%s' "$count" > "$state"
if [ "$ATTEMPT_MODE" = quick-rerun ] && [ "$level" = quick ] && [ "$count" = 1 ]; then exit 1; fi
if [ "$ATTEMPT_MODE" = full-rerun ] && [ "$level" = full ] && [ "$count" = 1 ]; then exit 1; fi
exit 0
`
	if err := os.WriteFile(verify, []byte(verifyScript), 0755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"git", "add", "scripts/verify"}, {"git", "commit", "-qm", "synthetic verifier"}} {
		if err := exec.Command(args[0], args[1:]...).Run(); err != nil {
			t.Fatalf("synthetic verifier commit failed: %v", err)
		}
	}
	account := accountHome(7)
	if err := os.MkdirAll(account, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(account, "auth.json"), []byte("synthetic auth only"), 0600); err != nil {
		t.Fatal(err)
	}
	defaultHome := filepath.Join(homeDir(), ".codex")
	if err := os.MkdirAll(defaultHome, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(account, "auth.json"), filepath.Join(defaultHome, "auth.json")); err != nil {
		t.Fatal(err)
	}
	writeTestAccountConfig(t, M{"id": 7, "name": "synthetic", "home": account})
	state := t.TempDir()
	t.Setenv("ATTEMPT_STATE", state)
	t.Setenv("ATTEMPT_MODE", mode)
	fake := filepath.Join(t.TempDir(), "fake-codex")
	fakeScript := `#!/bin/sh
output=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = -o ]; then output="$2"; shift 2; else shift; fi
done
if [ -n "$output" ]; then
  count=0
  if [ -f "$ATTEMPT_STATE/reviews" ]; then count=$(cat "$ATTEMPT_STATE/reviews"); fi
  count=$((count + 1))
  printf '%s' "$count" > "$ATTEMPT_STATE/reviews"
  if [ "$ATTEMPT_MODE" = reject ] || { [ "$ATTEMPT_MODE" = review-rerun ] && [ "$count" = 1 ]; }; then
    printf '{"pass":false,"findings":[{"severity":"high","detail":"ATTEMPT_PRIVATE_MARKER"}]}\n' > "$output"
  else
    printf '{"pass":true,"findings":[]}\n' > "$output"
  fi
elif [ "$ATTEMPT_MODE" != nochange ]; then
  count=0
  if [ -f "$ATTEMPT_STATE/models" ]; then count=$(cat "$ATTEMPT_STATE/models"); fi
  count=$((count + 1))
  printf '%s' "$count" > "$ATTEMPT_STATE/models"
  printf 'synthetic change %s\n' "$count" >> change.txt
fi
printf '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}\n'
`
	if err := os.WriteFile(fake, []byte(fakeScript), 0700); err != nil {
		t.Fatal(err)
	}
	oldSelf := flowSelfPath
	flowSelfPath = func() string { return fake }
	t.Cleanup(func() { flowSelfPath = oldSelf })
	key, err := flowAdd("Synthetic attempt history", "Pass synthetic checks")
	if err != nil {
		t.Fatal(err)
	}
	return root, file, key
}

func TestFlowAttemptHistorySyntheticOutcomes(t *testing.T) {
	tests := []struct {
		name        string
		mode        string
		rounds      string
		tokens      string
		wantError   bool
		wantRounds  int
		wantOutcome string
		wantCheck   string
		wantFirst   string
		wantStage   string
	}{
		{name: "quick verification reruns", mode: "quick-rerun", rounds: "2", wantRounds: 2, wantOutcome: "passed", wantCheck: "quick", wantFirst: "failed", wantStage: "verify_full"},
		{name: "review reruns", mode: "review-rerun", rounds: "2", wantRounds: 2, wantOutcome: "passed", wantCheck: "review", wantFirst: "rejected", wantStage: "verify_full"},
		{name: "full verification reruns", mode: "full-rerun", rounds: "2", wantRounds: 2, wantOutcome: "passed", wantCheck: "full", wantFirst: "failed", wantStage: "verify_full"},
		{name: "token budget blocks", mode: "normal", rounds: "2", tokens: "1", wantError: true, wantRounds: 1, wantOutcome: "failed", wantStage: "editing"},
		{name: "unchanged worktree blocks", mode: "nochange", rounds: "1", wantError: true, wantRounds: 1, wantOutcome: "failed", wantStage: "editing"},
		{name: "review rejection blocks", mode: "reject", rounds: "1", wantError: true, wantRounds: 1, wantOutcome: "failed", wantCheck: "review", wantStage: "reviewing"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, file, key := newAttemptProject(t, test.mode)
			args := []string{"-a", "7", "run", key, "--execute", "--rounds", test.rounds, "--timeout", "10"}
			if test.tokens != "" {
				args = append(args, "--tokens", test.tokens)
			}
			err := flowCommand(args)
			if (err != nil) != test.wantError {
				t.Fatalf("flowCommand error = %v, wantError=%v", err, test.wantError)
			}
			task, loadErr := flowStateTask(file, key)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			attempts := list(task["attempts"])
			if len(attempts) != 1 {
				t.Fatalf("attempt count = %d, want 1", len(attempts))
			}
			attempt := obj(attempts[0])
			if attempt["outcome"] != test.wantOutcome || attempt["stage"] != test.wantStage || num(attempt["developer"]) != 7 || num(attempt["reviewer"]) != 7 || num(attempt["round"]) != test.wantRounds || num(attempt["finished"]) == 0 {
				t.Fatalf("unexpected attempt result: %#v", attempt)
			}
			if test.wantCheck != "" {
				evidence := list(attempt["evidence"])
				if len(evidence) == 0 {
					t.Fatalf("missing check evidence: %#v", attempt)
				}
				last := obj(evidence[len(evidence)-1])
				want := "passed"
				if test.name == "review rejection blocks" {
					want = "rejected"
				}
				if str(last[test.wantCheck]) != want {
					t.Fatalf("evidence %s = %q, want %q: %#v", test.wantCheck, last[test.wantCheck], want, evidence)
				}
			}
			if test.mode == "quick-rerun" || test.mode == "review-rerun" || test.mode == "full-rerun" {
				evidence := list(attempt["evidence"])
				if len(evidence) != 2 || num(obj(evidence[0])["round"]) != 1 || num(obj(evidence[1])["round"]) != 2 {
					t.Fatalf("rerun evidence did not preserve both rounds: %#v", evidence)
				}
				if str(obj(evidence[0])[test.wantCheck]) != test.wantFirst || str(obj(evidence[1])[test.wantCheck]) != "passed" {
					t.Fatalf("rerun evidence lost first and second outcomes: %#v", evidence)
				}
			}
			if changes := obj(attempt["changes"]); changes == nil {
				t.Fatalf("missing aggregate changes: %#v", attempt)
			} else if test.mode == "nochange" && num(changes["files"]) != 0 {
				t.Fatalf("no-change attempt recorded changes: %#v", changes)
			}
			encoded, marshalErr := json.Marshal(task)
			if marshalErr != nil || strings.Contains(string(encoded), "ATTEMPT_PRIVATE_MARKER") {
				t.Fatalf("raw review output leaked into task state: %s", encoded)
			}
			view := flowAttemptView(task, false)
			if len(view) != 1 || obj(view[0])["outcome"] != test.wantOutcome {
				t.Fatalf("unsafe or missing attempt view: %#v", view)
			}
		})
	}
}

func TestFlowProgressStartPersistsPriorRunAsInterrupted(t *testing.T) {
	_, file := newWebLocalTestProject(t)
	webLocalUnlockTest(t)
	key, err := flowAdd("Persist interrupted attempt", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = flowUpdateTask(file, key, M{"phase": "starting"}); err != nil {
		t.Fatal(err)
	}
	task, err := flowStateTask(file, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = flowProgressStart(file, key, task); err != nil {
		t.Fatal(err)
	}
	if _, err = flowProgressStart(file, key, task); err != nil {
		t.Fatal(err)
	}
	updated, err := flowStateTask(file, key)
	if err != nil {
		t.Fatal(err)
	}
	attempts := list(updated["attempts"])
	if len(attempts) != 2 || obj(attempts[0])["outcome"] != "interrupted" || obj(attempts[1])["outcome"] != "running" {
		t.Fatalf("interrupted attempt was not persisted before retry: %#v", attempts)
	}
}

func TestFlowAttemptHistoryMarksInterruptedRunAndBoundsRetention(t *testing.T) {
	task := M{"account": 2, "review_account": 3}
	for range 14 {
		flowAttemptBegin(task, 100)
	}
	if got := len(list(task["attempts"])); got != flowAttemptLimit {
		t.Fatalf("retained attempts = %d, want bounded %d", got, flowAttemptLimit)
	}
	first := obj(list(task["attempts"])[0])
	if first["outcome"] != "interrupted" || obj(first["failure"])["kind"] != "interrupted" {
		t.Fatalf("prior running attempt was not marked interrupted: %#v", first)
	}
	view := flowAttemptView(task, true)
	if obj(view[len(view)-1])["outcome"] != "interrupted" {
		t.Fatalf("orphaned active attempt was not projected as interrupted: %#v", view[len(view)-1])
	}
}

func TestFlowRetryPreservesPinnedDeveloperAndReviewerAccounts(t *testing.T) {
	_, file, key := newAttemptProject(t, "quick-rerun")
	account7 := accountHome(7)
	account8 := installSyntheticAccount(t, 8)
	writeTestAccountConfig(t,
		M{"id": 7, "name": "synthetic-seven", "home": account7},
		M{"id": 8, "name": "synthetic-eight", "home": account8},
	)
	if err := flowUpdateTask(file, key, M{"account": 7, "review_account": 8}); err != nil {
		t.Fatal(err)
	}
	if err := flowCommand([]string{"-a", "7", "run", key, "--execute", "--rounds", "1", "--timeout", "10"}); err == nil {
		t.Fatal("first synthetic verification should fail")
	}
	t.Setenv("ATTEMPT_MODE", "normal")
	if err := flowCommand([]string{"-a", "7", "retry", key, "--execute", "--rounds", "1", "--timeout", "10"}); err != nil {
		t.Fatal(err)
	}
	task, err := flowStateTask(file, key)
	if err != nil {
		t.Fatal(err)
	}
	attempts := list(task["attempts"])
	if len(attempts) != 2 {
		t.Fatalf("retry attempts = %#v", attempts)
	}
	for i, raw := range attempts {
		attempt := obj(raw)
		if num(attempt["developer"]) != 7 || num(attempt["reviewer"]) != 8 {
			t.Fatalf("attempt %d changed pinned account identity: %#v", i+1, attempt)
		}
	}
	if task["phase"] != "ready" || num(task["account"]) != 7 || num(task["review_account"]) != 8 {
		t.Fatalf("retry did not retain the pinned pair: %#v", task)
	}
}
