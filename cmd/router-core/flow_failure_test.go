package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFlowFailureCaptureClassifiesOnlyExplicitFailureEvents(t *testing.T) {
	tests := []struct {
		name string
		line string
		kind string
		fail bool
	}{
		{
			name: "error event with auth message",
			line: `{"type":"error","error":{"code":"invalid_api_key","message":"invalid API key"}}`,
			kind: "auth",
			fail: false,
		},
		{
			name: "failed turn with unavailable model",
			line: `{"type":"turn.failed","error":{"message":"model is not available"}}`,
			kind: "model",
			fail: true,
		},
		{
			name: "failure without a clear category",
			line: `{"type":"turn.failed","error":{"message":"request failed"}}`,
			kind: "",
			fail: true,
		},
		{
			name: "normal event containing error-like model text",
			line: `{"type":"item.completed","item":{"text":"invalid API key"}}`,
			kind: "",
			fail: false,
		},
		{
			name: "normal event with null error is not a failure",
			line: `{"type":"item.completed","error":null}`,
			kind: "",
			fail: false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			capture := &flowFailureCapture{}
			if _, err := (flowFailureJSONWriter{capture}).Write([]byte(test.line + "\n")); err != nil {
				t.Fatal(err)
			}
			kind, failed := capture.result()
			if kind != test.kind || failed != test.fail {
				t.Fatalf("result = (%q, %v), want (%q, %v)", kind, failed, test.kind, test.fail)
			}
		})
	}
}

func TestFlowFailureCaptureClearsTransientEventOnCompletedTurn(t *testing.T) {
	capture := &flowFailureCapture{}
	line := `{"type":"error","error":{"message":"invalid API key"}}` + "\n" +
		`{"type":"turn.completed","usage":{}}` + "\n"
	if _, err := (flowFailureJSONWriter{capture}).Write([]byte(line)); err != nil {
		t.Fatal(err)
	}
	kind, failed := capture.result()
	if kind != "" || failed {
		t.Fatalf("completed turn retained prior error: (%q, %v)", kind, failed)
	}
}

func TestFlowModelPreservesSuccessfulExitAndClassifiesFailedTurn(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "fake-codex")
	oldSelf := flowSelfPath
	flowSelfPath = func() string { return fake }
	t.Cleanup(func() { flowSelfPath = oldSelf })
	writeFake := func(output string) {
		t.Helper()
		if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf '%s\\n' '"+output+"'\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	writeFake(`{"type":"error","error":{"message":"invalid API key"}}
{"type":"turn.completed"}`)
	if err := flowModel(t.TempDir(), 1, "synthetic prompt", false, deadline, nil, M{}, "", false); err != nil {
		t.Fatalf("successful synthetic process with transient error event failed: %v", err)
	}
	writeFake(`{"type":"error","error":{"message":"invalid API key"}}`)
	if err := flowModel(t.TempDir(), 1, "synthetic prompt", false, deadline, nil, M{}, "", false); err != nil {
		t.Fatalf("successful synthetic process changed its exit-0 behavior: %v", err)
	}
	writeFake(`{"type":"turn.failed","error":{"message":"invalid API key"}}`)
	err := flowModel(t.TempDir(), 1, "synthetic prompt", false, deadline, nil, M{}, "", false)
	var coded *flowCodedError
	if !errors.As(err, &coded) || coded.kind != "auth" || coded.code != nil {
		t.Fatalf("failed turn = %#v, want auth without process code", err)
	}
	if err = os.WriteFile(fake, []byte("#!/bin/sh\nprintf 'connection refused\\n' >&2\nexit 23\n"), 0700); err != nil {
		t.Fatal(err)
	}
	err = flowModel(t.TempDir(), 1, "synthetic prompt", false, deadline, nil, M{}, "", false)
	if !errors.As(err, &coded) || coded.kind != "network" || coded.code == nil || *coded.code != 23 || err.Error() != "Codex 进程退出 23，请检查授权、沙箱和模型可用性" {
		t.Fatalf("nonzero model exit = %#v, want compatible reason with network code 23", err)
	}
}

func TestFlowTimedFailureCaptureUsesSyntheticCommand(t *testing.T) {
	capture := &flowFailureCapture{}
	code, err := flowTimedWithFailure(
		[]string{"sh", "-c", "printf 'connection refused\\n' >&2; exit 23"},
		t.TempDir(),
		"",
		time.Now().Add(5*time.Second),
		nil,
		nil,
		false,
		capture,
	)
	if err != nil || code != 23 {
		t.Fatalf("flowTimedWithFailure = (%d, %v), want (23, nil)", code, err)
	}
	kind, failed := capture.result()
	if kind != "network" || failed {
		t.Fatalf("capture result = (%q, %v), want (network, false)", kind, failed)
	}
}

func TestFlowFailureCaptureBoundsInputAndTaskValueIsSanitized(t *testing.T) {
	capture := &flowFailureCapture{}
	if _, err := capture.Write([]byte(strings.Repeat("private-output", flowFailureStderrLimit))); err != nil {
		t.Fatal(err)
	}
	if len(capture.stderr) > flowFailureStderrLimit {
		t.Fatalf("stderr capture grew to %d bytes", len(capture.stderr))
	}
	if _, err := (flowFailureJSONWriter{capture}).Write([]byte(strings.Repeat("x", flowFailureJSONLimit+1))); err != nil {
		t.Fatal(err)
	}
	if len(capture.jsonPending) > flowFailureJSONLimit {
		t.Fatalf("JSON capture grew to %d bytes", len(capture.jsonPending))
	}

	code := 7
	value := (flowFailureRecord{Stage: "verify_quick", Kind: "verify", Code: &code}).taskValue()
	if len(value) != 3 || value["stage"] != "verify_quick" || value["kind"] != "verify" || value["code"] != 7 {
		t.Fatalf("unexpected failure task value: %#v", value)
	}
	unknown := (flowFailureRecord{Stage: "editing", Kind: "unknown"}).taskValue()
	if len(unknown) != 2 || unknown["stage"] != "editing" || unknown["kind"] != "unknown" {
		t.Fatalf("unknown failure should omit code: %#v", unknown)
	}
}

