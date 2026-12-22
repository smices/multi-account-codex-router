package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestNodeFailureReasonPrefixes(t *testing.T) {
	cases := []struct {
		name string
		line string
		turn bool
		want string
	}{
		{"authorization", `{"type":"turn.failed","error":{"message":"invalid api key secret-value"}}`, true, "Codex 请求未获授权"},
		{"quota", `{"type":"error","message":"rate limit exceeded"}`, false, "Codex 额度不足或受限"},
		{"network", `{"type":"turn.failed","error":{"message":"connection reset; /private/path"}}`, true, "Codex 网络连接失败"},
		{"timeout", `{"type":"turn.failed","error":{"message":"request timed out"}}`, true, "Codex 请求超时"},
		{"unknown", `{"type":"turn.failed","error":{"message":"provider secret /tmp/private.json"}}`, true, "Codex 回合失败"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			capture := new(flowFailureCapture)
			jsonWriter, _ := flowFailureWriter(capture)
			_, _ = jsonWriter.Write([]byte(tc.line + "\n"))
			got := nodeFailureReason(captureKind(capture), tc.turn)
			if !strings.HasPrefix(got, tc.want) {
				t.Fatalf("got %q, want prefix %q", got, tc.want)
			}
			if strings.Contains(got, "secret") || strings.Contains(got, "/private") || strings.Contains(got, ".json") {
				t.Fatalf("sensitive content leaked in %q", got)
			}
		})
	}
}

func TestNodeFailureSuccessEvent(t *testing.T) {
	capture := new(flowFailureCapture)
	jsonWriter, _ := flowFailureWriter(capture)
	_, _ = jsonWriter.Write([]byte(`{"type":"turn.failed","error":{"message":"request timed out"}}` + "\n"))
	_, _ = jsonWriter.Write([]byte(`{"type":"turn.completed"}` + "\n"))
	kind, failed := capture.result()
	if failed || kind != "" {
		t.Fatalf("completed event remained failed: kind=%q failed=%v", kind, failed)
	}
}

func captureKind(capture *flowFailureCapture) string {
	kind, _ := capture.result()
	return kind
}

func TestNodeFailureNodeRunSuccess(t *testing.T) {
	dir := t.TempDir()
	repo := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	exe := dir + "/codex"
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nprintf '%s\\n' '{\"type\":\"turn.completed\"}'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	oldPath := os.Getenv("PATH")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+oldPath)
	result, err := nodeRunModelCriteria(repo, "synthetic prompt", false, time.Now().Add(time.Minute), "", nil)
	if err != nil {
		t.Fatalf("node run failed: %v", err)
	}
	if result == nil || result["codexStartedMs"] == nil || result["codexEndedMs"] == nil {
		t.Fatalf("missing node usage timing: %#v", result)
	}
}
