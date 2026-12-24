package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkflowCriteriaEvidenceJointQuick(t *testing.T) {
	sha := strings.Repeat("a", 40)
	w := workflow{
		Spec: workflowSpec{Joint: true, Steps: []workflowStep{{Goal: "check the change"}}},
		Jobs: []workflowJob{{SHA: sha, Checksum: strings.Repeat("b", 64), Deps: "env-v1:" + strings.Repeat("c", 64)}},
	}
	goal := w.Spec.Steps[0].Goal
	if !strings.Contains(w.jointReviewGoal(sha), "开发端 "+sha[:12]) || w.jointReviewGoal(strings.Repeat("d", 40)) != goal {
		t.Fatal("quick receipt was not bound to the candidate")
	}
	w.Jobs[0].Deps = ""
	if w.jointReviewGoal(sha) != goal {
		t.Fatal("missing dependency proof was accepted")
	}
}

func TestWorkflowCriteriaEvidenceRetryUnfinishedJointReview(t *testing.T) {
	sha := strings.Repeat("a", 40)
	deps := "env-v1:" + digest("env")
	for _, status := range []string{"passed", "failed", "unverified"} {
		t.Run(status, func(t *testing.T) {
			w := workflow{Phase: "running",
				Spec: workflowSpec{Joint: true, Steps: []workflowStep{{Goal: "review", Criteria: []string{"first", "second"}}}},
				Jobs: []workflowJob{{SHA: sha, Phase: "running", Deps: deps, Receipt: "old", ReviewReturns: jointReturnLimit,
					Attempts: []workflowEvent{{Stage: "review", Status: "running"}}}}}
			j := &w.Jobs[0]
			checks := []workflowCheck{
				{Criterion: "first", Status: status, SHA: sha, Evidence: "first check"},
				{Criterion: "second", Status: "unverified", SHA: sha, Evidence: "missing evidence"},
			}
			w.finish(t.TempDir(), &workflowUnit{op: "review", info: M{"sha": sha, "full": true, "deps": deps, "passed": false, "checks": checks}})
			if j.Phase != "blocked" || j.Revise != (status == "failed") || j.Receipt != "" {
				t.Fatalf("unexpected decision %s revise=%v", j.Phase, j.Revise)
			}
			w.Phase, j.Revise = "blocked", true // an existing rejection saved by the previous release
			wfCheck(t, w.retry())
			if j.SHA != sha || (status == "failed" && (!j.Revise || j.Phase != "queued")) ||
				(status != "failed" && (j.Revise || j.Phase != "candidate")) {
				t.Fatal("retry selected the wrong stage")
			}
			j.Attempts[0].Status = "passed"
			if j.incompleteReview() {
				t.Fatal("misclassified a later final return")
			}
		})
	}
}

func TestWorkflowCriteriaEvidenceIsExplicitAndSHAForBound(t *testing.T) {
	sha := "0123456789012345678901234567890123456789"
	criteria := []string{"The result bundle exists", "The full verifier passes"}
	report := M{"pass": true, "findings": []any{}, "checks": []any{
		M{"criterion": criteria[0], "status": "passed", "evidence": "The generated bundle contains the expected commit."},
	}}
	passed, _, checks, err := nodeWorkflowReview(report, criteria, sha, true)
	wfCheck(t, err)
	if passed || len(checks) != 2 || checks[0].Status != "passed" || checks[0].SHA != sha || checks[1].Status != "unverified" {
		t.Fatalf("missing evidence was accepted: passed=%v checks=%#v", passed, checks)
	}
	if checks[0].Evidence == "" || checks[1].Evidence == "" {
		t.Fatal("criterion evidence status was not explained")
	}

	report["checks"] = []any{
		M{"criterion": criteria[0], "status": "passed", "evidence": "Bearer abcdefghijklmnopqrstuvwxyz0123456789"},
		M{"criterion": criteria[0], "status": "passed", "evidence": "duplicate"},
		M{"criterion": criteria[1], "status": "passed", "evidence": "The verifier completed successfully."},
	}
	passed, _, checks, err = nodeWorkflowReview(report, criteria, sha, true)
	wfCheck(t, err)
	if passed || checks[0].Status != "unverified" || checks[1].Status != "passed" || checks[0].Evidence == "duplicate" {
		t.Fatalf("duplicate or sensitive evidence was accepted: %#v", checks)
	}
	if checks[1].SHA != sha || checks[1].Evidence == "" {
		t.Fatal("verification evidence was not bound to the candidate")
	}
	report["checks"] = []any{
		M{"criterion": criteria[0], "status": "passed", "evidence": "Bearer abcdefghijklmnopqrstuvwxyz0123456789"},
		M{"criterion": criteria[1], "status": "passed", "evidence": "The verifier completed successfully."},
	}
	passed, _, checks, err = nodeWorkflowReview(report, criteria, sha, true)
	wfCheck(t, err)
	if passed || checks[0].Status != "unverified" || checks[0].Evidence == "Bearer abcdefghijklmnopqrstuvwxyz0123456789" {
		t.Fatal("redacted evidence was accepted as verified")
	}
}

