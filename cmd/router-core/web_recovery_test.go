package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func webRecoveryTestState(t *testing.T, withVerify bool) (webLocalPlanState, string) {
	t.Helper()
	root, file := newWebLocalTestProject(t)
	webLocalUnlockTest(t)
	if withVerify {
		path := filepath.Join(root, "scripts", "verify")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"git", "add", "scripts/verify"}, {"git", "commit", "-qm", "add synthetic verify"}} {
			if err := exec.Command(args[0], args[1:]...).Run(); err != nil {
				t.Fatalf("synthetic verify commit failed: %v", err)
			}
		}
	}
	key, err := flowAdd("Recover a synthetic task", "Keep changes reviewable")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := flowCreateTree(root, file, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := flowUpdateTask(file, key, M{"phase": "paused", "review": M{"passed": true}, "reason": "synthetic stopped state"}); err != nil {
		t.Fatal(err)
	}
	task, err := flowStateTask(file, key)
	if err != nil {
		t.Fatal(err)
	}
	head, err := flowCheckpoint(root)
	if err != nil {
		t.Fatal(err)
	}
	return webLocalPlanState{root: root, file: file, key: key, head: head, task: task}, tree
}

func webRecoveryWrite(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func webRecoveryNewTaskKey(t *testing.T, file, original string) string {
	t.Helper()
	data, err := loadProject(file)
	if err != nil {
		t.Fatal(err)
	}
	for key := range obj(data["tasks"]) {
		if key != original {
			return key
		}
	}
	return ""
}

func TestWebRecoveryCarryCopiesTrackedAndUntrackedChangesKeepsSource(t *testing.T) {
	state, source := webRecoveryTestState(t, false)
	webRecoveryWrite(t, source, "README.md", "modified in old task\n")
	webRecoveryWrite(t, source, "new-untracked.txt", "new file content\n")
	webLocalCommitFile(t, state.root, "later.txt", "new project commit\n")
	state.head, _ = flowCheckpoint(state.root)
	state.task, _ = flowStateTask(state.file, state.key)

	preview, execute, err := webRecoveryPlan(state, true)
	if err != nil || execute == nil || !strings.Contains(preview, "包含未跟踪文件") {
		t.Fatalf("carry preview omitted its file scope: preview=%q execute=%v err=%v", preview, execute != nil, err)
	}
	oldReadme := filepath.Join(source, "README.md")
	oldNewFile := filepath.Join(source, "new-untracked.txt")
	result, err := execute()
	if err != nil || !strings.Contains(result, "原任务不变") {
		t.Fatalf("carry execution failed or changed source task: result=%q err=%v", result, err)
	}
	newKey := webRecoveryNewTaskKey(t, state.file, state.key)
	if newKey == "" {
		t.Fatal("carry did not create a new task")
	}
	newTree, err := flowCheckTree(state.root, state.file, newKey)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"README.md": "modified in old task\n", "new-untracked.txt": "new file content\n"} {
		got, err := os.ReadFile(filepath.Join(newTree, name))
		if err != nil || string(got) != want {
			t.Fatalf("new task file %s = %q err=%v, want %q", name, got, err, want)
		}
	}
	if got, err := os.ReadFile(oldReadme); err != nil || string(got) != "modified in old task\n" {
		t.Fatalf("source tracked change was modified: %q err=%v", got, err)
	}
	if got, err := os.ReadFile(oldNewFile); err != nil || string(got) != "new file content\n" {
		t.Fatalf("source untracked file was modified: %q err=%v", got, err)
	}
	oldAfter, err := flowStateTask(state.file, state.key)
	if err != nil || !reflect.DeepEqual(oldAfter, state.task) {
		t.Fatalf("source task changed during carry: %#v err=%v", oldAfter, err)
	}
	projectStatus, err := flowGit(state.root, "status", "--porcelain")
	if err != nil || len(projectStatus) != 0 {
		t.Fatalf("project source changed during carry: %q err=%v", projectStatus, err)
	}
	newTask, err := flowStateTask(state.file, newKey)
	if err != nil || newTask["phase"] != "paused" || newTask["review"] != nil {
		t.Fatalf("new task was not left paused for review: %#v err=%v", newTask, err)
	}
}

func TestWebRecoveryCarryRejectsConflictWithoutChangingSource(t *testing.T) {
	state, source := webRecoveryTestState(t, false)
	webRecoveryWrite(t, source, "README.md", "old task conflict version\n")
	webLocalCommitFile(t, state.root, "README.md", "new project conflict version\n")
	state.head, _ = flowCheckpoint(state.root)
	state.task, _ = flowStateTask(state.file, state.key)

	_, execute, err := webRecoveryPlan(state, true)
	if err == nil || execute != nil || !strings.Contains(err.Error(), "冲突") {
		t.Fatalf("conflicting carry preview was accepted: execute=%v err=%v", execute != nil, err)
	}
	if got, readErr := os.ReadFile(filepath.Join(source, "README.md")); readErr != nil || string(got) != "old task conflict version\n" {
		t.Fatalf("source worktree changed on conflict: %q err=%v", got, readErr)
	}
	if got, readErr := os.ReadFile(filepath.Join(state.root, "README.md")); readErr != nil || string(got) != "new project conflict version\n" {
		t.Fatalf("new project HEAD changed on conflict: %q err=%v", got, readErr)
	}
	if key := webRecoveryNewTaskKey(t, state.file, state.key); key != "" {
		t.Fatalf("conflicting preview created task %s", key)
	}
}

