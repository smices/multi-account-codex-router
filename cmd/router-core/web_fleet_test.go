package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
)

func TestWebFleetRowsProjectsOnlyQueuedFleetJobs(t *testing.T) {
	base := strings.Repeat("a", 40)
	sha := strings.Repeat("b", 40)
	rows := []any{
		M{
			"queued": true, "id": "0123456789abcdef", "title": "Fix a small issue", "phase": "passed",
			"developer": "dev-a", "auditor": "review-b", "base": base, "sha": sha,
			"error": "", "offline": false, "private": "must not escape",
		},
		M{"queued": false, "id": "1111111111111111", "title": "local work", "phase": "editing"},
		M{"queued": true, "id": "not-an-id", "title": "invalid row", "phase": "passed"},
		M{
			"queued": true, "id": "2222222222222222", "title": "ignored offline title", "phase": "passed",
			"developer": "dev-a", "auditor": "review-b", "base": base, "sha": sha, "offline": true,
		},
		M{
			"queued": true, "id": "3333333333333333", "title": "offline failure", "phase": "failed",
			"error": "private token=not-for-ui", "offline": true,
		},
	}

	got := webFleetRows(rows)
	if len(got) != 3 {
		t.Fatalf("projected %d jobs, want 3", len(got))
	}
	wantKeys := []string{"base", "batchId", "canIntegrate", "canReceive", "developer", "goal", "id", "integration", "jobId", "mode", "offline", "phase", "progress", "projectId", "reason", "recovery", "reviewer", "stage", "title"}
	for _, row := range got {
		keys := make([]string, 0, len(row))
		for key := range row {
			keys = append(keys, key)
		}
		if !reflect.DeepEqual(sortedWebFleetKeys(keys), wantKeys) {
			t.Fatalf("unexpected API keys: %v", keys)
		}
		if _, found := row["private"]; found {
			t.Fatalf("unapproved field escaped: %#v", row)
		}
	}
	if got[0]["phase"] != "passed" || got[0]["base"] != "aaaaaaaaaaaa" || got[0]["canReceive"] != true {
		t.Fatalf("passed job projection lost its raw phase, base, or receive eligibility: %#v", got[0])
	}
	if got[0]["reason"] != "" {
		t.Fatalf("normal passed job should have no reason: %#v", got[0]["reason"])
	}
	if got[0]["recovery"] != nil {
		t.Fatalf("passed job should not suggest recovery: %#v", got[0]["recovery"])
	}
	if got[0]["goal"] != "Fix a small issue" || got[0]["stage"] != "passed" || got[0]["batchId"] != got[0]["id"] || got[0]["canIntegrate"] != false {
		t.Fatalf("scheduled row lost goal, stage, or integration fields: %#v", got[0])
	}
	progress := obj(got[0]["progress"])
	if progress["stage"] != "passed" || progress["tokens"] != nil {
		t.Fatalf("scheduled progress fabricated or omitted values: %#v", progress)
	}
	if got[1]["offline"] != true || got[1]["title"] != "离线演练" || got[1]["canReceive"] != false {
		t.Fatalf("offline candidate was made receivable: %#v", got[1])
	}
	recovery := obj(got[2]["recovery"])
	if recovery["action"] != "rehearse" || recovery["label"] != "重新离线演练" || strings.Contains(mustJSON(recovery), "not-for-ui") {
		t.Fatalf("offline failure recovery was unsafe or incorrectly wired: %#v", recovery)
	}
}

