package main

import (
	"os"
	"path/filepath"
	"testing"
)

func acceptanceRepo(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	t.Chdir(d)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SAMPLE_SECRET", "must-not-leak")
	t.Setenv("GIT_AUTHOR_NAME", "test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.invalid")
	if _, e := gitAt(d, "init", "-q"); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir("scripts", 0755); e != nil {
		t.Fatal(e)
	}
	return d
}
func snapshotCommit(t *testing.T, d, script string) {
	t.Helper()
	if e := os.WriteFile("scripts/verify", []byte("#!/bin/sh\nset -eu\n"+script+"\n"), 0755); e != nil {
		t.Fatal(e)
	}
	if _, e := gitAt(d, "add", "scripts"); e != nil {
		t.Fatal(e)
	}
	if _, e := gitAt(d, "commit", "-qm", "test"); e != nil {
		t.Fatal(e)
	}
}
func TestAcceptanceReceipt(t *testing.T) {
	d := acceptanceRepo(t)
	snapshotCommit(t, d, `test "${SAMPLE_SECRET-unset}" = unset; test "$1" = full; test "$(pwd)" != "`+d+`"`)
	if e := acceptance([]string{"full"}); e != nil {
		t.Fatal(e)
	}
	if e := acceptance([]string{"status"}); e != nil {
		t.Fatal(e)
	}
	snapshotCommit(t, d, "exit 3")
	if acceptance([]string{"status"}) == nil || acceptance([]string{"full"}) == nil || acceptance([]string{"status"}) == nil {
		t.Fatal("stale or failed receipt")
	}
	snapshotCommit(t, d, "touch unexpected")
	if acceptance([]string{"quick"}) == nil || regular(filepath.Join(d, "unexpected")) {
		t.Fatal("mutation escaped")
	}
}
func TestAcceptanceSymlinks(t *testing.T) {
	d := acceptanceRepo(t)
	if e := os.Symlink("/usr/bin/true", "scripts/verify"); e != nil {
		t.Fatal(e)
	}
	if _, e := gitAt(d, "add", "scripts"); e != nil {
		t.Fatal(e)
	}
	if _, e := gitAt(d, "commit", "-qm", "link"); e != nil {
		t.Fatal(e)
	}
	if acceptance([]string{"full"}) == nil {
		t.Fatal("accepted symlink")
	}
}
