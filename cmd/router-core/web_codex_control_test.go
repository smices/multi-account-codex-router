package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWebCodexSessionControls(t *testing.T) {
	root, _ := newFlowTestProject(t)
	home := dataPath("account-7")
	if e := os.MkdirAll(home, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(home, "auth.json"), []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := writeMap(dataPath("config.json"), M{"accounts": []any{M{"id": 7, "home": home}}}); e != nil {
		t.Fatal(e)
	}
	bin := t.TempDir()
	script := `#!/bin/sh
set -eu
test "$CODEX_HOME" = "$EXPECTED_HOME"
test "$PWD" -ef "$EXPECTED_DIR"
test "$1" = -c
shift 2
case "$1" in
 queue)
  test "$#" -eq 4 && test "$2" = --thread && test "$3" = "$SESSION" && test "$4" = "--message=--do not expand *" || exit 4
 ;;
 -a)
  test "$*" = "-a never exec --json --sandbox workspace-write resume $SESSION -"
  read -r line
  test "$line" = "do not echo me"
  if test -f block; then touch running; exec sleep 20; fi
 ;;
 *) exit 3;;
esac
echo private-do-not-display
`
	if e := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	s := webCodexSession{id: "fixture", thread: "018badba-0000-4000-8000-000000000001", home: home, dir: root, account: 7, phase: "open"}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("EXPECTED_HOME", home)
	t.Setenv("EXPECTED_DIR", root)
	t.Setenv("SESSION", s.thread)
	find := func(string) (webCodexSession, error) { return s, nil }
	if _, _, err := planSessionTurn(s, "codex-resume", "message", find); err == nil {
		t.Fatal("concurrent resume allowed")
	}
	_, run, err := planSessionTurn(s, "codex-queue", "--do not expand *", find)
	if err != nil {
		t.Fatal(err)
	}
	if msg, err := run(); err != nil || strings.Contains(msg, "private-") {
		t.Fatalf("queue: %v", err)
	}
	s.phase = "idle"
	if _, _, err := webCodexPlan("codex-stop", s.id, ""); err == nil {
		t.Fatal("foreign stop allowed")
	}
	_, run, err = planSessionTurn(s, "codex-resume", "do not echo me", find)
	if err != nil {
		t.Fatal(err)
	}
	s.phase = "open"
	if _, err := run(); err == nil {
		t.Fatal("stale action")
	}
	s.phase = "idle"
	if msg, err := run(); err != nil || strings.Contains(msg, "private-") {
		t.Fatalf("resume: %v", err)
	}
	if e := os.WriteFile("block", nil, 0600); e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { _, err := run(); done <- err }()
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until) && !regular("running"); {
		time.Sleep(15 * time.Millisecond)
	}
	if !regular("running") || !webCodexManaged(s.id) {
		t.Fatal("missing owned execution")
	}
	if _, err := run(); err == nil {
		t.Fatal("duplicate start")
	}
	_, stop, err := webCodexPlan("codex-stop", s.id, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop")
	}
	if _, err = stop(); err == nil {
		t.Fatal("stale stop allowed")
	}
}

func TestNodeUsageSafeProjection(t *testing.T) {
	w := new(nodeUsageWriter)
	event := `{"type":"turn.completed","usage":{"input_tokens":11,"output_tokens":4}}`
	for _, chunk := range []string{strings.Repeat("x", 280000) + event + "\n", event[:14], event[14:] + "\n", event} {
		if _, e := w.Write([]byte(chunk)); e != nil {
			t.Fatal(e)
		}
	}
	totals := addNodeUsage(M{"tokens": 4}, w.result(), M{})
	if len(totals) != 3 || totals["tokens"] != 34 || totals["input"] != 22 || totals["output"] != 8 {
		t.Fatal(totals)
	}
	if got := addNodeUsage(nil, M{"tokens": -1, "input": "12", "other": "secret"}, M{}); len(got) > 0 {
		t.Fatal("unsafe field accepted")
	}
}

func TestWebCodexOlderOpenSessionVisible(t *testing.T) {
	f := newWebCodexFixture(t)
	active := f.add(t, 1, "98888888-8888-4888-8888-888888888888", "active.jsonl", "cli", 1, 0)
	for i := 0; i < webCodexPerAccountLimit+3; i++ {
		f.add(t, 1, fmt.Sprintf("018badba-0000-4000-8000-%012d", i), fmt.Sprintf("rest-%d.jsonl", i), "cli", int64(i+20), 0)
	}
	path, err := filepath.EvalSymlinks(active)
	if err != nil {
		t.Fatal(err)
	}
	saved := webCodexOpenFileDetector
	t.Cleanup(func() { webCodexOpenFileDetector = saved })
	webCodexOpenFileDetector = func() (map[string]bool, error) { return map[string]bool{path: true}, nil }
	v, err := webCodexOverview()
	if err != nil {
		t.Fatal(err)
	}
	rows := v["sessions"].([]M)
	if len(rows) < 1 || rows[0]["phase"] != "open" {
		t.Fatal("older active session lost")
	}
	if _, err := webCodexFind(str(rows[0]["id"])); err != nil {
		t.Fatal("older session not targetable")
	}
}
