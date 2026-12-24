package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func jointTestProject(t *testing.T) (string, workflowStore) {
	t.Helper()
	newWebLocalTestProject(t)
	physical, e := filepath.EvalSymlinks(homeDir())
	wfCheck(t, e)
	t.Setenv("HOME", physical)
	webLocalUnlockTest(t)
	pair := wfFakeNodes(t)
	dir := jointBrowserFixture(t)
	t.Chdir(dir)
	return dir, workflowStore{pair: pair}
}
func jointBrowserFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	wfCheck(t, os.MkdirAll(filepath.Join(dir, "vendor"), 0700))
	for _, n := range []string{"api", "client", "vendor/types"} {
		d := t.TempDir()
		wfCheck(t, os.Symlink(d, filepath.Join(dir, n)))
		wfCheck(t, os.MkdirAll(filepath.Join(d, "scripts"), 0700))
		verify := "#!/bin/sh\nset -eu\ntest -f version\n"
		if n == "client" {
			verify += "cmp version ../api/version\ntest -f ../vendor/types/version\n"
		}
		wfCheck(t, os.WriteFile(filepath.Join(d, "scripts", "verify"), []byte(verify), 0700))
		wfCheck(t, os.WriteFile(filepath.Join(d, "version"), []byte("1\n"), 0600))
		if n == "vendor/types" {
			wfCheck(t, os.MkdirAll(filepath.Join(d, ".agents"), 0700))
			wfCheck(t, os.Symlink(filepath.Join(t.TempDir(), "synthetic-only"), filepath.Join(d, ".agents", "skills")))
		}
		for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"commit", "-qm", "baseline"}} {
			_, e := nodeGit(d, args...)
			wfCheck(t, e)
		}
	}
	return dir
}

