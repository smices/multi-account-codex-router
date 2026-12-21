package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func transportScript(t *testing.T, info M, body string) string {
	t.Helper()
	header, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "transport.sh")
	script := "#!/bin/sh\nprintf '%s\\n' '" + string(header) + "'\nprintf '%s' '" + body + "'\n"
	if err = os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestClusterTransportFrame(t *testing.T) {
	body := "reply"
	script := transportScript(t, M{"size": len(body), "sum": clusterChecksum([]byte(body)), "ok": true}, body)
	info, got, err := clusterTransport([]string{script}, "fake", "doctor", M{"live": false}, nil)
	if err != nil || string(got) != body || info["ok"] != true {
		t.Fatalf("transport result: info=%v body=%q err=%v", info, got, err)
	}
}

func TestClusterTransportRejectsBadFrame(t *testing.T) {
	script := transportScript(t, M{"size": 1, "sum": strings.Repeat("0", 64)}, "x")
	if _, _, err := clusterTransport([]string{script}, "fake", "doctor", nil, nil); err == nil || !strings.Contains(err.Error(), "响应校验失败") {
		t.Fatalf("expected checksum error, got %v", err)
	}
}

func TestClusterPlanRolesAndBounds(t *testing.T) {
	batch, err := clusterPlan([]string{"one", "two"}, []string{"dev", "review"}, "parallel", "codex", false)
	if err != nil {
		t.Fatal(err)
	}
	jobs := list(batch["jobs"])
	if str(obj(jobs[0])["developer"]) != "dev" || str(obj(jobs[1])["developer"]) != "review" {
		t.Fatal("parallel mode should alternate node ownership")
	}
	if _, err = clusterPlan([]string{""}, []string{"dev", "review"}, "serial", "codex", false); err == nil {
		t.Fatal("empty task was accepted")
	}
	if _, err = clusterPlan([]string{"one"}, []string{"same", "same"}, "serial", "codex", false); err == nil {
		t.Fatal("same developer and auditor were accepted")
	}
}

func TestNodeFramingAndPeerGate(t *testing.T) {
	var out strings.Builder
	if err := nodeFrameResponse(&out, M{"ok": true}, []byte("payload")); err != nil {
		t.Fatal(err)
	}
	line, payload, ok := strings.Cut(out.String(), "\n")
	if !ok || payload != "payload" {
		t.Fatalf("bad framed response %q", out.String())
	}
	var header M
	if err := json.Unmarshal([]byte(line), &header); err != nil || int(num(header["size"])) != len(payload) || str(header["sum"]) != clusterChecksum([]byte(payload)) {
		t.Fatalf("bad response header %v err=%v", header, err)
	}
	if _, _, err := nodeHandle(M{"op": "install"}, nil, true); err == nil || !strings.Contains(err.Error(), "连接仅限任务执行") {
		t.Fatalf("peer restriction failed: %v", err)
	}
	if _, _, err := nodeInstallTool(M{"python3": "3.12.0"}, []byte("not a binary")); err == nil || !strings.Contains(err.Error(), "工具不受管") {
		t.Fatalf("python is not a supported synced tool: %v", err)
	}
}

func TestPythonAndUVAreNotRequiredNodeTools(t *testing.T) {
	for _, name := range nodeRequiredTools {
		if name == "python3" || name == "uv" || name == "node" || name == "npm" {
			t.Fatalf("optional tool %q became required", name)
		}
	}
	if !nodeSyncOptionalTools["uv"] || !nodeSyncOptionalTools["opencode"] || !nodeSyncOptionalTools["rtk"] || !nodeSyncOptionalTools["hapi"] {
		t.Fatal("signed optional tool sync allowlist is incomplete")
	}
}

func TestOfflineNodeJobRoundTripIsIsolated(t *testing.T) {
	base, initial, err := clusterFixture()
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	devID := "1111111111111111"
	developed, candidate, err := nodeJobAt(M{"job": devID, "op": "develop", "sha": base, "base": base, "offline": true, "goal": "fixture"}, initial, workspace)
	if err != nil {
		t.Fatal(err)
	}
	if developed["quick"] != true || len(candidate) == 0 || !clusterHex40.MatchString(str(developed["sha"])) {
		t.Fatalf("invalid development result: %v", developed)
	}
	reviewed, _, err := nodeJobAt(M{"job": "2222222222222222", "op": "review", "sha": developed["sha"], "base": base, "offline": true, "reviewer": "codex", "goal": "fixture"}, candidate, workspace)
	if err != nil {
		t.Fatal(err)
	}
	if reviewed["passed"] != true || reviewed["full"] != true {
		t.Fatalf("offline review failed: %v", reviewed)
	}
}
