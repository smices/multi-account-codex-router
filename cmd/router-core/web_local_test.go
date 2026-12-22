package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func webLocalUnlockTest(t *testing.T) {
	t.Helper()
	if err := openSession([]byte("web-local-test-password"), true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = vaultCall("lock", "", nil) })
}

func newWebLocalTestProject(t *testing.T) (string, string) {
	t.Helper()
	root, _ := newFlowTestProject(t)
	home, err := os.MkdirTemp("/tmp", "rwl-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	return root, localProjectPath(root)
}

func webLocalCommitFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"git", "add", "--", name}, {"git", "commit", "-qm", "fixture update"}} {
		if err := exec.Command(args[0], args[1:]...).Run(); err != nil {
			t.Fatalf("git fixture update failed: %v", err)
		}
	}
}

func TestWebLocalDraftWithoutVerifyOnCleanProject(t *testing.T) {
	root, file := newWebLocalTestProject(t)
	webLocalUnlockTest(t)

	summary, execute, err := webLocalPlan("draft", "", "Add a narrow feature", "Check the result", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "加密任务库") || !strings.Contains(summary, "不调用模型") {
		t.Fatalf("unsafe or incomplete draft preview: %q", summary)
	}
	if _, err = os.Stat(filepath.Join(root, "scripts", "verify")); !os.IsNotExist(err) {
		t.Fatalf("fixture unexpectedly has scripts/verify: %v", err)
	}
	result, err := execute()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result, "草稿 #1") {
		t.Fatalf("draft result did not return its task ID: %q", result)
	}
	data, err := loadProject(file)
	if err != nil {
		t.Fatal(err)
	}
	task := obj(obj(data["tasks"])["1"])
	if task["phase"] != "created" || task["label"] != "Add a narrow feature" || task["accept"] != "Check the result" {
		t.Fatalf("unexpected created draft: %#v", task)
	}
}

func TestWebLocalPlanRevalidatesHead(t *testing.T) {
	root, file := newWebLocalTestProject(t)
	webLocalUnlockTest(t)
	_, execute, err := webLocalPlan("draft", "", "Bound to original HEAD", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	webLocalCommitFile(t, root, "later.txt", "head moved\n")
	if _, err = execute(); err == nil || !strings.Contains(err.Error(), "HEAD 已变化") {
		t.Fatalf("stale plan error = %v", err)
	}
	data, loadErr := loadProject(file)
	if loadErr == nil && len(obj(data["tasks"])) != 0 {
		t.Fatalf("stale plan created a task: %#v", obj(data["tasks"]))
	}
}

func TestWebLocalInfoHidesStoredErrorAndFindsOrphanDirtyStaleTask(t *testing.T) {
	root, file := newWebLocalTestProject(t)
	key, err := flowAdd("Interrupted fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	path, err := flowCreateTree(root, file, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "README.md"), []byte("changed in worktree\n"), 0600); err != nil {
		t.Fatal(err)
	}
	secret := "/private/test/path/provider-output-secret"
	if err := flowUpdateTask(file, key, M{"phase": "editing", "reason": secret}); err != nil {
		t.Fatal(err)
	}
	webLocalCommitFile(t, root, "later.txt", "HEAD moved\n")

	result := webLocalInfo(taskRow{localRoot: root, localKey: key})
	reason := str(result["reason"])
	if strings.Contains(reason, secret) || !strings.Contains(reason, "没有运行锁") || !strings.Contains(reason, "偏离任务检查点") || !strings.Contains(reason, "未核对的变更") || !strings.Contains(reason, "scripts/verify") {
		t.Fatalf("local info missed or leaked diagnostics: %q", reason)
	}
	actions, ok := result["actions"].([]string)
	if !ok {
		t.Fatalf("unexpected action schema: %#v", result["actions"])
	}
	if !containsString(actions, "pause") || !containsString(actions, "recreate") {
		t.Fatalf("stale interrupted task info = %#v", result)
	}
}

func TestWebLocalRunPreviewUsesOfflineAccountValidationAndCreatesTask(t *testing.T) {
	root, file := newWebLocalTestProject(t)
	webLocalCommitFile(t, root, "scripts/verify", "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(root, "scripts", "verify"), 0755); err != nil {
		t.Fatal(err)
	}
	// The execute bit must be part of HEAD for the same reason the runner checks it.
	if err := exec.Command("git", "add", "scripts/verify").Run(); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "commit", "-qm", "make verify executable").Run(); err != nil {
		t.Fatal(err)
	}
	webLocalUnlockTest(t)

	accountDir := accountHome(1)
	if err := os.MkdirAll(accountDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(accountDir, "auth.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	writeTestAccountConfig(t, M{"id": 1, "name": "fixture", "home": accountDir})

	capture := filepath.Join(t.TempDir(), "run-args")
	stub := filepath.Join(t.TempDir(), "router-stub")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$WEB_LOCAL_ARGS\"\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEB_LOCAL_ARGS", capture)
	oldSelf := webLocalSelfPath
	webLocalSelfPath = func() string { return stub }
	t.Cleanup(func() { webLocalSelfPath = oldSelf })

	summary, execute, err := webLocalPlan("run", "", "Run without online quota lookup", "Verify the task", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "开发账号 #1") || !strings.Contains(summary, "审查账号 #1") || !strings.Contains(summary, "scripts/verify") || !strings.Contains(summary, "模型提供方") {
		t.Fatalf("run preview omitted account or side effect details: %q", summary)
	}
	result, err := execute()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result, "新任务 #1") {
		t.Fatalf("run result did not return task ID: %q", result)
	}
	args, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "run\n1\n--review-account\n1\n--execute\n") {
		t.Fatalf("run handoff was not bound to the selected task/accounts: %q", args)
	}
	data, err := loadProject(file)
	if err != nil {
		t.Fatal(err)
	}
	task := obj(obj(data["tasks"])["1"])
	if task["label"] != "Run without online quota lookup" || num(task["account"]) != 1 || num(task["review_account"]) != 1 {
		t.Fatalf("unexpected task created for run: %#v", task)
	}
}

