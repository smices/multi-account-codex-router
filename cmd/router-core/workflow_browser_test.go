package main

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Invoked by scripts/verify release. Always serve the asset embedded in Go,
// with an ephemeral vault and test-only index, never a developer's workbench.
func TestWorkbenchBrowser(t *testing.T) {
	if os.Getenv("ROUTER_TEST_BROWSER") != "1" {
		t.Skip("opt in with scripts/verify release")
	}
	node, e := exec.LookPath("node")
	wfCheck(t, e)
	driver, e := filepath.Abs("../../workbench-ui/scripts/accept.mjs")
	wfCheck(t, e)
	root := wfStart(t)
	f := webCodexFixtureInTestHome(t)
	f.project = root
	files := map[string]bool{}
	for i := 0; i < 58; i++ {
		id := fmt.Sprintf("%08x-1234-4000-9000-%012x", i+1, i)
		path := f.add(t, 1+i%2, id, fmt.Sprintf("sample-%02d.jsonl", i), "cli", time.Now().Unix()-int64(60*i), 0)
		if i == 0 {
			files[path] = true
			resolved, err := filepath.EvalSymlinks(path)
			wfCheck(t, err)
			files[resolved] = true
		}
		if i > 1 {
			f.complete(t, 1+i%2, id)
		}
		if i == 1 {
			wfCheck(t, os.WriteFile(path, []byte("{\"type\":\"event_msg\",\"payload\":{\"type\":\"turn_aborted\"}}\n"), 0600))
		}
	}
	webCodexDeleteDetector(t, files, nil)
	bin := webCodexDeleteFakeCLI(t, "exit 92")
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("CODEX_HOME", accountHome(1))
	ts := httptest.NewUnstartedServer(nil)
	defer ts.Close()
	w, e := newWorkbench(ts.Listener.Addr().String())
	wfCheck(t, e)
	ts.Config.Handler = w
	ts.Start()
	ctx, stop := context.WithTimeout(context.Background(), 90*time.Second)
	defer stop()
	cmd := exec.CommandContext(ctx, node, driver, ts.URL)
	cmd.Env = append(os.Environ(), "ROUTER_TEST_CODE="+w.issue())
	out, e := cmd.CombinedOutput()
	if e != nil {
		t.Fatalf("browser acceptance: %v · %s", e, shortString(string(out), 750))
	}
	t.Log(shortString(string(out), 300))
	total := 0
	for _, db := range f.dbs {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM threads").Scan(&n); err != nil || n != 0 && n != 29 {
			t.Fatal("unexpected index change")
		}
		total += n
	}
	if total != 58 {
		t.Fatal("delete preview changed the session index")
	}
}
