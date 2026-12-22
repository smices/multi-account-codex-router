package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func controlTest(t *testing.T, id, op string) string {
	t.Helper()
	_, run, e := workflowControlPlan("workflow-"+op, id, 0)
	wfCheck(t, e)
	msg, e := run()
	wfCheck(t, e)
	return msg
}
func TestWorkflowPauseResumeCancelDelete(t *testing.T) {
	for _, fleet := range []bool{false, true} {
		label := "local"
		if fleet {
			label = "fleet"
		}
		t.Run(label, func(t *testing.T) {
			wfStart(t)
			s := workflowStore{}
			peer := s
			spec := wfGraph()
			if fleet {
				peer.pair = wfFakeNodes(t)
				spec.Executor = "fleet"
			}
			w := wfSubmit(t, spec)
			if _, _, e := workflowControlPlan("workflow-delete", w.ID, 0); e == nil {
				t.Fatal("active delete allowed")
			}
			controlTest(t, w.ID, "pause")
			if status, e := peer.tick(); e != nil || status != "" {
				t.Fatal("paused workflow progressed")
			}
			cur, e := peer.read(w.ID)
			wfCheck(t, e)
			if cur.Phase != "paused" {
				t.Fatal("not paused")
			}
			controlTest(t, w.ID, "resume")
			controlTest(t, w.ID, "cancel")
			cur, e = peer.read(w.ID)
			wfCheck(t, e)
			if cur.Phase != "cancelled" {
				t.Fatal("not cancelled")
			}
			if _, _, e := workflowControlPlan("workflow-resume", w.ID, 0); e == nil {
				t.Fatal("resumed cancelled")
			}
			wfCheck(t, os.WriteFile(filepath.Join(s.folder(w.ID), "unrelated"), []byte("keep"), 0600))
			controlTest(t, w.ID, "delete")
			for _, store := range []workflowStore{peer, s} {
				if _, e = store.read(w.ID); e == nil || store.usage(w.ID) != 0 || !store.wasDeleted(w.ID, w.identity()) {
					t.Fatal("record or bundle survived delete")
				}
			}
			if !existsEntry(filepath.Join(s.folder(w.ID), "unrelated")) {
				t.Fatal("touched unrelated file")
			}
		})
	}
}
func TestWorkflowActiveQueryAndSafeBoundary(t *testing.T) {
	wfStart(t)
	s := workflowStore{}
	w := wfSubmit(t, wfGraph())
	release, e := s.lock(w.ID)
	wfCheck(t, e)
	defer release()
	w.Phase = "running"
	wfCheck(t, s.save(w))
	wfCheck(t, workflowCommand([]string{"status", w.ID}))
	controlTest(t, w.ID, "pause")
	snap, e := s.read(w.ID)
	wfCheck(t, e)
	if snap.Pending != "pause" || snap.Phase != "running" {
		t.Fatal("lost control request")
	}
	stop, e := s.stopAtBoundary(w)
	wfCheck(t, e)
	if !stop || w.Phase != "paused" || w.Pending != "" {
		t.Fatal("did not pause at boundary")
	}
}
func TestWorkflowUpgradeAndChangedPlan(t *testing.T) {
	wfStart(t)
	s := workflowStore{}
	w := wfSubmit(t, wfGraph())
	wfCheck(t, s.run(w.ID))
	cur, e := s.read(w.ID)
	wfCheck(t, e)
	oldSHA := cur.Jobs[0].SHA
	if oldSHA == "" {
		t.Fatal("fixture missing candidate")
	}
	cur.Release = strings.Repeat("1", 64)
	wfCheck(t, s.save(cur))
	wfCheck(t, s.run(w.ID))
	controlTest(t, w.ID, "upgrade")
	cur, e = s.read(w.ID)
	wfCheck(t, e)
	if cur.Phase != "paused" || cur.Release != clusterRelease() || cur.Jobs[0].SHA != oldSHA {
		t.Fatal("upgrade lost work or ran without approval")
	}
	_, later, e := workflowControlPlan("workflow-resume", cur.ID, 0)
	wfCheck(t, e)
	controlTest(t, w.ID, "cancel")
	if _, e = later(); e == nil {
		t.Fatal("stale preview changed a cancelled workflow")
	}
}
func TestWorkflowCLISubmissionReplay(t *testing.T) {
	wfStart(t)
	path := filepath.Join(t.TempDir(), "plan.json")
	spec := wfGraph()
	wfCheck(t, os.WriteFile(path, []byte(mustJSON(spec)), 0600))
	preview := []string{"submit", path}
	execute := append(preview, "--execute")
	wfCheck(t, workflowCommand(preview))
	wfCheck(t, workflowCommand(execute))
	wfCheck(t, workflowCommand(execute))
	s := workflowStore{}
	rows, e := s.list()
	wfCheck(t, e)
	if len(rows) != 1 {
		t.Fatalf("created %d requests", len(rows))
	}
	spec.Limit = 1
	wfCheck(t, os.WriteFile(path, []byte(mustJSON(spec)), 0600))
	if e = workflowCommand(execute); e == nil {
		t.Fatal("stale preview permitted execution")
	}
	wfCheck(t, workflowCommand(preview))
	wfCheck(t, workflowCommand(execute))
	wfCheck(t, workflowCommand([]string{"submit", path, "--id", "1234567890abcdef", "--execute"}))
	rows, e = s.list()
	wfCheck(t, e)
	if len(rows) != 3 {
		t.Fatal("missing distinct submissions")
	}
	wfCheck(t, workflowCommand([]string{"storage"}))
}
func TestWorkflowPruneBindsClosedRecords(t *testing.T) {
	wfStart(t)
	s := workflowStore{}
	w := wfSubmit(t, wfGraph())
	w.Phase = "cancelled"
	w.Updated = time.Now().AddDate(0, 0, -7).Unix()
	wfCheck(t, vaultWrite(filepath.Join(s.folder(w.ID), "state.json"), M{"workflow": w}))
	wfCheck(t, workflowCommand([]string{"prune", "2"}))
	if e := workflowCommand([]string{"prune", "2", "--confirm", "wrong"}); e == nil {
		t.Fatal("wrong confirmation accepted")
	}
	if s.usage(w.ID) == 0 {
		t.Fatal("removed without matching preview")
	}
	key := digest(w.Root + "\n2\n" + workflowControlDigest(w))
	wfCheck(t, workflowCommand([]string{"prune", "2", "--confirm", key}))
	if s.usage(w.ID) != 0 {
		t.Fatal("retained source bundle")
	}
}