func webLocalReadyTask(t *testing.T, root, file string) (string, string) {
	t.Helper()
	key, err := flowAdd("Reviewed task", "Review and validation pass")
	if err != nil {
		t.Fatal(err)
	}
	path, err := flowCreateTree(root, file, key)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(path, "change.txt"), []byte("accepted\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fingerprint, err := flowFingerprint(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = flowUpdateTask(file, key, M{"phase": "ready", "review": fingerprint, "snapshot": fingerprint}); err != nil {
		t.Fatal(err)
	}
	return key, path
}

func TestWebLocalDoneRejectsPreAndPostPreviewWorktreeMutation(t *testing.T) {
	root, file := newWebLocalTestProject(t)
	webLocalUnlockTest(t)
	key, path := webLocalReadyTask(t, root, file)
	if err := os.WriteFile(filepath.Join(path, "change.txt"), []byte("changed before preview\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, execute, err := webLocalPlan("done", webLocalIDPrefix+key, "", "", 0, 0); err == nil || execute != nil {
		t.Fatalf("stale worktree passed completion preview: execute=%v err=%v", execute != nil, err)
	}
	if err := os.WriteFile(filepath.Join(path, "change.txt"), []byte("accepted\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fingerprint, err := flowFingerprint(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = flowUpdateTask(file, key, M{"review": fingerprint, "snapshot": fingerprint}); err != nil {
		t.Fatal(err)
	}
	_, execute, err := webLocalPlan("done", webLocalIDPrefix+key, "", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(path, "change.txt"), []byte("changed after preview\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = execute(); err == nil || !strings.Contains(err.Error(), "已偏离验收记录") {
		t.Fatalf("stale post-preview worktree error = %v", err)
	}
	item, err := flowStateTask(file, key)
	if err != nil || item["phase"] != "ready" || item["done"] == true {
		t.Fatalf("failed completion changed the accepted task: %#v err=%v", item, err)
	}
}

func TestWebLocalDoneRejectsChangedProjectBase(t *testing.T) {
	root, file := newWebLocalTestProject(t)
	webLocalUnlockTest(t)
	key, _ := webLocalReadyTask(t, root, file)
	webLocalCommitFile(t, root, "later.txt", "new base\n")
	if _, execute, err := webLocalPlan("done", webLocalIDPrefix+key, "", "", 0, 0); err == nil || execute != nil {
		t.Fatalf("task with a stale base passed completion preview: execute=%v err=%v", execute != nil, err)
	}
	key, _ = webLocalReadyTask(t, root, file)
	_, execute, err := webLocalPlan("done", webLocalIDPrefix+key, "", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	webLocalCommitFile(t, root, "later-again.txt", "base changed after preview\n")
	if _, err = execute(); err == nil || !strings.Contains(err.Error(), "项目分支或 HEAD 已变化") {
		t.Fatalf("post-preview base mutation error = %v", err)
	}
}

func TestWebLocalReadyStatusSeparatesCurrentAndStaleAcceptance(t *testing.T) {
	root, file := newWebLocalTestProject(t)
	webLocalUnlockTest(t)
	verifyPath := filepath.Join(root, "scripts", "verify")
	if err := os.MkdirAll(filepath.Dir(verifyPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(verifyPath, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "scripts/verify"}, {"commit", "-qm", "add verifier"}} {
		if err := exec.Command("git", args...).Run(); err != nil {
			t.Fatal(err)
		}
	}
	key, path := webLocalReadyTask(t, root, file)
	info := webLocalInfo(taskRow{localRoot: root, localKey: key})
	actions, ok := info["actions"].([]string)
	if !ok || !containsString(actions, "done") || workbenchTaskGroup("ready", actions) != "done" {
		t.Fatalf("current ready task lost its completion action or group: %#v", info)
	}

	if err := os.WriteFile(filepath.Join(path, "change.txt"), []byte("changed after review\n"), 0600); err != nil {
		t.Fatal(err)
	}
	info = webLocalInfo(taskRow{localRoot: root, localKey: key})
	actions, ok = info["actions"].([]string)
	if !ok || containsString(actions, "done") || !containsString(actions, "checkpoint") || !strings.Contains(str(info["reason"]), "审查通过后工作区内容已变化") || workbenchTaskGroup("ready", actions) != "attention" {
		t.Fatalf("stale ready task did not move to actionable attention: %#v", info)
	}
	_, execute, err := webLocalPlan("checkpoint", webLocalIDPrefix+key, "", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = execute(); err != nil {
		t.Fatalf("stale ready task could not take a reviewed checkpoint: %v", err)
	}
	updated, err := flowStateTask(file, key)
	if err != nil || updated["phase"] != "paused" || updated["review"] != nil {
		t.Fatalf("checkpoint did not invalidate the old acceptance: %#v err=%v", updated, err)
	}
}

func TestWebLocalReadyBaseDriftHasNoDoneAction(t *testing.T) {
	root, file := newWebLocalTestProject(t)
	key, _ := webLocalReadyTask(t, root, file)
	webLocalCommitFile(t, root, "base-moved.txt", "later base\n")
	info := webLocalInfo(taskRow{localRoot: root, localKey: key})
	actions, ok := info["actions"].([]string)
	if !ok || containsString(actions, "done") || !containsString(actions, "recreate") || !strings.Contains(str(info["reason"]), "偏离任务检查点") || workbenchTaskGroup("ready", actions) != "attention" {
		t.Fatalf("stale ready base did not offer the recreate path in attention: %#v", info)
	}
	if containsString(webLocalActions("ready", true, false, false, true, false), "done") {
		t.Fatal("locked ready task still offers done")
	}
}

func TestWebChangeSummaryOnlyAggregates(t *testing.T) {
	if got := webChangeSummary([]byte("?? private-dir/\n M private-name\nD  removed\nA  new\n")); got != "工作区变更 · 新增 2 项 · 修改 1 项 · 删除 1 项" {
		t.Fatalf("unexpected summary %q", got)
	}
}
