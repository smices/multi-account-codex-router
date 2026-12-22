package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func newFlowTestProject(t *testing.T) (string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(t.TempDir(), "project")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	commands := [][]string{
		{"git", "init", "-q"},
		{"git", "config", "user.name", "Flow Test"},
		{"git", "config", "user.email", "flow-test@example.invalid"},
	}
	for _, args := range commands {
		if err := exec.Command(args[0], args[1:]...).Run(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"git", "add", "README.md"}, {"git", "commit", "-qm", "initial"}} {
		if err := exec.Command(args[0], args[1:]...).Run(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	projectRoot, file, err := flowProject()
	if err != nil {
		t.Fatal(err)
	}
	return projectRoot, file
}

func TestFlowAddPreviewAndUpdate(t *testing.T) {
	_, file := newFlowTestProject(t)
	key, err := flowAdd("Add a focused change", "Quick verification passes")
	if err != nil || key != "1" {
		t.Fatalf("flowAdd = %q, %v", key, err)
	}
	if err := flowCommand([]string{"run", key}); err != nil {
		t.Fatal(err)
	}
	if err := flowCommand([]string{"tasks", "update", key, "Revise task", "--accept", "Full verification passes"}); err != nil {
		t.Fatal(err)
	}
	data, err := loadProject(file)
	if err != nil {
		t.Fatal(err)
	}
	item := obj(obj(data["tasks"])[key])
	if item["label"] != "Revise task" || item["accept"] != "Full verification passes" || item["phase"] != "created" {
		t.Fatalf("unexpected task after update: %#v", item)
	}
	if _, err := os.Stat(dataPath("config.json")); !os.IsNotExist(err) {
		t.Fatalf("preview unexpectedly consulted or created account config: %v", err)
	}
}

func TestFlowVerifyRecordsProjectMetric(t *testing.T) {
	_, file := newFlowTestProject(t)
	script := filepath.Join("scripts", "verify")
	if err := os.MkdirAll(filepath.Dir(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := flowCommand([]string{"verify", "quick"}); err != nil {
		t.Fatal(err)
	}
	data, err := loadProject(file)
	if err != nil {
		t.Fatal(err)
	}
	metric := obj(obj(data["metrics"])["verify-quick"])
	if num(metric["runs"]) != 1 || num(metric["passed"]) != 1 || floatValue(metric["seconds"]) < 0 {
		t.Fatalf("unexpected verification metric: %#v", metric)
	}
}

func TestFlowWorktreeCreateInspectAndCleanup(t *testing.T) {
	_, file := newFlowTestProject(t)
	key, err := flowAdd("Worktree lifecycle", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = flowCommand([]string{"worktree", "create", key}); err != nil {
		t.Fatal(err)
	}
	if err = flowCommand([]string{"worktree", "inspect", key}); err != nil {
		t.Fatal(err)
	}
	if err = flowCommand([]string{"tasks", "done", key}); err != nil {
		t.Fatal(err)
	}
	if err = flowCommand([]string{"worktree", "cleanup", key, "--confirm"}); err != nil {
		t.Fatal(err)
	}
	path, _, err := flowTreeInfo(file, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Lstat(path); !os.IsNotExist(statErr) {
		t.Fatalf("worktree path remains after cleanup: %v", statErr)
	}
}

func TestFlowDoneRejectsStaleReviewedWorktree(t *testing.T) {
	root, file := newFlowTestProject(t)
	key, path := webLocalReadyTask(t, root, file)
	if err := os.WriteFile(filepath.Join(path, "change.txt"), []byte("changed after review\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := flowCommand([]string{"tasks", "done", key}); err == nil {
		t.Fatal("completed a task whose worktree no longer matches the review")
	}
	item, err := flowStateTask(file, key)
	if err != nil || item["phase"] != "ready" || item["done"] == true {
		t.Fatalf("stale completion changed the task: %#v err=%v", item, err)
	}
}

func TestFlowLockedListUsesLegacyOnly(t *testing.T) {
	_, file := newFlowTestProject(t)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	legacy := M{"tasks": M{"2": M{"done": false, "label": "Legacy task"}}, "metrics": M{}}
	if err := writeMap(file, legacy); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataPath("private"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataPath("private", ".setup"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := flowCommand([]string{"tasks", "list"}); err != nil {
		t.Fatal(err)
	}
	if _, err := flowAdd("Must remain locked", ""); err == nil {
		t.Fatal("created a task while protected storage is locked")
	}
}

func TestFlowExecuteAndGateWithFakeCodexAndRealWorktree(t *testing.T) {
	root, file := newFlowTestProject(t)
	if err := os.MkdirAll(filepath.Join(root, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	verify := "#!/bin/sh\ntest -f change.txt\n"
	if err := os.WriteFile(filepath.Join(root, "scripts", "verify"), []byte(verify), 0755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"git", "add", "scripts/verify"}, {"git", "commit", "-qm", "add verifier"}} {
		if err := exec.Command(args[0], args[1:]...).Run(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	key, err := flowAdd("Create the verified file", "Quick and full checks pass")
	if err != nil {
		t.Fatal(err)
	}
	accountHome := dataPath("account-7")
	if err = os.MkdirAll(accountHome, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(accountHome, "auth.json"), []byte("synthetic test credential"), 0600); err != nil {
		t.Fatal(err)
	}
	defaultHome := filepath.Join(homeDir(), ".codex")
	if err = os.MkdirAll(defaultHome, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(filepath.Join(accountHome, "auth.json"), filepath.Join(defaultHome, "auth.json")); err != nil {
		t.Fatal(err)
	}
	if err = writeMap(dataPath("config.json"), M{"accounts": []any{M{"id": 7, "home": accountHome}}, "last_used": 0}); err != nil {
		t.Fatal(err)
	}
	if selected, e := flowChooseAccount(0); e != nil || selected != 7 {
		t.Fatalf("default auth symlink selected account %d, error %v", selected, e)
	}
	fake := filepath.Join(t.TempDir(), "fake-codex")
	fakeScript := `#!/bin/sh
out=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = -o ]; then shift; out="$1"; fi
  shift
done
if [ -n "$out" ]; then
  printf '{"pass":true,"findings":[]}\n' > "$out"
else
  printf 'ready\n' > change.txt
fi
printf '{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}\n'
`
	if err = os.WriteFile(fake, []byte(fakeScript), 0755); err != nil {
		t.Fatal(err)
	}
	oldSelf := flowSelfPath
	flowSelfPath = func() string { return fake }
	t.Cleanup(func() { flowSelfPath = oldSelf })
	if err = flowCommand([]string{"-a", "7", "run", key, "--execute", "--rounds", "1", "--timeout", "10"}); err != nil {
		t.Fatal(err)
	}
	item, err := flowStateTask(file, key)
	if err != nil || item["phase"] != "ready" || num(item["tokens"]) != 30 {
		t.Fatalf("task did not pass: %#v err=%v", item, err)
	}
	progress := webProgress(item)
	if progress["tokens"] != 30 || progress["input"] != 20 || progress["output"] != 10 || len(list(progress["events"])) < 5 || progress["activity"] != "等待人工交付" || obj(item["progress"])["active_since"] != nil {
		t.Fatal("incomplete end-to-end activity or token totals")
	}
	worktree, err := flowCheckTree(root, file, key)
	if err != nil {
		t.Fatal(err)
	}
	if data, e := os.ReadFile(filepath.Join(worktree, "change.txt")); e != nil || string(data) != "ready\n" {
		t.Fatalf("fake Codex did not modify isolated worktree: %q %v", data, e)
	}
	if err = flowCommand([]string{"gate", "--task", key, "--release", "--timeout", "10"}); err != nil {
		t.Fatal(err)
	}
}
