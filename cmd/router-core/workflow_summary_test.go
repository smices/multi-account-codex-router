package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestWorkflowSummaryProgress(t *testing.T) {
	w := &workflow{
		ID: "0123456789abcdef", Phase: "running", Root: "/private/project", Reason: "raw error",
		Spec: workflowSpec{Executor: "hybrid", Reviewer: "node-b", Steps: []workflowStep{{Goal: "secret goal"}, {Goal: "other goal"}}},
		Jobs: []workflowJob{
			{Phase: "running", Dev: 3, Tokens: 99999, Reason: "raw error", Attempts: []workflowEvent{
				{Stage: "develop", Status: "failed", Reason: "raw error", Tokens: 42, CodexStartedMs: 1000, CodexEndedMs: 2250, At: 1, End: 91},
				{Stage: "develop", Status: "passed", CodexStartedMs: 4000, CodexEndedMs: 4050},
				{Stage: "review", Status: "running", Tokens: 17, At: 1},
			}},
			{Phase: "queued"},
		},
	}
	got := workflowSummary(w)
	for _, want := range []string{
		"真实工作流 0123456789abcdef · hybrid · running",
		"步骤 1 · running · 开发 本机 #3 · 审核 节点 node-b",
		"尝试 1 · 开发 (develop) · failed · 插件报告 Token 42 · Codex 耗时 1.25s",
		"尝试 2 · 开发 (develop) · passed · 插件报告 Token 未报告 · Codex 耗时 50ms",
		"尝试 3 · 审核 (review) · running · 插件报告 Token 17 · Codex 耗时 未报告",
		"步骤 2 · queued", "暂无尝试记录",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("缺少 %q\n%s", want, got)
		}
	}
	for _, secret := range []string{"goal", "/private", "raw error", "99999", "90s"} {
		if strings.Contains(got, secret) {
			t.Fatalf("意外输出 %q", secret)
		}
	}
	w.Spec.Offline = true
	got = workflowSummary(w)
	if !strings.Contains(got, "离线演练") || strings.Contains(got, "Token") || strings.Contains(got, "耗时") || strings.Contains(got, "真实工作流") {
		t.Fatal(got)
	}
}

func TestWorkflowSummaryInvalidReports(t *testing.T) {
	w := &workflow{Spec: workflowSpec{Mode: "audit", Executor: "local"}, Jobs: []workflowJob{{Reviewer: "/private/node", Attempts: []workflowEvent{
		{Stage: "audit", Status: "passed", Tokens: -1, CodexStartedMs: 2, CodexEndedMs: 1},
		{Stage: "/private/stage", Status: "raw error", CodexEndedMs: 2000},
		{Stage: "audit", CodexStartedMs: 1, CodexEndedMs: 999999999},
	}}}}
	got := workflowSummary(w)
	if strings.Contains(got, "/private") || strings.Contains(got, "raw error") || !strings.Contains(got, "开发 不适用") || !strings.Contains(got, "只读审计") || strings.Count(got, "Token 未报告 · Codex 耗时 未报告") != 3 {
		t.Fatal(got)
	}
}

func TestWorkflowSummaryStatus(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const id = "0123456789abcdef"
	w := &workflow{ID: id, Phase: "queued", Spec: workflowSpec{Executor: "local", Steps: []workflowStep{{Goal: "example"}}}, Jobs: []workflowJob{{Phase: "queued"}}}
	var out bytes.Buffer
	calls := 0
	load := func(key string) (*workflow, error) {
		calls++
		if key != id {
			t.Fatal(key)
		}
		return w, nil
	}
	for _, args := range [][]string{nil, {"--summary"}, {id, "--other"}, {id, "--execute"}, {"--summary", id}, {id, "--summary", "--execute"}, {id, "--summary", "--summary"}, {"bad", "--summary"}} {
		if workflowStatus(&out, args, load) == nil {
			t.Fatal(args)
		}
	}
	if calls != 0 || out.Len() != 0 {
		t.Fatal("invalid arguments reached storage or output")
	}
	wfCheck(t, workflowStatus(&out, []string{id}, load))
	want, err := json.Marshal(workflowView(w))
	wfCheck(t, err)
	if out.String() != string(want)+"\n" {
		t.Fatal(out.String())
	}
	out.Reset()
	wfCheck(t, workflowStatus(&out, []string{id, "--summary"}, load))
	if out.String() != workflowSummary(w) || calls != 2 {
		t.Fatal(out.String())
	}
	out.Reset()
	err = workflowStatus(&out, []string{id, "--summary"}, func(string) (*workflow, error) { return nil, errors.New("/private/raw error") })
	if err == nil || strings.Contains(err.Error(), "private") || out.Len() != 0 {
		t.Fatal(err)
	}
}

