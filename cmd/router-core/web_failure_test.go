package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWebFailureKeepsOriginalCauseSeparateFromCurrentBlocker(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure M
		want    string
	}{
		{"legacy", nil, "旧记录未保存具体原因"},
		{"recent", M{"stage": "editing", "kind": "network", "code": 1}, "开发阶段 · 网络连接失败"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := M{"phase": "blocked", "round": 1, "reason": "Codex 进程退出 1，请检查授权、沙箱和模型可用性", "branch": "main"}
			if tc.failure != nil {
				task["failure"] = tc.failure
			}
			state := webLocalPlanState{task: task, head: M{"branch": "main"}}
			result := M{"actions": []string{"inspect", "cancel"}, "changes": "修改 1 项", "reason": webLocalStoredReason(str(task["reason"]))}
			webLocalRecovery(state, result, true, true, true, false)
			r := obj(result["recovery"])
			if r["action"] != "carry" || !strings.Contains(str(r["title"]), "旧工作区还有改动") || r["changes"] != "修改 1 项" || !strings.Contains(str(r["next"]), "原任务") {
				t.Fatalf("missing safe carry action: %v", r)
			}
			for _, part := range []string{"第 1 轮", "退出码 1", tc.want} {
				if !strings.Contains(str(r["cause"]), part) {
					t.Errorf("expected %q in failure %v", part, r["cause"])
				}
			}
		})
	}
}

func TestWebFailureOnlyDisplaysKnownFields(t *testing.T) {
	for kind, text := range map[string]string{
		"auth": "认证", "quota": "额度", "model": "模型", "network": "网络",
		"permission": "访问", "sandbox": "沙箱", "timeout": "超时", "verify": "验收", "review": "审查", "PRIVATE_KIND": "未能识别",
	} {
		task := M{"phase": "blocked", "reason": "PRIVATE_TEXT", "failure": M{"stage": "PRIVATE_STAGE", "kind": kind, "code": "PRIVATE_VALUE"}}
		f := webTaskFailure(task)
		if strings.Contains(f.summary+f.next, "PRIVATE") || !strings.Contains(f.summary, text) || f.next == "" || f.action == "" || f.label == "" {
			t.Errorf("unexpected failure guidance for %q: %+v", kind, f)
		}
		if (kind == "auth" || kind == "quota") != (f.action == "accounts") {
			t.Errorf("unexpected action for %v", kind)
		}
		task["phase"] = "ready"
		if webTaskFailure(task) != (webFailure{}) {
			t.Error("stale diagnosis on ready task")
		}
	}
}

func TestWebFailureStructuredStateCoversLegacyAndMalformedReasons(t *testing.T) {
	var task M
	if err := json.Unmarshal([]byte(`{"phase":"blocked","round":2,"failure":{"stage":"verify_full","kind":"verify","code":3},"reason":"PRIVATE_STDERR"}`), &task); err != nil {
		t.Fatal(err)
	}
	f := webTaskFailure(task)
	if !strings.Contains(f.summary, "第 2 轮 · 完整验证阶段") || !strings.Contains(f.summary, "退出码 3") || strings.Contains(f.summary, "PRIVATE") {
		t.Fatalf("unexpected summary %s", f.summary)
	}
	delete(task, "failure")
	if webTaskFailure(task).summary != "" || strings.Contains(webLocalStoredReason(str(task["reason"])), "PRIVATE") {
		t.Error("unknown legacy reason should be hidden")
	}
}

func TestWebFailureSpecificStopReasonOverridesStage(t *testing.T) {
	task := M{"phase": "blocked", "reason": "达到 Token 预算，停止后续调用", "failure": M{"stage": "reviewing", "kind": "review"}}
	f := webTaskFailure(task)
	if !strings.Contains(f.summary, "Token 预算") || strings.Contains(f.summary, "审查未通过") || !strings.Contains(f.next, "用量") {
		t.Fatal("a budget stop must not be presented as an adverse review")
	}
}
