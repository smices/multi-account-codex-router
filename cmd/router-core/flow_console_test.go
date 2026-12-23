package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFlowConsolePersistsOnlyVaultTaskTail(t *testing.T) {
	_, file := newWebLocalTestProject(t)
	if err := saveProject(file, M{"tasks": M{"1": M{"label": "legacy task"}}}); err != nil {
		t.Fatal(err)
	}
	webLocalUnlockTest(t)
	data, err := flowProjectState(file)
	if err != nil {
		t.Fatal(err)
	}
	obj(data["tasks"])["7"] = M{"label": "vault task", "account": 4}
	if err = saveProject(file, data); err != nil {
		t.Fatal(err)
	}
	if flowConsoleOpen(file, "1") != nil {
		t.Fatal("legacy plaintext task received a console collector")
	}
	collector := flowConsoleOpen(file, "7")
	if collector == nil {
		t.Fatal("vault-only task did not receive a console collector")
	}
	for i := 0; i < flowConsoleEventLimit+10; i++ {
		collector.emit(M{"kind": "status", "text": "synthetic event"})
	}
	collector.setStage("review")
	collector.emit(M{"kind": "assistant", "text": "PRIVATE_REVIEW_FIXTURE"})
	collector.emit(M{"kind": "output", "text": "token=synthetic-flow-secret"})
	flowConsoleFlush(file, "7", collector)

	vaultData, err := vaultRead(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	task := obj(obj(vaultData["tasks"])["7"])
	events := list(task["console"])
	if strings.Contains(mustJSON(events), "PRIVATE_REVIEW_FIXTURE") {
		t.Fatal("stored private review reply")
	}
	if len(events) != flowConsoleEventLimit {
		t.Fatalf("console tail was not capped: %d", len(events))
	}
	if obj(events[0])["truncated"] != true {
		t.Fatalf("dropped events were not marked: %#v", events[0])
	}
	lastSeq := 0
	for _, raw := range events {
		entry := obj(raw)
		seq := num(entry["seq"])
		if seq <= lastSeq || num(entry["at"]) <= 0 || num(entry["step"]) != 1 || (entry["stage"] != "develop" && entry["stage"] != "review") {
			t.Fatalf("invalid console event metadata: %#v", entry)
		}
		lastSeq = seq
	}
	last := obj(events[len(events)-1])
	if last["stage"] != "review" || !strings.Contains(str(last["text"]), "[redacted]") || strings.Contains(str(last["text"]), "synthetic-flow-secret") {
		t.Fatalf("console event was not safely scrubbed: %#v", last)
	}
	if num(task["account"]) != 4 {
		t.Fatalf("console write changed task account: %#v", task)
	}
	plain, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"synthetic-flow-secret", "vault task", "\"console\""} {
		if strings.Contains(string(plain), private) {
			t.Fatalf("vault console data leaked into plaintext project state: %q", private)
		}
	}
}

func TestFlowConsoleFlushFailureDoesNotDiscardOrBlock(t *testing.T) {
	_, file := newWebLocalTestProject(t)
	if err := saveProject(file, M{"tasks": M{"7": M{"label": "vault task"}}}); err != nil {
		t.Fatal(err)
	}
	webLocalUnlockTest(t)
	data, err := flowProjectState(file)
	if err != nil {
		t.Fatal(err)
	}
	obj(data["tasks"])["8"] = M{"label": "target"}
	if err = saveProject(file, data); err != nil {
		t.Fatal(err)
	}
	collector := flowConsoleOpen(file, "8")
	if collector == nil {
		t.Fatal("vault collector unavailable")
	}
	collector.emit(M{"kind": "status", "text": "queued event"})
	if _, err = vaultCall("lock", "", nil); err != nil {
		t.Fatal(err)
	}
	flowConsoleFlush(file, "8", collector)
	if err = openSession([]byte("web-local-test-password"), false); err != nil {
		t.Fatal(err)
	}
	flowConsoleFlush(file, "8", collector)
	vaultData, err := vaultRead(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	events := list(obj(obj(vaultData["tasks"])["8"])["console"])
	if len(events) != 1 || obj(events[0])["text"] != "queued event" {
		t.Fatalf("failed flush discarded buffered event: %#v", events)
	}
}

func TestFlowConsoleVerificationCapturesBothStreamsAndFailure(t *testing.T) {
	root, _ := newFlowTestProject(t)
	scripts := filepath.Join(root, "scripts")
	wfCheck(t, os.MkdirAll(scripts, 0700))
	wfCheck(t, os.WriteFile(filepath.Join(scripts, "verify"), []byte("#!/bin/sh\necho start-run\nprintf 'diagnostic' >&2\ntest \"$1\" = quick\n"), 0700))
	for _, level := range []string{"quick", "full"} {
		c := &flowConsoleCollector{stage: "develop"}
		code, err := flowVerify(root, level, time.Now().Add(5*time.Second), nil, c.emit)
		wfCheck(t, err)
		events, _ := c.snapshot()
		serialized := mustJSON(events)
		if !strings.Contains(serialized, "scripts/verify "+level) || !strings.Contains(serialized, "diagnostic") || !strings.Contains(serialized, "start-run") {
			t.Fatal("missing verification command or output")
		}
		last := events[len(events)-1]["kind"]
		if level == "quick" && (code != 0 || last != "check") || level == "full" && (code == 0 || last != "error") {
			t.Fatal("verification result diverged from exit status")
		}
	}
}