func TestWebFleetRecoveryUsesAllowlistedDiagnosticsAndManualSteps(t *testing.T) {
	tests := []struct {
		name, phase, issue, wantTitle, wantAction string
		manual, offline                           bool
		wantNext                                  string
	}{
		{"quota", "waiting", "dev-a 额度耗尽", "节点额度不足", "refresh", false, false, "在开发机和审核机检查"},
		{"version", "blocked", "版本已变更，请核对后重新派单", "节点版本不一致", "refresh", false, false, "此页不会同步机器"},
		{"workspace", "blocked", "工作区不可用", "节点工作区不可用", "refresh", false, false, "检查项目工作区可访问"},
		{"authorization", "retry", "授权或账号不可用", "节点账号授权不可用", "refresh", false, false, "完成登录或重新授权"},
		{"unavailable", "blocked", "connection timed out", "节点暂不可达", "refresh", false, false, "SSH 服务是否可用"},
		{"rejected-real", "rejected", "", "独立审核未通过", "fleet", false, false, "检查本次任务对应的差异"},
		{"rejected-scheduled-offline", "rejected", "", "独立审核未通过", "rehearse", false, true, "检查本次任务对应的差异"},
		{"rejected-manual-offline", "rejected", "", "独立审核未通过", "parallel-rehearse", true, true, "检查本次任务对应的差异"},
		{"unknown-real", "failed", "token=do-not-render", "任务失败，详情已隐藏", "fleet", false, false, "检查当前分支、git status"},
		{"unknown-wait", "retry", "unknown private failure", "任务正在等待节点", "refresh", false, false, "刷新不会重试任务"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recovery := webFleetRecovery(test.phase, test.issue, test.offline, test.manual)
			if recovery == nil {
				t.Fatal("expected recovery content")
			}
			keys := make([]string, 0, len(recovery))
			for key := range recovery {
				keys = append(keys, key)
			}
			if !reflect.DeepEqual(sortedWebFleetKeys(keys), []string{"action", "detail", "label", "next", "title"}) {
				t.Fatalf("unexpected recovery keys: %v", keys)
			}
			recoveryText := str(recovery["detail"]) + " " + str(recovery["next"])
			if recovery["title"] != test.wantTitle || recovery["action"] != test.wantAction || !strings.Contains(recoveryText, test.wantNext) {
				t.Fatalf("unexpected actionable recovery: %#v", recovery)
			}
			if strings.Contains(mustJSON(recovery), "do-not-render") {
				t.Fatalf("raw diagnostic escaped into recovery: %#v", recovery)
			}
		})
	}
	if recovery := webFleetRecovery("passed", "", false, false); recovery != nil {
		t.Fatalf("passed job should have no recovery: %#v", recovery)
	}
}

func TestWebFleetRowsMasksErrorsAndPaths(t *testing.T) {
	rows := []any{M{
		"queued": true, "id": "0123456789abcdef", "title": "Read /Volumes/person/private/project", "phase": "blocked",
		"error": "failed at /home/person/private/token.txt", "offline": false,
	}}
	got := webFleetRows(rows)
	if len(got) != 1 {
		t.Fatalf("projected %d jobs, want 1", len(got))
	}
	if got[0]["title"] != "内容已隐藏" || got[0]["reason"] != "任务异常，详情已隐藏" {
		t.Fatalf("sensitive text was not masked: %#v", got[0])
	}
}

func TestWebFleetBindingMatchesActionHeadNodesAndRoles(t *testing.T) {
	binding := webFleetBinding{
		action: "fleet-manual", repo: "/work/repo", head: strings.Repeat("a", 40),
		developer: "dev-a", reviewer: "review-b", nodes: []string{"dev-a", "review-b"},
	}
	if !binding.matches("fleet-manual", "/work/repo", strings.Repeat("a", 40), "dev-a", "review-b", []string{"review-b", "dev-a"}) {
		t.Fatal("equivalent node order should preserve binding")
	}
	checks := []struct {
		name                            string
		action, repo, head, dev, review string
		nodes                           []string
	}{
		{"action", "fleet", "/work/repo", strings.Repeat("a", 40), "dev-a", "review-b", []string{"dev-a", "review-b"}},
		{"repo", "fleet-manual", "/work/other", strings.Repeat("a", 40), "dev-a", "review-b", []string{"dev-a", "review-b"}},
		{"head", "fleet-manual", "/work/repo", strings.Repeat("b", 40), "dev-a", "review-b", []string{"dev-a", "review-b"}},
		{"developer", "fleet-manual", "/work/repo", strings.Repeat("a", 40), "review-b", "review-b", []string{"dev-a", "review-b"}},
		{"reviewer", "fleet-manual", "/work/repo", strings.Repeat("a", 40), "dev-a", "dev-a", []string{"dev-a", "review-b"}},
		{"nodes", "fleet-manual", "/work/repo", strings.Repeat("a", 40), "dev-a", "review-b", []string{"dev-a", "review-c"}},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			if binding.matches(check.action, check.repo, check.head, check.dev, check.review, check.nodes) {
				t.Fatal("changed plan binding was accepted")
			}
		})
	}
}

func TestWebFleetPlanRejectsUnknownActionWithoutReadingMachineState(t *testing.T) {
	if _, execute, err := webFleetPlan("unknown", "", "", "", ""); err == nil || execute != nil {
		t.Fatalf("unknown action returned executable plan: execute=%v err=%v", execute != nil, err)
	}
}