func TestWorkflowDeleteFailureRetainsBundleAndRecord(t *testing.T) {
	wfStart(t)
	s := workflowStore{}
	w := wfSubmit(t, wfGraph())
	controlTest(t, w.ID, "cancel")
	dir := s.folder(w.ID)
	old := s.usage(w.ID)
	if old <= 0 {
		t.Fatal("missing fixture bundle")
	}
	db, e := checkedDB()
	wfCheck(t, e)
	defer db.Close()
	_, e = db.Exec("CREATE TRIGGER deny_workflow_delete BEFORE DELETE ON records BEGIN SELECT RAISE(ABORT, 'simulated failure'); END")
	wfCheck(t, e)
	_, remove, e := workflowControlPlan("workflow-delete", w.ID, 0)
	wfCheck(t, e)
	if _, e = remove(); e == nil {
		t.Fatal("missed database failure")
	}
	if _, e = s.read(w.ID); e != nil || s.usage(w.ID) != old || existsEntry(filepath.Join(dir, ".deleted")) {
		t.Fatal("failed database delete changed workflow")
	}
	_, e = db.Exec("DROP TRIGGER deny_workflow_delete")
	wfCheck(t, e)
	target := filepath.Join(t.TempDir(), "outside")
	wfCheck(t, os.WriteFile(target, []byte("independent"), 0600))
	link := filepath.Join(dir, "step-01.bundle")
	wfCheck(t, os.Symlink(target, link))
	if _, e = remove(); e == nil || s.usage(w.ID) != old {
		t.Fatal("refused link caused partial cleanup")
	}
	wfCheck(t, os.Remove(link))
	controlTest(t, w.ID, "delete")
	if body, e := os.ReadFile(target); e != nil || string(body) != "independent" {
		t.Fatal("unrelated file changed")
	}
}

func TestWorkflowLegacyReverificationRequiresResume(t *testing.T) {
	wfStart(t)
	s := workflowStore{}
	w := wfSubmit(t, wfGraph())
	wfCheck(t, s.run(w.ID))
	cur, e := s.read(w.ID)
	wfCheck(t, e)
	sha := cur.Jobs[0].SHA
	cur.Release = strings.Repeat("8", 64)
	cur.Jobs[0].Deps = "fixture"
	wfCheck(t, s.save(cur))
	controlTest(t, cur.ID, "upgrade")
	preview, run, e := workflowControlPlan("workflow-resume", cur.ID, 0)
	wfCheck(t, e)
	paused, e := s.read(cur.ID)
	wfCheck(t, e)
	if !strings.Contains(preview, "重新运行快速") || paused.Phase != "paused" || !paused.Legacy || paused.Jobs[0].Deps != "fixture" {
		t.Fatal("upgrading or previewing executed project validation")
	}
	_, e = run()
	wfCheck(t, e)
	resumed, e := s.read(cur.ID)
	wfCheck(t, e)
	if resumed.Phase != "queued" || resumed.Legacy || resumed.Jobs[0].SHA != sha || !workflowDependencyFingerprintValid(resumed.Jobs[0].Deps) || len(resumed.Jobs[0].Attempts) != 1 {
		t.Fatal("resume should revalidate without regenerating the candidate")
	}
}