func TestWorkflowSummaryCandidates(t *testing.T) {
	nodeSHA := strings.Repeat("a", 40)
	localSHA := strings.Repeat("b", 40)
	returnedSHA := strings.Repeat("c", 40)
	otherLocalSHA := strings.Repeat("d", 40)
	w := &workflow{
		Phase: "passed",
		Spec: workflowSpec{Executor: "fleet", Joint: true, Mode: "parallel",
			Plan: &jointPlan{Repos: []jointRepo{{Name: "api"}, {Name: "client"}, {Name: "worker"}}}},
		Jobs: []workflowJob{
			{Phase: "passed", SHA: nodeSHA},
			{Phase: "blocked", Revise: true, SHA: returnedSHA, Attempts: []workflowEvent{{Stage: "review", Status: "failed"}}},
			{Phase: "queued"},
			{Phase: "candidate", SHA: "invalid candidate"},
		},
		Final: &jointFinal{Round: 1, Files: map[string]int{"api": 2},
			Branches: map[string]string{"api": localSHA, "client": "invalid local candidate", "worker": otherLocalSHA}},
	}
	for _, imported := range []bool{false, true} {
		w.Imported = imported
		got := workflowSummary(w)
		for _, want := range []string{"步骤 1 · passed · 开发 待分配 · 审核 待分配 · 节点候选 SHA " + nodeSHA[:12], "步骤 2 · blocked · 开发 待分配 · 审核 待分配 · 节点候选 SHA " + returnedSHA[:12], "步骤 3 · queued · 开发 待分配 · 审核 待分配\n", "步骤 4 · candidate · 开发 待分配 · 审核 待分配\n", "尝试 1 · 审核 (review) · failed · 插件报告 Token 未报告 · Codex 耗时 未报告", "本机终审 · 第 1 轮", "api · 2 个文件"} {
			if !strings.Contains(got, want) {
				t.Fatalf("缺少 %q\n%s", want, got)
			}
		}
		if strings.Contains(got, "api · 2 个文件 · 本地候选 SHA "+localSHA[:12]) != imported ||
			strings.Contains(got, "worker · 本地候选 SHA "+otherLocalSHA[:12]) != imported ||
			strings.Count(got, "节点候选 SHA") != 2 ||
			strings.Count(got, "本地候选 SHA") != map[bool]int{false: 0, true: 2}[imported] ||
			strings.Contains(got, "已接收至本地") != imported ||
			strings.Contains(got, "尚未接收至本地") == imported {
			t.Fatal(got)
		}
		for _, unexpected := range []string{nodeSHA, localSHA, returnedSHA, otherLocalSHA, "invalid", "节点候选 SHA " + localSHA[:12], "本地候选 SHA " + nodeSHA[:12]} {
			if strings.Contains(got, unexpected) {
				t.Fatalf("意外输出 %q\n%s", unexpected, got)
			}
		}
	}
	for _, spec := range []workflowSpec{{Mode: "audit", Joint: true, Plan: w.Spec.Plan}, {Offline: true, Joint: true, Plan: w.Spec.Plan}} {
		w.Spec = spec
		if got := workflowSummary(w); strings.Contains(got, "候选 SHA") {
			t.Fatal(got)
		}
	}
}
