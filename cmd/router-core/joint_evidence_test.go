package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// These cases run in the portable node suite too. No subprocess, project,
// current login or local scheduler is involved.
func TestWorkflowCriteriaEvidenceJointLeaseIntegrity(t *testing.T) {
	const nonce = "1234567890abcdef"
	for _, entry := range []jointLease{
		{}, {Seen: -1}, {Seen: 100, Owner: "runner"}, {Seen: 100, Nonce: nonce},
		{Seen: 100, Started: true}, {Seen: 100, Owner: "runner", Nonce: nonce},
	} {
		var lease jointLease
		if err := json.Unmarshal([]byte(mustJSON(entry)), &lease); err != nil {
			t.Fatal(err)
		}
		if lease.claim(700, "auto", "runner", nonce) == nil || lease != entry {
			t.Fatal("invalid persisted claim became executable or was modified")
		}
	}
	for _, bad := range []string{"", "1234567890abcde", "1234567890abcdef1", "1234567890abcdeG", "1234567890abcdeF", "1234567890abcde\n"} {
		lease := jointLease{Seen: 100}
		before := lease
		if lease.claim(700, "auto", "runner", bad) == nil || lease != before {
			t.Fatal("invalid nonce mutated claim")
		}
	}
	b := jointBroker{Dev: digest("developer"), Review: digest("reviewer")}
	for _, role := range []string{"develop", "review", "unknown"} {
		before := b
		if b.rememberActor(role, digest("changed")) == nil || b != before {
			t.Fatal("changed role identity accepted")
		}
	}
}

func TestWorkflowCriteriaEvidenceJointReport(t *testing.T) {
	const goal = "API version matches"
	for _, kind := range []string{"valid", "wrong-login", "readonly-change", "wrong-environment", "failed-check", "missing-check", "max-returns"} {
		t.Run(kind, func(t *testing.T) {
			sha, sum, base := strings.Repeat("a", 40), digest("bundle"), strings.Repeat("b", 40)
			b := &jointBroker{Lease: jointLease{Seen: 1, Owner: "runner", Nonce: "1234567890abcdef", Started: true}, Dev: digest("dev"), Review: digest("review"), Actor: digest("final")}
			w := workflow{Base: base, SHA: sha, Checksum: sum, Phase: "final_running", Verified: 1, Broker: b,
				Spec: workflowSpec{Joint: true, Executor: "fleet", Developer: "dev", Reviewer: "peer", FinalPolicy: &jointPolicy{Node: "peer", Account: 7, Mode: "assigned"},
					Plan: &jointPlan{Repos: []jointRepo{{Name: "api"}, {Name: "types", ReadOnly: true}}}, Steps: []workflowStep{{Goal: goal, Criteria: []string{goal}}}},
				Final: &jointFinal{Phase: "final_running", Started: 2, SHA: sha, Checksum: sum, Node: "peer", Account: 7, Round: 1},
				Jobs:  []workflowJob{{SHA: sha, Parent: base, Developer: "dev", Reviewer: "peer", Phase: "passed", Deps: "env-v1:" + digest("env")}}}
			check := M{"status": "passed", "criterion": goal, "sha": sha, "evidence": "compared two files"}
			info := M{"sha": sha, "passed": true, "full": true, "deps": w.Jobs[0].Deps, "jointActor": b.Actor, "jointFiles": M{"api": 1}, "checks": []any{check}}
			switch kind {
			case "wrong-login":
				info["jointActor"] = b.Review
			case "readonly-change":
				info["jointFiles"] = M{"types": 1}
			case "wrong-environment":
				info["deps"] = "env-v1:" + digest("other")
			case "failed-check":
				check["status"] = "failed"
			case "missing-check":
				delete(info, "checks")
			case "max-returns":
				w.Jobs[0].FinalReturns = jointReturnLimit
				w.Final.Round = jointReturnLimit + 1
				info["passed"] = false
			}
			r := &jointReport{Nonce: b.Lease.Nonce, SHA: sha, Sum: sum, Seq: 1, Info: info}
			if e := w.finishBrokerReview(r, "runner"); e != nil {
				t.Fatal(e)
			}
			switch kind {
			case "valid":
				if !w.jointApproved() {
					t.Fatalf("valid evidence rejected: %s", w.Reason)
				}
			case "failed-check", "missing-check":
				if w.Phase != "queued" || w.Final != nil || !w.Jobs[0].Revise || w.Jobs[0].FinalReturns != 1 || w.Broker.Lease.Started || w.Verified != 0 {
					t.Fatal("incomplete evidence failed to return the candidate")
				}
			default:
				if w.Phase != "final_blocked" || w.jointApproved() {
					t.Fatal("invalid evidence released the candidate")
				}
			}
			if err := w.finishBrokerReview(r, "runner"); err == nil {
				t.Fatal("accepted replay")
			}
		})
	}
}
