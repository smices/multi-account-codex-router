package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func replaceAcceptanceJob(t *testing.T, folder string, batch M, index int, replacement M) M {
	t.Helper()
	jobs := list(batch["jobs"])
	jobs[index] = replacement
	batch["jobs"] = jobs
	if err := writeMap(filepath.Join(folder, "state.json"), batch); err != nil {
		t.Fatal(err)
	}
	return batch
}

func TestClusterIntegrateRealGitConflictAndRetry(t *testing.T) {
	root, folder, batch := acceptanceIntegrationBatch(t, "parallel", "exit 0",
		[]acceptanceFile{{name: "shared.txt", content: "first candidate\n"}},
		[]acceptanceFile{{name: "shared.txt", content: "second candidate\n"}},
	)
	if err := clusterIntegrate(str(batch["id"])); err == nil || !strings.Contains(err.Error(), "冲突") {
		t.Fatalf("git merge conflict was not reported: %v", err)
	}
	if integration := webFleetIntegration(folder); integration["verified"] == true || integration["reason"] != "联合验证存在合并冲突" {
		t.Fatalf("merge conflict reason missing from fleet projection: %#v", integration)
	}
	if _, err := os.Stat(filepath.Join(folder, "integration.json")); !os.IsNotExist(err) {
		t.Fatalf("failed conflict wrote a success receipt: %v", err)
	}
	replacement := acceptanceBuildCandidate(t, root, str(batch["base"]), folder, "0000000000000002", acceptanceFile{name: "separate.txt", content: "retry candidate\n"})
	batch = replaceAcceptanceJob(t, folder, batch, 1, replacement)
	if err := clusterIntegrate(str(batch["id"])); err != nil {
		t.Fatalf("integration could not retry after fixing conflict: %v", err)
	}
	receipt, err := readMap(filepath.Join(folder, "integration.json"))
	if err != nil || !clusterIntegrationReceiptValid(folder, batch, receipt) {
		t.Fatalf("retry did not produce a bound receipt: %#v err=%v", receipt, err)
	}
}

func TestClusterIntegrateSemanticFailureAndRetry(t *testing.T) {
	root, folder, batch := acceptanceIntegrationBatch(t, "parallel", "test ! -e reject.flag",
		[]acceptanceFile{{name: "reject.flag", content: "invalid semantic state\n"}},
		[]acceptanceFile{{name: "other.txt", content: "independent candidate\n"}},
	)
	if err := clusterIntegrate(str(batch["id"])); err == nil || !strings.Contains(err.Error(), "验证失败") {
		t.Fatalf("semantic validation failure was not reported: %v", err)
	}
	if integration := webFleetIntegration(folder); integration["verified"] == true || integration["reason"] != "联合完整验证未通过" {
		t.Fatalf("semantic failure reason missing from fleet projection: %#v", integration)
	}
	if _, err := os.Stat(filepath.Join(folder, "integration.json")); !os.IsNotExist(err) {
		t.Fatalf("failed semantic validation wrote a success receipt: %v", err)
	}
	replacement := acceptanceBuildCandidate(t, root, str(batch["base"]), folder, "0000000000000001", acceptanceFile{name: "safe.txt", content: "valid retry\n"})
	batch = replaceAcceptanceJob(t, folder, batch, 0, replacement)
	if err := clusterIntegrate(str(batch["id"])); err != nil {
		t.Fatalf("integration could not retry after semantic fix: %v", err)
	}
	receipt, err := readMap(filepath.Join(folder, "integration.json"))
	if err != nil || !clusterIntegrationReceiptValid(folder, batch, receipt) {
		t.Fatalf("retry did not produce a bound receipt: %#v err=%v", receipt, err)
	}
}

func TestWebBatchIntegrationBindsBundlesBeforeAndAfterPreview(t *testing.T) {
	_, folder, batch := acceptanceIntegrationBatch(t, "parallel", "exit 0",
		[]acceptanceFile{{name: "one.txt", content: "one\n"}},
		[]acceptanceFile{{name: "two.txt", content: "two\n"}},
	)
	first := obj(list(batch["jobs"])[0])
	artifact := filepath.Join(folder, str(first["job"])+".bundle")
	original, err := os.ReadFile(artifact)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(artifact, append(append([]byte(nil), original...), 'x'), 0600); err != nil {
		t.Fatal(err)
	}
	if _, execute, planErr := webBatchPlan("integrate", "", nil, "", "", str(batch["id"])); planErr == nil || execute != nil {
		t.Fatalf("pre-preview bundle mutation was accepted: execute=%v err=%v", execute != nil, planErr)
	}
	if err = os.WriteFile(artifact, original, 0600); err != nil {
		t.Fatal(err)
	}
	_, execute, err := webBatchPlan("integrate", "", nil, "", "", str(batch["id"]))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(artifact, append(append([]byte(nil), original...), 'y'), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = execute(); err == nil || !strings.Contains(err.Error(), "候选包已变化") {
		t.Fatalf("post-preview bundle mutation error = %v", err)
	}
	if integration := webFleetIntegration(folder); integration["verified"] == true || integration["reason"] != "候选包或审核结果已变化" {
		t.Fatalf("stale bundle reason missing from fleet projection: %#v", integration)
	}
	if _, err = os.Stat(filepath.Join(folder, "integration.json")); !os.IsNotExist(err) {
		t.Fatalf("stale confirmation wrote a success receipt: %v", err)
	}
	if err = os.WriteFile(artifact, original, 0600); err != nil {
		t.Fatal(err)
	}
	_, retry, err := webBatchPlan("integrate", "", nil, "", "", str(batch["id"]))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = retry(); err != nil {
		t.Fatalf("bundle validation did not allow a fresh retry: %v", err)
	}
	if integration := webFleetIntegration(folder); integration["verified"] != true || integration["reason"] != "" {
		t.Fatalf("successful retry retained stale error state: %#v", integration)
	}
}

func TestClusterIntegratePreservesLastSuccessOnStaleBundleFailure(t *testing.T) {
	_, folder, batch := acceptanceIntegrationBatch(t, "parallel", "exit 0",
		[]acceptanceFile{{name: "one.txt", content: "one\n"}},
	)
	if err := clusterIntegrate(str(batch["id"])); err != nil {
		t.Fatal(err)
	}
	receiptPath := filepath.Join(folder, "integration.json")
	before, err := readMap(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	job := obj(list(batch["jobs"])[0])
	artifact := filepath.Join(folder, str(job["job"])+".bundle")
	original, err := os.ReadFile(artifact)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(artifact, append(append([]byte(nil), original...), 'x'), 0600); err != nil {
		t.Fatal(err)
	}
	if err = clusterIntegrate(str(batch["id"])); err == nil {
		t.Fatal("stale bundle unexpectedly integrated")
	}
	after, err := readMap(receiptPath)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("stale failure overwrote last-success receipt: before=%#v after=%#v err=%v", before, after, err)
	}
	if integration := webFleetIntegration(folder); integration["verified"] == true || integration["reason"] != "候选包或审核结果已变化" {
		t.Fatalf("stale failure reason missing from fleet projection: %#v", integration)
	}
}