func TestWorkflowJointApprovalAndBinding(t *testing.T) {
	dir, _ := jointTestProject(t)
	ui := &workbench{}
	project, err := ui.projectFromDirectory(dir)
	wfCheck(t, err)
	if project["aggregate"] != true || str(project["id"]) == "" {
		t.Fatal("aggregate not selectable")
	}
	spec := workflowSpec{Joint: true, Steps: []workflowStep{{Goal: "synchronize both clients"}}}
	file := filepath.Join(t.TempDir(), "plan")
	if _, _, err = workflowSubmitPlanAs(spec, workflowSubmission{path: file, execute: true}); err == nil {
		t.Fatal("direct execute accepted")
	}
	text, run, err := workflowSubmitPlanAs(spec, workflowSubmission{path: file})
	wfCheck(t, err)
	if !strings.Contains(text, "vendor/types") || strings.Contains(text, dir) || !strings.Contains(text, "终审") || !strings.Contains(text, "只读") {
		t.Fatal("incomplete preview or private path")
	}
	rows, err := (workflowStore{}).list()
	wfCheck(t, err)
	if len(rows) != 0 {
		t.Fatal("preview dispatched a job")
	}
	spec.Steps[0].Goal = "another goal"
	if _, _, err = workflowSubmitPlanAs(spec, workflowSubmission{path: file, execute: true}); err == nil {
		t.Fatal("changed goal accepted")
	}
	wfCheck(t, os.WriteFile(filepath.Join(dir, "api", "version"), []byte("drift"), 0600))
	if _, err = run(); err == nil {
		t.Fatal("checkout changed after approval")
	}
	spec.Plan = &jointPlan{}
	if _, _, err = workflowSubmitPlan(spec); err == nil {
		t.Fatal("untrusted manifest accepted")
	}
}
func TestWorkflowJointThreeRoles(t *testing.T) {
	dir, remote := jointTestProject(t)
	// Never delegate to a real model or inspect real account data.
	bin := strings.Split(os.Getenv("PATH"), ":")[0]
	wfCheck(t, os.WriteFile(filepath.Join(bin, "codex"), []byte(`#!/bin/sh
set -eu
case " $* " in
 *" exec "*) ;;
 *) exit 0 ;;
esac
prompt=$(cat)
case " $* " in
 *" read-only "*)
   tip=$(git rev-parse HEAD | cut -c1-12)
   case "$prompt" in *"开发端 $tip"*"scripts/verify quick"*) ;; *) exit 81;; esac
   case "$prompt" in *"审核端 $tip"*"scripts/verify full"*) ;; *) exit 82;; esac
   while [ "$1" != -o ]; do shift; done
   case "$prompt" in
     *独立终审员*) marker=final;;
     *) marker=review;;
   esac
   if [ ! -f "$HOME/$marker" ]; then
     touch "$HOME/$marker"
     echo '{"pass":false,"findings":[{"severity":"high","detail":"verify both clients"}]}' > "$2"
   else
     echo '{"pass":true,"findings":[]}' > "$2"
   fi
   ;;
 *)
   echo 2 >api/version
   echo 2 >client/version
   echo x >>api/changes
   ;;
esac
`), 0700))
	prev := localWaitResource
	localWaitResource = func() string { return "" }
	t.Cleanup(func() { localWaitResource = prev })
	w := wfSubmit(t, workflowSpec{Joint: true, Steps: []workflowStep{{Goal: "synchronize api and client"}}})
	local := workflowStore{}
	// Synthetic capacities avoid any live quota query. All workflow transport,
	// verification, bundle transfer, receipts and subprocesses are real.
	advance := func() *workflow {
		for i := 0; i < 5; i++ {
			r, e := remote.read(w.ID)
			wfCheck(t, e)
			if r.Phase == "passed" {
				return r
			}
			if !r.active() {
				t.Fatalf("remote phase %s: %s", r.Phase, r.Reason)
			}
			nodes := []M{}
			for _, n := range []string{"a", "b"} {
				nodes = append(nodes, M{"name": n, "online": true, "workspace": true, "account": "ready", "quota": 10})
			}
			wfCheck(t, remote.advance(r, workflowCapacity{nodes: nodes, occupied: map[string]bool{}}))
		}
		t.Fatal("remote did not finish")
		return nil
	}
	first := advance()
	if first.Jobs[0].ReviewReturns != 1 || first.Jobs[0].Developer != "a" || first.Jobs[0].Reviewer != "b" {
		t.Fatal("review rejection was not returned to the original developer")
	}
	wfCheck(t, workflowRefresh(w.ID))
	pending, e := local.read(w.ID)
	wfCheck(t, e)
	if pending.Phase != "final_pending" {
		t.Fatal("not waiting for controller review")
	}
	for _, n := range []int{0, 1} {
		if _, _, e = workflowControlPlan("workflow-receive", w.ID, n); e == nil {
			t.Fatal("bypassed final")
		}
	}
	// A controller update while waiting for resources must not strand the
	// only reviewed candidate or silently bypass local review.
	first.Release = strings.Repeat("a", 64)
	wfCheck(t, remote.save(first))
	pending.Release, pending.Updated = first.Release, first.Updated
	pending.finalStatus("final_pending", "等待内存压力下降")
	wfCheck(t, local.save(pending))
	if workflowView(pending)["upgradePendingFinal"] != true {
		t.Fatal("missing upgrade action")
	}
	for _, change := range []func(*jointFinal){
		func(f *jointFinal) { f.Started = 1 },
		func(f *jointFinal) { f.Returning = true },
		func(f *jointFinal) { f.Checksum = "changed" },
	} {
		bad, final := *pending, *pending.Final
		change(&final)
		bad.Final = &final
		if workflowTransition(&bad, "upgrade") == nil {
			t.Fatal("allowed upgrade with an unconfirmed review, return or candidate")
		}
	}
	// Reject a damaged result even though the source and step are valid.
	result := filepath.Join(remote.folder(w.ID), "result.bundle")
	body, e := os.ReadFile(result)
	wfCheck(t, e)
	wfCheck(t, os.WriteFile(result, []byte("invalid"), 0600))
	_, upgrade, e := workflowControlPlan("workflow-upgrade", w.ID, 0)
	wfCheck(t, e)
	if _, e = upgrade(); e == nil {
		t.Fatal("upgrade ignored invalid joint result")
	}
	wfCheck(t, os.WriteFile(result, body, 0600))
	controlTest(t, w.ID, "upgrade")
	paused, e := local.read(w.ID)
	wfCheck(t, e)
	if paused.Phase != "paused" || paused.Release != clusterRelease() || paused.Jobs[0].SHA != first.SHA || paused.Final != nil || paused.Verified != 0 {
		t.Fatal("upgrade lost reviewed step, retained verification or restarted automatically")
	}
	controlTest(t, w.ID, "resume")
	rechecked := advance()
	if rechecked.SHA != first.SHA || len(rechecked.Jobs[0].Attempts) != len(first.Jobs[0].Attempts) {
		t.Fatal("upgrade changed the candidate or repeated a model call")
	}
	wfCheck(t, workflowRefresh(w.ID))
	pending, e = local.read(w.ID)
	wfCheck(t, e)
	if pending.Phase != "final_pending" || pending.Final == nil || pending.jointApproved() {
		t.Fatal("resumed candidate bypassed controller")
	}
	pending.finalStatus("final_running", "interrupted")
	wfCheck(t, local.save(pending))
	wfCheck(t, local.runJointFinal(w.ID))
	interrupted, e := local.read(w.ID)
	wfCheck(t, e)
	if interrupted.Phase != "final_blocked" {
		t.Fatal("unconfirmed final model call was repeated")
	}
	_, retry, e := workflowControlPlan("workflow-retry", w.ID, 0)
	wfCheck(t, e)
	_, e = retry()
	wfCheck(t, e)
	wfCheck(t, os.MkdirAll(accountHome(1), 0700))
	wfCheck(t, os.MkdirAll(defaultCodexHome(), 0700))
	wfCheck(t, os.WriteFile(filepath.Join(accountHome(1), "auth.json"), []byte("{}"), 0600))
	wfCheck(t, os.Symlink(filepath.Join(accountHome(1), "auth.json"), filepath.Join(defaultCodexHome(), "auth.json")))
	wfCheck(t, writeMap(accountConfigPath(), M{"accounts": []any{M{"id": 1, "name": "test", "home": accountHome(1)}}}))
	wfCheck(t, local.runJointFinal(w.ID))
	r, e := local.read(w.ID)
	wfCheck(t, e)
	if r.Phase != "queued" || !r.Jobs[0].Revise || r.Jobs[0].FinalReturns != 1 {
		t.Fatalf("expected rework: %s %s", r.Phase, r.Reason)
	}
	second := advance()
	if second.SHA == first.SHA {
		t.Fatal("unchanged candidate")
	}
	// Automatic dispatch must stop at warning. A confirmed one-time request
	// is still checked for critical pressure at execution, then consumed.
	localWaitResource = func() string { return memoryWarningWait }
	oldImmediate := jointImmediateWait
	t.Cleanup(func() { jointImmediateWait = oldImmediate })
	jointImmediateWait = func() string { return resourceWaitReason(0.5, 2, true) }
	_, e = local.tick()
	wfCheck(t, e)
	cur, e := local.read(w.ID)
	wfCheck(t, e)
	if !cur.canAdvanceFinal() || cur.Final.Started != 0 {
		t.Fatal("automatic review ignored memory warning")
	}
	controlTest(t, w.ID, "advance")
	jointImmediateWait = func() string { return resourceWaitReason(0.5, 4, true) }
	_, e = local.tick()
	wfCheck(t, e)
	cur, e = local.read(w.ID)
	wfCheck(t, e)
	if cur.Final.Started != 0 || cur.Final.AdvanceUntil != 0 || cur.Phase != "final_pending" || cur.canAdvanceFinal() {
		t.Fatal("critical pressure must stop the review and consume the request")
	}
	jointImmediateWait = func() string { return resourceWaitReason(0.5, 2, true) }
	_, e = local.tick()
	wfCheck(t, e)
	controlTest(t, w.ID, "advance")
	_, e = local.tick()
	wfCheck(t, e)
	wfCheck(t, workflowRefresh(w.ID))
	w, e = local.read(w.ID)
	wfCheck(t, e)
	if !w.jointApproved() || w.Final.Round != 2 {
		t.Fatalf("not approved: %s %s", w.Phase, w.Reason)
	}
	page, e := w.consolePage(0)
	wfCheck(t, e)
	frames, e := openConsolePage(w.ID, w.consoleSecret, page, 0)
	wfCheck(t, e)
	if frames["truncated"] == true || !strings.Contains(mustJSON(frames), `"stage":"final"`) {
		t.Fatal("lost controller timeline")
	}
	_, receive, e := workflowControlPlan("workflow-receive", w.ID, 0)
	wfCheck(t, e)
	_, e = receive()
	wfCheck(t, e)
	w, e = local.read(w.ID)
	wfCheck(t, e)
	if !w.Imported || len(w.Final.Branches) != 2 || w.Final.Files["api"] != 2 || w.Final.Files["client"] != 1 {
		t.Fatal("per-repository results missing")
	}
	for _, n := range []string{"api", "client", "vendor/types"} {
		root := filepath.Join(dir, n)
		value, e := nodeGitText(root, "show", "router/workflow-"+w.ID+":version")
		if n == "vendor/types" {
			if e == nil {
				t.Fatal("wrote vendor")
			}
		} else if e != nil || value != "2" {
			t.Fatal("wrong branch")
		}
		orig, e := nodeGitText(root, "show", "HEAD:version")
		wfCheck(t, e)
		if orig != "1" {
			t.Fatal("modified original branch")
		}
	}
	_, drop, e := workflowControlPlan("workflow-delete", w.ID, 0)
	wfCheck(t, e)
	_, e = drop()
	wfCheck(t, e)
}

