package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

type acceptanceFile struct {
	name, content string
}

func acceptanceBuildCandidate(t *testing.T, root, base, folder, jobID string, files ...acceptanceFile) M {
	t.Helper()
	candidate := filepath.Join(t.TempDir(), "candidate")
	cmd := exec.Command("git", "clone", "--quiet", root, candidate)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clone candidate: %v: %s", err, out)
	}
	for _, args := range [][]string{
		{"-C", candidate, "config", "user.name", "Acceptance Test"},
		{"-C", candidate, "config", "user.email", "acceptance-test@example.invalid"},
		{"-C", candidate, "checkout", "-q", "-b", "acceptance-" + jobID, base},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("prepare candidate: %v: %s", err, out)
		}
	}
	for _, file := range files {
		path := filepath.Join(candidate, filepath.FromSlash(file.name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(file.content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"-C", candidate, "add", "--all"},
		{"-C", candidate, "commit", "-qm", "candidate " + jobID},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("commit candidate: %v: %s", err, out)
		}
	}
	sha, err := gitAt(candidate, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := nodeBundle(candidate)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, jobID+".bundle"), bundle, 0600); err != nil {
		t.Fatal(err)
	}
	return M{"job": jobID, "phase": "passed", "sha": sha, "checksum": clusterChecksum(bundle)}
}

func acceptanceIntegrationBatch(t *testing.T, mode, verify string, candidates ...[]acceptanceFile) (string, string, M) {
	t.Helper()
	root, _ := newFlowTestProject(t)
	verifyPath := filepath.Join(root, "scripts", "verify")
	if err := os.MkdirAll(filepath.Dir(verifyPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(verifyPath, []byte("#!/bin/sh\nset -eu\n"+verify+"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "scripts/verify"}, {"commit", "-qm", "add verifier"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("commit verifier: %v: %s", err, out)
		}
	}
	base, err := gitAt(root, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	ident := randomHex(8)
	folder := clusterBatchDir(ident)
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	baseBundle, err := nodeBundle(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "fixture.bundle"), baseBundle, 0600); err != nil {
		t.Fatal(err)
	}
	jobs := make([]any, 0, len(candidates))
	for i, changes := range candidates {
		jobID := fmt.Sprintf("%016x", i+1)
		jobs = append(jobs, acceptanceBuildCandidate(t, root, base, folder, jobID, changes...))
	}
	batch := M{
		"id": ident, "base": base, "mode": mode, "offline": true,
		"web_project_id": webBatchOfflineProjectID, "input": clusterChecksum(baseBundle), "jobs": jobs,
	}
	if err := writeMap(filepath.Join(folder, "state.json"), batch); err != nil {
		t.Fatal(err)
	}
	return root, folder, batch
}
