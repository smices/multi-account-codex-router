package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWorkbenchReadOnlyPair(t *testing.T) {
	setupRoutedAccounts(t)
	w := &workbench{}
	server := httptest.NewServer(w)
	defer server.Close()
	w.host = strings.TrimPrefix(server.URL, "http://")
	owner := w.pair(w.issue())
	code := w.issueFor(true)
	if !w.canControl(owner) {
		t.Fatal("issuing a code changed an active role")
	}
	viewer := w.pair(code)
	if viewer == "" || w.authorized(owner) || w.canControl(viewer) {
		t.Fatal("invalid viewer role")
	}
	fresh := w.issue()
	if w.canControl(viewer) {
		t.Fatal("pending owner code upgraded a viewer")
	}
	send := func(method, path string, want int) M {
		t.Helper()
		req := httptest.NewRequest(method, server.URL+"/api/v1/"+path, strings.NewReader(`{"readOnly":false}`))
		req.Header.Set("Authorization", "Bearer "+viewer)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", server.URL)
		rr := httptest.NewRecorder()
		w.ServeHTTP(rr, req)
		if rr.Code != want {
			t.Fatalf("%s returned %d", path, rr.Code)
		}
		var m M
		_ = json.Unmarshal(rr.Body.Bytes(), &m)
		return m
	}
	state := send("GET", "state", 200)
	if state["readOnly"] != true || state["project"] != nil || state["workflowNodes"] != nil {
		t.Fatal("viewer scope missing")
	}
	for _, key := range []string{"terminals", "accounts", "skills", "receipts", "projects"} {
		if len(list(state[key])) != 0 {
			t.Fatal("viewer leaked " + key)
		}
	}
	for _, path := range []string{"preview", "confirm", "pick", "project", "workflow-refresh", "fleet", "directories", "codex", "codex-models", "codex-console", "codex-git", "hapi"} {
		send("POST", path, 403)
	}
	for _, method := range []string{"terminal.attach", "terminal.watch", "session.watch"} {
		client := connectWebTerminal(t, "ws://"+w.host+"/api/v1/terminal", server.URL)
		reply := client.call(1, method, M{"token": viewer, "target": "placeholder"})
		if reply.Error == nil || reply.Error.Code != -32001 {
			t.Fatalf("viewer allowed %s", method)
		}
		client.assertClosed()
		_ = client.conn.CloseNow()
	}
	send("POST", "logout", 204)
	send("GET", "state", 401)
	if !w.canControl(w.pair(fresh)) {
		t.Fatal("ordinary pairing did not restore control")
	}
}

func TestWorkflowRunningView(t *testing.T) {
	w := &workflow{Spec: workflowSpec{Executor: "fleet"}, Updated: 144, Jobs: []workflowJob{{Phase: "running", Attempts: []workflowEvent{{Stage: "review", At: 121, Status: "running"}}}}}
	progress := obj(obj(list(workflowView(w)["jobs"])[0])["progress"])
	if progress["stage"] != "review" || progress["elapsed"] != int64(23) {
		t.Fatal("running stage must be bound to the last remote snapshot")
	}
	w.Jobs[0].Phase = "blocked"
	if obj(list(workflowView(w)["jobs"])[0])["progress"] != nil {
		t.Fatal("stale progress after failure")
	}
}
