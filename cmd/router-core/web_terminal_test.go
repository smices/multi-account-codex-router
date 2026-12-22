package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type webTerminalRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type webTerminalRPCMessage struct {
	JSONRPC string               `json:"jsonrpc"`
	ID      *int64               `json:"id"`
	Method  string               `json:"method"`
	Params  json.RawMessage      `json:"params"`
	Result  json.RawMessage      `json:"result"`
	Error   *webTerminalRPCError `json:"error"`
}

type webTerminalRPCClient struct {
	t      *testing.T
	conn   *websocket.Conn
	output strings.Builder
	cursor int64
	done   bool
}

func connectWebTerminal(t *testing.T, address, origin string) *webTerminalRPCClient {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, response, err := websocket.Dial(ctx, address, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{origin}},
	})
	if err != nil {
		if response != nil {
			t.Fatalf("WebSocket dial failed with HTTP %d: %v", response.StatusCode, err)
		}
		t.Fatalf("WebSocket dial failed: %v", err)
	}
	return &webTerminalRPCClient{t: t, conn: conn}
}

func (c *webTerminalRPCClient) receive(timeout time.Duration) (webTerminalRPCMessage, error) {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var message webTerminalRPCMessage
	if err := wsjson.Read(ctx, c.conn, &message); err != nil {
		return webTerminalRPCMessage{}, err
	}
	if message.JSONRPC != "2.0" {
		return webTerminalRPCMessage{}, errors.New("WebSocket message is not JSON-RPC 2.0")
	}
	if message.Method == "terminal.output" {
		if message.ID != nil {
			return webTerminalRPCMessage{}, errors.New("terminal.output notification unexpectedly has an id")
		}
		var frame webPTYFrame
		if err := json.Unmarshal(message.Params, &frame); err != nil {
			return webTerminalRPCMessage{}, err
		}
		c.output.Write(frame.Data)
		c.cursor = frame.Next
		c.done = frame.Done
	}
	return message, nil
}

