package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Invoked by scripts/verify release. Serve both the embedded baseline and the locally installed asset,
// with an ephemeral vault and test-only index, never a developer's workbench.
func TestWorkbenchBrowser(t *testing.T) {
	if os.Getenv("ROUTER_TEST_BROWSER") != "1" {
		t.Skip("opt in with scripts/verify release")
	}
	node, e := exec.LookPath("node")
	wfCheck(t, e)
	driver, e := filepath.Abs("../../workbench-ui/scripts/accept.mjs")
	wfCheck(t, e)
	var bundle []byte
	if os.Getenv("ROUTER_TEST_UI") == "1" {
		bundle, e = os.ReadFile("../../workbench-ui/build/workbench.ui")
		wfCheck(t, e)
	}
	testVisit := func(t *testing.T, scenario string) {
		t.Helper()
		ts := httptest.NewUnstartedServer(nil)
		defer ts.Close()
		w, e := newWorkbench(ts.Listener.Addr().String())
		wfCheck(t, e)
		if bundle != nil && w.uiID != clusterChecksum(bundle) {
			t.Fatal("workbench did not serve the installed frontend build")
		}
		ts.Config.Handler = w
		ts.Start()
		ctx, stop := context.WithTimeout(context.Background(), 90*time.Second)
		defer stop()
		cmd := exec.CommandContext(ctx, node, driver, ts.URL, scenario)
		cmd.Env = append(os.Environ(), "ROUTER_TEST_CODE="+w.issueFor(scenario == "viewer"))
		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("browser acceptance: %v · %s", e, shortString(string(out), 750))
		}
		t.Log(shortString(string(out), 300))
	}
	t.Run("joint", func(t *testing.T) {
		wfStart(t)
		if bundle != nil {
			wfCheck(t, installUIBundle(bundle))
		}
		dir := jointBrowserFixture(t)
		t.Chdir(dir)
		t.Setenv("ROUTER_JOINT_FIXTURE", dir)
		wfCheck(t, writeMap(clusterRegistryPath(), M{"a": "worker@a.invalid", "b": "worker@b.invalid"}))
		wfCheck(t, writeMap(dataPath("cluster", "scheduler.json"), M{"primary": "a"}))
		wfFakeNodes(t)
		jointAccountsFixture(t)
		testVisit(t, "joint")
		if rows, err := (workflowStore{}).list(); err != nil || len(rows) != 0 {
			t.Fatal("preview dispatched a joint workflow")
		}
	})
	t.Run("joint-advance", func(t *testing.T) {
		_, _ = jointTestProject(t)
		if bundle != nil {
			wfCheck(t, installUIBundle(bundle))
		}
		w := pendingJointFixture(t)
		prev := jointImmediateWait
		jointImmediateWait = func() string { return "" }
		t.Cleanup(func() { jointImmediateWait = prev })
		testVisit(t, "joint-advance")
		cur, err := (workflowStore{}).read(w.ID)
		wfCheck(t, err)
		if cur.Final.AdvanceUntil == 0 || cur.Final.Started != 0 || cur.Phase != "final_pending" {
			t.Fatal("confirmation must request a single scheduler attempt only")
		}
	})
	t.Run("standard", func(t *testing.T) {
		root := wfStart(t)
		bare := filepath.Join(t.TempDir(), "monitor.git")
		for _, args := range [][]string{{"init", "-q", "--bare", bare}, {"remote", "add", "origin", bare}, {"push", "origin", "HEAD:refs/heads/main"}} {
			_, err := nodeGit(root, args...)
			wfCheck(t, err)
		}
		if bundle != nil {
			wfCheck(t, installUIBundle(bundle))
		}
		f := webCodexFixtureInTestHome(t)
		f.project = root
		fixtureID := func(i int) string { return fmt.Sprintf("%08x-1234-4000-9000-%012x", i+1, i) }
		files := map[string]bool{}
		paths := map[int]string{}
		for i := 0; i < 58; i++ {
			id := fixtureID(i)
			path := f.add(t, 1+i%2, id, fmt.Sprintf("sample-%02d.jsonl", i), "cli", time.Now().Unix()-int64(60*i), 0)
			paths[i] = path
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
		visit := func(scenario string) { testVisit(t, scenario) }
		visit("preview")
		visit("viewer")
		visit("fleet")
		visit("lifecycle")
		if rows, e := (workflowStore{}).list(); e != nil || len(rows) != 0 {
			t.Fatal("workflow delete did not retire the fixture")
		}
		// Also exercise the real Go WebSocket and the rendered UI together.
		// The separate mocked stream covers deterministic gaps and pagination.
		live := wfSubmit(t, workflowSpec{Mode: "parallel", Executor: "local", Offline: true, Limit: 2, Steps: []workflowStep{{Goal: "one"}, {Goal: "two"}}})
		store := workflowStore{}
		pre, err := store.tick()
		wfCheck(t, err)
		if pre != "已处理一项" {
			t.Fatal("could not start synthetic development")
		}
		visit("live-console")
		live, err = store.read(live.ID)
		wfCheck(t, err)
		if live.Phase != "passed" || live.Verified == 0 {
			t.Fatal("missing joint acceptance")
		}
		wfCheck(t, store.deleteWorkflow(live))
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

		child := fixtureID(60)
		childPath := f.add(t, 1, child, "child.jsonl", "subagent", time.Now().Unix(), 0)
		_, e = f.dbs[1].Exec("INSERT INTO thread_spawn_edges (parent_thread_id,child_thread_id) VALUES (?,?)", fixtureID(2), child)
		wfCheck(t, e)
		resolved, e := filepath.EvalSymlinks(childPath)
		wfCheck(t, e)
		files[resolved] = true

		// The fake CLI can only address these four files created by this test.
		// The real workbench performs its normal command and post-delete checks.
		fake := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
			for i := 3; i < 7; i++ {
				if r.Method != http.MethodPost || r.URL.Path != "/"+fixtureID(i) {
					continue
				}
				result, err := f.dbs[1+i%2].Exec("DELETE FROM threads WHERE id=? AND rollout_path=?", fixtureID(i), paths[i])
				if err == nil {
					if n, err := result.RowsAffected(); err == nil && n == 1 && os.Remove(paths[i]) == nil {
						out.WriteHeader(http.StatusNoContent)
						return
					}
				}
				out.WriteHeader(http.StatusConflict)
				return
			}
			out.WriteHeader(http.StatusForbidden)
		}))
		defer fake.Close()
		stub := webCodexDeleteFakeCLI(t, fmt.Sprintf(`[ "$3" = delete ] && [ "$4" = --force ] || exit 90
exec "$0.node" -e 'fetch("%s/"+process.argv[1],{method:"POST"}).then(r=>process.exit(r.ok?0:1))' "$5"`, fake.URL))
		wfCheck(t, os.Symlink(node, filepath.Join(stub, "codex.node")))
		t.Setenv("PATH", stub+":/usr/bin:/bin")
		visit("delete")
		for id, db := range f.dbs {
			var n int
			if db.QueryRow("SELECT count(*) FROM threads").Scan(&n) != nil || n != map[int]int{1: 28, 2: 27, 3: 0}[id] {
				t.Fatal("two batches did not remove exactly four synthetic rows")
			}
		}
		for i, path := range paths {
			if existsEntry(path) == (i >= 3 && i < 7) {
				t.Fatal("unexpected synthetic file deletion")
			}
		}
		if !regular(childPath) {
			t.Fatal("active child removed")
		}
	})
}