func TestWebFleetManualJobRef(t *testing.T) {
	batch, job, ok := webFleetManualJobRef("0123456789abcdef:fedcba9876543210")
	if !ok || batch != "0123456789abcdef" || job != "fedcba9876543210" {
		t.Fatalf("valid manual candidate reference rejected: %q %q %v", batch, job, ok)
	}
	for _, value := range []string{"0123456789abcdef", "../bad:fedcba9876543210", "0123456789abcdef:bad", "0123456789abcdef:fedcba9876543210:extra"} {
		if _, _, ok := webFleetManualJobRef(value); ok {
			t.Fatalf("invalid manual candidate reference accepted: %q", value)
		}
	}
}

func sortedWebFleetKeys(keys []string) []string {
	copyKeys := append([]string(nil), keys...)
	sort.Strings(copyKeys)
	return copyKeys
}

func webBatchTestProject(t *testing.T) (string, string) {
	t.Helper()
	root, _ := newFlowTestProject(t)
	if err := os.MkdirAll(clusterRoot(), 0700); err != nil {
		t.Fatal(err)
	}
	nodes := M{
		"dev-a":    "router@dev-a.invalid",
		"review-b": "router@review-b.invalid",
		"extra-c":  "router@extra-c.invalid",
	}
	if err := writeMap(clusterRegistryPath(), nodes); err != nil {
		t.Fatal(err)
	}
	return root, localProjectPath(root)
}

func TestWebBatchPlanModesRoleSwapsAndProjectBinding(t *testing.T) {
	root, _ := webBatchTestProject(t)
	goals := []string{"First independent goal", "Second independent goal", "Third independent goal"}
	for _, mode := range []string{"serial", "chain", "parallel"} {
		t.Run(mode, func(t *testing.T) {
			summary, execute, err := webBatchPlan("collaborate", mode, goals, "dev-a", "review-b", "")
			if err != nil {
				t.Fatal(err)
			}
			if execute == nil || !strings.Contains(summary, "First independent goal") || !strings.Contains(summary, "Third independent goal") {
				t.Fatalf("incomplete collaboration preview: %q", summary)
			}
			if mode == "parallel" {
				if !strings.Contains(summary, "review-b → dev-a") {
					t.Fatalf("parallel plan did not swap roles: %q", summary)
				}
			} else if strings.Contains(summary, "review-b → dev-a") {
				t.Fatalf("%s plan unexpectedly swapped roles: %q", mode, summary)
			}
		})
	}

	_, execute, err := webBatchPlan("collaborate", "parallel", goals[:2], "dev-a", "review-b", "")
	if err != nil {
		t.Fatal(err)
	}
	webLocalCommitFile(t, root, "changed-after-preview.txt", "new HEAD\n")
	if _, err := execute(); err == nil || !strings.Contains(err.Error(), "重新预览") {
		t.Fatalf("stale project/base confirmation was accepted: %v", err)
	}
}

func TestWebBatchPlanRejectsInvalidModeRolesAndTooFewGoals(t *testing.T) {
	webBatchTestProject(t)
	for _, args := range []struct {
		name, mode  string
		goals       []string
		dev, review string
	}{
		{"mode", "random", []string{"a", "b"}, "dev-a", "review-b"},
		{"same roles", "parallel", []string{"a", "b"}, "dev-a", "dev-a"},
		{"one goal", "parallel", []string{"a"}, "dev-a", "review-b"},
	} {
		t.Run(args.name, func(t *testing.T) {
			if _, execute, err := webBatchPlan("collaborate", args.mode, args.goals, args.dev, args.review, ""); err == nil || execute != nil {
				t.Fatalf("invalid plan returned execution=%v err=%v", execute != nil, err)
			}
		})
	}
}

func TestWebBatchReceiveKeepsLegacyCLIBaseBinding(t *testing.T) {
	root, _ := webBatchTestProject(t)
	_, head, _, err := webFleetContext()
	if err != nil {
		t.Fatal(err)
	}
	batchID, jobID := "0123456789abcdef", "fedcba9876543210"
	folder := clusterBatchDir(batchID)
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	batch := M{"id": batchID, "base": head, "mode": "serial", "jobs": []any{M{"job": jobID, "phase": "passed", "sha": strings.Repeat("a", 40)}}}
	if err := writeMap(filepath.Join(folder, "state.json"), batch); err != nil {
		t.Fatal(err)
	}
	if _, execute, err := webFleetPlan("receive", "", "", "", batchID+":"+jobID); err != nil || execute == nil {
		t.Fatalf("unbound CLI batch receive preview changed: execute=%v err=%v", execute != nil, err)
	}
	if root == "" {
		t.Fatal("test project missing")
	}
}