func (c *webTerminalRPCClient) call(id int64, method string, params any) webTerminalRPCMessage {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := wsjson.Write(ctx, c.conn, M{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		c.t.Fatalf("write JSON-RPC %s: %v", method, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if time.Now().After(deadline) {
			c.t.Fatalf("timed out waiting for JSON-RPC id %d (%s)", id, method)
		}
		message, err := c.receive(time.Until(deadline))
		if err != nil {
			c.t.Fatalf("read JSON-RPC %s reply: %v", method, err)
		}
		if message.Method == "terminal.output" {
			continue
		}
		if message.Error != nil && (message.ID == nil || *message.ID == id) {
			return message
		}
		if message.ID == nil || *message.ID != id {
			c.t.Fatalf("unexpected JSON-RPC message while waiting for %s: %#v", method, message)
		}
		return message
	}
}

func (c *webTerminalRPCClient) waitOutput(needle string, timeout time.Duration) string {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	for !strings.Contains(c.output.String(), needle) {
		if c.done {
			c.t.Fatalf("terminal exited before output %q: %q", needle, c.output.String())
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("timed out waiting for terminal output %q: %q", needle, c.output.String())
		}
		message, err := c.receive(time.Until(deadline))
		if err != nil {
			c.t.Fatalf("read terminal output: %v", err)
		}
		if message.Method != "terminal.output" {
			c.t.Fatalf("unexpected message while waiting for terminal output: %#v", message)
		}
	}
	return c.output.String()
}

func (c *webTerminalRPCClient) waitDone(timeout time.Duration) {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	for !c.done {
		if time.Now().After(deadline) {
			c.t.Fatalf("terminal did not report done; output=%q", c.output.String())
		}
		message, err := c.receive(time.Until(deadline))
		if err != nil {
			c.t.Fatalf("read terminal completion: %v", err)
		}
		if message.Method != "terminal.output" {
			c.t.Fatalf("unexpected message while waiting for terminal completion: %#v", message)
		}
	}
}

func (c *webTerminalRPCClient) waitError(code int, timeout time.Duration) webTerminalRPCMessage {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if time.Now().After(deadline) {
			c.t.Fatalf("timed out waiting for JSON-RPC error %d", code)
		}
		message, err := c.receive(time.Until(deadline))
		if err != nil {
			c.t.Fatalf("read JSON-RPC error: %v", err)
		}
		if message.Method == "terminal.output" {
			continue
		}
		if message.Error == nil || message.Error.Code != code {
			c.t.Fatalf("JSON-RPC error = %#v, want code %d", message.Error, code)
		}
		return message
	}
}

func (c *webTerminalRPCClient) assertClosed() {
	c.t.Helper()
	if _, err := c.receive(2 * time.Second); err == nil {
		c.t.Fatal("WebSocket remained open after terminal error or completion")
	}
}

func assertJSONRPCOK(t *testing.T, message webTerminalRPCMessage) {
	t.Helper()
	if message.Error != nil {
		t.Fatalf("JSON-RPC returned error %d: %s", message.Error.Code, message.Error.Message)
	}
	var result struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(message.Result, &result); err != nil || !result.OK {
		t.Fatalf("JSON-RPC result = %s (%v), want {ok:true}", message.Result, err)
	}
}

func TestWebTerminalPreviewConfirmAndJSONRPCPTY(t *testing.T) {
	fixture := newWebCodexFixture(t)
	if out, err := exec.Command("git", "-C", fixture.project, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("initialize synthetic Git project: %v (%s)", err, out)
	}
	projectRoot, err := filepath.EvalSymlinks(fixture.project)
	if err != nil {
		t.Fatal(err)
	}

	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	mock := `#!/bin/sh
printf '%s\n' "$PWD" > "$CODEX_HOME/mock-cwd"
printf '%s\n' "$@" > "$CODEX_HOME/mock-args"
if [ -t 0 ]; then
  printf 'SYNTHETIC_TTY_READY\r\n'
else
  printf 'SYNTHETIC_NO_TTY\r\n'
  exit 17
fi
while IFS= read -r line; do
  printf 'SYNTHETIC_INPUT:<%s>\r\n' "$line"
done
`
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(mock), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	w := &workbench{}
	server := httptest.NewServer(w)
	defer server.Close()
	w.host = strings.TrimPrefix(server.URL, "http://")
	t.Cleanup(w.stopTerminals)
	origin := server.URL
	wsAddress := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/v1/terminal"

	request := func(method, path, session, from string, payload any) (*httptest.ResponseRecorder, string) {
		t.Helper()
		body := ""
		if payload != nil {
			encoded, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			body = string(encoded)
		}
		req := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Origin", from)
		if session != "" {
			req.Header.Set("Authorization", "Bearer "+session)
		}
		out := httptest.NewRecorder()
		w.ServeHTTP(out, req)
		return out, out.Body.String()
	}
	post := func(path, session string, payload any, want int) string {
		t.Helper()
		out, body := request("POST", path, session, origin, payload)
		if out.Code != want {
			t.Fatalf("POST %s status = %d, want %d (body %q)", path, out.Code, want, body)
		}
		return body
	}
	getState := func(session string) (int, string) {
		t.Helper()
		out, body := request("GET", "/api/v1/state", session, origin, nil)
		return out.Code, body
	}
	assertDeniedUpgrade := func(address, from string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, response, err := websocket.Dial(ctx, address, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{from}}})
		if conn != nil {
			_ = conn.Close(websocket.StatusNormalClosure, "unexpected upgrade")
		}
		if err == nil || response == nil || response.StatusCode != http.StatusForbidden {
			t.Fatalf("upgrade %s with Origin %q returned response %#v and error %v; want HTTP 403", address, from, response, err)
		}
	}

	assertDeniedUpgrade(wsAddress, "https://example.invalid")
	assertDeniedUpgrade(wsAddress+"?token=must-not-be-in-url", origin)

	token := w.pair(w.issue())
	if token == "" {
		t.Fatal("failed to pair synthetic workbench")
	}
	unauthenticated := connectWebTerminal(t, wsAddress, origin)
	unauthenticatedReply := unauthenticated.call(1, "terminal.attach", M{"target": "unknown", "after": 0})
	if unauthenticatedReply.Error == nil || unauthenticatedReply.Error.Code != -32001 {
		t.Fatalf("unauthenticated attach reply = %#v, want -32001", unauthenticatedReply)
	}
	unauthenticated.assertClosed()
	_ = unauthenticated.conn.Close(websocket.StatusNormalClosure, "test done")

	projectID := w.rememberProject(projectRoot)
	preview := func(payload any, want int) string {
		t.Helper()
		body := post("/api/v1/preview", token, payload, want)
		if want != http.StatusOK {
			return ""
		}
		var response struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(body), &response); err != nil || response.ID == "" {
			t.Fatalf("invalid terminal preview: %q (%v)", body, err)
		}
		if strings.Contains(body, fixture.project) || strings.Contains(body, projectRoot) || strings.Contains(body, "mock-codex") {
			t.Fatalf("preview exposed a local path or executable: %q", body)
		}
		return response.ID
	}
	preview(M{"action": "web-terminal", "project": "unregistered-project", "dev": 1}, http.StatusConflict)
	preview(M{"action": "shell", "project": "unregistered-project", "dev": 1}, http.StatusConflict)
	preview(M{"action": "web-terminal", "project": projectID, "dev": 1, "command": "touch unsafe"}, http.StatusBadRequest)

	tabID := preview(M{"action": "web-terminal", "project": projectID, "dev": 1}, http.StatusOK)
	confirm := func(id string, want int) {
		t.Helper()
		post("/api/v1/confirm", token, M{"id": id}, want)
	}
	confirm(tabID, http.StatusOK)

	deadline := time.Now().Add(5 * time.Second)
	var state string
	for {
		if time.Now().After(deadline) {
			t.Fatal("confirmed terminal did not appear in workbench state")
		}
		status, body := getState(token)
		if status == http.StatusOK {
			var payload struct {
				Terminals []struct {
					ID string `json:"id"`
				} `json:"terminals"`
			}
			if err := json.Unmarshal([]byte(body), &payload); err != nil {
				t.Fatalf("decode workbench state: %v", err)
			}
			for _, terminal := range payload.Terminals {
				if terminal.ID == tabID {
					state = body
					break
				}
			}
		}
		if state != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	missing := connectWebTerminal(t, wsAddress, origin)
	missingReply := missing.call(1, "terminal.attach", M{"token": token, "target": "missing-tab", "after": 0})
	if missingReply.Error == nil || missingReply.Error.Code != -32004 {
		t.Fatalf("missing-target attach reply = %#v, want -32004", missingReply)
	}
	missing.assertClosed()
	_ = missing.conn.Close(websocket.StatusNormalClosure, "test done")

	client := connectWebTerminal(t, wsAddress, origin)
	defer client.conn.Close(websocket.StatusNormalClosure, "test done")
	attach := client.call(1, "terminal.attach", M{"token": token, "target": tabID, "after": 0})
	assertJSONRPCOK(t, attach)
	client.waitOutput("SYNTHETIC_TTY_READY", 5*time.Second)

	argsPath := filepath.Join(fixture.homes[1], "mock-args")
	cwdPath := filepath.Join(fixture.homes[1], "mock-cwd")
	var args []string
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		b, err := os.ReadFile(argsPath)
		if err == nil {
			args = strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("mock Codex did not capture argv: %v", err)
		}
	}
	wantArgs := []string{"-c", `cli_auth_credentials_store="file"`}
	if strings.Join(args, "\x00") != strings.Join(wantArgs, "\x00") {
		t.Fatalf("Codex argv = %#v, want %#v", args, wantArgs)
	}
	if b, err := os.ReadFile(cwdPath); err != nil || strings.TrimSpace(string(b)) != projectRoot {
		t.Fatalf("Codex working directory = %q, err %v", b, err)
	}

	unknown := client.call(2, "terminal.run-command", M{"command": "touch unsafe"})
	if unknown.Error == nil || unknown.Error.Code != -32601 {
		t.Fatalf("unknown method reply = %#v, want -32601", unknown)
	}
	for id, params := range []M{
		{"data": "x", "target": "another-tab"},
		{"cols": 0, "rows": 30},
		{"cols": 100, "rows": 0},
		{"cols": 1000, "rows": 1000},
	} {
		method := "terminal.resize"
		if id == 0 {
			method = "terminal.input"
		}
		reply := client.call(int64(id+3), method, params)
		if reply.Error == nil || reply.Error.Code != -32602 {
			t.Fatalf("invalid %s params reply = %#v, want -32602", method, reply)
		}
	}
	resize := client.call(7, "terminal.resize", M{"cols": 100, "rows": 30})
	assertJSONRPCOK(t, resize)

	// An asset swap must not disturb existing PTY and JSON-RPC connections.
	bundle, _ := uiReloadBundle(t, "during-terminal")
	wfCheck(t, installUIBundle(bundle))
	wfCheck(t, w.reloadUI())
	assertJSONRPCOK(t, client.call(8, "terminal.input", M{"data": "after-reload\r"}))
	client.waitOutput("SYNTHETIC_INPUT:<after-reload>", 5*time.Second)
	wfCheck(t, rollbackUI())
	wfCheck(t, w.reloadUI())
	assertJSONRPCOK(t, client.call(9, "terminal.input", M{"data": "after-rollback\r"}))
	client.waitOutput("SYNTHETIC_INPUT:<after-rollback>", 5*time.Second)

	staleWriter := connectWebTerminal(t, wsAddress, origin)
	defer staleWriter.conn.Close(websocket.StatusNormalClosure, "test done")
	staleAttach := staleWriter.call(1, "terminal.attach", M{"token": token, "target": tabID, "after": client.cursor})
	assertJSONRPCOK(t, staleAttach)

	newToken := w.pair(w.issue())
	if newToken == "" || newToken == token {
		t.Fatal("re-pair did not issue a replacement session")
	}
	client.waitError(-32001, 5*time.Second)
	client.assertClosed()
	stale := staleWriter.call(2, "terminal.input", M{"data": "STALE\r"})
	if stale.Error == nil || stale.Error.Code != -32001 {
		t.Fatalf("stale-token input reply = %#v, want -32001", stale)
	}
	if strings.Contains(staleWriter.output.String(), "SYNTHETIC_INPUT:<STALE>") {
		t.Fatalf("stale-token input reached the PTY: %q", staleWriter.output.String())
	}
	staleWriter.assertClosed()

	reconnected := connectWebTerminal(t, wsAddress, origin)
	defer reconnected.conn.Close(websocket.StatusNormalClosure, "test done")
	reattach := reconnected.call(1, "terminal.attach", M{"token": newToken, "target": tabID, "after": client.cursor})
	assertJSONRPCOK(t, reattach)
	resize = reconnected.call(2, "terminal.resize", M{"cols": 120, "rows": 32})
	assertJSONRPCOK(t, resize)
	input := reconnected.call(3, "terminal.input", M{"data": "synthetic-键\x1b\r"})
	assertJSONRPCOK(t, input)
	reconnected.waitOutput("SYNTHETIC_INPUT:<synthetic-键\x1b>", 5*time.Second)

	if !strings.Contains(state, `"terminals"`) || strings.Contains(state, "SYNTHETIC_TTY_READY") || strings.Contains(state, fixture.project) || strings.Contains(state, projectRoot) || strings.Contains(state, "mock-args") {
		t.Fatalf("state does not expose metadata only: %q", state)
	}

	stopID := previewForToken(t, request, newToken, origin, M{"action": "web-terminal-stop", "target": tabID})
	postForToken(t, request, newToken, origin, "POST", "/api/v1/confirm", M{"id": stopID}, http.StatusOK)
	reconnected.waitDone(5 * time.Second)
	reconnected.assertClosed()
}

