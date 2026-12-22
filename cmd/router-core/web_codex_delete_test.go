package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func webCodexDeleteFixture(t *testing.T) webCodexFixture {
	t.Helper()
	fixture := newWebCodexFixture(t)
	fixture.finished = true
	if _, err := fixture.dbs[1].Exec(`CREATE TABLE IF NOT EXISTS thread_spawn_edges (parent_thread_id TEXT, child_thread_id TEXT)`); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func webCodexDeleteDetector(t *testing.T, files map[string]bool, err error) {
	t.Helper()
	saved := webCodexOpenFileDetector
	webCodexOpenFileDetector = func() (map[string]bool, error) { return files, err }
	t.Cleanup(func() { webCodexOpenFileDetector = saved })
}

func webCodexDeleteAddEdge(t *testing.T, fixture webCodexFixture, parent, child string) {
	t.Helper()
	if _, err := fixture.dbs[1].Exec(`INSERT INTO thread_spawn_edges(parent_thread_id,child_thread_id) VALUES (?,?)`, parent, child); err != nil {
		t.Fatal(err)
	}
}

func webCodexDeleteFakeCLI(t *testing.T, script string) string {
	t.Helper()
	bin := t.TempDir()
	path := filepath.Join(bin, "codex")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return bin
}

func TestWebCodexDeleteSelectionIncludesArchivedDescendants(t *testing.T) {
	fixture := webCodexDeleteFixture(t)
	webCodexDeleteDetector(t, map[string]bool{}, nil)
	const parent = "10000000-0000-4000-8000-000000000001"
	const child = "10000000-0000-4000-8000-000000000002"
	const grandchild = "10000000-0000-4000-8000-000000000003"
	fixture.add(t, 1, parent, "parent.jsonl", "cli", 10, 0)
	fixture.add(t, 1, child, "child.jsonl", "cli", 9, 1)
	fixture.add(t, 1, grandchild, filepath.Join("nested", "grandchild.jsonl"), "cli", 8, 1)
	webCodexDeleteAddEdge(t, fixture, parent, child)
	webCodexDeleteAddEdge(t, fixture, child, grandchild)

	selected, err := webCodexDeleteSelection([]string{webCodexOpaqueID(fixture.homes[1], parent)})
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 1 || len(selected[0].files) != 3 || !selected[0].files[child].archived || !selected[0].files[grandchild].archived {
		t.Fatalf("expected parent and both archived descendants: %#v", selected)
	}
}

func TestWebCodexDeletePlanRejectsStalePreviewBeforeCLI(t *testing.T) {
	fixture := webCodexDeleteFixture(t)
	webCodexDeleteDetector(t, map[string]bool{}, nil)
	const parent = "20000000-0000-4000-8000-000000000001"
	const child = "20000000-0000-4000-8000-000000000002"
	fixture.add(t, 1, parent, "stale-parent.jsonl", "cli", 20, 0)
	childPath := fixture.add(t, 1, child, "stale-child.jsonl", "cli", 19, 1)
	webCodexDeleteAddEdge(t, fixture, parent, child)
	marker := filepath.Join(t.TempDir(), "cli-called")
	webCodexDeleteFakeCLI(t, `printf called > "$DELETE_TEST_MARKER"`)
	t.Setenv("DELETE_TEST_MARKER", marker)

	_, run, err := webCodexDeletePlan([]string{webCodexOpaqueID(fixture.homes[1], parent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(childPath, []byte("changed after preview\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(); !errors.Is(err, errDeleteChanged) {
		t.Fatalf("stale preview should be rejected, got %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("CLI ran despite stale preview: %v", err)
	}
}

func TestWebCodexDeleteSelectionFailsClosedOnDetectorError(t *testing.T) {
	fixture := webCodexDeleteFixture(t)
	const parent = "30000000-0000-4000-8000-000000000001"
	fixture.add(t, 1, parent, "detector.jsonl", "cli", 30, 0)
	webCodexDeleteDetector(t, nil, errors.New("synthetic detector failure"))
	if _, err := webCodexDeleteSelection([]string{webCodexOpaqueID(fixture.homes[1], parent)}); err == nil || !strings.Contains(err.Error(), "无法核对本机进程") {
		t.Fatalf("detector failure should block selection, got %v", err)
	}
}

func TestWebCodexDeleteSelectionRejectsSymlinkDescendant(t *testing.T) {
	fixture := webCodexDeleteFixture(t)
	webCodexDeleteDetector(t, map[string]bool{}, nil)
	const parent = "40000000-0000-4000-8000-000000000001"
	const child = "40000000-0000-4000-8000-000000000002"
	fixture.add(t, 1, parent, "safe-parent.jsonl", "cli", 40, 0)
	childPath := fixture.add(t, 1, child, "symlink-child.jsonl", "cli", 39, 1)
	webCodexDeleteAddEdge(t, fixture, parent, child)
	outside := filepath.Join(t.TempDir(), "outside.jsonl")
	if err := os.WriteFile(outside, []byte("synthetic outside file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(childPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, childPath); err != nil {
		t.Fatal(err)
	}
	if _, err := webCodexDeleteSelection([]string{webCodexOpaqueID(fixture.homes[1], parent)}); !errors.Is(err, errDeleteChanged) {
		t.Fatalf("symlink descendant should block deletion, got %v", err)
	}
}

func TestWebCodexDeleteSelectionRejectsOpenDescendant(t *testing.T) {
	fixture := webCodexDeleteFixture(t)
	const parent = "50000000-0000-4000-8000-000000000001"
	const child = "50000000-0000-4000-8000-000000000002"
	fixture.add(t, 1, parent, "busy-parent.jsonl", "cli", 50, 0)
	childPath := fixture.add(t, 1, child, "busy-child.jsonl", "cli", 49, 1)
	webCodexDeleteAddEdge(t, fixture, parent, child)
	resolved, err := filepath.EvalSymlinks(childPath)
	if err != nil {
		t.Fatal(err)
	}
	webCodexDeleteDetector(t, map[string]bool{resolved: true}, nil)
	if _, err := webCodexDeleteSelection([]string{webCodexOpaqueID(fixture.homes[1], parent)}); !errors.Is(err, errDeleteBusy) {
		t.Fatalf("open descendant should block deletion, got %v", err)
	}
}

func TestWebCodexDeleteSelectionRejectsDuplicateAndLimit(t *testing.T) {
	fixture := webCodexDeleteFixture(t)
	const parent = "60000000-0000-4000-8000-000000000001"
	fixture.add(t, 1, parent, "limits.jsonl", "cli", 60, 0)
	webCodexDeleteDetector(t, map[string]bool{}, nil)
	id := webCodexOpaqueID(fixture.homes[1], parent)
	if _, err := webCodexDeleteSelection([]string{id, id}); err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("duplicate selection should fail, got %v", err)
	}
	tooMany := make([]string, maxDeleteSessions+1)
	for i := range tooMany {
		tooMany[i] = id
	}
	if _, err := webCodexDeleteSelection(tooMany); err == nil || !strings.Contains(err.Error(), "1 至 100") {
		t.Fatalf("oversized selection should fail before duplicate check, got %v", err)
	}
}

func TestWebCodexDeleteReservationLocksWholeFamily(t *testing.T) {
	fixture := webCodexDeleteFixture(t)
	webCodexDeleteDetector(t, map[string]bool{}, nil)
	const parent = "70000000-0000-4000-8000-000000000001"
	const child = "70000000-0000-4000-8000-000000000002"
	fixture.add(t, 1, parent, "lock-parent.jsonl", "cli", 70, 0)
	fixture.add(t, 1, child, "lock-child.jsonl", "cli", 69, 1)
	webCodexDeleteAddEdge(t, fixture, parent, child)
	selected, err := webCodexDeleteSelection([]string{webCodexOpaqueID(fixture.homes[1], parent)})
	if err != nil {
		t.Fatal(err)
	}
	release, err := webReserveDeletion(selected)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := webReserveDeletion(selected); !errors.Is(err, errDeleteBusy) {
		release()
		t.Fatalf("second reservation should observe family lock, got %v", err)
	}
	release()
	for thread := range selected[0].files {
		id := webCodexOpaqueID(fixture.homes[1], thread)
		if webCodexRuns.deleting[id] {
			t.Fatalf("deletion lock leaked for session %s", id)
		}
	}
}

func TestWebCodexDeleteControlledCLIFailureKeepsLocalData(t *testing.T) {
	fixture := webCodexDeleteFixture(t)
	webCodexDeleteDetector(t, map[string]bool{}, nil)
	const parent = "80000000-0000-4000-8000-000000000001"
	path := fixture.add(t, 1, parent, "cli-failure.jsonl", "cli", 80, 0)
	webCodexDeleteFakeCLI(t, "exit 23")
	selected, err := webCodexDeleteSelection([]string{webCodexOpaqueID(fixture.homes[1], parent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := selected[0].remove(); err == nil || !strings.Contains(err.Error(), "未确认删除") {
		t.Fatalf("fake CLI failure should be returned generically, got %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("failed CLI unexpectedly removed rollout: %v", err)
	}
}