func TestWebFleetManualRowsExposeProgressAndBoundIntegration(t *testing.T) {
	root, _ := webBatchTestProject(t)
	_, head, _, err := webFleetContext()
	if err != nil {
		t.Fatal(err)
	}
	batchID, jobID := "0123456789abcdef", "fedcba9876543210"
	folder := clusterBatchDir(batchID)
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	job := acceptanceBuildCandidate(t, root, head, folder, jobID, acceptanceFile{name: "candidate.txt", content: "checked candidate\n"})
	batch := M{
		"id": batchID, "base": head, "mode": "chain", "web_project_id": webBatchProjectID(root),
		"jobs": []any{M{
			"job": jobID, "goal": "Integrate two checked changes", "phase": "passed", "sha": job["sha"], "checksum": job["checksum"], "developer": "dev-a", "auditor": "review-b",
			"started": 100, "updated": 112, "attempt": jobID, "tokens": 37, "input": 21, "output": 16,
		}},
	}
	if err := writeMap(filepath.Join(folder, "state.json"), batch); err != nil {
		t.Fatal(err)
	}
	rows := webFleetManualRows()
	var row M
	for _, candidate := range rows {
		if candidate["batchId"] == batchID {
			row = candidate
			break
		}
	}
	if row == nil {
		t.Fatalf("batch %s missing from fleet projection", batchID)
	}
	keys := make([]string, 0, len(row))
	for key := range row {
		keys = append(keys, key)
	}
	wantKeys := []string{"base", "batchId", "canIntegrate", "canReceive", "developer", "goal", "id", "integration", "jobId", "mode", "offline", "phase", "progress", "projectId", "reason", "recovery", "reviewer", "stage", "title"}
	if !reflect.DeepEqual(sortedWebFleetKeys(keys), wantKeys) {
		t.Fatalf("unexpected manual fleet API keys: %v", keys)
	}
	progress := obj(row["progress"])
	if row["projectId"] != webBatchProjectID(root) || len(str(row["projectId"])) != 24 || row["mode"] != "chain" || row["goal"] != "Integrate two checked changes" || row["stage"] != "passed" || row["canIntegrate"] != true {
		t.Fatalf("fleet row lost batch, goal, project, or integration binding: %#v", row)
	}
	if progress["stage"] != "passed" || progress["started"] != 100 || progress["updated"] != 112 || progress["elapsed"] != 12 || progress["tokens"] != 37 || progress["input"] != 21 || progress["output"] != 16 {
		t.Fatalf("fleet progress projection lost worker usage or duration: %#v", progress)
	}
	_, execute, err := webBatchPlan("integrate", "", nil, "", "", batchID)
	if err != nil || execute == nil {
		t.Fatalf("valid bound integration preview rejected: execute=%v err=%v", execute != nil, err)
	}
	webLocalCommitFile(t, root, "advance-head.txt", "moved HEAD\n")
	if _, err := execute(); err == nil || !strings.Contains(err.Error(), "基准") {
		t.Fatalf("stale integration plan ignored project base binding: %v", err)
	}
}

func TestWebFleetManualRowsExposeOfflineRecoveryWithoutRawIssue(t *testing.T) {
	_, _ = webBatchTestProject(t)
	batchID, jobID := "1234567890abcdef", "fedcba9876543210"
	folder := clusterBatchDir(batchID)
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	batch := M{
		"id": batchID, "base": strings.Repeat("a", 40), "mode": "parallel", "offline": true,
		"web_project_id": webBatchOfflineProjectID,
		"jobs":           []any{M{"job": jobID, "goal": "Inspect sample validation", "phase": "rejected", "error": ""}},
	}
	if err := writeMap(filepath.Join(folder, "state.json"), batch); err != nil {
		t.Fatal(err)
	}
	var row M
	for _, candidate := range webFleetManualRows() {
		if candidate["batchId"] == batchID {
			row = candidate
			break
		}
	}
	if row == nil {
		t.Fatalf("manual batch %s missing from fleet projection", batchID)
	}
	recovery := obj(row["recovery"])
	if recovery["action"] != "parallel-rehearse" || recovery["title"] != "独立审核未通过" || strings.Contains(mustJSON(recovery), "Inspect sample validation") {
		t.Fatalf("offline manual recovery was unsafe or incorrectly wired: %#v", recovery)
	}
}