func previewForToken(t *testing.T, request func(string, string, string, string, any) (*httptest.ResponseRecorder, string), token, origin string, payload any) string {
	t.Helper()
	out, body := request("POST", "/api/v1/preview", token, origin, payload)
	if out.Code != http.StatusOK {
		t.Fatalf("terminal stop preview status = %d (body %q)", out.Code, body)
	}
	var response struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &response); err != nil || response.ID == "" {
		t.Fatalf("invalid stop preview: %q (%v)", body, err)
	}
	return response.ID
}

func postForToken(t *testing.T, request func(string, string, string, string, any) (*httptest.ResponseRecorder, string), token, origin, method, path string, payload any, want int) string {
	t.Helper()
	out, body := request(method, path, token, origin, payload)
	if out.Code != want {
		t.Fatalf("%s %s status = %d, want %d (body %q)", method, path, out.Code, want, body)
	}
	return body
}

func TestWebTerminalResumeOnlyIdleOriginalSession(t *testing.T) {
	f := newWebCodexFixture(t)
	const thread = "018badba-0000-4000-8000-000000000073"
	path := f.add(t, 2, thread, "old.jsonl", "cli", 42, 0)
	opened := map[string]bool{}
	webCodexDeleteDetector(t, opened, nil)
	bin := t.TempDir()
	script := `#!/bin/sh
set -eu
test "$CODEX_HOME" = "$EXPECTED_HOME"
test "$PWD" -ef "$EXPECTED_DIR"
test "$#" = 4 && test "$1" = "-c" && test "$3" = "resume" && test "$4" = "$EXPECTED_THREAD" || exit 7
printf 'RESUMED'
exec cat
`
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("EXPECTED_HOME", f.homes[2])
	t.Setenv("EXPECTED_DIR", f.project)
	t.Setenv("EXPECTED_THREAD", thread)
	w := &workbench{}
	defer w.stopTerminals()
	token := w.pair(w.issue())
	req := webRequest{Action: "web-resume", Target: webCodexOpaqueID(f.homes[2], thread)}
	if _, _, e := w.prepare(token, req); e == nil {
		t.Fatal("unfinished session was eligible for PTY resume")
	}
	if e := os.WriteFile(path, []byte(`{"type":"event_msg","payload":{"type":"task_complete"}}`+"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	req.Dev = 1
	if _, _, e := w.prepare(token, req); e == nil {
		t.Fatal("accepted account override")
	}
	req.Dev = 0
	plan, _, e := w.prepare(token, req)
	if e != nil {
		t.Fatal(e)
	}
	rollout, e := webCodexReadRollout(f.homes[2], path)
	if e != nil {
		t.Fatal(e)
	}
	opened[rollout.path] = true
	if _, e = plan.run(); e == nil {
		t.Fatal("session became busy during preview")
	}
	delete(opened, rollout.path)
	plan, _, e = w.prepare(token, req)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = plan.run(); e != nil {
		t.Fatal(e)
	}
	tab := w.getTerminal(plan.id)
	if tab == nil || tab.source != req.Target || tab.account != 2 {
		t.Fatal("lost session identity")
	}
	frame, e := tab.process.read(context.Background(), 0, 2*time.Second)
	if e != nil || string(frame.Data) != "RESUMED" {
		t.Fatalf("failed to launch original account, argv and directory: %v", e)
	}
	overview, e := webCodexOverview()
	if e != nil {
		t.Fatal(e)
	}
	rows := overview["sessions"].([]M)
	if len(rows) != 1 || rows[0]["terminal"] != plan.id || len(rows[0]["actions"].([]string)) != 0 || rows[0]["canDelete"] != false {
		t.Fatal("resume must lead to original live tab only")
	}
	if _, _, e = w.prepare(token, req); e == nil {
		t.Fatal("duplicate resume accepted")
	}
	if _, _, e = webCodexPlan("codex-stop", req.Target, ""); e == nil {
		t.Fatal("one-turn stop accepted for PTY")
	}
	tab.process.terminate()
	for until := time.Now().Add(time.Second); webCodexManaged(req.Target) && time.Now().Before(until); {
		time.Sleep(5 * time.Millisecond)
	}
	if webCodexManaged(req.Target) {
		t.Fatal("session ownership leaked")
	}
}
