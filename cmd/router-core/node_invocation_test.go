package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNodeCodexInvocationEvidence(t *testing.T) {
	bin := t.TempDir()
	fake := `#!/bin/sh
printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":17,"output_tokens":4}}'
`
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	start := time.Now().UnixMilli()
	stats, err := nodeRunModel(t.TempDir(), "test", false, time.Now().Add(time.Second*5), "")
	if err != nil {
		t.Fatal(err)
	}
	finish := time.Now().UnixMilli()
	data := addNodeUsage(nil, stats, M{"codexStartedMs": 1, "codexEndedMs": 2})
	a, b := codexInterval(data)
	if a < start || b < a || b > finish || num(data["tokens"]) != 21 {
		t.Fatal("expected measured CLI interval and reported tokens")
	}
	for _, bad := range []M{nil, {"codexStartedMs": 1}, {"codexStartedMs": 17, "codexEndedMs": 12}, {"codexStartedMs": 1, "codexEndedMs": 999999999}} {
		got := addNodeUsage(nil, bad, M{"codexStartedMs": 1, "codexEndedMs": 2})
		if got["codexStartedMs"] != nil || got["codexEndedMs"] != nil {
			t.Fatal("invalid interval retained")
		}
	}
	for _, offline := range []bool{false, true} {
		w := workflow{Spec: workflowSpec{Offline: offline}, Jobs: []workflowJob{{Attempts: []workflowEvent{{Stage: "develop"}}}}}
		w.finish(t.TempDir(), &workflowUnit{op: "develop", info: data, err: os.ErrInvalid})
		event := w.Jobs[0].Attempts[0]
		if offline && (event.CodexStartedMs != 0 || event.CodexEndedMs != 0) || !offline && (event.CodexStartedMs != a || event.CodexEndedMs != b) {
			t.Fatal("interval attached to wrong kind of attempt")
		}
	}
}

func TestNodeFleetServiceRequiresMatchingProcess(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	release := clusterRelease()
	wfCheck(t, os.MkdirAll(fleetDir(), 0700))
	wfCheck(t, writeMap(fleetDir("pair.json"), M{"primary": "a", "secondary": "b"}))
	req := M{"op": "fleet-service", "primary": "a", "release": release}
	check := func(ok bool) {
		t.Helper()
		_, _, err := nodeHandle(req, nil, false)
		if (err == nil) != ok {
			t.Fatalf("unexpected readiness: %v", err)
		}
	}
	check(false)
	unlock, err := lockFile(fleetDir("service.lock"), true)
	wfCheck(t, err)
	wfCheck(t, writeMap(fleetDir("instance.json"), M{"release": "old"}))
	check(false)
	wfCheck(t, writeMap(fleetDir("instance.json"), M{"release": release}))
	check(true)
	req["op"] = "fleet-start"
	check(true)
	if _, _, err := nodeHandle(req, nil, true); err == nil {
		t.Fatal("execution-only peer allowed to start scheduler")
	}
	unlock()
	req["primary"] = "b"
	check(false)
	req["primary"], req["op"] = "a", "fleet-service"
	check(false)
}

func TestNodeBuildToolsProbe(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("PATH", h)
	if err := os.WriteFile(filepath.Join(h, "go"), []byte("#!/bin/sh\n[ \"$1\" = version ] || exit 1\necho go-test-version\n"), 0700); err != nil {
		t.Fatal(err)
	}
	info, _, err := nodeHandle(M{"op": "doctor", "build": true}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	tools := obj(info["build"])
	if tools["go"] != "go-test-version" || tools["npm"] != "unavailable" || tools["node"] != "unavailable" {
		t.Fatal("incomplete build tool metadata")
	}
	info, _, err = nodeHandle(M{"op": "doctor"}, nil, false)
	if err != nil || info["build"] != nil {
		t.Fatal("build probe must be opt-in")
	}
	if err = clusterStatusCommand("sync", []string{"--build"}); err == nil {
		t.Fatal("build probe accepted for writes")
	}
}