func TestWebBatchFakePeer(t *testing.T) {
	if os.Getenv("WEB_BATCH_FAKE_PEER") != "1" {
		return
	}
	reader := bufio.NewReader(os.Stdin)
	header, err := nodeReadHeader(reader)
	if err != nil {
		_ = nodeFrameResponse(os.Stdout, M{"error": err.Error()}, nil)
		os.Exit(0)
	}
	request := M{}
	if err := json.Unmarshal(header, &request); err != nil {
		_ = nodeFrameResponse(os.Stdout, M{"error": "test request invalid"}, nil)
		os.Exit(0)
	}
	body := make([]byte, num(request["size"]))
	if _, err := io.ReadFull(reader, body); err != nil {
		_ = nodeFrameResponse(os.Stdout, M{"error": "test body invalid"}, nil)
		os.Exit(0)
	}
	if request["console_stream"] == true && (request["op"] == "develop" || request["op"] == "review") {
		delete(request, "console_stream")
		var mu sync.Mutex
		request["_console"] = consoleEmit(func(event M) {
			mu.Lock()
			defer mu.Unlock()
			if nodeFrameConsoleEvent(os.Stdout, event) != nil {
				os.Exit(2)
			}
		})
	}
	peer := false
	if os.Getenv("WEB_BATCH_JOINT_PAIR") == "1" {
		// The pair's subprocesses on both machines use the restricted peer entry.
		peer = request["op"] == "fleet-probe" || request["op"] == "develop" || request["op"] == "review"
		localWaitResource = func() string { return "" }
	}
	info, payload, err := nodeHandle(request, body, peer)
	if err != nil {
		info, payload = M{"error": nodeError(err)}, nil
	}
	if err := nodeFrameResponse(os.Stdout, info, payload); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func TestWebBatchParallelRehearseRunsSyntheticIntegration(t *testing.T) {
	webBatchTestProject(t)
	if err := os.MkdirAll(nodeWorkspace(), 0700); err != nil {
		t.Fatal(err)
	}
	bin, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	sshDir := t.TempDir()
	ssh := filepath.Join(sshDir, "ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nexec \"$WEB_BATCH_FAKE_TEST_BIN\" -test.run='^TestWebBatchFakePeer$'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEB_BATCH_FAKE_TEST_BIN", bin)
	t.Setenv("WEB_BATCH_FAKE_PEER", "1")
	t.Setenv("PATH", sshDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, _, err := clusterRPC("dev-a", "doctor", M{"live": false}, nil); err != nil {
		t.Fatalf("synthetic SSH peer failed its preflight frame: %v", err)
	}

	_, execute, err := webBatchPlan("parallel-rehearse", "parallel", nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	result, err := execute()
	if err != nil {
		t.Fatal(err)
	}
	batchID := strings.TrimSuffix(strings.TrimPrefix(result, "并行演练批次 "), " 已通过交叉审核与联合验证")
	if !clusterHex16.MatchString(batchID) {
		t.Fatalf("rehearsal result omitted batch id: %q", result)
	}
	folder := clusterBatchDir(batchID)
	batch, err := readMap(filepath.Join(folder, "state.json"))
	if err != nil || !webBatchAllPassed(batch) || batch["offline"] != true || str(batch["mode"]) != "parallel" {
		t.Fatalf("synthetic rehearsal did not pass both parallel jobs: %#v err=%v", batch, err)
	}
	integration, err := readMap(filepath.Join(folder, "integration.json"))
	if err != nil || num(integration["verified"]) == 0 || !clusterHex40.MatchString(str(integration["tree"])) {
		t.Fatalf("synthetic joint integration did not pass: %#v err=%v", integration, err)
	}
	rows := webFleetManualRows()
	found := false
	for _, row := range rows {
		if row["batchId"] == batchID {
			found = true
			progress := obj(row["progress"])
			if row["mode"] != "parallel" || row["phase"] != "passed" || row["stage"] != "passed" || row["canIntegrate"] != false || str(row["projectId"]) != webBatchOfflineProjectID || progress["stage"] != "passed" {
				t.Fatalf("fleet row omitted collaboration progress or integration state: %#v", row)
			}
			if obj(row["integration"])["verified"] != true {
				t.Fatalf("fleet row omitted completed integration: %#v", row["integration"])
			}
		}
	}
	if !found {
		t.Fatalf("synthetic batch %s missing from fleet rows", batchID)
	}
}
