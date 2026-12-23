package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type webWatchReadResult struct {
	message webTerminalRPCMessage
	err     error
}

func startWebWatchReader(c *webTerminalRPCClient) <-chan webWatchReadResult {
	results := make(chan webWatchReadResult, 8)
	go func() {
		for {
			message, err := c.receive(30 * time.Second)
			results <- webWatchReadResult{message: message, err: err}
			if err != nil {
				return
			}
		}
	}()
	return results
}

func writeWebWatchRPC(t *testing.T, c *webTerminalRPCClient, id int64, method string, params any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := wsjson.Write(ctx, c.conn, M{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		t.Fatalf("write JSON-RPC %s: %v", method, err)
	}
}

func waitWebWatchReply(t *testing.T, results <-chan webWatchReadResult, id int64) webTerminalRPCMessage {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case result := <-results:
			if result.err != nil {
				t.Fatalf("read JSON-RPC reply %d: %v", id, result.err)
			}
			if result.message.ID != nil && *result.message.ID == id {
				return result.message
			}
		case <-deadline:
			t.Fatalf("timed out waiting for JSON-RPC reply %d", id)
		}
	}
}

func waitWebWatchError(t *testing.T, results <-chan webWatchReadResult, code int, timeout time.Duration) webTerminalRPCMessage {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case result := <-results:
			if result.err != nil {
				t.Fatalf("read JSON-RPC error %d: %v", code, result.err)
			}
			if result.message.Error != nil {
				if result.message.Error.Code != code {
					t.Fatalf("JSON-RPC error = %#v, want code %d", result.message.Error, code)
				}
				return result.message
			}
		case <-deadline:
			t.Fatalf("timed out waiting for JSON-RPC error %d", code)
		}
	}
}

func waitWebSessionOutput(t *testing.T, results <-chan webWatchReadResult, timeout time.Duration) webTerminalRPCMessage {
	t.Helper()
	select {
	case result := <-results:
		if result.err != nil {
			t.Fatalf("read session output: %v", result.err)
		}
		if result.message.Method != "session.output" || result.message.ID != nil {
			t.Fatalf("unexpected session watch message: %#v", result.message)
		}
		return result.message
	case <-time.After(timeout):
		t.Fatal("timed out waiting for session.output")
		return webTerminalRPCMessage{}
	}
}

func TestWebTerminalWatchIsReadOnlyAndRevocationClosesIt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	w := &workbench{}
	server := httptest.NewServer(w)
	defer server.Close()
	w.host = strings.TrimPrefix(server.URL, "http://")
	data := []byte("SYNTHETIC_EXISTING_OUTPUT\r\n")
	pty := &webPTY{changed: make(chan struct{}), ring: make([]byte, webPTYBufferSize), next: int64(len(data))}
	copy(pty.ring, data)
	const target = "synthetic-terminal"
	w.terminals = []*webTerminal{{id: target, process: pty}}
	token := w.pair(w.issue())
	if token == "" {
		t.Fatal("failed to pair synthetic workbench")
	}
	address := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/v1/terminal"
	client := connectWebTerminal(t, address, server.URL)
	defer client.conn.Close(websocket.StatusNormalClosure, "test done")

	ack := client.call(1, "terminal.watch", M{"token": token, "target": target, "after": 0})
	assertJSONRPCOK(t, ack)
	client.waitOutput("SYNTHETIC_EXISTING_OUTPUT", 2*time.Second)

	input := client.call(2, "terminal.input", M{"data": "must-not-reach-pty\r"})
	if input.Error == nil || input.Error.Code != -32003 {
		t.Fatalf("terminal.input in watch mode = %#v, want -32003", input)
	}
	resize := client.call(3, "terminal.resize", M{"cols": 110, "rows": 35})
	if resize.Error == nil || resize.Error.Code != -32003 {
		t.Fatalf("terminal.resize in watch mode = %#v, want -32003", resize)
	}
	if pty.next != int64(len(data)) {
		t.Fatalf("read-only RPC changed PTY output state: next=%d", pty.next)
	}

	if replacement := w.pair(w.issue()); replacement == "" || replacement == token {
		t.Fatal("re-pair did not revoke the watch token")
	}
	revoked := client.waitError(-32001, 4*time.Second)
	if revoked.ID != nil {
		t.Fatalf("revocation reply should not be tied to a new RPC: %#v", revoked)
	}
	client.assertClosed()
}