func TestWorkflowRemoteDeleteLostReceipt(t *testing.T) {
	wfStart(t)
	s := workflowStore{}
	remote := workflowStore{pair: wfFakeNodes(t)}
	spec := wfGraph()
	spec.Executor = "fleet"
	w := wfSubmit(t, spec)
	controlTest(t, w.ID, "cancel")
	remoteBefore, e := remote.read(w.ID)
	wfCheck(t, e)
	localBefore, e := s.read(w.ID)
	wfCheck(t, e)
	_, _, e = remote.controlRPC(w.ID, M{"action": "delete", "identity": remoteBefore.identity(), "version": workflowControlDigest(remoteBefore)})
	wfCheck(t, e)
	if _, e = s.read(w.ID); e != nil {
		t.Fatal("client deleted without receipt")
	}
	if _, _, e = remote.controlRPC(w.ID, M{"action": "delete", "identity": strings.Repeat("0", 64), "version": workflowControlDigest(remoteBefore)}); e == nil {
		t.Fatal("wrong identity replayed tombstone")
	}
	controlTest(t, w.ID, "delete")
	if !s.wasDeleted(w.ID, localBefore.identity()) || !remote.wasDeleted(w.ID, remoteBefore.identity()) {
		t.Fatal("lost delete reply was not recoverable")
	}
}

func TestWorkflowUnconfirmedWithdrawAcrossUpgrade(t *testing.T) {
	for _, delivered := range []bool{false, true} {
		name := "never-received"
		if delivered {
			name = "acknowledgement-lost"
		}
		t.Run(name, func(t *testing.T) {
			wfStart(t)
			s := workflowStore{}
			peer := workflowStore{pair: wfFakeNodes(t)}
			original := os.Getenv("PATH")
			unavailable := t.TempDir()
			wfCheck(t, os.WriteFile(filepath.Join(unavailable, "ssh"), []byte("#!/bin/sh\nexit 74\n"), 0700))
			t.Setenv("PATH", unavailable+":"+original)
			spec := wfGraph()
			spec.Executor = "fleet"
			_, submit, e := workflowSubmitPlan(spec)
			wfCheck(t, e)
			if _, e = submit(); e == nil {
				t.Fatal("offline scheduler received workflow")
			}
			rows, e := s.list()
			wfCheck(t, e)
			if len(rows) != 1 || rows[0].Phase != "unconfirmed" {
				t.Fatal("tracking record lost")
			}
			old := rows[0]
			old.Release = strings.Repeat("1", 64)
			wfCheck(t, s.save(old))
			outbox, e := workflowBundle(s.folder(old.ID), "outbox", old.Digest)
			wfCheck(t, e)
			remote := *old
			remote.Root, remote.Binding, remote.Phase, remote.Reason = "", "", "queued", ""
			if delivered {
				wfCheck(t, peer.create(&remote, outbox))
			}
			_, cancel, e := workflowControlPlan("workflow-cancel", old.ID, 0)
			wfCheck(t, e)
			if _, e = cancel(); e == nil || s.usage(old.ID) == 0 {
				t.Fatal("lost unconfirmed work while unreachable")
			}
			t.Setenv("PATH", original)
			controlTest(t, old.ID, "cancel")
			cur, e := s.read(old.ID)
			wfCheck(t, e)
			if s.usage(old.ID) > 0 {
				t.Fatal("retained acknowledged outbox")
			}
			if delivered {
				saved, e := peer.read(old.ID)
				wfCheck(t, e)
				if cur.Phase != "queued" || saved.Phase != "queued" || cur.Withdrawn {
					t.Fatal("blindly cancelled a delivered job")
				}
				controlTest(t, old.ID, "cancel")
			} else {
				if cur.Phase != "cancelled" || !cur.Withdrawn || !peer.wasDeleted(old.ID, old.identity()) {
					t.Fatal("incomplete withdrawal")
				}
				if e = peer.create(&remote, outbox); e == nil {
					t.Fatal("delayed delivery resurrected a cancelled request")
				}
				wfCheck(t, workflowRefresh(old.ID))
			}
			controlTest(t, old.ID, "delete")
		})
	}
}
