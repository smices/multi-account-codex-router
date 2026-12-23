package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestWorkflowConsolePublicKeyRetention(t *testing.T) {
	dir := t.TempDir()
	wfCheck(t, os.Chmod(dir, 0700))
	w := &workflow{ID: randomHex(8)}
	wfCheck(t, w.initConsole())
	j, e := newConsoleJournal(dir, w.ID, w.ConsoleKey)
	wfCheck(t, e)
	send := j.sink(1, "develop", randomHex(8), "")
	send(M{"kind": "command", "text": "synthetic-marker-9931", "extra": "not allowed"})
	send(M{"kind": "output", "text": "test output"})
	page, e := readConsolePage(dir, 0, false, false)
	wfCheck(t, e)
	if len(page.Records) != 2 || page.Done {
		t.Fatal("must be readable during execution")
	}
	raw, e := os.ReadFile(filepath.Join(dir, consoleFile))
	wfCheck(t, e)
	if bytes.Contains(raw, []byte("synthetic-marker")) || bytes.Contains(raw, []byte(w.consoleSecret)) {
		t.Fatal("unsealed event")
	}
	result, e := openConsolePage(w.ID, w.consoleSecret, page, 0)
	wfCheck(t, e)
	if result["after"] != int64(2) || strings.Contains(mustJSON(result), "not allowed") || !strings.Contains(mustJSON(result), "synthetic-marker") {
		t.Fatal("invalid replay")
	}
	if _, e = openConsolePage(randomHex(8), w.consoleSecret, page, 0); e == nil {
		t.Fatal("accepted different workflow")
	}
	page.Records[0].Payload[43] ^= 1
	if _, e = openConsolePage(w.ID, w.consoleSecret, page, 0); e == nil {
		t.Fatal("accepted tampering")
	}
	j.seq = consoleKeep + 2
	send(M{"kind": "status", "text": "rotated"})
	j.close()
	page, e = readConsolePage(dir, 1, true, false)
	wfCheck(t, e)
	result, e = openConsolePage(w.ID, w.consoleSecret, page, 1)
	wfCheck(t, e)
	if result["truncated"] != true || len(page.Records) != 1 {
		t.Fatal("missing retention gap")
	}
}

func TestWorkflowConsoleReplayAndDeletion(t *testing.T) {
	for _, mode := range []string{"local", "fleet", "hybrid"} {
		t.Run(mode, func(t *testing.T) {
			wfStart(t)
			s := workflowStore{}
			spec := workflowSpec{Executor: mode, Mode: "parallel", Limit: 2, Offline: true, Steps: []workflowStep{{Goal: "a"}, {Goal: "b"}}}
			if mode != "local" {
				pair := wfFakeNodes(t)
				if mode == "fleet" {
					s.pair = pair
					spec.Developer, spec.Reviewer, spec.Rotate = "a", "b", true
				} else {
					spec.Developer = "a"
				}
			}
			initial := wfSubmit(t, spec)
			if initial.consoleSecret == "" || strings.Contains(mustJSON(workflowView(initial)), initial.consoleSecret) {
				t.Fatal("missing or exposed controller key")
			}
			w := wfDrain(t, s, initial)
			if mode == "fleet" && (len(w.Jobs) != 2 || w.Jobs[0].Developer != "a" || w.Jobs[0].Reviewer != "b" || w.Jobs[1].Developer != "b" || w.Jobs[1].Reviewer != "a") {
				t.Fatal("parallel developer/reviewer rotation lost")
			}
			if mode == "fleet" && w.consoleSecret != "" {
				t.Fatal("remote has controller key")
			}
			local, e := (workflowStore{}).read(w.ID)
			wfCheck(t, e)
			page, e := local.consolePage(0)
			wfCheck(t, e)
			result, e := openConsolePage(w.ID, local.consoleSecret, page, 0)
			wfCheck(t, e)
			if result["done"] != true || len(page.Records) < 10 || result["truncated"] == true {
				t.Fatal("missing replay", len(page.Records))
			}
			seen := map[string]bool{}
			for _, r := range result["entries"].([]M) {
				seen[str(r["stage"])] = true
				seen[str(r["kind"])] = true
			}
			if !seen["develop"] || !seen["review"] || !seen["integrate"] || !seen["diff"] {
				t.Fatal("missing events", seen)
			}
			tail, e := local.consolePage(result["after"].(int64))
			wfCheck(t, e)
			if len(tail.Records) != 0 {
				t.Fatal("duplicated tail")
			}
			wfCheck(t, s.deleteWorkflow(w))
			if existsEntry(filepath.Join(s.folder(w.ID), consoleFile)) {
				t.Fatal("orphan console")
			}
		})
	}
}