func TestWebSessionWatchIncrementalPinnedReadAndReadOnly(t *testing.T) {
	fixture := newWebCodexFixture(t)
	const thread = "12345678-1234-4234-8234-123456789012"
	path := fixture.add(t, 1, thread, "watch.jsonl", "cli", 1_800_000_000, 0)
	line := func(message string) string {
		encoded, err := json.Marshal(M{"type": "event_msg", "payload": M{"type": "user_message", "message": message}})
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded) + "\n"
	}
	if err := os.WriteFile(path, []byte(line("synthetic first")), 0600); err != nil {
		t.Fatal(err)
	}
	opened := true
	detectorCalls := 0
	oldDetector := webCodexOpenFileDetector
	webCodexOpenFileDetector = func() (map[string]bool, error) {
		detectorCalls++
		if opened {
			return map[string]bool{path: true}, nil
		}
		return map[string]bool{}, nil
	}
	t.Cleanup(func() { webCodexOpenFileDetector = oldDetector })

	w := &workbench{}
	server := httptest.NewServer(w)
	defer server.Close()
	w.host = strings.TrimPrefix(server.URL, "http://")
	token := w.pair(w.issue())
	if token == "" {
		t.Fatal("failed to pair synthetic workbench")
	}
	address := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/v1/terminal"
	client := connectWebTerminal(t, address, server.URL)
	defer client.conn.Close(websocket.StatusNormalClosure, "test done")
	target := webCodexOpaqueID(fixture.homes[1], thread)
	if _, err := webCodexConsoleRecord(target, true); err != nil {
		t.Fatalf("cannot resolve synthetic open session: %v", err)
	}
	detectorCalls = 0
	ack := client.call(1, "session.watch", M{"token": token, "target": target})
	assertJSONRPCOK(t, ack)
	initialMessage, err := client.receive(2 * time.Second)
	if err != nil || initialMessage.Method != "session.output" {
		t.Fatalf("initial session.output = %#v, err %v", initialMessage, err)
	}
	var initial struct {
		Cursor    string `json:"cursor"`
		Entries   []M    `json:"entries"`
		Reset     bool   `json:"reset"`
		Truncated bool   `json:"truncated"`
	}
	if err := json.Unmarshal(initialMessage.Params, &initial); err != nil {
		t.Fatal(err)
	}
	if initial.Cursor == "" || !initial.Reset || len(initial.Entries) != 1 || str(initial.Entries[0]["text"]) != "synthetic first" {
		t.Fatalf("initial session output has wrong shape or content: %#v", initial)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(initialMessage.Params, &keys); err != nil || len(keys) != 4 {
		t.Fatalf("session.output params should contain only cursor, entries, reset and truncated: %#v (%v)", keys, err)
	}

	results := startWebWatchReader(client)
	writeWebWatchRPC(t, client, 2, "terminal.input", M{"data": "must-not-be-executed"})
	denied := waitWebWatchReply(t, results, 2)
	if denied.Error == nil || denied.Error.Code != -32003 {
		t.Fatalf("terminal.input after session.watch = %#v, want -32003", denied)
	}
	writeWebWatchRPC(t, client, 3, "session.watch", M{"token": token, "target": "another-target"})
	switchDenied := waitWebWatchReply(t, results, 3)
	if switchDenied.Error == nil || switchDenied.Error.Code != -32003 {
		t.Fatalf("binding switch after session.watch = %#v, want -32003", switchDenied)
	}
	select {
	case result := <-results:
		if result.err != nil {
			t.Fatalf("watch ended while idle: %v", result.err)
		}
		t.Fatalf("session watch resent output without changes: %#v", result.message)
	case <-time.After(webSessionWatchInterval + 300*time.Millisecond):
	}
	if detectorCalls != 1 {
		t.Fatalf("session watcher repeated account/process discovery %d times", detectorCalls)
	}

	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.WriteString(line("synthetic second"))
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("append synthetic session row: write %v close %v", writeErr, closeErr)
	}
	secondMessage := waitWebSessionOutput(t, results, 4*time.Second)
	var second struct {
		Cursor    string `json:"cursor"`
		Entries   []M    `json:"entries"`
		Reset     bool   `json:"reset"`
		Truncated bool   `json:"truncated"`
	}
	if err := json.Unmarshal(secondMessage.Params, &second); err != nil {
		t.Fatal(err)
	}
	if second.Cursor == initial.Cursor || second.Reset || len(second.Entries) != 1 || str(second.Entries[0]["text"]) != "synthetic second" {
		t.Fatalf("incremental session output is incorrect: %#v", second)
	}

	// Once the opened session ends, the socket keeps reading the same checked
	// rollout and does not rescan account state to discover it again.
	opened = false
	file, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(line("synthetic final after close")); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	finalMessage := waitWebSessionOutput(t, results, 4*time.Second)
	var final struct {
		Entries []M `json:"entries"`
	}
	if err := json.Unmarshal(finalMessage.Params, &final); err != nil || len(final.Entries) != 1 || str(final.Entries[0]["text"]) != "synthetic final after close" {
		t.Fatalf("watch did not retain last-output access after close: %#v (%v)", final, err)
	}
	if detectorCalls != 1 {
		t.Fatalf("session watcher repeated account/process discovery %d times", detectorCalls)
	}
	if replacement := w.pair(w.issue()); replacement == "" || replacement == token {
		t.Fatal("re-pair did not revoke the session watcher token")
	}
	revoked := waitWebWatchError(t, results, -32001, 4*time.Second)
	if revoked.ID != nil {
		t.Fatalf("session watch heartbeat error should not have a request id: %#v", revoked)
	}
}

