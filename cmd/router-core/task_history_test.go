package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func historySetPhase(t *testing.T, file, id, phase string) {
	t.Helper()
	data, err := loadProject(file)
	if err != nil {
		t.Fatal(err)
	}
	item := obj(obj(data["tasks"])[id])
	if item == nil {
		t.Fatalf("task %s missing while setting phase", id)
	}
	item["phase"] = phase
	item["done"] = phase == "done" || phase == "cancelled"
	if err := saveProject(file, data); err != nil {
		t.Fatal(err)
	}
}

func historyHasTask(t *testing.T, file, id string) bool {
	t.Helper()
	data, err := loadProject(file)
	if err != nil {
		t.Fatal(err)
	}
	return obj(obj(data["tasks"])[id]) != nil
}

func historyPlan(t *testing.T, action, id, phase string) (string, func() (string, error)) {
	t.Helper()
	summary, execute, err := taskHistoryPlan(action, id, phase)
	if err != nil {
		t.Fatal(err)
	}
	if execute == nil {
		t.Fatalf("taskHistoryPlan(%q, %q, %q) returned no execution", action, id, phase)
	}
	return summary, execute
}

func TestTaskHistoryDeleteOnlyFinalAndRejectsInterruptedOrLocked(t *testing.T) {
	_, file := newFlowTestProject(t)
	interrupted, err := flowAdd("Interrupted", "")
	if err != nil {
		t.Fatal(err)
	}
	historySetPhase(t, file, interrupted, "editing")
	if _, _, err := taskHistoryPlan("delete", interrupted, ""); err == nil {
		t.Fatal("deletion plan accepted an interrupted task")
	}

	active, err := flowAdd("Active and locked", "")
	if err != nil {
		t.Fatal(err)
	}
	historySetPhase(t, file, active, "editing")
	release, err := flowExclusive(file, active)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, _, err := taskHistoryPlan("delete", active, ""); err == nil {
		t.Fatal("deletion plan accepted a locked active task")
	}

	ready, err := flowAdd("Ready is not final", "")
	if err != nil {
		t.Fatal(err)
	}
	historySetPhase(t, file, ready, "ready")
	if _, _, err := taskHistoryPlan("delete", ready, ""); err == nil {
		t.Fatal("deletion plan accepted a ready task")
	}
}