func TestFlowFailureForUsesStageFallbackAndCodedCause(t *testing.T) {
	verify := flowFailureFor(errors.New("synthetic failure"), "verify_full", flowFailureKindForStage("verify_full"))
	if verify.Stage != "verify_full" || verify.Kind != "verify" || verify.Code != nil {
		t.Fatalf("stage fallback = %#v", verify)
	}
	code := 19
	coded := &flowCodedError{err: errors.New("synthetic failure"), kind: "quota", code: &code}
	record := flowFailureFor(coded, "editing", "unknown")
	if record.Stage != "editing" || record.Kind != "quota" || record.Code == nil || *record.Code != 19 {
		t.Fatalf("coded failure = %#v", record)
	}
	timeout := flowFailureFor(errFlowTimeout, "verify_quick", "verify")
	if timeout.Stage != "verify_quick" || timeout.Kind != "timeout" || timeout.Code != nil {
		t.Fatalf("timeout failure = %#v", timeout)
	}
}

func TestFlowCheckpointClearsStaleFailure(t *testing.T) {
	_, file := newFlowTestProject(t)
	key, err := flowAdd("Synthetic checkpoint task", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = flowUpdateTask(file, key, M{"failure": M{"stage": "editing", "kind": "auth"}}); err != nil {
		t.Fatal(err)
	}
	if err = flowUpdateTaskClearing(file, key, M{"phase": "paused"}, "failure"); err != nil {
		t.Fatal(err)
	}
	item, err := flowStateTask(file, key)
	if err != nil || item["failure"] != nil {
		t.Fatalf("checkpoint retained stale failure: %#v, err=%v", item["failure"], err)
	}
}

func TestFlowRetryClearsStaleFailureBeforeSyntheticRun(t *testing.T) {
	root, file := newFlowTestProject(t)
	if err := os.MkdirAll(filepath.Join(root, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "scripts", "verify"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"git", "add", "scripts/verify"}, {"git", "commit", "-qm", "add verifier"}} {
		if err := exec.Command(args[0], args[1:]...).Run(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	key, err := flowAdd("Synthetic retry task", "Quick and full checks pass")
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
  printf 'synthetic change\n' > change.txt
fi
printf '{"type":"turn.completed"}\n'
`
	oldSelf := flowSelfPath
	flowSelfPath = func() string { return fake }
	t.Cleanup(func() { flowSelfPath = oldSelf })
	// Exercise the entire persisted failure and retry path with no provider.
	if err = os.WriteFile(fake, []byte("#!/bin/sh\necho '401 Unauthorized PRIVATE_MARKER' >&2\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err = flowCommand([]string{"-a", "7", "run", key, "--execute", "--rounds", "1", "--timeout", "10"}); err == nil {
		t.Fatal("failed process should block the synthetic task")
	}
	stopped, err := flowStateTask(file, key)
	failure := obj(stopped["failure"])
	stored, encodeErr := json.Marshal(stopped)
	if err != nil || encodeErr != nil || stopped["phase"] != "blocked" || len(failure) != 3 || failure["kind"] != "auth" || failure["stage"] != "editing" || num(failure["code"]) != 1 || strings.Contains(string(stored), "PRIVATE_MARKER") {
		t.Fatal("failure state omitted its diagnosis or included raw output")
	}
	if err = os.WriteFile(fake, []byte(fakeScript), 0755); err != nil {
		t.Fatal(err)
	}
	if err = flowCommand([]string{"-a", "7", "retry", key, "--execute", "--rounds", "1", "--timeout", "10"}); err != nil {
		t.Fatal(err)
	}
	item, err := flowStateTask(file, key)
	if err != nil || item["phase"] != "ready" || item["failure"] != nil {
		t.Fatalf("synthetic retry did not clear stale failure: phase=%v failure=%#v err=%v", item["phase"], item["failure"], err)
	}
}

func TestFlowStoredFailureReasonNeverCopiesProviderOrPathErrors(t *testing.T) {
	code := 1
	for _, err := range []error{
		&flowCodedError{err: errors.New("PRIVATE_PROVIDER"), kind: "unknown", code: &code},
		&os.PathError{Op: "open", Path: "PRIVATE_LOCATION", Err: os.ErrPermission},
		errors.New("PRIVATE_TEXT"),
	} {
		if strings.Contains(flowStoredFailureReason(err), "PRIVATE") {
			t.Fatal("raw error persisted")
		}
	}
	c := &flowFailureCapture{}
	line := `{"type":"error","message":"invalid API key"}` + "\n" +
		`{"type":"turn.failed","error":{"message":"request failed"}}`
	_, _ = c.writeJSON([]byte(line))
	if kind, failed := c.result(); !failed || kind != "auth" {
		t.Fatal("generic terminal event lost the known cause")
	}
}
