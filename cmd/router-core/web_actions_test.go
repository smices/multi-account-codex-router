package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWebConfirmBoundOnce(t *testing.T) {
	accountTestHome(t)
	w := &workbench{host: "127.0.0.1:39001"}
	session := w.pair(w.issue())
	var runs atomic.Int32
	ran := make(chan struct{}, 2)
	build := func() *webPlan {
		return &webPlan{id: randomHex(16), session: session, action: "inspect", until: time.Now().Add(time.Minute), run: func() (string, error) { runs.Add(1); ran <- struct{}{}; return "verified", nil }}
	}
	p := build()
	w.plan = p
	if _, e := w.confirm("other", p.id); e == nil {
		t.Fatal("other session")
	}
	if _, e := w.confirm(session, "other"); e == nil {
		t.Fatal("other id")
	}
	p.until = time.Now().Add(-time.Minute)
	if _, e := w.confirm(session, p.id); e == nil {
		t.Fatal("expired confirmation")
	}
	p = build()
	w.plan = p
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, e := w.confirm(session, p.id); e == nil {
				accepted.Add(1)
			}
		}()
	}
	wg.Wait()
	select {
	case <-ran:
	case <-time.After(time.Second):
		t.Fatal("execution timeout")
	}
	if accepted.Load() != 1 || runs.Load() != 1 {
		t.Fatal("duplicate execution")
	}
	w.mu.Lock()
	next := build()
	w.plan = next
	w.mu.Unlock()
	w.pair(w.issue())
	if _, e := w.confirm(session, next.id); e == nil {
		t.Fatal("new pairing did not revoke earlier plan")
	}
}

func TestWebActionsPolicy(t *testing.T) {
	root, _ := newFlowTestProject(t)
	if _, e := flowAdd("fixture", ""); e != nil {
		t.Fatal(e)
	}
	w := &workbench{host: "127.0.0.1:40191"}
	token := w.pair(w.issue())
	origin := "http://" + w.host
	send := func(path, session, from, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest("POST", origin+"/api/v1/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", from)
		req.Header.Set("Authorization", "Bearer "+session)
		out := httptest.NewRecorder()
		w.ServeHTTP(out, req)
		if out.Code != want || out.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: status %d, want %d", path, out.Code, want)
		}
		return out.Body.String()
	}
	for _, endpoint := range []string{"preview", "confirm", "hapi", "fleet", "pick", "project", "joint-discover", "codex", "codex-console", "codex-git", "codex-models", "directories"} {
		send(endpoint, "bad", origin, "{}", 401)
		send(endpoint, token, "", "{}", 403)
		send(endpoint, token, "https://example.invalid", "{}", 403)
		send(endpoint, token, origin, `{"command":"unsafe"}`, 400)
	}
	id := w.rememberProject(root)
	bodyPath, _ := json.Marshal(M{"path": root + "/.git/.."})
	selected := send("project", token, origin, string(bodyPath), 200)
	if strings.Contains(selected, root) || !strings.Contains(selected, id) {
		t.Fatal("project selection leaked a path or selected wrong repo")
	}
	for _, bad := range []string{"relative", root + "/missing", root + "\n"} {
		payload, _ := json.Marshal(M{"path": bad})
		send("project", token, origin, string(payload), 409)
	}
	send("preview", token, origin, `{"action":"draft","title":"test","project":"`+id+`"}`, 409)
	send("preview", token, origin, `{"action":"inspect","project":"other","task":"本项目-1"}`, 409)
	send("preview", token, origin, `{"action":"inspect","project":"`+id+`","task":"000000-1"}`, 409)
	send("preview", token, origin, `{"action":"inspect","project":"`+id+`","task":"本项目-1"}{}`, 400)
	send("preview", token, origin, `{"action":"shell","project":"`+id+`"}`, 409)
	send("preview", token, origin, `{"title":"`+strings.Repeat("a", 15000)+`"}`, 400)
	preview := send("preview", token, origin, `{"action":"inspect","project":"`+id+`","task":"本项目-1"}`, 200)
	var plan struct{ ID string }
	if json.Unmarshal([]byte(preview), &plan) != nil || plan.ID == "" || strings.Contains(preview, root) {
		t.Fatal("bad preview")
	}
	body := `{"id":"` + plan.ID + `"}`
	send("confirm", token, origin, `{"id":"`+plan.ID+`","title":"changed"}`, 400)
	send("confirm", token, origin, body, 200)
	send("confirm", token, origin, body, 409)
	for deadline := time.Now().Add(4 * time.Second); ; time.Sleep(15 * time.Millisecond) {
		w.mu.Lock()
		r := w.receipts[0]
		w.mu.Unlock()
		if r.Phase == "done" {
			break
		}
		if r.Phase == "error" || time.Now().After(deadline) {
			t.Fatalf("unexpected receipt phase %s", r.Phase)
		}
	}
}

func TestWebRecreatePreservesInterruptedTask(t *testing.T) {
	root, file := newWebLocalTestProject(t)
	webLocalUnlockTest(t)
	id, err := flowAdd("original goal", "match acceptance")
	if err != nil {
		t.Fatal(err)
	}
	if err = flowUpdateTask(file, id, M{"phase": "editing", "round": 1}); err != nil {
		t.Fatal(err)
	}
	webLocalCommitFile(t, root, "change.txt", "release")
	old, err := flowStateTask(file, id)
	if err != nil {
		t.Fatal(err)
	}
	_, retry, e := webLocalPlan("retry", "本项目-"+id, "", "", 0, 0)
	if e == nil || retry != nil {
		t.Fatal("offered retry on a changed base")
	}
	for _, action := range []string{"recreate", "pause"} {
		_, apply, e := webLocalPlan(action, "本项目-"+id, "", "", 0, 0)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = apply(); e != nil {
			t.Fatal(e)
		}
	}
	current, err := flowStateTask(file, id)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := flowStateTask(file, "2")
	if err != nil {
		t.Fatal(err)
	}
	head, _ := gitAt(root, "rev-parse", "HEAD")
	if current["phase"] != "paused" || current["label"] != old["label"] || current["base"] != old["base"] || draft["phase"] != "created" || draft["base"] != head || draft["label"] != old["label"] || draft["accept"] != old["accept"] || draft["background"] == true {
		t.Fatal("original or copied task state incorrect")
	}
}
