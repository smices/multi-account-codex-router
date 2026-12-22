package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWebCodexSessionPagingFiltersOlderHistory(t *testing.T) {
	fixture := newWebCodexFixture(t)
	now := time.Now().UTC().Truncate(time.Second).Unix()
	var olderID string
	for account := 1; account <= 2; account++ {
		for i := 0; i < 43; i++ {
			thread := fmt.Sprintf("%08x-1111-4111-8111-%012x", account, i+1)
			fixture.add(t, account, thread, fmt.Sprintf("page-%d-%d.jsonl", account, i), "cli", now-int64(i), 0)
			fixture.complete(t, account, thread)
			if account == 1 && i == 42 {
				olderID = webCodexOpaqueID(fixture.homes[account], thread)
			}
		}
	}
	oldDetector := webCodexOpenFileDetector
	webCodexOpenFileDetector = func() (map[string]bool, error) { return map[string]bool{}, nil }
	t.Cleanup(func() { webCodexOpenFileDetector = oldDetector })

	query, err := webCodexParseSessionQuery(webCodexSessionQuery{
		Statuses: []string{"idle"}, Results: []string{"completed"}, Deletion: "eligible",
		Projects: []string{filepath.Base(fixture.project)}, Accounts: []int{1, 2},
		Models: []string{"gpt-5-codex"}, From: time.Unix(now-3600, 0).UTC().Format("2006-01-02"),
		To:                 time.Unix(now+3600, 0).UTC().Format("2006-01-02"),
		CompletedDeletable: true, Sort: "recent", Offset: 40, Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := webCodexOverviewWithQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	rows := result["sessions"].([]M)
	if result["total"] != 86 || result["offset"] != 40 || result["nextOffset"] != 50 || len(rows) != 10 {
		t.Fatalf("unexpected second page of account history: total=%v offset=%v next=%v rows=%d", result["total"], result["offset"], result["nextOffset"], len(rows))
	}
	for _, row := range rows {
		if row["status"] != "idle" || row["result"] != "completed" || row["canDelete"] != true {
			t.Fatalf("compound result/deletion filter returned a mismatched row: %#v", row)
		}
	}

	query.Offset = 90
	last, err := webCodexOverviewWithQuery(query)
	if err != nil || last["offset"] != 80 || len(last["sessions"].([]M)) != 6 {
		t.Fatal("missing last page fallback")
	}
	query.Query = "no-such-synthetic-session"
	empty, err := webCodexOverviewWithQuery(query)
	if err != nil || empty["offset"] != 0 || empty["sessions"].([]M) == nil || len(empty["sessions"].([]M)) != 0 {
		t.Fatal("empty page must use a JSON array")
	}
	query.Query = olderID[:14]
	query.Offset = 0
	query.Limit = 5
	result, err = webCodexOverviewWithQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	rows = result["sessions"].([]M)
	if result["total"] != 1 || len(rows) != 1 || rows[0]["id"] != olderID {
		t.Fatalf("search did not find the old row past the former per-account limit: %#v", result)
	}
}

func TestWebCodexRecentPagingParsesOnlyFreshPageForThousandSessions(t *testing.T) {
	fixture := newWebCodexFixture(t)
	base := time.Now().Unix()
	for i := 0; i < 1000; i++ {
		thread := fmt.Sprintf("%08x-1111-4111-8111-%012x", 0xabc000+i, i+1)
		fixture.add(t, 1, thread, fmt.Sprintf("scale-%04d.jsonl", i), "cli", base+int64(i), 0)
	}
	oldDetector := webCodexOpenFileDetector
	webCodexOpenFileDetector = func() (map[string]bool, error) { return map[string]bool{}, nil }
	t.Cleanup(func() { webCodexOpenFileDetector = oldDetector })
	webCodexRolloutCache.clear()
	t.Cleanup(webCodexRolloutCache.clear)

	query, err := webCodexParseSessionQuery(webCodexSessionQuery{Sort: "recent", Offset: 525, Limit: 25})
	if err != nil {
		t.Fatal(err)
	}
	freshStart := time.Now()
	fresh, err := webCodexOverviewWithQuery(query)
	freshElapsed := time.Since(freshStart)
	if err != nil {
		t.Fatal(err)
	}
	freshRows := fresh["sessions"].([]M)
	if fresh["total"] != 1000 || fresh["offset"] != 525 || len(freshRows) != 25 || freshRows[0]["updated"] != base+474 {
		t.Fatalf("unexpected synthetic page: total=%v offset=%v rows=%d first=%#v", fresh["total"], fresh["offset"], len(freshRows), freshRows[0])
	}
	freshReads := webCodexRolloutCache.parseReadCount()
	if freshReads != 25 {
		t.Fatalf("fresh page parsed %d rollout tails, want exactly 25", freshReads)
	}

	warmStart := time.Now()
	warm, err := webCodexOverviewWithQuery(query)
	warmElapsed := time.Since(warmStart)
	if err != nil {
		t.Fatal(err)
	}
	warmRows := warm["sessions"].([]M)
	if webCodexRolloutCache.parseReadCount() != freshReads {
		t.Fatalf("warm page reread rollout tails: before=%d after=%d", freshReads, webCodexRolloutCache.parseReadCount())
	}
	if len(warmRows) != len(freshRows) || str(warmRows[0]["id"]) != str(freshRows[0]["id"]) {
		t.Fatalf("warm page changed pagination: fresh=%#v warm=%#v", freshRows[0], warmRows[0])
	}
	t.Logf("1000 synthetic rollout records: fresh page %s (%d parsed), warm page %s (0 parsed)", freshElapsed, freshReads, warmElapsed)
}

func TestWebCodexUnknownAndLiveChildAreNotDeletable(t *testing.T) {
	fixture := newWebCodexFixture(t)
	parent := "99999999-1111-4111-8111-111111111111"
	child := "99999999-2222-4222-8222-222222222222"
	now := time.Now().Unix()
	fixture.add(t, 1, parent, "parent.jsonl", "cli", now, 0)
	fixture.complete(t, 1, parent)
	childPath := fixture.add(t, 1, child, "child.jsonl", "subagent", now-1, 0)
	if _, err := fixture.dbs[1].Exec("INSERT INTO thread_spawn_edges(parent_thread_id,child_thread_id) VALUES (?,?)", parent, child); err != nil {
		t.Fatal(err)
	}
	unknown := "aaaaaaaa-1111-4111-8111-111111111111"
	missing := fixture.add(t, 1, unknown, "unknown.jsonl", "cli", now-2, 0)
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	oldDetector := webCodexOpenFileDetector
	webCodexOpenFileDetector = func() (map[string]bool, error) {
		resolved, err := filepath.EvalSymlinks(childPath)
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
	rows := result["sessions"].([]M)
	byID := map[string]M{}
	for _, row := range rows {
		byID[str(row["id"])] = row
	}
	parentID := webCodexOpaqueID(fixture.homes[1], parent)
	if fresh, e := webCodexFind(parentID); e != nil || fresh.phase != "protected" {
		t.Fatal("a live child must also prevent direct session takeover")
	}
	if _, _, e := webCodexPlan("codex-resume", parentID, "test"); e == nil {
		t.Fatal("direct continuation bypassed child state")
	}
	unknownID := webCodexOpaqueID(fixture.homes[1], unknown)
	if byID[parentID]["canDelete"] != false || byID[parentID]["status"] != "child-active" || len(byID[parentID]["actions"].([]string)) != 0 || !strings.Contains(str(byID[parentID]["deleteReason"]), "子会话") {
		t.Fatalf("parent with a live child was shown as deletable: %#v", byID[parentID])
	}
	if byID[unknownID]["phase"] != "unknown" || byID[unknownID]["canDelete"] != false {
		t.Fatalf("unknown session was not protected by default: %#v", byID[unknownID])
	}
	if _, err := webCodexDeleteSelection([]string{parentID}); err == nil {
		t.Fatal("delete endpoint accepted a parent with a live child")
	}
	if _, err := webCodexDeleteSelection([]string{unknownID}); err == nil {
		t.Fatal("delete endpoint accepted an unknown session")
	}
}

func TestWebCodexSessionSortUsesRequestedMetric(t *testing.T) {
	rows := []M{
		{"id": "a", "account": 1, "updated": 10, "created": 2, "duration": 4, "progress": M{"tokens": 900}},
		{"id": "b", "account": 1, "updated": 20, "created": 1, "duration": 8, "progress": M{"tokens": 100}},
	}
	webCodexSortSessionRows(rows, "token")
	if str(rows[0]["id"]) != "a" {
		t.Fatalf("token sort ignored cumulative usage: %#v", rows)
	}
	webCodexSortSessionRows(rows, "duration")
	if str(rows[0]["id"]) != "b" {
		t.Fatalf("duration sort ignored session duration: %#v", rows)
	}
	webCodexSortSessionRows(rows, "created")
	if str(rows[0]["id"]) != "a" {
		t.Fatalf("created sort ignored creation time: %#v", rows)
	}
}

func TestWebCodexSessionFailedResultFilter(t *testing.T) {
	fixture := newWebCodexFixture(t)
	const failedThread = "bbbbbbbb-1111-4111-8111-111111111111"
	path := fixture.add(t, 1, failedThread, "failed.jsonl", "cli", time.Now().Unix(), 0)
	if err := os.WriteFile(path, []byte(strings.Join([]string{
		`{"type":"event_msg","payload":{"type":"task_started"}}`,
		`{"type":"event_msg","payload":{"type":"turn_failed"}}`,
	}, "\n")), 0600); err != nil {
		t.Fatal(err)
	}
	oldDetector := webCodexOpenFileDetector
	webCodexOpenFileDetector = func() (map[string]bool, error) { return map[string]bool{}, nil }
	t.Cleanup(func() { webCodexOpenFileDetector = oldDetector })

	query, err := webCodexParseSessionQuery(webCodexSessionQuery{Results: []string{"failed"}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	result, err := webCodexOverviewWithQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	rows := result["sessions"].([]M)
	if result["total"] != 1 || len(rows) != 1 || rows[0]["result"] != "failed" || rows[0]["canDelete"] != true {
		t.Fatalf("failed terminal outcome was not independently searchable/deletable: %#v", result)
	}
}

func TestWebCodexSessionCannotResumeWhenChildStateIsUnverifiable(t *testing.T) {
	fixture := newWebCodexFixture(t)
	const thread = "cccccccc-1111-4111-8111-111111111111"
	fixture.add(t, 1, thread, "finished.jsonl", "cli", time.Now().Unix(), 0)
	fixture.complete(t, 1, thread)
	if _, err := fixture.dbs[1].Exec("DROP TABLE thread_spawn_edges"); err != nil {
		t.Fatal(err)
	}
	oldDetector := webCodexOpenFileDetector
	webCodexOpenFileDetector = func() (map[string]bool, error) { return map[string]bool{}, nil }
	t.Cleanup(func() { webCodexOpenFileDetector = oldDetector })

	result, err := webCodexOverview()
	if err != nil {
		t.Fatal(err)
	}
	rows := result["sessions"].([]M)
	var row M
	for _, candidate := range rows {
		if candidate["id"] == webCodexOpaqueID(fixture.homes[1], thread) {
			row = candidate
			break
		}
	}
	if fresh, e := webCodexFind(webCodexOpaqueID(fixture.homes[1], thread)); e != nil || fresh.phase != "protected" {
		t.Fatal("missing child index allowed direct takeover")
	}
	if row == nil || row["status"] != "unknown" || row["canDelete"] != false || len(row["actions"].([]string)) != 0 {
		t.Fatalf("session with unverifiable descendants was offered controls: %#v", row)
	}
}
