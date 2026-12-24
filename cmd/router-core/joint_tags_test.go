package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJointInstructionsMatchSnapshotScope(t *testing.T) {
	plan := &jointPlan{Repos: []jointRepo{{Name: "service"}}}
	w := &workflow{Spec: workflowSpec{Joint: true, Plan: plan, Steps: []workflowStep{{Goal: "check service"}}}}
	goal := jointInstructions(plan) + str(w.finalReq("test")["goal"])
	if strings.Contains(goal, "跨仓") || !strings.Contains(goal, "单仓库") || !strings.Contains(goal, "check service") {
		t.Fatal("single repository review scope does not match the plan")
	}
	plan.Aggregate = true
	plan.Repos = append(plan.Repos, jointRepo{Name: "other", ReadOnly: true})
	goal = jointInstructions(plan) + w.jointFinalGoal()
	if !strings.Contains(goal, "跨仓库接口") || strings.Contains(goal, "other") {
		t.Fatal("aggregate must retain cross-project checks and honor read-only inputs")
	}
}

func TestJointGoRaceProofRequiresExecution(t *testing.T) {
	for _, other := range []string{"# go test -race ./...", "go test ./...", "go test -race ./pkg", "go test -race ./... || true"} {
		if jointGoRaceCommand.MatchString(other) {
			t.Fatalf("unexpected race opt-in %q", other)
		}
	}
	repo := t.TempDir()
	sha := jointSourceFixtureRepo(t, repo, map[string]jointSourceFixtureFile{
		"service/go.mod":         {"module example.test/service\n", 0644},
		"service/scripts/verify": {"#!/bin/sh\nif [ -z \"$ROUTER_NODE_SANDBOX\" ]; then\n CGO_ENABLED=1 go test -race -mod=readonly -count=1 ./...\nfi\n", 0755},
	})
	plan := &jointPlan{Repos: []jointRepo{{Name: "service"}}}
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	goTool := filepath.Join(bin, "go")
	wfCheck(t, os.WriteFile(goTool, []byte("#!/bin/sh\nexit 1\n"), 0755))
	if proof, err := jointVerifyGoRace(repo, sha, plan, nil); err == nil || proof != "" {
		t.Fatal("reported race success without passing the command")
	}
	wfCheck(t, os.WriteFile(goTool, []byte(`#!/bin/sh
test "$*" = 'test -race -mod=readonly -count=1 ./...' && test "$GOPROXY" = off && test "$CGO_ENABLED" = 1 && test -f go.mod
`), 0755))
	proof, err := jointVerifyGoRace(repo, sha, plan, nil)
	wfCheck(t, err)
	if !strings.Contains(proof, sha[:12]) || !strings.Contains(proof, "go test -race") {
		t.Fatal("race result not bound to the candidate")
	}
	plan.Aggregate = true
	if proof, err = jointVerifyGoRace(repo, sha, plan, nil); err != nil || proof != "" {
		t.Fatal("single-module receipt applied to an aggregate")
	}
}