func TestWorkflowEnvironmentFingerprintIncludesSetupLocksAndTools(t *testing.T) {
	repo := t.TempDir()
	bin := t.TempDir()
	wfCheck(t, os.MkdirAll(filepath.Join(repo, "scripts"), 0700))
	wfCheck(t, os.WriteFile(filepath.Join(repo, "scripts", "agent-setup"), []byte("setup one\n"), 0600))
	wfCheck(t, os.WriteFile(filepath.Join(repo, "package-lock.json"), []byte("lock one\n"), 0600))
	for name, output := range map[string]string{"node": "node-v1", "npm": "npm-v1"} {
		path := filepath.Join(bin, name)
		wfCheck(t, os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s\\n' '"+output+"'\n"), 0700))
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	first, err := nodeEnvironmentFingerprint(repo, false, "npm")
	wfCheck(t, err)
	if !workflowDependencyFingerprintValid(first) || workflowDependencyFingerprintValid("npm") {
		t.Fatalf("invalid dependency proof format: %q", first)
	}
	wfCheck(t, os.WriteFile(filepath.Join(repo, "package-lock.json"), []byte("lock two\n"), 0600))
	lockChanged, err := nodeEnvironmentFingerprint(repo, false, "npm")
	wfCheck(t, err)
	if first == lockChanged {
		t.Fatal("lockfile change was omitted from dependency fingerprint")
	}
	wfCheck(t, os.WriteFile(filepath.Join(repo, "scripts", "agent-setup"), []byte("setup two\n"), 0600))
	setupChanged, err := nodeEnvironmentFingerprint(repo, false, "npm")
	wfCheck(t, err)
	if lockChanged == setupChanged {
		t.Fatal("setup script change was omitted from dependency fingerprint")
	}
	wfCheck(t, os.WriteFile(filepath.Join(bin, "node"), []byte("#!/bin/sh\nprintf '%s\\n' 'node-v2'\n"), 0700))
	toolChanged, err := nodeEnvironmentFingerprint(repo, false, "npm")
	wfCheck(t, err)
	if setupChanged == toolChanged {
		t.Fatal("toolchain version change was omitted from dependency fingerprint")
	}
	offlineA, err := nodeEnvironmentFingerprint(repo, true, "fixture")
	wfCheck(t, err)
	wfCheck(t, os.WriteFile(filepath.Join(repo, "package-lock.json"), []byte("lock three\n"), 0600))
	offlineB, err := nodeEnvironmentFingerprint(repo, true, "fixture")
	wfCheck(t, err)
	if offlineA != "offline-fixture-v1" || offlineA != offlineB {
		t.Fatal("offline environment fingerprint leaked host dependency state")
	}
}

func TestWorkflowEnvironmentFingerprintIncludesWorkbenchAndAlternativeLocks(t *testing.T) {
	repo := t.TempDir()
	bin := t.TempDir()
	wfCheck(t, os.MkdirAll(filepath.Join(repo, "workbench-ui"), 0700))
	wfCheck(t, os.MkdirAll(filepath.Join(repo, "frontend"), 0700))
	for path, content := range map[string]string{
		"workbench-ui/package.json":      "{\"name\":\"workbench-ui\"}\n",
		"workbench-ui/package-lock.json": "npm lock one\n",
		"workbench-ui/pnpm-lock.yaml":    "pnpm workbench lock\n",
		"workbench-ui/yarn.lock":         "yarn workbench lock\n",
		"frontend/pnpm-lock.yaml":        "pnpm lock one\n",
		"frontend/yarn.lock":             "yarn lock one\n",
	} {
		full := filepath.Join(repo, filepath.FromSlash(path))
		wfCheck(t, os.WriteFile(full, []byte(content), 0600))
	}
	for name, output := range map[string]string{"node": "node-v1", "npm": "npm-v1", "pnpm": "pnpm-v1", "yarn": "yarn-v1", "git": "git-v1"} {
		path := filepath.Join(bin, name)
		wfCheck(t, os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s\\n' '"+output+"'\n"), 0700))
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	first, err := nodeEnvironmentFingerprint(repo, false, "npm")
	wfCheck(t, err)
	wfCheck(t, os.WriteFile(filepath.Join(repo, "workbench-ui", "package.json"), []byte("{\"name\":\"workbench-ui\",\"version\":\"2\"}\n"), 0600))
	manifestChanged, err := nodeEnvironmentFingerprint(repo, false, "npm")
	wfCheck(t, err)
	if first == manifestChanged {
		t.Fatal("workbench frontend manifest was omitted from the fingerprint")
	}
	wfCheck(t, os.WriteFile(filepath.Join(repo, "workbench-ui", "package-lock.json"), []byte("npm lock two\n"), 0600))
	lockChanged, err := nodeEnvironmentFingerprint(repo, false, "npm")
	wfCheck(t, err)
	if manifestChanged == lockChanged {
		t.Fatal("workbench frontend lockfile was omitted from the fingerprint")
	}
	wfCheck(t, os.WriteFile(filepath.Join(bin, "pnpm"), []byte("#!/bin/sh\nprintf '%s\\n' 'pnpm-v2'\n"), 0700))
	toolChanged, err := nodeEnvironmentFingerprint(repo, false, "npm")
	wfCheck(t, err)
	if lockChanged == toolChanged {
		t.Fatal("alternative lockfile tool version was omitted from the fingerprint")
	}
}

func TestNodeProtectsDependencyInputsFromCandidates(t *testing.T) {
	repo := wfStart(t)
	paths := []string{
		"scripts/agent-setup", "package.json", "package-lock.json", "frontend/package.json", "frontend/package-lock.json",
		"workbench-ui/package.json", "workbench-ui/package-lock.json", "workbench-ui/pnpm-lock.yaml", "workbench-ui/yarn.lock",
		"frontend/pnpm-lock.yaml", "frontend/yarn.lock",
		"uv.lock", "pyproject.toml", "go.mod", "go.sum", "Cargo.toml", "Cargo.lock",
	}
	for _, name := range paths {
		path := filepath.Join(repo, filepath.FromSlash(name))
		wfCheck(t, os.MkdirAll(filepath.Dir(path), 0700))
		wfCheck(t, os.WriteFile(path, []byte("baseline\n"), 0600))
	}
	_, err := nodeGit(repo, "add", "-A")
	wfCheck(t, err)
	_, err = nodeGit(repo, "commit", "-m", "dependency baseline")
	wfCheck(t, err)
	for _, name := range paths {
		wfCheck(t, os.WriteFile(filepath.Join(repo, filepath.FromSlash(name)), []byte("changed\n"), 0600))
	}
	changed, err := nodeProtectedChanged(repo, "HEAD")
	wfCheck(t, err)
	if !changed {
		t.Fatal("candidate dependency or setup changes were not protected")
	}
}

func TestWorkflowReviewFindingsPersistForPassedAndRejectedAttempts(t *testing.T) {
	wfStart(t)
	s := workflowStore{}
	w := wfSubmit(t, workflowSpec{Mode: "parallel", Offline: true, Steps: []workflowStep{{Goal: "check output", Criteria: []string{"the output is ready"}}}})
	wfCheck(t, s.run(w.ID))
	w, err := s.read(w.ID)
	wfCheck(t, err)
	if w.Jobs[0].Phase != "candidate" {
		t.Fatalf("candidate not prepared: %s", w.Jobs[0].Phase)
	}
	criteria := w.Spec.Steps[0].Criteria
	checks := []workflowCheck{{Criterion: criteria[0], SHA: w.Jobs[0].SHA, Status: "passed", Evidence: "完整验证已通过；离线演练 fixture.txt 为 ready"}}
	u, err := w.stage(s.folder(w.ID), 0, workflowCapacity{occupied: map[string]bool{}})
	wfCheck(t, err)
	u.info = M{"sha": w.Jobs[0].SHA, "full": true, "deps": w.Jobs[0].Deps, "passed": true, "findings": 1,
		"details": []any{M{"severity": "low", "detail": "No additional issue; reviewer checked the candidate."}}, "checks": checks}
	w.finish(s.folder(w.ID), u)
	if w.Jobs[0].Phase != "passed" || len(w.Jobs[0].Findings) != 1 || w.Jobs[0].Findings[0].Severity != "low" || w.Jobs[0].Feedback[0] == "" || w.Jobs[0].Checks[0].SHA != w.Jobs[0].SHA {
		t.Fatal("passed review evidence was not retained")
	}
	wfCheck(t, s.save(w))
	w, err = s.read(w.ID)
	wfCheck(t, err)
	w.Jobs[0].Phase = "candidate"
	u, err = w.stage(s.folder(w.ID), 0, workflowCapacity{occupied: map[string]bool{}})
	wfCheck(t, err)
	u.info = M{"sha": w.Jobs[0].SHA, "full": true, "deps": w.Jobs[0].Deps, "passed": false, "findings": 1,
		"details": []any{M{"severity": "high", "detail": "The requested output is missing."}},
		"checks":  []workflowCheck{{Criterion: criteria[0], SHA: w.Jobs[0].SHA, Status: "failed", Evidence: "完整验证已通过；the output was not found"}}}
	w.finish(s.folder(w.ID), u)
	if w.Jobs[0].Phase != "blocked" || !w.Jobs[0].Revise || w.Jobs[0].Findings[0].Severity != "high" || w.Jobs[0].Feedback[0] != "The requested output is missing." || w.Jobs[0].Attempts[len(w.Jobs[0].Attempts)-1].Review[0].Severity != "high" {
		t.Fatal("rejected review evidence was not retained")
	}
	wfCheck(t, s.save(w))
	w, err = s.read(w.ID)
	wfCheck(t, err)
	if len(w.Jobs[0].Attempts) != 3 || w.Jobs[0].Attempts[1].Review[0].Severity != "low" || w.Jobs[0].Attempts[2].Review[0].Severity != "high" {
		t.Fatal("per-attempt review history was lost")
	}
	oldSHA := w.Jobs[0].SHA
	w.Jobs[0].Phase = "queued"
	u, err = w.stage(s.folder(w.ID), 0, workflowCapacity{occupied: map[string]bool{}})
	wfCheck(t, err)
	if u.op != "develop" || !strings.Contains(str(u.req["goal"]), "The requested output is missing.") || !strings.Contains(str(u.req["goal"]), criteria[0]) {
		t.Fatal("revision did not receive sanitized review and criterion feedback")
	}
	newSHA := strings.Repeat("c", 40)
	u.info, u.body = M{"sha": newSHA, "quick": true, "deps": w.Jobs[0].Deps}, []byte("revision bundle")
	w.finish(s.folder(w.ID), u)
	if w.Jobs[0].SHA != newSHA || w.Jobs[0].SHA == oldSHA || w.Jobs[0].Checks != nil || w.Jobs[0].Findings != nil || w.Jobs[0].Feedback != nil || len(w.Jobs[0].Attempts) != 4 {
		t.Fatal("new SHA retained stale current review evidence or lost attempt history")
	}
	if w.Jobs[0].Attempts[2].Review[0].Severity != "high" {
		t.Fatal("candidate replacement erased historical review evidence")
	}
	wfCheck(t, s.save(w))
	w, err = s.read(w.ID)
	wfCheck(t, err)
	if w.Jobs[0].Checks != nil || w.Jobs[0].Findings != nil || w.Jobs[0].Feedback != nil || w.Jobs[0].Attempts[2].Review[0].Severity != "high" {
		t.Fatal("candidate replacement persistence confused current and historical evidence")
	}
}

func TestWorkflowCriteriaRejectionFeedbackWithoutFindings(t *testing.T) {
	wfStart(t)
	s := workflowStore{}
	w := wfSubmit(t, workflowSpec{Mode: "parallel", Offline: true, Steps: []workflowStep{{Goal: "check output", Criteria: []string{"the output is ready"}}}})
	wfCheck(t, s.run(w.ID))
	w, err := s.read(w.ID)
	wfCheck(t, err)
	u, err := w.stage(s.folder(w.ID), 0, workflowCapacity{occupied: map[string]bool{}})
	wfCheck(t, err)
	criteria := w.Spec.Steps[0].Criteria
	secret := "Bearer abcdefghijklmnopqrstuvwxyz0123456789"
	u.info = M{"sha": w.Jobs[0].SHA, "full": true, "deps": w.Jobs[0].Deps, "passed": false, "findings": 0,
		"details": []any{}, "checks": []workflowCheck{{Criterion: criteria[0], SHA: w.Jobs[0].SHA, Status: "failed", Evidence: secret}}}
	w.finish(s.folder(w.ID), u)
	if len(w.Jobs[0].Feedback) != 1 || !strings.Contains(w.Jobs[0].Feedback[0], criteria[0]) || !strings.Contains(w.Jobs[0].Feedback[0], "原因") || strings.Contains(w.Jobs[0].Feedback[0], secret) {
		t.Fatalf("criterion rejection feedback was missing or unsafe: %#v", w.Jobs[0].Feedback)
	}
	if len(w.Jobs[0].Attempts[len(w.Jobs[0].Attempts)-1].Review) != 0 {
		t.Fatal("empty finding report unexpectedly added review findings")
	}
	long := workflowFeedback(nil, []workflowCheck{{Criterion: "criterion", Status: "failed", Evidence: strings.Repeat("explanation ", 100)}})
	if len(long) != 1 || len(long[0]) > 243 {
		t.Fatalf("criterion feedback was not truncated: length=%d", len(long[0]))
	}
}

func TestWorkflowRecoveryKeepsCompletedParallelStage(t *testing.T) {
	wfStart(t)
	s := workflowStore{}
	w := wfSubmit(t, workflowSpec{Mode: "parallel", Limit: 2, Offline: true, Steps: []workflowStep{{Goal: "first"}, {Goal: "second"}}})
	c := workflowCapacity{occupied: map[string]bool{}}
	first, err := w.stage(s.folder(w.ID), 0, c)
	wfCheck(t, err)
	second, err := w.stage(s.folder(w.ID), 1, c)
	wfCheck(t, err)
	if first == nil || second == nil {
		t.Fatal("parallel stages unavailable")
	}
	w.Phase = "running"
	wfCheck(t, s.save(w))
	s.execute(first)
	w.finish(s.folder(w.ID), first)
	wfCheck(t, s.save(w))
	w, err = s.read(w.ID)
	wfCheck(t, err)
	if w.Jobs[0].Phase != "candidate" || w.Jobs[1].Phase != "running" || w.Jobs[0].Attempts[0].Status != "passed" {
		t.Fatal("completed parallel result was not durably isolated")
	}
	wfCheck(t, s.run(w.ID))
	w, err = s.read(w.ID)
	wfCheck(t, err)
	if w.Jobs[0].Phase != "passed" || len(w.Jobs[0].Attempts) != 2 || w.Jobs[0].Attempts[0].Stage != "develop" || w.Jobs[0].Attempts[1].Stage != "review" {
		t.Fatal("recovery repeated or lost the completed stage")
	}
	if w.Jobs[1].Phase != "blocked" || len(w.Jobs[1].Attempts) != 1 || w.Jobs[1].Attempts[0].Status != "interrupted" {
		t.Fatal("uncertain concurrent stage was replayed")
	}
}

func TestWorkflowLegacyRecheckBindsOnlyAfterAllCandidatesPass(t *testing.T) {
	wfStart(t)
	s := workflowStore{}
	w := wfSubmit(t, workflowSpec{Mode: "parallel", Limit: 2, Offline: true, Steps: []workflowStep{{Goal: "first"}, {Goal: "second"}}})
	wfCheck(t, s.run(w.ID))
	w, err := s.read(w.ID)
	wfCheck(t, err)
	if w.Jobs[0].Phase != "candidate" || w.Jobs[1].Phase != "candidate" {
		t.Fatal("legacy recheck fixture did not create candidates")
	}
	originalParents := []string{w.Jobs[0].Parent, w.Jobs[1].Parent}
	for i := range w.Jobs {
		w.Jobs[i].Deps = "fixture"
	}
	w.Jobs[1].Parent = "0123456789012345678901234567890123456789"
	if err = w.recheckLegacy(s.folder(w.ID)); err == nil {
		t.Fatal("inconsistent candidate parent was accepted")
	}
	if w.Jobs[0].Deps != "fixture" || w.Jobs[1].Deps != "fixture" {
		t.Fatal("partial legacy recheck updated a job before the whole batch passed")
	}
	w.Jobs[1].Parent = originalParents[1]
	wfCheck(t, w.recheckLegacy(s.folder(w.ID)))
	if w.Jobs[0].Deps != "offline-fixture-v1" || w.Jobs[1].Deps != "offline-fixture-v1" || w.Jobs[0].Phase != "candidate" || w.Jobs[1].Phase != "candidate" {
		t.Fatal("successful offline recheck did not bind both candidate fingerprints")
	}
}
