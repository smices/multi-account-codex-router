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

func TestNodeFailureSubprocess(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", dir)
	const fake = `#!/bin/sh
case "$TEST_STEP" in
  fail)
    printf '%s\n' '{"type":"turn.failed","error":{"message":"connection reset private-marker"}}'
    exit 0 ;;
  recover)
    printf '%s\n' '{"type":"turn.failed","error":{"message":"request timed out"}}'
    printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":23,"output_tokens":4}}'
    exit 0 ;;
  review)
    while [ "$#" -gt 1 ]; do
      if [ "$1" = "-o" ]; then
        printf '%s\n' '{"pass":true,"findings":[],"tokens":999,"codexStartedMs":2,"codexEndedMs":5}' > "$2"
        printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":13,"output_tokens":4}}'
        exit 0
      fi
      shift
    done
    exit 9 ;;
  *) printf '%s\n' "$TEST_STEP private-marker" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(dir+"/codex", []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ step, want string }{
		{"fail", "网络连接失败"}, {"unauthorized", "未获授权"}, {"quota exceeded", "额度不足"},
		{"sandbox denied", "沙箱拒绝"}, {"operation not permitted", "访问权限"}, {"model not found", "模型不可用"},
		{"request timeout", "请求超时"}, {"mystery", "进程失败"},
	} {
		t.Setenv("TEST_STEP", tc.step)
		out, err := nodeRunModel(t.TempDir(), "sample", false, time.Now().Add(10*time.Second), "")
		if out != nil || err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private-marker") {
			t.Errorf("unexpected result for %s", tc.step)
		}
	}
	for _, tc := range []struct {
		step   string
		tokens int
	}{{"recover", 27}, {"review", 17}} {
		t.Setenv("TEST_STEP", tc.step)
		review := tc.step == "review"
		started := time.Now().UnixMilli()
		out, err := nodeRunModel(t.TempDir(), "sample", review, time.Now().Add(10*time.Second), "")
		start, end := codexInterval(out)
		if err != nil || num(out["tokens"]) != tc.tokens || start < started || end < start || review && out["pass"] != true {
			t.Errorf("invalid %s result", tc.step)
		}
	}
}
