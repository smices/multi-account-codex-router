package main

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type webCodexFixture struct {
	homes    map[int]string
	dbs      map[int]*sql.DB
	project  string
	finished bool
}

func newWebCodexFixture(t *testing.T) webCodexFixture {
	t.Helper()
	accountTestHome(t)
	return webCodexFixtureInTestHome(t)
}

func webCodexFixtureInTestHome(t *testing.T) webCodexFixture {
	t.Helper()
	fixture := webCodexFixture{homes: map[int]string{}, dbs: map[int]*sql.DB{}}
	fixture.project = filepath.Join(t.TempDir(), "private-project-name")
	if err := os.MkdirAll(fixture.project, 0700); err != nil {
		t.Fatal(err)
	}
	accounts := []M{}
	for _, id := range []int{1, 2, 3} {
		home := accountHome(id)
		fixture.homes[id] = home
		if err := os.MkdirAll(filepath.Join(home, "sessions"), 0700); err != nil {
			t.Fatal(err)
		}
		if id != 3 {
			if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		accounts = append(accounts, M{"id": id, "name": "fixture", "home": home, "paused": id == 3})
		db, err := sql.Open("sqlite", filepath.Join(home, "state_5.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`CREATE TABLE threads (
			id TEXT PRIMARY KEY, rollout_path TEXT, created_at INTEGER, updated_at INTEGER,
			source TEXT, cwd TEXT, tokens_used INTEGER, archived INTEGER, model TEXT
		)`)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(`CREATE TABLE thread_spawn_edges (parent_thread_id TEXT, child_thread_id TEXT)`); err != nil {
			t.Fatal(err)
		}
		fixture.dbs[id] = db
		t.Cleanup(func() { _ = db.Close() })
	}
	writeTestAccountConfig(t, accounts...)
	return fixture
}

func (f webCodexFixture) add(t *testing.T, account int, id, rollout, source string, updated int64, archived int) string {
	t.Helper()
	path := filepath.Join(f.homes[account], "sessions", rollout)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	lines := []string{`{"type":"event_msg","payload":{"type":"task_started"}}`}
	if f.finished {
		lines = append(lines, `{"type":"event_msg","payload":{"type":"task_complete"}}`)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := f.dbs[account].Exec(`INSERT INTO threads
		(id, rollout_path, created_at, updated_at, source, cwd, tokens_used, archived, model)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, path, updated-60, updated, source, f.project, 30, archived, "gpt-5-codex")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func (f webCodexFixture) complete(t *testing.T, account int, id string) {
	t.Helper()
	var path string
	if err := f.dbs[account].QueryRow("SELECT rollout_path FROM threads WHERE id=?", id).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join([]string{
		`{"type":"event_msg","payload":{"type":"task_started"}}`,
		`{"type":"event_msg","payload":{"type":"task_complete"}}`,
	}, "\n")), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWebCodexOverviewProjectsSafeSessionMetadata(t *testing.T) {
	fixture := newWebCodexFixture(t)
	now := time.Now().Unix()
	const openThread = "11111111-1111-4111-8111-111111111111"
	const idleThread = "22222222-2222-4222-8222-222222222222"
	const unknownThread = "33333333-3333-4333-8333-333333333333"
	const archivedThread = "44444444-4444-4444-8444-444444444444"
	const subagentThread = "55555555-5555-4555-8555-555555555555"
	const pausedThread = "66666666-6666-4666-8666-666666666666"

	openPath := fixture.add(t, 1, openThread, "open.jsonl", "exec", now, 0)
	if err := os.WriteFile(openPath, []byte(strings.Join([]string{
		`{"type":"event_msg","timestamp":"2026-02-03T04:05:06Z","payload":{"type":"task_started","title":"PRIVATE_TITLE"}}`,
		`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","arguments":"PRIVATE_ARGUMENT"}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":321,"input_tokens":200,"output_tokens":121}}}}`,
	}, "\n")), 0600); err != nil {
		t.Fatal(err)
	}
	idlePath := fixture.add(t, 1, idleThread, "idle.jsonl", "cli", now-30, 0)
	if err := os.WriteFile(idlePath, []byte(strings.Join([]string{
		`{"type":"event_msg","timestamp":"2026-02-03T04:05:06Z","payload":{"type":"task_started"}}`,
		`{"type":"event_msg","timestamp":"2026-02-03T04:05:16Z","payload":{"type":"task_complete","text":"PRIVATE_OUTPUT"}}`,
	}, "\n")), 0600); err != nil {
		t.Fatal(err)
	}
	missingPath := fixture.add(t, 1, unknownThread, "missing.jsonl", "cli", now-20, 0)
	if err := os.Remove(missingPath); err != nil {
		t.Fatal(err)
	}
	fixture.add(t, 1, archivedThread, "archived.jsonl", "cli", now-10, 1)
	fixture.add(t, 1, subagentThread, filepath.Join("subagents", "child.jsonl"), "cli", now-5, 0)
	fixture.add(t, 2, openThread, "duplicate.jsonl", "vscode", now-1, 0)
	fixture.add(t, 3, pausedThread, "paused.jsonl", "cli", now-2, 0)
	if err := os.WriteFile(filepath.Join(fixture.homes[3], "sessions", "paused.jsonl"), []byte(`{"type":"event_msg","payload":{"type":"task_complete"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	oldDetector := webCodexOpenFileDetector
	webCodexOpenFileDetector = func() (map[string]bool, error) {
		resolved, err := filepath.EvalSymlinks(openPath)
		if err != nil {
			return nil, err
		}
		return map[string]bool{resolved: true}, nil
	}
	t.Cleanup(func() { webCodexOpenFileDetector = oldDetector })

	result, err := webCodexOverview()
	if err != nil {
		t.Fatal(err)
	}
	rows, ok := result["sessions"].([]M)
	if !ok {
		t.Fatalf("unexpected session list: %#v", result["sessions"])
	}
	if len(rows) != 4 {
		t.Fatalf("expected open, idle, unknown and paused rows only, got %#v", rows)
	}
	if result["unavailable"] != 1 || result["detection_unavailable"] != false {
		t.Fatalf("unexpected availability metadata: %#v", result)
	}
	if rows[0]["phase"] != "open" || rows[0]["actions"].([]string)[0] != "codex-queue" {
		t.Fatalf("open session was not prioritized or queueable: %#v", rows[0])
	}
	byID := map[string]M{}
	for _, row := range rows {
		byID[str(row["id"])] = row
		if row["id"] == openThread || row["id"] == idleThread || row["id"] == unknownThread {
			t.Fatalf("raw thread ID leaked into row: %#v", row)
		}
	}
	idle := byID[webCodexOpaqueID(fixture.homes[1], idleThread)]
	unknown := byID[webCodexOpaqueID(fixture.homes[1], unknownThread)]
	paused := byID[webCodexOpaqueID(fixture.homes[3], pausedThread)]
	if idle == nil || idle["phase"] != "idle" || len(idle["actions"].([]string)) != 1 || idle["actions"].([]string)[0] != "codex-resume" {
		t.Fatalf("idle session actions are unsafe or incomplete: %#v", idle)
	}
	if unknown == nil || unknown["phase"] != "unknown" || unknown["canDelete"] != false || unknown["result"] != "unknown" || obj(unknown["progress"])["activity"] != "缺少活动文件或无法读取" || unknown["actions"].([]string)[0] != "codex-queue" {
		t.Fatalf("unknown session should only allow queue: %#v", unknown)
	}
	if paused == nil || len(paused["actions"].([]string)) != 0 {
		t.Fatalf("paused unauthenticated session exposed actions: %#v", paused)
	}
	open := byID[webCodexOpaqueID(fixture.homes[1], openThread)]
	if open["progress"].(M)["tokens"] != int64(321) {
		t.Fatalf("token count was not projected safely: %#v", open["progress"])
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"PRIVATE_TITLE", "PRIVATE_ARGUMENT", "PRIVATE_OUTPUT", fixture.project, openThread, idleThread, unknownThread, archivedThread, subagentThread} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("session overview leaked private detail %q", forbidden)
		}
	}
}

func TestWebCodexFindRevalidatesOpaqueTarget(t *testing.T) {
	fixture := newWebCodexFixture(t)
	now := time.Now().Unix()
	const thread = "77777777-7777-4777-8777-777777777777"
	fixture.add(t, 1, thread, "find.jsonl", "cli", now, 0)
	oldDetector := webCodexOpenFileDetector
	webCodexOpenFileDetector = func() (map[string]bool, error) { return map[string]bool{}, nil }
	t.Cleanup(func() { webCodexOpenFileDetector = oldDetector })
	_, err := webCodexOverview()
	if err != nil {
		t.Fatal(err)
	}
	target := webCodexOpaqueID(fixture.homes[1], thread)
	if target == "" || target != webCodexOpaqueID(fixture.homes[1], thread) {
		t.Fatalf("opaque ID does not match expected digest: %q", target)
	}
	session, err := webCodexFind(target)
	if err != nil {
		t.Fatal(err)
	}
	project, err := filepath.EvalSymlinks(fixture.project)
	if err != nil {
		t.Fatal(err)
	}
	if session.id != target || session.thread != thread || session.account != 1 || session.home != fixture.homes[1] || session.dir != project {
		t.Fatalf("unexpected revalidated session: %#v", session)
	}
	if _, err := fixture.dbs[1].Exec("UPDATE threads SET archived=1 WHERE id=?", thread); err != nil {
		t.Fatal(err)
	}
	if _, err := webCodexFind(target); err == nil {
		t.Fatal("archived session remained targetable")
	}
}

func TestWebCodexUnavailableDetectionNeverMarksIdle(t *testing.T) {
	fixture := newWebCodexFixture(t)
	now := time.Now().Unix()
	fixture.add(t, 1, "88888888-8888-4888-8888-888888888888", "done.jsonl", "cli", now, 0)
	if err := os.WriteFile(filepath.Join(fixture.homes[1], "sessions", "done.jsonl"), []byte(`{"type":"event_msg","payload":{"type":"task_complete"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	oldDetector := webCodexOpenFileDetector
	webCodexOpenFileDetector = func() (map[string]bool, error) { return nil, os.ErrPermission }
	t.Cleanup(func() { webCodexOpenFileDetector = oldDetector })
	data, err := webCodexOverview()
	if err != nil {
		t.Fatal(err)
	}
	rows := data["sessions"].([]M)
	if data["detection_unavailable"] != true || len(rows) == 0 {
		t.Fatalf("missing fail-closed detection state: %#v", data)
	}
	for _, row := range rows {
		if row["phase"] == "idle" || containsString(row["actions"].([]string), "codex-resume") {
			t.Fatalf("unavailable process detection exposed resume: %#v", row)
		}
	}
}