func TestWorkflowJointFinalEvidenceGates(t *testing.T) {
	base, sha, sum, env := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 64), "env-v1:"+strings.Repeat("4", 64)
	remote := workflow{Phase: "passed", Base: base, SHA: sha, Checksum: sum, Verified: 1,
		Spec: workflowSpec{Joint: true, Developer: "a", Reviewer: "b", Steps: []workflowStep{{Goal: "update protocol", Criteria: []string{"equal"}}}},
		Jobs: []workflowJob{{Phase: "passed", Parent: base, SHA: sha, Deps: env, Developer: "a", Reviewer: "b"}}}
	w := workflow{Root: "controller"}
	spoof := remote
	spoof.Final = &jointFinal{Phase: "passed", SHA: sha, Checksum: sum, Ended: 1}
	if w.attachRemote(&spoof) == nil {
		t.Fatal("trusted remote terminal decision")
	}
	wfCheck(t, w.attachRemote(&remote))
	if w.Phase != "final_pending" || w.jointApproved() {
		t.Fatal("premature approval")
	}
	info := M{"full": true, "deps": env, "passed": true, "sha": base}
	if w.acceptFinalReport(info) == nil {
		t.Fatal("foreign revision accepted")
	}
	info["sha"], info["deps"] = sha, "env-v1:"+strings.Repeat("5", 64)
	if w.acceptFinalReport(info) == nil {
		t.Fatal("drift accepted")
	}
	info["deps"] = env
	wfCheck(t, w.acceptFinalReport(info))
	if w.jointApproved() || !w.Final.Returning {
		t.Fatal("missing criterion accepted")
	}
	w.Jobs[0].FinalReturns = jointReturnLimit
	if w.acceptFinalReport(info) == nil {
		t.Fatal("unbounded remediation")
	}
	w.Jobs[0].FinalReturns = 0
	w.Final.Returning = false
	w.Final.Ended = 2
	info["checks"] = []workflowCheck{{Criterion: "equal", Status: "passed", Evidence: "version matched", SHA: sha}}
	wfCheck(t, w.acceptFinalReport(info))
	if !w.jointApproved() {
		t.Fatal("verified report not accepted")
	}
	w.Checksum = digest("changed")
	if w.jointApproved() {
		t.Fatal("approval survived change")
	}
}