func TestWebSessionWatchRejectsUnavailableAndUnpairedTargets(t *testing.T) {
	fixture := newWebCodexFixture(t)
	const thread = "87654321-4321-4321-8321-210987654321"
	fixture.add(t, 1, thread, "closed.jsonl", "cli", 1_800_000_000, 0)
	webCodexDeleteDetector(t, map[string]bool{}, nil)
	w := &workbench{}
	server := httptest.NewServer(w)
	defer server.Close()
	w.host = strings.TrimPrefix(server.URL, "http://")
	token := w.pair(w.issue())
	address := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/v1/terminal"
	target := webCodexOpaqueID(fixture.homes[1], thread)

	unpaired := connectWebTerminal(t, address, server.URL)
	unpairedReply := unpaired.call(1, "session.watch", M{"token": "wrong-token", "target": target})
	if unpairedReply.Error == nil || unpairedReply.Error.Code != -32001 {
		t.Fatalf("unpaired session.watch = %#v, want -32001", unpairedReply)
	}
	unpaired.assertClosed()
	_ = unpaired.conn.Close(websocket.StatusNormalClosure, "test done")

	closed := connectWebTerminal(t, address, server.URL)
	closedReply := closed.call(1, "session.watch", M{"token": token, "target": target})
	if closedReply.Error == nil || closedReply.Error.Code != -32004 {
		t.Fatalf("closed session.watch = %#v, want -32004", closedReply)
	}
	closed.assertClosed()
	_ = closed.conn.Close(websocket.StatusNormalClosure, "test done")
}

func TestWebTerminalWatchUsesAfterCursor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	w := &workbench{}
	server := httptest.NewServer(w)
	defer server.Close()
	w.host = strings.TrimPrefix(server.URL, "http://")
	data := []byte("SYNTHETIC_PAST_OUTPUT\r\n")
	pty := &webPTY{changed: make(chan struct{}), ring: make([]byte, webPTYBufferSize), next: int64(len(data))}
	copy(pty.ring, data)
	const target = "synthetic-terminal-after"
	w.terminals = []*webTerminal{{id: target, process: pty}}
	token := w.pair(w.issue())
	address := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/v1/terminal"
	client := connectWebTerminal(t, address, server.URL)
	defer client.conn.Close(websocket.StatusNormalClosure, "test done")
	ack := client.call(1, "terminal.watch", M{"token": token, "target": target, "after": int64(len(data))})
	assertJSONRPCOK(t, ack)
	if _, err := client.receive(300 * time.Millisecond); err == nil {
		t.Fatal("terminal.watch replayed bytes at the supplied after cursor")
	} else if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("read with after cursor ended unexpectedly: %v", err)
	}
}
