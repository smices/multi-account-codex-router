package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

func probeJointAccount(req M) M {
	scope := str(req["finalProbe"])
	id, ok := webProgressInteger(req["account"])
	if !ok || !fleetID.MatchString(scope) {
		return M{"available": false}
	}
	base, err := jointIdentity(defaultCodexHome(), scope)
	if err != nil {
		return M{"available": false}
	}
	if req["identityOnly"] == true {
		return M{"defaultTag": base, "release": clusterRelease()}
	}
	_, accounts, e := readAccountConfig()
	if e != nil {
		return M{"available": false}
	}
	var ids []int
	selected, tag := 0, ""
	for _, a := range accounts {
		if id != 0 && id != a.ID {
			continue
		}
		_, candidate, e := jointFinalAccount(a.ID, scope)
		if e != nil || candidate == str(req["excluded"]) || candidate == str(req["prior"]) {
			continue
		}
		ids = append(ids, a.ID)
		if selected == 0 || a.ID < selected {
			selected, tag = a.ID, candidate
		}
	}
	return M{"available": selected != 0, "account": selected, "accounts": ids, "tag": tag, "release": clusterRelease(), "busy": held(filepath.Join(nodeBase(), "node.lock")), "reason": localWaitResource()}
}

func (w *workflow) finalReq(nonce string) M {
	step := w.Spec.Steps[0]
	req := M{"job": nonce, "op": "review", "base": w.Base, "sha": w.SHA, "release": w.Release, "reviewer": "codex", "receipt": true, "jointPlan": w.Spec.Plan, "collectJoint": true,
		"goal": "你是独立终审员。核对原始目标、所有候选的跨仓接口和集成测试。只读审核，不得再次派单。\n" + w.jointReviewGoal(w.SHA), "criteria": step.Criteria}
	w.attachReviewTag(req)
	return req
}

func (s workflowStore) reviewJournal(w *workflow, req M, host string) *consoleJournal {
	journal, _ := newConsoleJournal(s.folder(w.ID), w.ID, w.ConsoleKey)
	if journal != nil {
		journal.seq = max(journal.seq, w.JointSeq)
	}
	if emit := journal.sink(1, "final", str(req["job"]), host); emit != nil {
		req["_console"] = emit
		emit(M{"kind": "status", "text": "开始完整验证和独立终审"})
	}
	return journal
}
func brokerReport(w *workflow, journal *consoleJournal, nonce string, info M, err error) *jointReport {
	seq := w.JointSeq
	if journal != nil {
		seq = max(seq, journal.seq)
		journal.close()
	}
	r := &jointReport{Nonce: nonce, SHA: w.SHA, Sum: w.Checksum, Seq: seq, Info: info}
	if err != nil {
		r.Error = webActionError(err)
		r.Info = nodeFailedUsage(info)
	}
	return r
}

func (s workflowStore) waitBroker(w *workflow, reason string) error {
	w.finalStatus("final_pending", reason)
	w.Next = time.Now().Unix() + 15
	return s.save(w)
}

// Runs under the scheduler's per-workflow lock. A receipt is at most once:
// an interrupted invocation requires explicit reconciliation before retry.
func (s workflowStore) runFleetFinal(w *workflow) error {
	p, b, f := w.Spec.FinalPolicy, w.Broker, w.Final
	if s.pair == nil || p == nil || b == nil || f == nil || w.Release != clusterRelease() {
		return nil
	}
	now := time.Now().Unix()
	if w.Phase == "final_running" {
		if b.Lease.Owner == "runner" || now-f.Started > 3600 {
			return s.blockFinal(w, errors.New("上次终审结果未确认，核对原进程已结束后再手动重试"))
		}
		return nil
	}
	if !w.awaitingFirstJointReview() || w.Next > now {
		return nil
	}
	s.refreshBeat(w)
	if p.Mode == "auto" && (now < b.Lease.Seen || now-b.Lease.Seen < 600) {
		return nil
	}
	probe, _, err := s.call(p.Node, "fleet-probe", M{"finalProbe": w.ID, "account": p.Account, "excluded": b.Dev, "prior": b.Review}, nil)
	if err != nil || probe["release"] != w.Release || probe["available"] != true || !independentFinal(str(probe["tag"]), b.Dev, b.Review) {
		return s.waitBroker(w, "等待独立终审账号，请检查审核节点、版本、登录及账号是否与开发或审核重复")
	}
	selected, ok := webProgressInteger(probe["account"])
	if !ok || selected <= 0 || p.Account != 0 && selected != p.Account {
		return s.waitBroker(w, "等待已确认的终审账号")
	}
	if probe["busy"] == true || str(probe["reason"]) != "" {
		return s.waitBroker(w, "等待终审节点空闲及资源恢复")
	}
	bundle, err := workflowBundle(s.folder(w.ID), "result", w.Checksum)
	if err != nil {
		return s.blockFinal(w, err)
	}
	nonce := randomHex(8)
	// Serialise the final heartbeat decision with concurrent reconnects.
	guard, err := lockFile(filepath.Join(s.folder(w.ID), ".control.lock"), false)
	if err != nil {
		return err
	}
	s.refreshBeat(w)
	err = w.claimFinal(time.Now().Unix(), "runner", nonce, str(probe["tag"]))
	if err != nil {
		guard()
		return nil
	}
	f.Account = selected
	err = s.save(w)
	guard()
	if err != nil {
		return err
	}
	req := w.finalReq(nonce)
	req["jointScope"], req["jointAccount"], req["jointModel"] = w.ID, selected, p.Model
	req["jointDev"], req["jointReview"], req["jointTag"] = b.Dev, b.Review, b.Actor
	journal := s.reviewJournal(w, req, p.Node)
	defer keepAwake()()
	info, _, e := s.call(p.Node, "review", req, bundle)
	rec := brokerReport(w, journal, nonce, info, e)
	if err = w.finishBrokerReview(rec, "runner"); err != nil {
		return s.blockFinal(w, err)
	}
	return s.save(w)
}

