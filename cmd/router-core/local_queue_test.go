package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func installLocalQueueVerifier(t *testing.T, root string) {
	t.Helper()
	verify := filepath.Join(root, "scripts", "verify")
	if err := os.MkdirAll(filepath.Dir(verify), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(verify, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"git", "add", "scripts/verify"}, {"git", "commit", "-qm", "synthetic local verifier"}} {
		if err := exec.Command(args[0], args[1:]...).Run(); err != nil {
			t.Fatalf("synthetic verifier commit failed: %v", err)
		}
	}
}

func installSyntheticAccount(t *testing.T, id int) string {
	t.Helper()
	home := accountHome(id)
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte("synthetic auth only"), 0600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestWebLocalAutomaticQueueDefersBindingAndSingleAccountFallsBack(t *testing.T) {
	root, file := newWebLocalTestProject(t)
	installLocalQueueVerifier(t, root)
	account := installSyntheticAccount(t, 1)
	writeTestAccountConfig(t, M{"id": 1, "name": "synthetic", "home": account})
	webLocalUnlockTest(t)

	summary, execute, err := webLocalPlan("queue", "", "Queue with live account selection", "Verify the queued change", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "开发账号 自动") || !strings.Contains(summary, "审查账号 自动") {
		t.Fatalf("automatic queue preview did not preserve automatic roles: %q", summary)
	}
	if _, err = execute(); err != nil {
		t.Fatal(err)
	}
	task, err := flowStateTask(file, "1")
	if err != nil || task["phase"] != "queued" || task["account"] != nil || task["review_account"] != nil {
		t.Fatalf("automatic queue was pinned before dispatch: %#v err=%v", task, err)
	}
	dev, reviewer, err := webLocalAccounts(nil, 0, 0)
	if err != nil || dev != 1 || reviewer != 1 {
		t.Fatalf("one-account developer/reviewer fallback = (%d,%d,%v), want (1,1,nil)", dev, reviewer, err)
	}
}

func TestLocalTickResolvesMixedQueueLiveAndPreservesPinsOffline(t *testing.T) {
	root, file := newWebLocalTestProject(t)
	webLocalUnlockTest(t)
	oldWait := localWaitResource
	localWaitResource = func() string { return "" }
	t.Cleanup(func() { localWaitResource = oldWait })
	account1 := installSyntheticAccount(t, 1)
	account2 := installSyntheticAccount(t, 2)
	writeTestAccountConfig(t,
		M{"id": 1, "name": "synthetic-one", "home": account1},
		M{"id": 2, "name": "synthetic-two", "home": account2},
	)
	first, err := flowAdd("Automatic queued task", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := flowAdd("Pinned queued task", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = flowUpdateTask(file, first, M{"background": true, "phase": "queued", "queued_at": 1.0, "waiting_reason": ""}); err != nil {
		t.Fatal(err)
	}
	if err = flowUpdateTask(file, second, M{"background": true, "phase": "queued", "queued_at": 2.0, "account": 1, "review_account": 2, "waiting_reason": ""}); err != nil {
		t.Fatal(err)
	}
	oldQuota := localAccountQuota
	localAccountQuota = func(home string) (float64, error) {
		if home == account2 {
			return 80, nil
		}
		return 20, nil
	}
	t.Cleanup(func() { localAccountQuota = oldQuota })
	capture := filepath.Join(t.TempDir(), "args")
	stub := filepath.Join(t.TempDir(), "router-worker")
	if err = os.WriteFile(stub, []byte("#!/bin/sh\nprintf 'CALL\\n' >> \"$LOCAL_QUEUE_ARGS\"\nprintf '%s\\n' \"$@\" >> \"$LOCAL_QUEUE_ARGS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOCAL_QUEUE_ARGS", capture)
	oldSelf := localSelfPath
	localSelfPath = func() string { return stub }
	t.Cleanup(func() { localSelfPath = oldSelf })

	if status, tickErr := localTick(); tickErr != nil || status != "已处理一项" {
		t.Fatalf("first mixed queue dispatch = (%q,%v)", status, tickErr)
	}
	if err = flowUpdateTask(file, first, M{"background": false, "phase": "ready"}); err != nil {
		t.Fatal(err)
	}
	if status, tickErr := localTick(); tickErr != nil || status != "已处理一项" {
		t.Fatalf("pinned mixed queue dispatch = (%q,%v)", status, tickErr)
	}
	args, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	text := string(args)
	auto := "CALL\n-a\n2\nrun\n" + first + "\n--review-account\n1\n--execute\n--queued\n"
	pinned := "CALL\n-a\n1\nrun\n" + second + "\n--review-account\n2\n--execute\n--queued\n"
	if !strings.Contains(text, auto) || !strings.Contains(text, pinned) {
		t.Fatalf("mixed queue did not resolve live roles and preserve pins: %q", text)
	}
	if strings.Contains(text, "PRIVATE") || strings.Contains(text, account1) || strings.Contains(text, account2) {
		t.Fatal("dispatch arguments exposed synthetic account paths")
	}
	_ = root
}

func TestLocalTickPersistsAndProjectsPerTaskWaitingReason(t *testing.T) {
	root, file := newWebLocalTestProject(t)
	installLocalQueueVerifier(t, root)
	webLocalUnlockTest(t)
	oldWait := localWaitResource
	localWaitResource = func() string { return "" }
	t.Cleanup(func() { localWaitResource = oldWait })
	account := installSyntheticAccount(t, 1)
	writeTestAccountConfig(t, M{"id": 1, "name": "synthetic", "home": account})
	key, err := flowAdd("Wait for synthetic quota", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = flowUpdateTask(file, key, M{"background": true, "phase": "queued", "queued_at": 1.0}); err != nil {
		t.Fatal(err)
	}
	oldQuota := localAccountQuota
	localAccountQuota = func(string) (float64, error) { return 0, nil }
	t.Cleanup(func() { localAccountQuota = oldQuota })
	if status, tickErr := localTick(); tickErr != nil || status != "等待可用账号或额度" {
		t.Fatalf("quota wait = (%q,%v)", status, tickErr)
	}
	task, err := flowStateTask(file, key)
	if err != nil || task["waiting_reason"] != "等待账号额度恢复" {
		t.Fatalf("queued task did not retain a safe wait reason: %#v err=%v", task, err)
	}
	info := webLocalInfo(taskRow{localRoot: root, localKey: key})
	if info["waitingReason"] != "等待账号额度恢复" || !strings.Contains(str(info["reason"]), "等待账号额度恢复") {
		t.Fatalf("web local info did not expose the task wait reason: %#v", info)
	}
	localWaitResource = func() string { return "等待内存压力下降" }
	if status, tickErr := localTick(); tickErr != nil || status != "等待内存压力下降" {
		t.Fatalf("memory wait = (%q,%v)", status, tickErr)
	}
	updated, err := flowStateTask(file, key)
	if err != nil || updated["waiting_reason"] != "等待内存压力下降" {
		t.Fatalf("memory wait reason did not replace the prior quota reason: %#v err=%v", updated, err)
	}
}

func TestWorkbenchStateProjectsSanitizedAttemptsAndWaitReason(t *testing.T) {
	root, file := newWebLocalTestProject(t)
	installLocalQueueVerifier(t, root)
	webLocalUnlockTest(t)
	account := installSyntheticAccount(t, 1)
	writeTestAccountConfig(t, M{"id": 1, "name": "synthetic", "home": account})
	key, err := flowAdd("Workbench attempt projection", "")
	if err != nil {
		t.Fatal(err)
	}
	state := M{"account": 1, "review_account": 1, "attempt_seq": 1, "current_attempt": 1}
	flowAttemptBegin(state, 100)
	attempt := flowAttemptFind(state, 2)
	flowAttemptStage(state, "editing", 1, 101)
	attempt = flowAttemptFind(state, 2)
	attempt["tokens"], attempt["changes"], attempt["provider_output"] = 9, M{"files": 1, "added": 1, "changed": 0, "deleted": 0}, "WORKBENCH_PRIVATE_MARKER"
	state["phase"], state["failure"] = "blocked", M{"stage": "editing", "kind": "auth", "code": 7}
	flowAttemptFinish(state, "执行受阻", 102)
	if err = flowUpdateTask(file, key, M{
		"attempts": state["attempts"], "attempt_seq": state["attempt_seq"], "current_attempt": state["current_attempt"],
		"phase": "queued", "background": true, "queued_at": 1.0, "waiting_reason": "等待账号额度恢复",
	}); err != nil {
		t.Fatal(err)
	}
	workbench := &workbench{host: "127.0.0.1:43210", policy: "default-src 'none'"}
	token := workbench.pair(workbench.issue())
	request := httptest.NewRequest("GET", "http://"+workbench.host+"/api/v1/state", nil)
	request.Host = workbench.host
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	workbench.ServeHTTP(response, request)
	if response.Code != 200 {
		t.Fatalf("state endpoint returned %d: %s", response.Code, response.Body.String())
	}
	var result M
	if err = json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	var job M
	for _, raw := range list(result["tasks"]) {
		candidate := obj(raw)
		if candidate["id"] == webLocalIDPrefix+key {
			job = candidate
			break
		}
	}
	if job == nil || job["waitingReason"] != "等待账号额度恢复" {
		t.Fatalf("workbench omitted per-task wait reason: %#v", result["tasks"])
	}
	attempts := list(job["attempts"])
	if len(attempts) != 1 {
		t.Fatalf("workbench omitted attempt history: %#v", job)
	}
	view := obj(attempts[0])
	failure := obj(view["failure"])
	if view["outcome"] != "failed" || num(view["tokens"]) != 9 || num(obj(view["changes"])["files"]) != 1 || failure["kind"] != "auth" || num(failure["code"]) != 7 {
		t.Fatalf("workbench attempt projection omitted safe history: %#v", view)
	}
	encoded, err := json.Marshal(result)
	if err != nil || strings.Contains(string(encoded), "WORKBENCH_PRIVATE_MARKER") || strings.Contains(string(encoded), account) {
		t.Fatalf("workbench exposed raw output or account path: %s", encoded)
	}
}