func TestTaskHistoryPlanRejectsStaleAndDoesNotBroadenPurge(t *testing.T) {
	_, file := newFlowTestProject(t)
	selected, err := flowAdd("Initially final", "")
	if err != nil {
		t.Fatal(err)
	}
	historySetPhase(t, file, selected, "done")
	_, execute := historyPlan(t, "delete", selected, "")
	// Simulate a state change between preview and confirmation.
	historySetPhase(t, file, selected, "created")
	if _, err := execute(); err == nil {
		t.Fatal("stale deletion confirmation succeeded")
	}
	if !historyHasTask(t, file, selected) {
		t.Fatal("stale confirmation deleted the changed task")
	}

	first, err := flowAdd("Selected for purge", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := flowAdd("Must stay outside preview", "")
	if err != nil {
		t.Fatal(err)
	}
	historySetPhase(t, file, first, "cancelled")
	_, purge := historyPlan(t, "purge", "", "cancelled")
	// This task becomes eligible only after the preview; the preview's exact IDs
	// must remain bound to the confirmation.
	historySetPhase(t, file, second, "cancelled")
	if _, err := purge(); err != nil {
		t.Fatal(err)
	}
	if historyHasTask(t, file, first) {
		t.Fatal("purge did not delete its selected task")
	}
	if !historyHasTask(t, file, second) {
		t.Fatal("purge broadened its selection after preview")
	}
}

func TestTaskHistoryDeleteLeavesTaskWorktree(t *testing.T) {
	root, file := newFlowTestProject(t)
	id, err := flowAdd("Keep its worktree", "")
	if err != nil {
		t.Fatal(err)
	}
	path, err := flowCreateTree(root, file, id)
	if err != nil {
		t.Fatal(err)
	}
	_, branch, err := flowTreeInfo(file, id)
	if err != nil {
		t.Fatal(err)
	}
	historySetPhase(t, file, id, "done")
	_, execute := historyPlan(t, "delete", id, "")
	if _, err := execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("task deletion removed its worktree: %v", err)
	}
	if _, err := flowGit(root, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err != nil {
		t.Fatalf("task deletion removed its branch %q: %v", branch, err)
	}
}

func TestTaskHistoryCleanupRefusesDirtyUntrackedAndIgnored(t *testing.T) {
	for _, kind := range []string{"modified", "untracked", "ignored"} {
		t.Run(kind, func(t *testing.T) {
			root, file := newFlowTestProject(t)
			if kind == "ignored" {
				if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("ignored.tmp\n"), 0600); err != nil {
					t.Fatal(err)
				}
				for _, args := range [][]string{{"git", "add", ".gitignore"}, {"git", "commit", "-qm", "add ignore rule"}} {
					if err := exec.Command(args[0], args[1:]...).Run(); err != nil {
						t.Fatalf("%v: %v", args, err)
					}
				}
			}
			id, err := flowAdd("Refuse unsafe cleanup", "")
			if err != nil {
				t.Fatal(err)
			}
			path, err := flowCreateTree(root, file, id)
			if err != nil {
				t.Fatal(err)
			}
			_, branch, err := flowTreeInfo(file, id)
			if err != nil {
				t.Fatal(err)
			}
			historySetPhase(t, file, id, "cancelled")
			var name, content string
			switch kind {
			case "modified":
				name, content = "README.md", "dirty\n"
			case "untracked":
				name, content = "new-file.txt", "untracked\n"
			case "ignored":
				name, content = "ignored.tmp", "ignored\n"
			}
			if err := os.WriteFile(filepath.Join(path, name), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			_, cleanup, planErr := taskHistoryPlan("cleanup", id, "")
			if planErr == nil {
				if cleanup == nil {
					t.Fatal("cleanup plan returned no execution")
				}
				_, planErr = cleanup()
			}
			if planErr == nil {
				t.Fatalf("cleanup succeeded with %s content", kind)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("refused cleanup removed worktree: %v", err)
			}
			if _, err := flowGit(root, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err != nil {
				t.Fatalf("cleanup changed preserved branch %q: %v", branch, err)
			}
		})
	}
}

func TestTaskHistoryPurgeDoneAndAllSelectOnlyFinalTasks(t *testing.T) {
	_, file := newFlowTestProject(t)
	done, err := flowAdd("Done entry", "")
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := flowAdd("Cancelled entry", "")
	if err != nil {
		t.Fatal(err)
	}
	ready, err := flowAdd("Ready entry", "")
	if err != nil {
		t.Fatal(err)
	}
	historySetPhase(t, file, done, "done")
	historySetPhase(t, file, cancelled, "cancelled")
	historySetPhase(t, file, ready, "ready")
	_, purgeDone := historyPlan(t, "purge", "", "done")
	if _, err := purgeDone(); err != nil {
		t.Fatal(err)
	}
	if historyHasTask(t, file, done) || !historyHasTask(t, file, cancelled) || !historyHasTask(t, file, ready) {
		t.Fatal("done purge selected tasks outside the done phase")
	}
	_, purgeAll := historyPlan(t, "purge", "", "all")
	if _, err := purgeAll(); err != nil {
		t.Fatal(err)
	}
	if historyHasTask(t, file, cancelled) || !historyHasTask(t, file, ready) {
		t.Fatal("all purge failed to select final history or selected a ready task")
	}
	if _, _, err := taskHistoryPlan("purge", "", "ready"); err == nil {
		t.Fatal("purge accepted a nonfinal phase")
	}
}

func TestTaskHistoryCleanupRemovesCleanWorktreeAndKeepsBranch(t *testing.T) {
	root, file := newFlowTestProject(t)
	id, err := flowAdd("Clean task tree", "")
	if err != nil {
		t.Fatal(err)
	}
	path, err := flowCreateTree(root, file, id)
	if err != nil {
		t.Fatal(err)
	}
	_, branch, err := flowTreeInfo(file, id)
	if err != nil {
		t.Fatal(err)
	}
	historySetPhase(t, file, id, "cancelled")
	_, execute := historyPlan(t, "cleanup", id, "")
	if _, err := execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("clean worktree remains or stat failed: %v", err)
	}
	if _, err := flowGit(root, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err != nil {
		t.Fatalf("cleanup did not preserve branch %q: %v", branch, err)
	}
}

func TestTaskHistoryDeletePreservesIDHighWaterForFlowAndWebDraft(t *testing.T) {
	_, file := newWebLocalTestProject(t)
	webLocalUnlockTest(t)
	first, err := flowAdd("First task", "")
	if err != nil || first != "1" {
		t.Fatalf("first flowAdd = %q, %v", first, err)
	}
	last, err := flowAdd("Highest task", "")
	if err != nil || last != "2" {
		t.Fatalf("second flowAdd = %q, %v", last, err)
	}
	historySetPhase(t, file, last, "done")
	_, deleteLast := historyPlan(t, "delete", last, "")
	if _, err := deleteLast(); err != nil {
		t.Fatal(err)
	}

	next, err := flowAdd("After deleting maximum", "")
	if err != nil || next != "3" {
		t.Fatalf("flowAdd reused deleted ID: got %q, %v", next, err)
	}
	summary, execute, err := webLocalPlan("draft", "", "Web draft after deletion", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "草稿") {
		t.Fatalf("draft preview missing: %q", summary)
	}
	result, err := execute()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result, "#4") {
		t.Fatalf("webLocalPlan reused a deleted ID or disagreed with flowAdd: %q", result)
	}
}

func TestTaskHistoryCLIRequiresConfirmationAndPreviewsPurge(t *testing.T) {
	_, file := newFlowTestProject(t)
	id, err := flowAdd("CLI deletion preview", "")
	if err != nil {
		t.Fatal(err)
	}
	historySetPhase(t, file, id, "done")
	output, err := captureDiagnostics(t, func() error { return flowCommand([]string{"tasks", "delete", id}) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(output) == "" || !historyHasTask(t, file, id) {
		t.Fatalf("delete did not preview and leave task untouched: output=%q", output)
	}
	if err := flowCommand([]string{"tasks", "delete", id, "--confirm"}); err != nil {
		t.Fatal(err)
	}
	if historyHasTask(t, file, id) {
		t.Fatal("confirmed CLI deletion left task behind")
	}

	cancelled, err := flowAdd("CLI purge preview", "")
	if err != nil {
		t.Fatal(err)
	}
	historySetPhase(t, file, cancelled, "cancelled")
	output, err = captureDiagnostics(t, func() error { return flowCommand([]string{"tasks", "purge", "cancelled"}) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(output) == "" || !historyHasTask(t, file, cancelled) {
		t.Fatalf("purge did not preview and leave task untouched: output=%q", output)
	}
	if err := flowCommand([]string{"tasks", "purge", "cancelled", "--confirm"}); err != nil {
		t.Fatal(err)
	}
	if historyHasTask(t, file, cancelled) {
		t.Fatal("confirmed CLI purge left task behind")
	}
}
