package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"
)

// Exercise the same pipe and Unix socket protocol as the installed executable.
func TestMain(m *testing.M) {
	if os.Getenv("ROUTER_STUB_CLI") == "1" && strings.HasSuffix(os.Args[0], "/.router-core") {
		main()
		os.Exit(0)
	}
	if len(os.Args) == 2 && os.Args[1] == "vault-agent" {
		if vaultAgent() != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestNativeTaskStorage(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "router-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("HOME", home)
	file := localProjectPath("fixture")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	raw := func(f string) []byte { t.Helper(); b, err := os.ReadFile(f); check(err); return b }
	check(saveProject(file, M{"tasks": M{"old": M{"title": "legacy"}}}))
	before := raw(file)
	pass := []byte("sample")
	if openSession([]byte("short"), true) == nil {
		t.Fatal("accepted short password")
	}
	check(openSession(pass, true))
	defer func() { _, _ = vaultCall("lock", "", nil) }()
	state, err := loadProject(file)
	check(err)
	const secret = "private-fixture-task-27"
	obj(state["tasks"])["new"] = M{"title": secret}
	check(saveProject(file, state))
	dbPath := privatePath("tasks.sqlite3")
	if !bytes.Equal(raw(file), before) || bytes.Contains(raw(dbPath), []byte(secret)) {
		t.Fatal("new record leaked or old file changed")
	}
	if _, err := recordName(home); err == nil {
		t.Fatal("out-of-tree record allowed")
	}
	_, err = vaultCall("lock", "", nil)
	check(err)
	for i := 0; i < 100 && existsEntry(privatePath(".vault.sock")); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if _, err = loadProject(file); err == nil || saveProject(file, state) == nil {
		t.Fatal("locked store fell back to plaintext")
	}
	if !bytes.Equal(raw(file), before) {
		t.Fatal("locked write changed plaintext")
	}
	if openSession([]byte("wrong-value"), false) == nil {
		t.Fatal("accepted incorrect password")
	}
	check(openSession(pass, false))
	data, err := loadProject(file)
	check(err)
	tasks := obj(data["tasks"])
	if len(tasks) != 2 || obj(tasks["new"])["title"] != secret || obj(tasks["old"])["title"] != "legacy" {
		t.Fatal("incomplete merged tasks")
	}
	batch := dataPath("cluster", "batches", "sample", "state.json")
	check(writeMap(batch, M{"goal": secret}))
	if string(raw(batch)) != encryptedMarker {
		t.Fatal("batch was not sealed")
	}
	state, err = readMap(batch)
	check(err)
	if state["goal"] != secret {
		t.Fatal("batch failed to round-trip")
	}
	check(os.WriteFile(batch, []byte("Router encrypted task"), 0600))
	if writeMap(batch, M{"goal": secret}) == nil {
		t.Fatal("damaged batch marker allowed plaintext write")
	}
	db, err := checkedDB()
	check(err)
	_, err = db.Exec("UPDATE records SET value = zeroblob(length(value))")
	check(err)
	check(db.Close())
	if _, err = loadProject(file); err == nil {
		t.Fatal("corrupt task accepted")
	}
	if !bytes.Equal(raw(file), before) {
		t.Fatal("legacy record changed")
	}
}

func TestLocalRoleSelection(t *testing.T) {
	all := []capacity{{id: 1, left: 0}, {id: 3, left: 95}, {id: 4, left: 30}}
	for _, c := range []struct {
		n, dev, review, d, r int
		ok                   bool
	}{{3, 0, 0, 3, 4, true}, {3, 0, 3, 4, 3, true}, {2, 0, 0, 3, 3, true}, {3, 1, 0, 0, 3, false}, {1, 0, 0, 0, 0, false}} {
		d, r, ok := rolePair(all[:c.n], c.dev, c.review)
		if d != c.d || r != c.r || ok != c.ok {
			t.Fatalf("case %+v got %d %d %v", c, d, r, ok)
		}
	}
}
