package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkflowIndependentBranchSurvivesFailure(t *testing.T) {
	wfStart(t)
	s := workflowStore{}
	spec := wfGraph()
	spec.Steps[1].Needs = nil
	spec.Steps[2].Needs = []int{2}
	spec.Steps[3].Needs = []int{1, 3}
	w := wfSubmit(t, spec)
	w.Jobs[0].Phase = "blocked"
	w.Jobs[0].Reason = "synthetic interruption"
	w.settle(s.folder(w.ID))
	if w.Jobs[2].Phase != "queued" || w.Jobs[3].Phase != "skipped" {
		t.Fatal("failure leaked into an independent branch")
	}
	wfCheck(t, s.save(w))
	for range 4 {
		wfCheck(t, s.run(w.ID))
	}
	w, err := s.read(w.ID)
	wfCheck(t, err)
	if w.Phase != "blocked" || w.Jobs[2].Phase != "passed" || w.Jobs[3].Phase != "skipped" {
		t.Fatal("independent branch did not finish")
	}
	wfCheck(t, w.retry())
	wfCheck(t, s.save(w))
	w = wfDrain(t, s, w)
	if len(w.Jobs[2].Attempts) != 2 {
		t.Fatal("completed step executed twice")
	}
}

func TestWorkflowLostReplyReusesNodeReceipt(t *testing.T) {
	wfStart(t)
	s := workflowStore{pair: wfFakeNodes(t)}
	spec := wfGraph()
	spec.Executor = "fleet"
	spec.Steps = spec.Steps[:1]
	local := wfSubmit(t, spec)
	w, err := s.read(local.ID)
	wfCheck(t, err)
	c, err := s.resources(w)
	wfCheck(t, err)
	c.occupied["a"], c.occupied["b"] = true, true
	wfCheck(t, s.advance(w, c))
	if w.Phase != "waiting" || w.Jobs[0].Developer != "" {
		t.Fatal("busy fleet should not bind or dispatch")
	}
	w.Next = 0
	c.occupied = map[string]bool{}
	u, err := w.stage(s.folder(w.ID), 0, c)
	wfCheck(t, err)
	if u == nil {
		t.Fatal("stage unavailable")
	}
	wfCheck(t, s.save(w))
	s.execute(u)
	wfCheck(t, u.err)
	receipt := fleetDir("receipts", w.Jobs[0].Receipt+"-develop", "result.json")
	first, err := os.Stat(receipt)
	wfCheck(t, err)
	// Lose the controller response and restart with only the running record.
	wfCheck(t, s.run(w.ID))
	w, err = s.read(w.ID)
	wfCheck(t, err)
	after, err := os.Stat(receipt)
	wfCheck(t, err)
	j := w.Jobs[0]
	if !os.SameFile(first, after) || j.Phase != "candidate" || j.SHA != u.info["sha"] || j.Checksum != clusterChecksum(u.body) || len(j.Attempts) != 2 || j.Attempts[0].Status != "interrupted" {
		t.Fatal("lost response resulted in repeated work or an unverified candidate")
	}
	c, err = s.resources(w)
	wfCheck(t, err)
	c.occupied[j.Reviewer] = true
	wfCheck(t, s.advance(w, c))
	if w.Phase != "waiting" || len(w.Jobs[0].Attempts) != 2 {
		t.Fatal("busy reviewer was bypassed")
	}
	w.Next = 0
	wfCheck(t, s.save(w))
	wfDrain(t, s, w)
}

