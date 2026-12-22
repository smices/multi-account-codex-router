package main

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

const (
	testHAPIMachineID = "machine-real-123"
	testHAPISessionID = "session-real-456"
	testHAPIRoot      = "/srv/workspaces/projects"
	testHAPIPeerPath  = "/srv/workspaces/alpha"
)

func setupWebHAPITest(t *testing.T) (*[]any, *[]any) {
	t.Helper()
	oldFactory := webHAPIHubAPICallFactory
	oldCommand := webHAPICommand
	webHAPITargetStore.Lock()
	oldItems, oldByTarget := webHAPITargetStore.items, webHAPITargetStore.byTarget
	webHAPITargetStore.items = map[string]webHAPITargetEntry{}
	webHAPITargetStore.byTarget = map[webHAPITarget]string{}
	webHAPITargetStore.Unlock()

	machines := &[]any{M{
		"id":          testHAPIMachineID,
		"displayName": "runner-alpha",
		"metadata": M{
			"host":           "runner-alpha.local",
			"workspaceRoots": []any{testHAPIRoot},
			"credential":     "must-not-leak",
		},
	}}
	sessions := &[]any{M{
		"id":       testHAPISessionID,
		"active":   true,
		"thinking": true,
		"name":     "private session title",
		"messages": []any{M{"text": "private chat must not leak"}},
		"metadata": M{
			"machineId": testHAPIMachineID,
			"path":      testHAPIPeerPath,
			"title":     "private session title",
		},
	}}
	webHAPIHubAPICallFactory = func() (hubCall, error) {
		return func(path string, _ M) (M, error) {
			switch path {
			case "machines":
				return M{"machines": *machines}, nil
			case "sessions?limit=500&order=updatedAt&active=true":
				return M{"sessions": *sessions}, nil
			default:
				return nil, errors.New("unexpected synthetic HAPI path")
			}
		}, nil
	}
	webHAPICommand = func([]string, string, time.Duration) error { return nil }
	t.Cleanup(func() {
		webHAPIHubAPICallFactory = oldFactory
		webHAPICommand = oldCommand
		webHAPITargetStore.Lock()
		webHAPITargetStore.items = oldItems
		webHAPITargetStore.byTarget = oldByTarget
		webHAPITargetStore.Unlock()
	})
	return machines, sessions
}

func TestWebHAPIOverviewExposesOnlyOpaqueSafeFields(t *testing.T) {
	setupWebHAPITest(t)
	got, err := webHAPIOverview()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	output := string(encoded)
	for _, forbidden := range []string{testHAPIMachineID, testHAPISessionID, testHAPIRoot, testHAPIPeerPath, "must-not-leak", "private chat", "private session title"} {
		if strings.Contains(output, forbidden) {
			t.Fatalf("overview leaked %q: %s", forbidden, output)
		}
	}

	machines := got["machines"].([]M)
	peers := got["peers"].([]M)
	if len(machines) != 1 || len(peers) != 1 {
		t.Fatalf("unexpected overview counts: machines=%d peers=%d", len(machines), len(peers))
	}
	machine := machines[0]
	if machine["online"] != true || machine["name"] != "runner-alpha" {
		t.Fatalf("unexpected machine row: %#v", machine)
	}
	machineID := machine["id"].(string)
	peer := peers[0]
	if peer["machine"] != machineID || peer["project"] != "alpha" || peer["busy"] != true {
		t.Fatalf("unexpected peer row: %#v", peer)
	}
	dirs := machine["dirs"].([]M)
	if len(dirs) != 1 || dirs[0]["name"] != "projects" {
		t.Fatalf("unexpected directory rows: %#v", dirs)
	}
	for _, id := range []string{machineID, peer["id"].(string), dirs[0]["id"].(string)} {
		if !strings.HasPrefix(id, "hapi_") || strings.Contains(id, testHAPIMachineID) || strings.Contains(id, testHAPISessionID) {
			t.Fatalf("target id is not opaque: %q", id)
		}
	}
}

func TestWebHAPISendRevalidatesPeerPathAndKeepsMessageOnStdin(t *testing.T) {
	machines, sessions := setupWebHAPITest(t)
	view, err := webHAPIOverview()
	if err != nil {
		t.Fatal(err)
	}
	peer := view["peers"].([]M)[0]
	message := "Run the focused synthetic check"
	summary, execute, err := webHAPIPlan("hapi-send", peer["id"].(string), message)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(summary, message) || strings.Contains(summary, testHAPIPeerPath) || !strings.Contains(summary, "runner-alpha") || !strings.Contains(summary, "alpha") {
		t.Fatalf("unsafe or incomplete summary: %q", summary)
	}

	called := false
	webHAPICommand = func(args []string, gotMessage string, timeout time.Duration) error {
		called = true
		if gotMessage != message || timeout != 90*time.Second {
			t.Fatalf("unexpected command input: message=%q timeout=%s", gotMessage, timeout)
		}
		joined := strings.Join(args, " ")
		if strings.Contains(joined, message) || !strings.Contains(joined, testHAPISessionID) || !strings.Contains(joined, "--message-file -") {
			t.Fatalf("unsafe or incomplete peer command args: %#v", args)
		}
		return nil
	}
	(*sessions)[0].(M)["metadata"].(M)["path"] = "/srv/workspaces/changed"
	if _, err := execute(); err == nil || called {
		t.Fatalf("changed peer path was not rejected before send: called=%v err=%v", called, err)
	}
	(*sessions)[0].(M)["metadata"].(M)["path"] = testHAPIPeerPath
	(*machines)[0].(M)["online"] = false
	called = false
	if _, err := execute(); err == nil || called {
		t.Fatalf("offline peer machine was not rejected before send: called=%v err=%v", called, err)
	}
	(*machines)[0].(M)["online"] = true
	result, err := execute()
	if err != nil || !called || !strings.Contains(result, "已提交") {
		t.Fatalf("synthetic send did not complete: result=%q called=%v err=%v", result, called, err)
	}
}

