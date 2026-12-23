package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func wfCheck(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func wfStart(t *testing.T) string {
	t.Helper()
	root, _ := newWebLocalTestProject(t)
	webLocalUnlockTest(t)
	return root
}
func wfSubmit(t *testing.T, spec workflowSpec) *workflow {
	t.Helper()
	_, execute, e := webOperation(webRequest{Action: "workflow-submit", Workflow: spec})
	wfCheck(t, e)
	_, e = execute()
	wfCheck(t, e)
	rows, e := (workflowStore{}).list()
	wfCheck(t, e)
	if len(rows) != 1 {
		t.Fatal("expected exactly one durable workflow")
	}
	return rows[0]
}
func wfDrain(t *testing.T, s workflowStore, w *workflow) *workflow {
	t.Helper()
	for n := 0; w.active() && n < 2*len(w.Jobs)+2; n++ {
		status, e := s.tick()
		wfCheck(t, e)
		if status != "已处理一项" {
			t.Fatalf("stalled: %s (%s)", status, w.Reason)
		}
		w, e = s.read(w.ID)
		wfCheck(t, e)
		if w.Phase == "waiting" {
			t.Fatalf("unexpected wait: %s", w.Reason)
		}
	}
	if w.Phase != "passed" || w.Verified <= 0 || !gitRevision.MatchString(w.SHA) {
		t.Fatalf("not verified: %s %s", w.Phase, w.Reason)
	}
	return w
}
func wfGraph() workflowSpec {
	return workflowSpec{Mode: "custom", Limit: 2, Offline: true, Steps: []workflowStep{{Goal: "A"}, {Goal: "B", Needs: []int{1}}, {Goal: "C", Needs: []int{1}}, {Goal: "D", Needs: []int{2, 3}}}}
}
func TestWorkflowLocalGraphAndRecovery(t *testing.T) {
	root := wfStart(t)
	t.Setenv("GIT_AUTHOR_NAME", "Caller Author")
	t.Setenv("GIT_COMMITTER_NAME", "Caller Committer")
	before, e := gitAt(root, "rev-parse", "HEAD")
	wfCheck(t, e)
	s := workflowStore{}
	w := wfSubmit(t, wfGraph())
	if _, err := os.Stat(filepath.Join(s.folder(w.ID), "state.json")); !os.IsNotExist(err) {
		t.Fatal("plaintext state")
	}
	_, stale, e := workflowControlPlan("workflow-advance", w.ID, 0)
	wfCheck(t, e)
	status, e := workflowAfterLocal("空闲")
	wfCheck(t, e)
	if status != "已处理一项" {
		t.Fatal("workflow not scheduled")
	}
	if _, e = stale(); e == nil {
		t.Fatal("stale plan replay")
	}
	w, e = s.read(w.ID)
	wfCheck(t, e)
	if w.Jobs[0].Phase != "candidate" || w.Jobs[1].Phase != "queued" {
		t.Fatal("dependencies not enforced")
	}
	w = wfDrain(t, s, w)
	if w.Jobs[1].Parent != w.Jobs[0].SHA || w.Jobs[2].Parent != w.Jobs[0].SHA {
		t.Fatal("fork lineage")
	}
	body, e := workflowBundle(s.folder(w.ID), "result", w.Checksum)
	wfCheck(t, e)
	repo := filepath.Join(t.TempDir(), "result")
	wfCheck(t, os.Chmod(filepath.Dir(repo), 0700))
	wfCheck(t, nodeCheckout(repo, body, w.SHA))
	for _, j := range w.Jobs {
		if j.Phase != "passed" || len(j.Attempts) != 2 || j.Attempts[0].Stage != "develop" || j.Attempts[1].Stage != "review" {
			t.Fatal("missing history")
		}
		_, e = nodeGit(repo, "merge-base", "--is-ancestor", j.SHA, w.SHA)
		wfCheck(t, e)
	}
	// Check the actual candidate and join commits, excluding the caller's base.
	log, e := nodeGitText(repo, "log", "--format=%an%x09%cn%x09%P", w.Base+".."+w.SHA)
	wfCheck(t, e)
	candidates, merges := 0, 0
	for _, line := range strings.Split(log, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 3 || fields[0] != "JBotCoder" || fields[1] != "JBotCoder" {
			t.Fatal("expected JBotCoder as both author and committer")
		}
		if len(strings.Fields(fields[2])) > 1 {
			merges++
		} else {
			candidates++
		}
	}
	if candidates != len(w.Jobs) || merges == 0 {
		t.Fatalf("incomplete commit coverage: %d candidates and %d merges", candidates, merges)
	}
	steps, e := filepath.Glob(filepath.Join(repo, "step-*"))
	wfCheck(t, e)
	if len(steps) != 4 {
		t.Fatalf("missing fork outputs: %d", len(steps))
	}
	if _, _, e = workflowControlPlan("workflow-receive", w.ID, 0); e == nil {
		t.Fatal("fixture eligible for import")
	}
	after, e := gitAt(root, "rev-parse", "HEAD")
	wfCheck(t, e)
	if after != before {
		t.Fatal("source checkout changed")
	}
	b, _ := json.Marshal(workflowView(w))
	if bytes.Contains(b, []byte(root)) {
		t.Fatal("local root exposed")
	}
}
func TestWorkflowModes(t *testing.T) {
	for _, mode := range []string{"serial", "parallel", "chain", "audit"} {
		t.Run(mode, func(t *testing.T) {
			wfStart(t)
			steps := []workflowStep{{Goal: "A"}, {Goal: "B"}}
			if mode == "audit" {
				steps = steps[:1]
			}
			s := workflowStore{}
			w := wfSubmit(t, workflowSpec{Offline: true, Limit: 2, Mode: mode, Steps: steps})
			_, e := s.tick()
			wfCheck(t, e)
			w, e = s.read(w.ID)
			wfCheck(t, e)
			if mode == "parallel" && w.Jobs[1].Phase != "candidate" || mode != "parallel" && mode != "audit" && w.Jobs[1].Phase != "queued" {
				t.Fatal("batch concurrency")
			}
			w = wfDrain(t, s, w)
			if mode == "audit" {
				if w.SHA != w.Base || w.Checksum != "" {
					t.Fatal("audit changed content")
				}
				return
			}
			parent := w.Base
			if mode == "chain" {
				parent = w.Jobs[0].SHA
			}
			if w.Jobs[1].Parent != parent {
				t.Fatal("wrong parent")
			}
		})
	}
}
func TestWorkflowRejectsUnsafeOrMalformedGraph(t *testing.T) {
	for _, s := range []workflowSpec{
		{Mode: "custom", Steps: []workflowStep{{Goal: "1", Needs: []int{1}}}},
		{Mode: "custom", Steps: []workflowStep{{Goal: "1"}, {Goal: "2", Needs: []int{1, 1}}}},
		{Mode: "parallel", Steps: []workflowStep{{Goal: "1", Needs: []int{2}}}},
		{Executor: "local", Developer: "foreign", Steps: []workflowStep{{Goal: "1"}}},
		{Executor: "fleet", Developer: "t", Reviewer: "t", Steps: []workflowStep{{Goal: "1"}}},
		{Mode: "audit", Steps: []workflowStep{{Goal: "A"}, {Goal: "B"}}},
		{Executor: "hybrid", Steps: []workflowStep{{Goal: "1"}}},
		{Limit: 5, Steps: []workflowStep{{Goal: "1"}}},
	} {
		if s.normalize() == nil {
			t.Fatal("invalid plan accepted")
		}
	}
}
func wfFakeNodes(t *testing.T) M {
	t.Helper()
	wfCheck(t, os.MkdirAll(nodeWorkspace(), 0700))
	wfCheck(t, writeMap(clusterRegistryPath(), M{"a": "worker@a.invalid", "b": "worker@b.invalid"}))
	wfCheck(t, writeMap(dataPath("cluster", "scheduler.json"), M{"primary": "a"}))
	pair := M{"primary": "a", "secondary": "b", "target": "worker@b.invalid"}
	wfCheck(t, writeMap(fleetDir("pair.json"), pair))
	bin, e := filepath.Abs(os.Args[0])
	wfCheck(t, e)
	dir := t.TempDir()
	fake := []byte("#!/bin/sh\nexec \"$WEB_BATCH_FAKE_TEST_BIN\" -test.run='^TestWebBatchFakePeer$'\n")
	wfCheck(t, os.WriteFile(filepath.Join(dir, "ssh"), fake, 0700))
	wfCheck(t, os.MkdirAll(filepath.Dir(peerBinary()), 0700))
	wfCheck(t, os.WriteFile(peerBinary(), fake, 0700))
	t.Setenv("WEB_BATCH_FAKE_PEER", "1")
	t.Setenv("WEB_BATCH_FAKE_TEST_BIN", bin)
	t.Setenv("PATH", dir+":/usr/bin:/bin:/usr/sbin:/sbin")
	return pair
}
func TestWorkflowFleetAndHybrid(t *testing.T) {
	for _, mode := range []string{"hybrid-develop", "hybrid-review", "fleet"} {
		t.Run(mode, func(t *testing.T) {
			wfStart(t)
			pair := wfFakeNodes(t)
			spec := wfGraph()
			s := workflowStore{}
			if mode == "fleet" {
				spec.Executor = "fleet"
				s.pair = pair
			} else {
				spec.Executor = "hybrid"
				spec.Steps = spec.Steps[:1]
				if mode == "hybrid-develop" {
					spec.Developer = "a"
				} else {
					spec.Reviewer = "b"
				}
			}
			w := wfSubmit(t, spec)
			if mode == "fleet" {
				if status, e := (workflowStore{}).tick(); e != nil || status != "" {
					t.Fatal("controller ran a remote task")
				}
				w0, e := s.read(w.ID)
				wfCheck(t, e)
				if w0.Root != "" || strings.Contains(w0.Spec.Steps[0].Goal, "A") {
					t.Fatal("private project details transmitted")
				}
				w = w0
			}
			w = wfDrain(t, s, w)
			if mode == "fleet" {
				if w.Jobs[1].Developer == w.Jobs[2].Developer || w.Jobs[1].Developer == w.Jobs[1].Reviewer {
					t.Fatal("cross-review or parallelism missing")
				}
				wfCheck(t, workflowRefresh(w.ID))
				v, e := (workflowStore{}).read(w.ID)
				wfCheck(t, e)
				if v.SHA != w.SHA || v.Root == "" || v.Verified == 0 {
					t.Fatal("lost acceptance after reconnect")
				}
			}
		})
	}
}
func TestWorkflowInterruptedLocalPropagates(t *testing.T) {
	wfStart(t)
	w := wfSubmit(t, wfGraph())
	s := workflowStore{}
	_, e := w.stage(s.folder(w.ID), 0, workflowCapacity{occupied: map[string]bool{}})
	wfCheck(t, e)
	wfCheck(t, s.save(w))
	wfCheck(t, s.run(w.ID))
	w, e = s.read(w.ID)
	wfCheck(t, e)
	if w.Phase != "blocked" || w.Jobs[0].Phase != "blocked" || w.Jobs[1].Phase != "skipped" || w.Jobs[0].Attempts[0].Status != "interrupted" {
		t.Fatal("unknown execution replayed")
	}
	_, retry, e := workflowControlPlan("workflow-retry", w.ID, 0)
	wfCheck(t, e)
	_, e = retry()
	wfCheck(t, e)
	current, e := s.read(w.ID)
	wfCheck(t, e)
	if current.Phase != "queued" || current.Jobs[1].Phase != "queued" {
		t.Fatal("retry didn't restore DAG")
	}
}