func TestWorkflowLocalIdentityAndReceive(t *testing.T) {
	root := wfStart(t)
	installLocalQueueVerifier(t, root)
	first, second := installSyntheticAccount(t, 1), installSyntheticAccount(t, 2)
	writeTestAccountConfig(t, M{"id": 1, "name": "one", "home": first}, M{"id": 2, "name": "two", "home": second})
	dir := t.TempDir()
	wfCheck(t, os.WriteFile(filepath.Join(dir, "codex"), []byte(`#!/bin/sh
set -eu
case "$*" in
*"workspace-write"*) test "$CODEX_HOME" = "$WF_DEV"; echo fixture > feature.txt;;
*"read-only"*) test "$CODEX_HOME" = "$WF_REVIEW"; test -f feature.txt
while [ "$1" != "-o" ]; do shift; done
echo '{"pass":true,"findings":[]}' > "$2";;
*) exit 19;;
esac
echo '{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":8}}'
`), 0700))
	t.Setenv("WF_DEV", first)
	t.Setenv("WF_REVIEW", second)
	t.Setenv("PATH", dir+":/usr/bin:/bin:/usr/sbin:/sbin")
	w := wfSubmit(t, workflowSpec{Mode: "parallel", Distinct: true, Steps: []workflowStep{{Goal: "add a test feature"}}})
	s := workflowStore{}
	for range 2 {
		c := workflowCapacity{occupied: map[string]bool{}, accounts: []capacity{{id: 1, left: 90}, {id: 2, left: 70}}}
		wfCheck(t, s.advance(w, c))
	}
	j := w.Jobs[0]
	if w.Phase != "passed" || j.Dev != 1 || j.Review != 2 || j.Tokens != 36 {
		t.Fatalf("roles or usage lost %d/%d tokens=%d %s %s", j.Dev, j.Review, j.Tokens, w.Phase, w.Reason)
	}
	_, apply, err := workflowControlPlan("workflow-receive", w.ID, 0)
	wfCheck(t, err)
	_, err = apply()
	wfCheck(t, err)
	checked, err := nodeGitText(root, "rev-parse", "HEAD")
	wfCheck(t, err)
	imported, err := nodeGitText(root, "rev-parse", "refs/heads/router/workflow-"+w.ID)
	wfCheck(t, err)
	if checked != w.Base || imported != w.SHA || existsEntry(filepath.Join(root, "feature.txt")) {
		t.Fatal("receive altered checkout or imported the wrong commit")
	}
	if _, err = apply(); err == nil {
		t.Fatal("outdated receive preview accepted")
	}
}

func TestFleetQueueWithWorkflowsInstalled(t *testing.T) {
	wfStart(t)
	pair := wfFakeNodes(t)
	base, src, err := clusterFixture()
	wfCheck(t, err)
	id := randomHex(8)
	req := M{"base": base, "id": id, "goal": "fixture", "release": clusterRelease(), "offline": true}
	wfCheck(t, enqueueFleet(req, src))
	wfCheck(t, enqueueFleet(req, src))
	req["goal"] = "changed"
	if enqueueFleet(req, src) == nil {
		t.Fatal("id collision accepted")
	}
	jobs, err := fleetJobs()
	wfCheck(t, err)
	if len(jobs) != 1 {
		t.Fatal("duplicate queue entries")
	}
	job := jobs[0]
	nodes := []M{{"name": "a", "online": false}, {"name": "b", "online": true, "workspace": true, "release": clusterRelease()}}
	wfCheck(t, runFleetStep(job, pair, nodes))
	if job["phase"] != "waiting" || job["developer"] != nil {
		t.Fatal("unexpected dispatch with one node unavailable")
	}
	wfCheck(t, fleetPass(pair, job))
	if job["phase"] != "candidate" || job["developer"] == job["auditor"] {
		t.Fatal("no independent candidate", job["phase"])
	}
	jobs, err = fleetJobs()
	wfCheck(t, err)
	wfCheck(t, fleetPass(pair, jobs[0]))
	if jobs[0]["phase"] != "passed" || jobs[0]["sha"] != job["sha"] {
		t.Fatal("queue restart lost candidate")
	}
}