func TestWorkflowConsoleSocketLiveAndResume(t *testing.T) {
	wfStart(t)
	row := wfSubmit(t, workflowSpec{Offline: true, Steps: []workflowStep{{Goal: "test"}}})
	s := workflowStore{}
	j, e := newConsoleJournal(s.folder(row.ID), row.ID, row.ConsoleKey)
	wfCheck(t, e)
	defer j.close()
	emit := j.sink(1, "develop", "test", "")
	emit(M{"kind": "command", "text": "fixture live"})
	w := &workbench{}
	server := httptest.NewServer(w)
	defer server.Close()
	w.host = strings.TrimPrefix(server.URL, "http://")
	token := w.pair(w.issue())
	address := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/v1/terminal"
	connect := func(after int) *webTerminalRPCClient {
		c := connectWebTerminal(t, address, server.URL)
		ack := c.call(1, "workflow.watch", M{"token": token, "target": row.ID, "after": after})
		assertJSONRPCOK(t, ack)
		return c
	}
	check := func(c *webTerminalRPCClient, want int) {
		msg, e := c.receive(3 * time.Second)
		wfCheck(t, e)
		var p M
		wfCheck(t, json.Unmarshal(msg.Params, &p))
		if msg.Method != "workflow.output" || num(p["after"]) != want || len(list(p["entries"])) != 1 || p["done"] == true {
			t.Fatal("bad incremental replay")
		}
	}
	c := connect(0)
	check(c, 1)
	emit(M{"kind": "output", "text": "not finished"})
	check(c, 2)
	c.conn.Close(websocket.StatusNormalClosure, "test")
	emit(M{"kind": "output", "text": "offline"})
	c = connect(2)
	defer c.conn.CloseNow()
	check(c, 3)
	w.mu.Lock()
	w.token = ""
	w.mu.Unlock()
	waitWebWatchError(t, startWebWatchReader(c), -32001, 3*time.Second)
	other := connectWebTerminal(t, address, server.URL)
	defer other.conn.CloseNow()
	if reply := other.call(1, "workflow.watch", M{"token": token, "target": row.ID}); reply.Error == nil || reply.Error.Code != -32001 {
		t.Fatal("expired token accepted")
	}
}

func TestWorkflowTaskWatchScope(t *testing.T) {
	root := wfStart(t)
	file := localProjectPath(root)
	w := &workbench{}
	token := w.rememberProject(root)
	wfCheck(t, vaultWrite(file, M{"tasks": M{"1": M{"project": root, "phase": "editing", "console": []any{
		M{"seq": 3, "stage": "develop", "at": 111, "text": "check repo", "kind": "command", "unexpected": "ignore me"},
		M{"seq": 4, "stage": "develop", "at": 112, "text": "success", "kind": "output"},
	}}}}))
	target := token + ":1"
	first, e := w.localTaskPage(target, 0)
	wfCheck(t, e)
	if first["truncated"] != true || first["done"] != false || len(first["entries"].([]M)) != 2 || strings.Contains(mustJSON(first), "unexpected") {
		t.Fatal("incorrect task projection")
	}
	for _, invalid := range []string{token + ":2", token + ":../1", "other:1", root + ":1"} {
		if _, e = w.localTaskPage(invalid, 0); e == nil {
			t.Fatal("unregistered target")
		}
	}
	next, e := w.localTaskPage(target, 3)
	wfCheck(t, e)
	if len(next["entries"].([]M)) != 1 || next["truncated"] != false {
		t.Fatal("invalid incremental stream")
	}
	wfCheck(t, vaultWrite(file, M{"tasks": M{}}))
	if _, e = w.localTaskPage(target, 4); e == nil {
		t.Fatal("deleted task still accessible")
	}
}