func TestWebRecoveryCheckpointKeepsFilesAndInvalidatesReview(t *testing.T) {
	state, source := webRecoveryTestState(t, false)
	if err := flowUpdateTask(state.file, state.key, M{"failure": M{"stage": "editing", "kind": "network"}}); err != nil {
		t.Fatal(err)
	}
	state.task, _ = flowStateTask(state.file, state.key)
	webRecoveryWrite(t, source, "README.md", "checkpointed change\n")
	webRecoveryWrite(t, source, "checkpoint-new.txt", "checkpointed untracked\n")
	headBefore, err := flowGit(source, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	preview, execute, err := webRecoveryPlan(state, false)
	if err != nil || execute == nil || !strings.Contains(preview, "不会提交代码或调用模型") {
		t.Fatalf("checkpoint preview was incomplete: preview=%q execute=%v err=%v", preview, execute != nil, err)
	}
	result, err := execute()
	if err != nil || !strings.Contains(result, "已接管当前改动") {
		t.Fatalf("checkpoint execution failed: result=%q err=%v", result, err)
	}
	task, err := flowStateTask(state.file, state.key)
	if err != nil || task["phase"] != "paused" || task["review"] != nil || task["failure"] != nil {
		t.Fatalf("checkpoint did not pause task and clear review: %#v err=%v", task, err)
	}
	fingerprint, err := flowFingerprint(source)
	if err != nil || task["snapshot"] != fingerprint {
		t.Fatalf("checkpoint snapshot mismatch: got=%v want=%s err=%v", task["snapshot"], fingerprint, err)
	}
	headAfter, err := flowGit(source, "rev-parse", "HEAD")
	if err != nil || string(headAfter) != string(headBefore) {
		t.Fatalf("checkpoint committed files unexpectedly: before=%q after=%q err=%v", headBefore, headAfter, err)
	}
	if key := webRecoveryNewTaskKey(t, state.file, state.key); key != "" {
		t.Fatalf("checkpoint created another task %s", key)
	}
	if got, err := os.ReadFile(filepath.Join(source, "checkpoint-new.txt")); err != nil || string(got) != "checkpointed untracked\n" {
		t.Fatalf("checkpoint removed untracked file: %q err=%v", got, err)
	}
}

func TestWebRecoveryPlanRejectsChangedFilesAfterPreview(t *testing.T) {
	state, source := webRecoveryTestState(t, false)
	webRecoveryWrite(t, source, "README.md", "change in preview\n")
	_, execute, err := webRecoveryPlan(state, false)
	if err != nil || execute == nil {
		t.Fatalf("checkpoint preview failed: execute=%v err=%v", execute != nil, err)
	}
	webRecoveryWrite(t, source, "README.md", "change after preview\n")
	if _, err := execute(); err == nil || !strings.Contains(err.Error(), "重新预览") {
		t.Fatalf("stale recovery preview was not rejected: %v", err)
	}
	task, err := flowStateTask(state.file, state.key)
	if err != nil || !reflect.DeepEqual(task, state.task) {
		t.Fatalf("stale preview changed task state: %#v err=%v", task, err)
	}
	if key := webRecoveryNewTaskKey(t, state.file, state.key); key != "" {
		t.Fatalf("stale preview created task %s", key)
	}
	if got, err := os.ReadFile(filepath.Join(source, "README.md")); err != nil || string(got) != "change after preview\n" {
		t.Fatalf("stale preview changed the user's latest file: %q err=%v", got, err)
	}
}

func TestWebLocalRecoveryAdviceOffersCheckpointForChangedPausedWorktree(t *testing.T) {
	state, source := webRecoveryTestState(t, true)
	fingerprint, err := flowFingerprint(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := flowUpdateTask(state.file, state.key, M{"snapshot": fingerprint}); err != nil {
		t.Fatal(err)
	}
	webRecoveryWrite(t, source, "README.md", "changed after pause\n")

	result := webLocalInfo(taskRow{localRoot: state.root, localKey: state.key})
	actions, ok := result["actions"].([]string)
	recovery := obj(result["recovery"])
	if !ok || !containsString(actions, "checkpoint") || !containsString(actions, "cancel") {
		t.Fatalf("changed paused worktree lacks conditional actions: %#v", result)
	}
	if recovery["action"] != "checkpoint" || recovery["title"] != "任务暂停后工作区发生了变化" || !strings.Contains(str(result["advice"]), "检查工作区变更") || !strings.Contains(str(recovery["next"]), "新的检查点") {
		t.Fatalf("recovery advice does not describe checkpoint action: %#v", result)
	}
}