func pendingJointFixture(t *testing.T) *workflow {
	t.Helper()
	w := wfSubmit(t, workflowSpec{Joint: true, Steps: []workflowStep{{Goal: "test pending controller review"}}})
	j := &w.Jobs[0]
	w.SHA, w.Checksum, w.Verified = strings.Repeat("c", 40), strings.Repeat("d", 64), time.Now().Unix()
	j.Developer, j.Reviewer, j.Phase, j.Parent, j.SHA = w.Spec.Developer, w.Spec.Reviewer, "passed", w.Base, w.SHA
	w.Final = &jointFinal{SHA: w.SHA, Checksum: w.Checksum, Round: 1}
	w.finalStatus("final_pending", memoryWarningWait)
	wfCheck(t, (workflowStore{}).save(w))
	return w
}

func TestWorkflowJointManualApproval(t *testing.T) {
	jointTestProject(t)
	w := pendingJointFixture(t)
	old := jointImmediateWait
	t.Cleanup(func() { jointImmediateWait = old })
	jointImmediateWait = func() string { return resourceWaitReason(1.8, 2, true) }
	summary, run, e := workflowControlPlan("workflow-advance", w.ID, 0)
	wfCheck(t, e)
	if !strings.Contains(summary, w.SHA[:12]) || !strings.Contains(summary, "内存压力严重") || workflowView(w)["canAdvanceFinal"] != true {
		t.Fatal("incomplete one-time review preview")
	}
	if _, e = run(); e == nil {
		t.Fatal("high CPU accepted")
	}
	jointImmediateWait = func() string { return "" }
	if _, _, e = workflowControlPlan("workflow-advance", w.ID, 1); e == nil {
		t.Fatal("step advance allowed")
	}
	_, run, e = workflowControlPlan("workflow-advance", w.ID, 0)
	wfCheck(t, e)
	s := workflowStore{}
	cur, e := s.read(w.ID)
	wfCheck(t, e)
	if cur.Final.AdvanceUntil != 0 {
		t.Fatal("preview granted permission")
	}
	controlTest(t, w.ID, "advance")
	if _, e = run(); e == nil {
		t.Fatal("replayed prior confirmation")
	}
	if _, _, e = workflowControlPlan("workflow-advance", w.ID, 0); e == nil {
		t.Fatal("issued duplicate grant")
	}
	cur, e = s.read(w.ID)
	wfCheck(t, e)
	if cur.Final.AdvanceUntil <= 0 || cur.takeFinalAdvance(cur.Final.AdvanceUntil) {
		t.Fatal("expired grant accepted")
	}
	cur.Final.AdvanceUntil = time.Now().Unix() + 10
	cur.Final.SHA = strings.Repeat("d", 40)
	if cur.takeFinalAdvance(time.Now().Unix()) {
		t.Fatal("grant usable with another candidate")
	}
}

func TestJointReviewResourceGate(t *testing.T) {
	for _, tc := range []struct {
		load            float64
		pressure        int
		manual, allowed bool
	}{
		{0.5, 1, false, true}, {0.5, 1, true, true}, {0.5, 2, false, false}, {0.5, 2, true, true},
		{0.5, 4, false, false}, {0.5, 4, true, false}, {1.51, 2, true, false}, {0.5, 0, true, false}, {0.5, 3, true, false},
	} {
		if (resourceWaitReason(tc.load, tc.pressure, tc.manual) == "") != tc.allowed {
			t.Fatalf("wrong admission: %+v", tc)
		}
	}
}