func TestWorkflowResendKeepsOriginalIdentity(t *testing.T) {
	for _, lost := range []bool{false, true} {
		name := "unreachable"
		if lost {
			name = "missing-ack"
		}
		t.Run(name, func(t *testing.T) {
			wfStart(t)
			remote := workflowStore{pair: wfFakeNodes(t)}
			local := workflowStore{}
			orig := os.Getenv("PATH")
			failDir := t.TempDir()
			script := "#!/bin/sh\nexit 74\n"
			if lost {
				script = "#!/bin/sh\n\"$WEB_BATCH_FAKE_TEST_BIN\" -test.run='^TestWebBatchFakePeer$' >/dev/null\nexit 74\n"
			}
			wfCheck(t, os.WriteFile(filepath.Join(failDir, "ssh"), []byte(script), 0700))
			t.Setenv("PATH", failDir+":"+orig)
			spec := workflowSpec{Executor: "fleet", Mode: "chain", Offline: true, Steps: []workflowStep{{Goal: "first"}, {Goal: "second"}}}
			_, send, err := workflowSubmitPlan(spec)
			wfCheck(t, err)
			if _, err = send(); err == nil {
				t.Fatal("unexpected transport success")
			}
			rows, err := local.list()
			wfCheck(t, err)
			if len(rows) != 1 || rows[0].Phase != "unconfirmed" {
				t.Fatal("missing unconfirmed tracking record")
			}
			w := rows[0]
			pending := filepath.Join(local.folder(w.ID), "outbox.bundle")
			if !regular(pending) {
				t.Fatal("missing offline retry data")
			}
			original, err := remote.list()
			wfCheck(t, err)
			if (len(original) == 1) != lost {
				t.Fatal("wrong delivery failure fixture")
			}
			t.Setenv("PATH", orig)
			if lost {
				wfCheck(t, remote.run(w.ID))
			}
			_, retry, err := webOperation(webRequest{Action: "workflow-resend", Target: w.ID})
			wfCheck(t, err)
			_, err = retry()
			wfCheck(t, err)
			rows, err = remote.list()
			wfCheck(t, err)
			got, err := local.read(w.ID)
			wfCheck(t, err)
			if len(rows) != 1 || rows[0].identity() != w.identity() || got.identity() != w.identity() || existsEntry(pending) || got.Phase == "unconfirmed" {
				t.Fatal("retry duplicated or changed the original dispatch")
			}
			if lost && (len(got.Jobs[0].Attempts) != 1 || got.Jobs[0].Phase != "candidate") {
				t.Fatal("duplicate dispatch lost existing progress")
			}
			if _, err = retry(); err == nil {
				t.Fatal("reused stale confirmation")
			}
		})
	}
}

func TestWorkflowRejectedCandidateReturnsToDeveloper(t *testing.T) {
	wfStart(t)
	spec := wfGraph()
	spec.Steps = spec.Steps[:1]
	s := workflowStore{}
	w := wfSubmit(t, spec)
	wfCheck(t, s.run(w.ID))
	w, err := s.read(w.ID)
	wfCheck(t, err)
	old := w.Jobs[0]
	dir := s.folder(w.ID)
	u, err := w.stage(dir, 0, workflowCapacity{occupied: map[string]bool{}})
	wfCheck(t, err)
	u.info = M{"sha": old.SHA, "full": true, "deps": old.Deps, "passed": false, "findings": 2, "details": []any{M{"detail": "Fix the feature"}, M{"detail": "Bearer dummy-value"}}}
	w.finish(dir, u)
	w.settle(dir)
	if w.Phase != "blocked" || !w.Jobs[0].Revise || len(w.Jobs[0].Feedback) != 2 || w.Jobs[0].Feedback[0] != "Fix the feature" || w.Jobs[0].Feedback[1] == "Bearer dummy-value" {
		t.Fatal("rejection or sanitized feedback unavailable")
	}
	wfCheck(t, s.save(w))
	summary, run, err := workflowControlPlan("workflow-retry", w.ID, 0)
	wfCheck(t, err)
	if !strings.Contains(summary, "整改") {
		t.Fatal("undisclosed rework")
	}
	_, err = run()
	wfCheck(t, err)
	w, err = s.read(w.ID)
	wfCheck(t, err)
	w = wfDrain(t, s, w)
	j := w.Jobs[0]
	if j.SHA == old.SHA || j.Parent != old.Parent || j.Revise || len(j.Attempts) != 4 || j.Attempts[2].Stage != "develop" || j.Attempts[3].Stage != "review" {
		t.Fatal("retry did not revise and re-review candidate")
	}
}

func TestFleetIncompleteAttemptNeverAutomaticallyReplays(t *testing.T) {
	wfStart(t)
	wfFakeNodes(t)
	base, src, err := clusterFixture()
	wfCheck(t, err)
	id := randomHex(8)
	pending := fleetDir("receipts", id+"-develop")
	wfCheck(t, writeMap(filepath.Join(pending, "started.json"), M{"job": randomHex(8)}))
	req := M{"op": "develop", "job": id, "release": clusterRelease(), "base": base, "sha": base, "offline": true, "goal": "synthetic"}
	if _, _, err = fleetRecorded(req, src); err == nil || err.Error() != fleetIncomplete || existsEntry(filepath.Join(pending, "result.json")) {
		t.Fatal("abandoned remote attempt was replayed automatically")
	}
}
