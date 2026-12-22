package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func webCodexCacheTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "sessions"), 0700); err != nil {
		t.Fatal(err)
	}
	return home
}

func webCodexCacheTestWrite(t *testing.T, path string, tokens int) {
	t.Helper()
	content := fmt.Sprintf("%s\n%s\n%s\n", `{"type":"event_msg","payload":{"type":"task_started"}}`,
		fmt.Sprintf(`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":%d,"input_tokens":%d,"output_tokens":1}}}}`, tokens, tokens-1),
		`{"type":"event_msg","payload":{"type":"task_complete"}}`)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWebCodexRolloutCacheReusesMetricsAndInvalidatesOnAppend(t *testing.T) {
	webCodexRolloutCache.clear()
	t.Cleanup(webCodexRolloutCache.clear)
	home := webCodexCacheTestHome(t)
	path := filepath.Join(home, "sessions", "rollout.jsonl")
	webCodexCacheTestWrite(t, path, 111)

	first, err := webCodexReadRollout(home, path)
	if err != nil || first.summary.result != "completed" || first.summary.progress["tokens"] != int64(111) {
		t.Fatalf("initial metrics were not read: summary=%#v err=%v", first.summary, err)
	}
	second, err := webCodexReadRollout(home, path)
	if err != nil || webCodexRolloutCache.parseReadCount() != 1 {
		t.Fatalf("unchanged rollout was reread: reads=%d err=%v", webCodexRolloutCache.parseReadCount(), err)
	}
	if second.summary.progress["tokens"] != int64(111) || len(second.summary.progress["events"].([]any)) != 0 {
		t.Fatalf("cache hit did not return metrics-only summary: %#v", second.summary)
	}
	changed := `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":222}}}}` + "\n" + `{"type":"event_msg","payload":{"type":"turn_failed"}}` + "\n"
	if err := os.WriteFile(path, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	updated, err := webCodexReadRollout(home, path)
	if err != nil || webCodexRolloutCache.parseReadCount() != 2 {
		t.Fatalf("append did not invalidate rollout metrics: reads=%d err=%v", webCodexRolloutCache.parseReadCount(), err)
	}
	if updated.summary.result != "failed" || updated.summary.progress["tokens"] != int64(222) {
		t.Fatalf("changed terminal result or usage was not reread: %#v", updated.summary)
	}
}

func TestWebCodexRolloutCacheKeysPathIdentityAndModificationTime(t *testing.T) {
	webCodexRolloutCache.clear()
	t.Cleanup(webCodexRolloutCache.clear)
	home := webCodexCacheTestHome(t)
	path := filepath.Join(home, "sessions", "rollout.jsonl")
	webCodexCacheTestWrite(t, path, 111)
	if _, err := webCodexReadRollout(home, path); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	otherPath := filepath.Join(home, "sessions", "other.jsonl")
	webCodexCacheTestWrite(t, otherPath, 222)
	if err := os.Chtimes(otherPath, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if _, err := webCodexReadRollout(home, otherPath); err != nil || webCodexRolloutCache.parseReadCount() != 2 {
		t.Fatalf("different paths shared a cache entry: reads=%d err=%v", webCodexRolloutCache.parseReadCount(), err)
	}

	replacement := filepath.Join(home, "sessions", "replacement.jsonl")
	webCodexCacheTestWrite(t, replacement, 333)
	if err := os.Chtimes(replacement, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || os.SameFile(before, after) {
		t.Fatalf("test replacement did not preserve size/time while changing identity: before=%v after=%v err=%v", before, after, err)
	}
	updated, err := webCodexReadRollout(home, path)
	if err != nil || webCodexRolloutCache.parseReadCount() != 3 || updated.summary.progress["tokens"] != int64(333) {
		t.Fatalf("file identity change reused old metrics: reads=%d summary=%#v err=%v", webCodexRolloutCache.parseReadCount(), updated.summary, err)
	}
}

func TestWebCodexOverviewRechecksOpenStateOnCacheHit(t *testing.T) {
	webCodexRolloutCache.clear()
	t.Cleanup(webCodexRolloutCache.clear)
	fixture := newWebCodexFixture(t)
	const thread = "dddddddd-1111-4111-8111-111111111111"
	path := fixture.add(t, 1, thread, "cached.jsonl", "cli", time.Now().Unix(), 0)
	fixture.complete(t, 1, thread)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	open := false
	oldDetector := webCodexOpenFileDetector
	webCodexOpenFileDetector = func() (map[string]bool, error) {
		if open {
			return map[string]bool{resolved: true}, nil
		}
		return map[string]bool{}, nil
	}
	t.Cleanup(func() { webCodexOpenFileDetector = oldDetector })

	target := webCodexOpaqueID(fixture.homes[1], thread)
	first, err := webCodexOverview()
	if err != nil {
		t.Fatal(err)
	}
	firstRows := first["sessions"].([]M)
	if len(firstRows) != 1 || firstRows[0]["phase"] != "idle" || firstRows[0]["canDelete"] != true {
		t.Fatalf("completed fixture was not initially idle and eligible: %#v", firstRows)
	}
	if got := webCodexRolloutCache.parseReadCount(); got != 1 {
		t.Fatalf("initial refresh parsed %d files, want 1", got)
	}

	open = true
	second, err := webCodexOverview()
	if err != nil {
		t.Fatal(err)
	}
	secondRows := second["sessions"].([]M)
	if len(secondRows) != 1 || secondRows[0]["phase"] != "open" || secondRows[0]["canDelete"] != false {
		t.Fatalf("cache hit hid newly open process state: %#v", secondRows)
	}
	if got := webCodexRolloutCache.parseReadCount(); got != 1 {
		t.Fatalf("open-state refresh reread unchanged rollout %d times", got-1)
	}
	if _, err := webCodexDeleteSelection([]string{target}); err == nil {
		t.Fatal("deletion selection ignored newly open state")
	}
	if got := webCodexRolloutCache.parseReadCount(); got != 2 {
		t.Fatalf("deletion protection did not reread rollout fresh: parse reads=%d", got)
	}
}