func TestJointTagHandoff(t *testing.T) {
	root := filepath.Join(t.TempDir(), "service")
	original := jointSourceFixtureRepo(t, root, map[string]jointSourceFixtureFile{
		"scripts/verify": {"#!/bin/sh\nexit 0\n", 0755}, "value": {"original", 0644},
	})
	plan, err := discoverJoint(root, nil)
	wfCheck(t, err)
	plan.Tagged = true
	base, src, err := jointSource(root, plan)
	wfCheck(t, err)
	newRepo := func() string { return filepath.Join(t.TempDir(), "private", "isolated") }
	dev := newRepo()
	wfCheck(t, nodeCheckoutTag(dev, src, base, "source", base, ""))
	wfCheck(t, os.WriteFile(filepath.Join(dev, "service", "value"), []byte("updated"), 0644))
	jointDeliveryGit(t, dev, "commit", "-qam", "work")
	tip := jointDeliveryGit(t, dev, "rev-parse", "HEAD")
	untagged, err := nodeBundle(dev)
	wfCheck(t, err)
	if nodeCheckoutTag(newRepo(), untagged, tip, "develop", tip, "") == nil {
		t.Fatal("missing tag accepted")
	}
	wfCheck(t, nodeCheckout(newRepo(), untagged, tip)) // legacy
	wrong, err := createJointTag(dev, "develop", tip, base)
	wfCheck(t, err)
	if _, err = createJointTag(dev, "develop", tip, tip); err == nil {
		t.Fatal("overwrote a tag")
	}
	bad, err := nodeBundle(dev, wrong)
	wfCheck(t, err)
	if nodeCheckoutTag(newRepo(), bad, tip, "develop", tip, "") == nil {
		t.Fatal("mismatched tag accepted")
	}
	jointDeliveryGit(t, dev, "update-ref", "-d", wrong, base)
	b, err := jointCodeBundle(dev, "develop", tip, true)
	wfCheck(t, err)
	reviewer := newRepo()
	wfCheck(t, nodeCheckoutTag(reviewer, b, tip, "develop", tip, ""))
	deps := "env-v1:" + strings.Repeat("d", 64)
	review, err := makeJointReceipt(reviewer, "review", tip, deps)
	wfCheck(t, err)
	integration := newRepo()
	wfCheck(t, nodeCheckoutTag(integration, b, tip, "develop", tip, ""))
	if importJointReceipt(integration, "final", tip, deps, review) == nil {
		t.Fatal("review receipt used as final")
	}
	wfCheck(t, importJointReceipt(integration, "review", tip, deps, review))
	result, err := nodeBundle(integration, jointTag("review", tip))
	wfCheck(t, err)
	if nodeCheckoutTag(newRepo(), result, tip, "review", review.Commit, "env-v1:"+strings.Repeat("e", 64)) == nil {
		t.Fatal("wrong environment accepted")
	}
	final := newRepo()
	wfCheck(t, nodeCheckoutTag(final, result, tip, "review", review.Commit, deps))
	signed, err := makeJointReceipt(final, "final", tip, deps)
	wfCheck(t, err)
	id := "1122334455667788"
	sum := clusterChecksum(result)
	w := &workflow{ID: id, Spec: workflowSpec{Joint: true, Plan: plan}, Base: base, SHA: tip, Checksum: sum, Verified: 1, Phase: "passed",
		Jobs:  []workflowJob{{GitReview: review, Deps: deps, SHA: tip, Phase: "passed", Parent: base}},
		Final: &jointFinal{GitFinal: signed, Phase: "passed", SHA: tip, Checksum: sum, Ended: 2}}
	prefix := "refs/tags/jbot/" + id + "/"
	jointDeliveryGit(t, root, "update-ref", prefix+"review", original)
	if _, err = jointReceive(root, id, base, tip, result, plan, w); err == nil {
		t.Fatal("accepted conflicting tag")
	}
	if _, err = nodeGit(root, "rev-parse", "--verify", "refs/heads/router/workflow-"+id); err == nil {
		t.Fatal("partially published branch")
	}
	jointDeliveryGit(t, root, "update-ref", "-d", prefix+"review", original)
	for i := 0; i < 2; i++ {
		branches, err := jointReceive(root, id, base, tip, result, plan, w)
		wfCheck(t, err)
		for stage, want := range map[string]string{"base": original, "source": base, "develop": tip, "review": review.Commit, "final": signed.Commit, "accepted": branches["service"]} {
			if got := jointDeliveryGit(t, root, "rev-parse", prefix+stage); got != want {
				t.Fatalf("%s tag mismatch", stage)
			}
		}
		if jointDeliveryGit(t, root, "rev-parse", "HEAD") != original {
			t.Fatal("modified checkout")
		}
	}
}