func (w *workflow) brokerFields() M {
	return M{"id": w.ID, "identity": w.identity(), "release": w.Release, "sha": w.SHA, "checksum": w.Checksum}
}

func (s workflowStore) postBrokerReview(w *workflow) error {
	r := w.Broker.Outbox
	body, e := json.Marshal(r)
	if e != nil {
		return e
	}
	answer, _, err := fleetRemote("workflow-report", w.brokerFields(), body)
	if err == nil && answer["accepted"] != r.Nonce {
		return errors.New("终审回执不匹配")
	}
	if e = w.syncRemote(false); e != nil {
		return e
	}
	if err != nil && w.Phase == "final_running" {
		return err
	}
	return s.save(w)
}

// Heartbeats continue while the controller scheduler is busy running a
// different project. Only an unlocked controller with the same registration
// and binary may maintain priority. The scheduler owns all timestamps.
func controllerHeartbeatLoop(stop <-chan struct{}) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if isUnlocked() {
			s := workflowStore{}
			if rows, err := s.list(); err == nil {
				for _, w := range rows {
					if w.Spec.FinalPolicy == nil || w.Spec.FinalPolicy.Mode != "auto" ||
						w.Release != workflowLocalRelease() || (!w.active() && w.Phase != "final_pending") || w.Withdrawn {
						continue
					}
					select {
					case <-stop:
						return
					default:
					}
					if binding, e := workflowBinding(w.Spec); e == nil && binding == w.Binding && isUnlocked() {
						_, _, _ = fleetRemote("workflow-heartbeat", w.brokerFields(), nil)
					}
				}
			}
		}
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
	}
}

// The laptop is a client of the scheduler for transferable workflows. A
// network error never turns a pending claim into a second model invocation.
func (s workflowStore) tickControllerFinal(w *workflow) error {
	if s.pair != nil {
		return nil
	}
	if binding, e := workflowBinding(w.Spec); e != nil || binding != w.Binding {
		return errors.New("终审节点登记已变化")
	}
	if w.Broker != nil && w.Broker.Outbox != nil {
		return s.postBrokerReview(w)
	}
	p := w.Spec.FinalPolicy
	if p.Mode == "auto" {
		if _, _, e := fleetRemote("workflow-heartbeat", w.brokerFields(), nil); e != nil {
			return e
		}
	}
	if e := w.syncRemote(false); e != nil {
		return e
	}
	if e := s.acknowledge(w); e != nil {
		return e
	}
	if p.Mode != "auto" || !w.awaitingFirstJointReview() {
		return nil
	}
	wait := func(reason string) error { w.finalStatus("final_pending", reason); return s.save(w) }
	if e := w.validateJointSource(); e != nil {
		return wait("项目基准已变化，本机终审暂停。请核对候选及原项目")
	}
	_, accounts, e := readAccountConfig()
	a, ok := accountByID(accounts, defaultAccountID(accounts))
	if e != nil || !ok || a.Paused || !hasAuth(a) {
		return wait("本机默认账号不可用，等待恢复")
	}
	actor, e := jointIdentity(a.Home, w.ID)
	if e != nil || !independentFinal(actor, w.Broker.Dev, w.Broker.Review) {
		return wait("本机终审需要与开发和审核不同的独立登录")
	}
	check := localWaitResource
	hadRequest := w.Final.AdvanceUntil != 0
	if w.takeFinalAdvance(time.Now().Unix()) {
		check = jointImmediateWait
	}
	if hadRequest {
		if err := s.save(w); err != nil {
			return err
		}
	}
	if reason := check(); reason != "" {
		return wait(reason)
	}
	tmp, e := os.MkdirTemp("", "router-joint-final-*")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	nonce := randomHex(8)
	fields := w.brokerFields()
	fields["nonce"], fields["actor"] = nonce, actor
	reply, bundle, e := fleetRemote("workflow-claim", fields, nil)
	if e != nil {
		return e
	}
	if reply["nonce"] != nonce || reply["sha"] != w.SHA || clusterChecksum(bundle) != w.Checksum {
		return errors.New("终审授权或任务包不匹配")
	}
	defer keepAwake()()
	req := w.finalReq(nonce)
	w.Final.Node = "本机"
	w.Final.Started = time.Now().Unix()
	w.finalStatus("final_running", "本机已获常驻调度器授权，正在独立终审")
	if e = s.save(w); e != nil {
		return e
	}
	journal := s.reviewJournal(w, req, "本机")
	var info M
	if reason := check(); reason != "" {
		e = errors.New(reason)
	} else {
		info, _, e = nodeJobAs(req, bundle, tmp, a.Home)
	}
	if e == nil {
		if tag, err := jointIdentity(a.Home, w.ID); err != nil || tag != actor {
			e = errJointIdentity
		} else {
			info["jointActor"] = tag
		}
	}
	if e == nil {
		e = w.validateJointSource()
	}
	w.Broker.Outbox = brokerReport(w, journal, nonce, info, e)
	if e = s.save(w); e != nil {
		return e
	}
	return s.postBrokerReview(w)
}
