package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestWorkflowJointPolicyGates(t *testing.T) {
	spec := workflowSpec{Joint: true, Executor: "fleet", Developer: "a", Reviewer: "b"}
	for _, p := range []jointPolicy{
		{Mode: "auto", Node: "a"}, {Mode: "auto", Node: "other"},
		{Mode: "assigned", Node: "b"}, {Mode: "auto", Node: "b", Account: -1},
		{Mode: "other", Node: "b", Account: 3}, {Mode: "auto", Node: "b", Model: "--flag"},
	} {
		if p.validate(spec) == nil {
			t.Fatalf("accepted invalid policy %+v", p)
		}
	}
	p := jointPolicy{Mode: "assigned", Node: "b", Account: 1}
	wfCheck(t, p.validate(spec))
	for _, invalid := range []workflowSpec{{Executor: "fleet", Reviewer: "b"}, {Joint: true, Executor: "local", Reviewer: "b"}, {Joint: true, Executor: "fleet", Reviewer: "b", Offline: true}} {
		if p.validate(invalid) == nil {
			t.Fatal("accepted unapproved mode")
		}
	}
	w := workflow{Spec: spec}
	nodes := []M{{"name": "b", "jointActor": digest("dev")}, {"name": "a", "jointActor": digest("dev")}}
	if w.verifyJointActors(nodes) == nil || nodes[0]["jointActor"] != nil || nodes[1]["jointActor"] != nil {
		t.Fatal("preflight admitted duplicate or exposed identity")
	}
	if w.verifyJointActors(nodes) == nil {
		t.Fatal("missing identity passed preflight")
	}
	nodes[0]["jointActor"], nodes[1]["jointActor"] = digest("review"), digest("dev")
	wfCheck(t, w.verifyJointActors(nodes))
	var b jointBroker
	wfCheck(t, b.rememberActor("develop", digest("one")))
	if b.rememberActor("review", digest("one")) == nil || b.rememberActor("develop", digest("two")) == nil {
		t.Fatal("accepted duplicate or changed developer")
	}
	wfCheck(t, b.rememberActor("review", digest("two")))
	if independentFinal(b.Dev, b.Dev, b.Review) || independentFinal(b.Review, b.Dev, b.Review) || independentFinal(digest("three"), b.Dev, b.Dev) {
		t.Fatal("accepted self-review")
	}
	if _, _, e := nodeHandle(M{"op": "review", "jointScope": randomHex(8), "jointAccount": 3}, nil, false); e == nil || !strings.Contains(e.Error(), "常驻调度器") {
		t.Fatal("ordinary node accepted explicit login")
	}
	if _, _, e := nodeHandle(M{"op": "fleet-workflow-claim"}, nil, true); e == nil {
		t.Fatal("peer acquired controller privilege")
	}
}

func TestWorkflowJointLostReply(t *testing.T) {
	_, s := jointTestProject(t)
	w := wfSubmit(t, workflowSpec{Joint: true, Steps: []workflowStep{{Goal: "sync"}}, FinalPolicy: &jointPolicy{Mode: "auto", Node: "b"}})
	r, e := s.read(w.ID)
	wfCheck(t, e)
	r.SHA, r.Checksum, r.Verified = strings.Repeat("b", 40), digest("bundle"), time.Now().Unix()
	r.Jobs[0] = workflowJob{Phase: "passed", Parent: r.Base, SHA: r.SHA, Developer: "a", Reviewer: "b", Deps: "offline-fixture-v1"}
	r.Broker = &jointBroker{Dev: digest("dev"), Review: digest("review")}
	r.beginBrokerReview()
	wfCheck(t, atomicWrite(s.folder(w.ID)+"/result.bundle", []byte("bundle"), 0600))
	wfCheck(t, s.save(r))
	req := r.brokerFields()
	req["op"], req["nonce"], req["actor"] = "fleet-workflow-claim", randomHex(8), digest("controller")
	// Two in-flight deliveries may race, but only one gets the snapshot.
	claims := make(chan bool, 2)
	for range 2 {
		go func() { _, blob, err := s.brokerRPC(w.ID, req, nil); claims <- err == nil && string(blob) == "bundle" }()
	}
	if <-claims == <-claims {
		t.Fatal("expected exactly one durable claim")
	}
	r, e = s.read(w.ID)
	wfCheck(t, e)
	if r.Phase != "final_running" || !r.Broker.Lease.Started {
		t.Fatal("lost start")
	}
	wfCheck(t, s.runFleetFinal(r))
	if r.Phase != "final_running" {
		t.Fatal("runner took over an in-flight controller")
	}
	out := &jointReport{Nonce: r.Broker.Lease.Nonce, SHA: r.SHA, Sum: r.Checksum, Seq: r.JointSeq, Error: "fixture failed"}
	fake := *out
	fake.SHA = r.Base
	if r.finishBrokerReview(&fake, "controller") == nil || r.finishBrokerReview(out, "runner") == nil {
		t.Fatal("invalid report accepted")
	}
	wfCheck(t, w.attachRemote(r))
	w.Broker.Outbox = out
	local := workflowStore{}
	wfCheck(t, local.save(w))
	wfCheck(t, workflowRefresh(w.ID))
	w, e = local.read(w.ID)
	wfCheck(t, e)
	if w.Broker.Outbox == nil {
		t.Fatal("refresh lost pending delivery")
	}
	// Scheduler committed the decision, but the controller missed its ACK.
	body, e := json.Marshal(out)
	wfCheck(t, e)
	req["op"] = "fleet-workflow-report"
	_, _, e = s.brokerRPC(w.ID, req, body)
	wfCheck(t, e)
	wfCheck(t, local.runJointFinal(w.ID))
	w, e = local.read(w.ID)
	wfCheck(t, e)
	if w.Phase != "final_blocked" || w.Broker.Outbox != nil {
		t.Fatal("commit not reconciled")
	}
	controlTest(t, w.ID, "retry")
	r, e = s.read(w.ID)
	wfCheck(t, e)
	if !r.awaitingFirstJointReview() || r.Broker.Lease.Started {
		t.Fatal("manual retry failed")
	}
	if _, _, e := s.brokerRPC(w.ID, req, body); e == nil {
		t.Fatal("accepted stale result after retry")
	}
	preview, e := s.fleetFinals([]string{w.ID, "cancel"})
	wfCheck(t, e)
	parts := strings.Fields(preview)
	_, e = s.fleetFinals([]string{w.ID, "cancel", "--confirm", parts[len(parts)-1]})
	wfCheck(t, e)
	wfCheck(t, workflowRefresh(w.ID))
	w, e = local.read(w.ID)
	wfCheck(t, e)
	if w.Phase != "cancelled" {
		t.Fatal("phone cancellation not synchronized")
	}
}
