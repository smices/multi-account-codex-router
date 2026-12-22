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

func TestWebCodexChoiceNewThreadAndResume(t *testing.T) {
	f := newWebCodexFixture(t)
	home := f.homes[1]
	raw, e := os.ReadFile(filepath.Join(webModelTestHome(t), "models_cache.json"))
	if e != nil {
		t.Fatal(e)
	}
	cache := filepath.Join(home, "models_cache.json")
	if e = os.WriteFile(cache, raw, 0600); e != nil {
		t.Fatal(e)
	}
	if len(webModelCatalog()[1]) != 1 {
		t.Fatal("account options not available")
	}
	bin := t.TempDir()
	script := `#!/bin/sh
set -eu
test "$CODEX_HOME" = "$EXPECTED_HOME"
test "$PWD" -ef "$EXPECTED_DIR"
test "$1" = -c
shift 2
test "$1 $2 $3 $4 $5" = '-a never exec --json --sandbox'
shift 5
if test "$1" = read-only; then
 shift
 test "$#" = 7
 printf '{"type":"thread.star'
 printf 'ted","thread_id":"018badba-0000-4000-8000-000000000002"}\n'
else
 test "$1 $2" = 'workspace-write resume'
 shift 2
 test "$#" = 8
 test "$7" = "018badba-0000-4000-8000-000000000001"
fi
test "$1 $2 $3 $4 $5 $6" = '--model fixture-model -c model_reasoning_effort="high" -c service_tier="fast"'
for value in "$@";do last="$value";done
test "$last" = "-"
read -r line
test "$line" = 'test prompt'
`
	if e = os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("EXPECTED_HOME", home)
	t.Setenv("EXPECTED_DIR", f.project)
	s := webCodexSession{id: "fixture", thread: "018badba-0000-4000-8000-000000000001", account: 1, home: home, dir: f.project, phase: "open"}
	lookup := func(string) (webCodexSession, error) { return s, nil }
	started := make(chan string, 1)
	options := webTurnOptions{settings: webModelChoice{Model: "fixture-model", Effort: "high", Speed: "fast"},
		started: func(id string) {
			if webCodexManaged(id) && !webCodexManaged(s.id) {
				started <- id
			}
		}}
	if _, _, e := planSessionTurn(s, "codex-queue", "test prompt", lookup, options); e == nil {
		t.Fatal("queued message unexpectedly accepted settings")
	}
	for _, op := range []string{"codex-new", "codex-resume"} {
		if op == "codex-resume" {
			s.phase = "idle"
		}
		summary, run, e := planSessionTurn(s, op, "test prompt", lookup, options)
		if e != nil || !strings.Contains(summary, "fixture-model") || !strings.Contains(summary, "fast") || !strings.Contains(summary, "high") {
			t.Fatalf("preview: %v %v", summary, e)
		}
		if _, e = run(); e != nil {
			t.Fatal(e)
		}
	}
	select {
	case id := <-started:
		if id != webCodexOpaqueID(home, "018badba-0000-4000-8000-000000000002") || webCodexManaged(id) {
			t.Fatal("wrong identity or run not released")
		}
	default:
		t.Fatal("new thread ID was not published during execution")
	}
	_, run, e := planSessionTurn(s, "codex-resume", "test prompt", lookup, options)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Remove(cache); e != nil {
		t.Fatal(e)
	}
	if _, e = run(); e == nil {
		t.Fatal("settings not revalidated after preview")
	}
}

func TestWebCodexLastCommitUsesOnlySessionDirectory(t *testing.T) {
	f := newWebCodexFixture(t)
	const thread = "018badba-0000-4000-8000-000000000001"
	f.add(t, 1, thread, "fixture.jsonl", "cli", 1800000000, 0)
	detector := webCodexOpenFileDetector
	t.Cleanup(func() { webCodexOpenFileDetector = detector })
	webCodexOpenFileDetector = func() (map[string]bool, error) { return map[string]bool{}, nil }
	target := webCodexOpaqueID(f.homes[1], thread)
	if _, err := webCodexLastCommit(f.project); err == nil {
		t.Fatal("path accepted instead of opaque id")
	}
	if _, err := webCodexLastCommit(target); err == nil {
		t.Fatal("no git repository")
	}
	if _, e := flowGit(f.project, "init", "-q"); e != nil {
		t.Fatal(e)
	}
	if _, e := flowGit(f.project, "-c", "user.name=Example", "-c", "user.email=example@example.invalid", "commit", "--allow-empty", "-qm", "fixture summary password=sensitive"); e != nil {
		t.Fatal(e)
	}
	result, e := webCodexLastCommit(target)
	if e != nil || !strings.Contains(str(result["text"]), "fixture summary") || strings.Contains(str(result["text"]), "sensitive") {
		t.Fatalf("filtered commit: %v %v", result, e)
	}
}