func TestWebHAPISpawnUsesSelectedAllowedDirectoryAndCodexDefaultMode(t *testing.T) {
	machines, _ := setupWebHAPITest(t)
	view, err := webHAPIOverview()
	if err != nil {
		t.Fatal(err)
	}
	dir := view["machines"].([]M)[0]["dirs"].([]M)[0]
	message := "Inspect this selected project"
	summary, execute, err := webHAPIPlan("hapi-spawn", dir["id"].(string), message)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(summary, testHAPIRoot) || strings.Contains(summary, message) || !strings.Contains(summary, "runner-alpha") || !strings.Contains(summary, "projects") || !strings.Contains(summary, "default") {
		t.Fatalf("unsafe or incomplete spawn summary: %q", summary)
	}

	called := false
	webHAPICommand = func(args []string, gotMessage string, timeout time.Duration) error {
		called = true
		if gotMessage != message || timeout != 90*time.Second {
			t.Fatalf("unexpected command input: message=%q timeout=%s", gotMessage, timeout)
		}
		joined := strings.Join(args, " ")
		for _, arg := range []string{"spawn-peer", "--dir " + testHAPIRoot, "--machine " + testHAPIMachineID, "--agent codex", "--permission-mode default", "--message-file -"} {
			if !strings.Contains(joined, arg) {
				t.Fatalf("spawn args missing %q: %#v", arg, args)
			}
		}
		if strings.Contains(joined, message) {
			t.Fatalf("task content appeared in process arguments: %#v", args)
		}
		return nil
	}
	result, err := execute()
	if err != nil || !called || !strings.Contains(result, "Codex") {
		t.Fatalf("synthetic spawn did not complete: result=%q called=%v err=%v", result, called, err)
	}

	called = false
	(*machines)[0].(M)["metadata"].(M)["workspaceRoots"] = []any{"/srv/workspaces/revoked"}
	if _, err := execute(); err == nil || called {
		t.Fatalf("revoked directory was not rejected before spawn: called=%v err=%v", called, err)
	}
}

func TestWebHAPIRejectsUnregisteredTargetsAndInvalidMessages(t *testing.T) {
	setupWebHAPITest(t)
	if _, _, err := webHAPIPlan("hapi-send", "hapi_not-issued", "task"); err == nil {
		t.Fatal("unregistered opaque target was accepted")
	}
	view, err := webHAPIOverview()
	if err != nil {
		t.Fatal(err)
	}
	peerID := view["peers"].([]M)[0]["id"].(string)
	if _, _, err := webHAPIPlan("hapi-send", peerID, " \n "); err == nil {
		t.Fatal("blank peer task was accepted")
	}
	if _, _, err := webHAPIPlan("hapi-send", peerID, strings.Repeat("x", webHAPIMaxMessage+1)); err == nil {
		t.Fatal("oversized peer task was accepted")
	}
	if _, _, err := webHAPIPlan("hapi-spawn", peerID, "task"); err == nil {
		t.Fatal("peer id was accepted as a directory target")
	}
}

func TestWebHAPICLIUsesSettingsAndDoesNotInheritPeerParent(t *testing.T) {
	t.Setenv("HAPI_API_URL", "https://other-hub.invalid")
	t.Setenv("CLI_API_TOKEN", "synthetic-token")
	t.Setenv("HAPI_SESSION_ID", "synthetic-parent")
	t.Setenv("HAPI_SESSION_NAME", "synthetic parent")
	t.Setenv("HAPI_AGENT_SESSION_ID", "synthetic-agent")
	t.Setenv("HAPI_DISABLE_PEER_TOOLS", "1")

	got := map[string]string{}
	for _, item := range webHAPICLIEnvironment() {
		key, value, ok := strings.Cut(item, "=")
		if ok {
			got[key] = value
		}
	}
	for _, key := range []string{"HAPI_API_URL", "CLI_API_TOKEN", "HAPI_SESSION_ID", "HAPI_SESSION_NAME", "HAPI_AGENT_SESSION_ID"} {
		if _, exists := got[key]; exists {
			t.Fatalf("CLI inherited %s override", key)
		}
	}
	if got["HAPI_DISABLE_PEER_TOOLS"] != "1" {
		t.Fatal("HAPI peer-tools disable switch was not preserved")
	}
	if got["HOME"] != os.Getenv("HOME") {
		t.Fatal("CLI settings home was changed")
	}
}
