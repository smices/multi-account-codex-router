package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestWorkbenchPolicy(t *testing.T) {
	home, _, _ := setupRoutedAccounts(t)
	w, err := newWorkbench("127.0.0.1:43111")
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://" + w.host
	send := func(method, path, from, token, body string, code int) string {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		r.Header.Set("Origin", from)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		w.ServeHTTP(out, r)
		if out.Code != code || out.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s = %d", method, path, out.Code)
		}
		return out.Body.String()
	}
	page := send("GET", "/", "", "", "", 200)
	if !strings.Contains(page, "Codex Router") || !strings.Contains(w.policy, "sha256-") || strings.Contains(page, "<script src=") {
		t.Fatal("page is not self-contained")
	}
	wrong := httptest.NewRequest("GET", "http://example.invalid/", nil)
	out := httptest.NewRecorder()
	w.ServeHTTP(out, wrong)
	if out.Code != 403 {
		t.Fatal("wrong host")
	}
	const pair = "/api/v1/pair"
	const state = "/api/v1/state"
	send("GET", state, origin, "", "", 401)
	body := "{\"code\":\"" + w.issue() + "\"}"
	send("POST", pair, "http://example.invalid", "", body, 403)
	send("POST", pair, "", "", body, 403)
	send("POST", pair, origin, "", strings.Repeat("a", 260), 400)
	var session struct{ Token string }
	if json.Unmarshal([]byte(send("POST", pair, origin, "", body, 200)), &session) != nil || len(session.Token) != 64 {
		t.Fatal("pair")
	}
	send("POST", pair, origin, "", body, 401)
	send("GET", state, "https://example.invalid", session.Token, "", 403)
	send("POST", state, origin, session.Token, "", 405)
	send("GET", state+"?foo=bar", origin, session.Token, "", 403)
	send("POST", "/api/v1/exec", origin, session.Token, "", 404)
	for _, old := range []string{"terminal-read", "terminal-input", "terminal-size"} {
		send("POST", "/api/v1/"+old, origin, session.Token, "{}", 404)
	}
	send("POST", "/api/v1/terminal", origin, session.Token, "{}", 403)
	payload := send("GET", state, "", session.Token, "", 200)
	if !strings.Contains(payload, "accounts") || strings.Contains(payload, home) || strings.Contains(payload, session.Token) || strings.Contains(payload, "auth.json") {
		t.Fatal("bad state projection")
	}
	send("POST", "/api/v1/logout", origin, session.Token, "", 204)
	send("GET", state, origin, session.Token, "", 401)
	old := w.pair(w.issue())
	token := w.pair(w.issue())
	if w.authorized(old) || !w.authorized(token) {
		t.Fatal("session replacement")
	}
	if e := privateRoot(); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(privatePath(".setup"), nil, 0600); e != nil {
		t.Fatal(e)
	}
	send("GET", state, origin, token, "", 401)
	send("POST", pair, origin, "", body, 423)
}

func TestWorkbenchNumericPairing(t *testing.T) {
	accountTestHome(t)
	w := &workbench{}
	for i := 0; i < 64; i++ {
		code := w.issue()
		if len(code) != 6 || strings.Trim(code, "0123456789") != "" {
			t.Fatal("pairing code must be six digits")
		}
	}
	w.code = "000012"
	if w.pair("12") != "" || w.pair("000012") == "" || w.pair("000012") != "" {
		t.Fatal("leading zeros and single use")
	}
}

func TestWorkbenchExpiration(t *testing.T) {
	accountTestHome(t)
	w := &workbench{}
	c := w.issue()
	w.until = time.Now().Add(-time.Minute)
	if w.pair(c) != "" {
		t.Fatal("expired code")
	}
	c = w.issue()
	for i := 0; i < 5; i++ {
		if w.pair("wrong") != "" {
			t.Fatal("bad code accepted")
		}
	}
	if w.pair(c) != "" {
		t.Fatal("too many guesses")
	}
	tkn := w.pair(w.issue())
	w.expires = time.Now().Add(-time.Minute)
	if w.authorized(tkn) {
		t.Fatal("expired session")
	}
	if workbenchCommand([]string{"--host", "0.0.0.0"}) == nil {
		t.Fatal("unexpected bind option")
	}
}
