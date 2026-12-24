package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Only the scheduler writes shared decisions. Outbox is a local encrypted
// retry record for a completed controller call whose acknowledgement was lost.
type jointBroker struct {
	Lease  jointLease   `json:"lease"`
	Dev    string       `json:"dev,omitempty"`
	Review string       `json:"review,omitempty"`
	Actor  string       `json:"actor,omitempty"`
	Outbox *jointReport `json:"outbox,omitempty"`
}
type jointReport struct {
	Nonce string `json:"nonce"`
	SHA   string `json:"sha"`
	Sum   string `json:"sum"`
	Seq   int64  `json:"seq"`
	Error string `json:"error,omitempty"`
	Info  M      `json:"info,omitempty"`
}

func (b *jointBroker) rememberActor(stage, tag string) error {
	if !sha256Pattern.MatchString(tag) {
		return errJointIdentity
	}
	switch stage {
	case "develop":
		if b.Dev != "" && b.Dev != tag || b.Review == tag {
			return errJointIdentity
		}
		b.Dev = tag
	case "review":
		if b.Dev == "" || b.Dev == tag || b.Review != "" && b.Review != tag {
			return errJointIdentity
		}
		b.Review = tag
	default:
		return errJointIdentity
	}
	return nil
}

func (w *workflow) beginBrokerReview() {
	if w.Broker == nil || w.Spec.FinalPolicy == nil || !w.jointUpgradeCandidate() || w.Broker.Dev == w.Broker.Review || !sha256Pattern.MatchString(w.Broker.Dev) || !sha256Pattern.MatchString(w.Broker.Review) {
		w.Phase, w.Reason = "blocked", "缺少独立开发与审核回执"
		return
	}
	b := w.Broker
	b.Lease = jointLease{Seen: w.Created}
	b.Actor, b.Outbox = "", nil
	w.Final = &jointFinal{SHA: w.SHA, Checksum: w.Checksum, Round: w.Jobs[0].FinalReturns + 1}
	w.Next = 0
	w.finalStatus("final_pending", "双机审核通过，等待常驻调度器分配终审")
}

func (w *workflow) validBrokerApproval() bool {
	b, f, p := w.Broker, w.Final, w.Spec.FinalPolicy
	if p == nil || b == nil || f == nil || len(f.Files) == 0 || !b.Lease.Started || !fleetID.MatchString(b.Lease.Nonce) || !independentFinal(b.Actor, b.Dev, b.Review) || b.Dev == b.Review || b.Lease.Seen <= 0 || f.Started <= 0 || f.Ended < f.Started || f.Returning || len(w.Jobs) != 1 {
		return false
	}
	j := w.Jobs[0]
	if j.SHA != w.SHA || j.Parent != w.Base || j.Phase != "passed" || j.Developer != w.Spec.Developer || j.Reviewer != w.Spec.Reviewer || f.Round != j.FinalReturns+1 || !workflowDependencyFingerprintValid(j.Deps) || len(f.Checks) != len(w.Spec.Steps[0].Criteria) {
		return false
	}
	for i, c := range f.Checks {
		if c.SHA != w.SHA || c.Status != "passed" || c.Criterion != w.Spec.Steps[0].Criteria[i] {
			return false
		}
	}
	switch b.Lease.Owner {
	case "controller":
		return p.Mode == "auto" && f.Node == "本机" && f.Account == 0 && f.Model == ""
	case "runner":
		return f.Node == p.Node && p.Node != j.Developer && f.Account > 0 && (p.Account == 0 || f.Account == p.Account) && f.Model == p.Model
	}
	return false
}

func (w *workflow) attachBroker(remote *workflow) error {
	if remote.identity() != w.identity() || remote.ConsoleKey != w.ConsoleKey || remote.Broker != nil && remote.Broker.Outbox != nil {
		return errors.New("常驻终审回执与原计划不一致")
	}
	f := remote.Final
	if remote.Phase == "passed" && !remote.jointApproved() {
		return errors.New("缺少常驻调度器的独立终审证据")
	}
	if remote.Phase == "final_pending" || remote.Phase == "final_running" || remote.Phase == "final_blocked" {
		if f == nil || remote.Broker == nil || f.Phase != remote.Phase || f.SHA != remote.SHA || f.Checksum != remote.Checksum || !remote.jointUpgradeCandidate() {
			return errors.New("终审候选绑定失效")
		}
	}
	if w.Imported && (!remote.jointApproved() || w.SHA != remote.SHA || w.Final == nil) {
		return errors.New("已接收版本与远端不一致")
	}
	if w.awaitingFirstJointReview() && remote.awaitingFirstJointReview() &&
		w.SHA == remote.SHA && w.Checksum == remote.Checksum && w.Final.Round == f.Round && remote.Spec.FinalPolicy.Mode == "auto" {
		f.AdvanceUntil = w.Final.AdvanceUntil
		if f.AdvanceUntil != 0 || w.Reason == memoryWarningWait {
			remote.Reason, f.Reason = w.Reason, w.Reason
		}
	}
	if w.Imported {
		f.Branches = w.Final.Branches
	}
	if w.Broker != nil && w.Broker.Outbox != nil && remote.Phase == "final_running" && remote.Broker.Lease.Nonce == w.Broker.Outbox.Nonce {
		remote.Broker.Outbox = w.Broker.Outbox
	}
	remote.Root, remote.Binding, remote.Imported, remote.consoleSecret = w.Root, w.Binding, w.Imported, w.consoleSecret
	*w = *remote
	return nil
}

func (w *workflow) claimFinal(now int64, owner, nonce, actor string) error {
	b, f, p := w.Broker, w.Final, w.Spec.FinalPolicy
	if p == nil || b == nil || !w.awaitingFirstJointReview() || w.Release != clusterRelease() || !independentFinal(actor, b.Dev, b.Review) || b.Dev == b.Review {
		return errJointIdentity
	}
	if e := b.Lease.claim(now, p.Mode, owner, nonce); e != nil {
		return e
	}
	b.Actor = actor
	f.Node = "本机"
	if owner == "runner" {
		f.Node, f.Account, f.Model = p.Node, p.Account, p.Model
	}
	f.Started = now
	w.Next = 0
	w.finalStatus("final_running", "正在执行完整验证和独立终审")
	return nil
}

func (w *workflow) finishBrokerReview(r *jointReport, owner string) error {
	b, f := w.Broker, w.Final
	if b == nil || f == nil || w.Phase != "final_running" || !b.Lease.Started || b.Lease.Owner != owner || r.Nonce != b.Lease.Nonce || r.SHA != w.SHA || r.Sum != w.Checksum || r.Seq < w.JointSeq || r.Seq > 1<<52 {
		return errors.New("终审回执已经过期或候选不符")
	}
	w.JointSeq, f.Seq, f.Ended = r.Seq, r.Seq, time.Now().Unix()
	if n, ok := webProgressInteger(r.Info["tokens"]); ok && n <= 1<<40 {
		f.Tokens = n
	}
	if r.Error != "" {
		w.finalStatus("final_blocked", webFleetSafeText(r.Error, 180))
		return nil
	}
	var files map[string]int
	if unpackRow(r.Info["jointFiles"], &files) != nil || len(files) == 0 || r.Info["jointActor"] != b.Actor {
		w.finalStatus("final_blocked", "终审身份或文件清单不匹配")
		return nil
	}
	for name, n := range files {
		valid := false
		for _, repo := range w.Spec.Plan.Repos {
			if repo.Name == name && !repo.ReadOnly && n > 0 {
				valid = true
				break
			}
		}
		if !valid {
			w.finalStatus("final_blocked", "终审范围超出已确认的仓库")
			return nil
		}
	}
	f.Files = files
	if err := w.acceptFinalReport(r.Info); err != nil {
		w.finalStatus("final_blocked", webActionError(err))
		return nil
	}
	if f.Returning {
		w.Phase = "passed"
		if err := w.returnCandidate(M{"rejected": w.SHA, "checksum": w.Checksum, "after": float64(r.Seq), "feedback": f.Feedback}); err != nil {
			w.finalStatus("final_blocked", webActionError(err))
			return nil
		}
		w.Final = nil
		b.Lease, b.Actor = jointLease{}, ""
	} else if !w.jointApproved() {
		w.finalStatus("final_blocked", "终审证据不完整")
	}
	return nil
}

// Heartbeats use the scheduler's clock, never the laptop's wall time.
// A brief metadata lock lets the controller report liveness even while a
// long development step holds the workflow lock.
func (s workflowStore) controllerBeat(id, identity string) error {
	dir := s.folder(id)
	unlock, err := lockFile(filepath.Join(dir, ".control.lock"), false)
	if err != nil {
		return err
	}
	defer unlock()
	w, e := s.read(id)
	if e != nil || w.identity() != identity || w.Release != clusterRelease() || w.Spec.FinalPolicy == nil || w.Spec.FinalPolicy.Mode != "auto" {
		return errors.New("终审计划已变化")
	}
	if !w.active() && w.Phase != "final_pending" {
		return nil
	}
	file := filepath.Join(dir, "controller.beat")
	if st, e := os.Stat(file); e == nil && time.Since(st.ModTime()) < 20*time.Second {
		return nil
	}
	return atomicWrite(file, []byte(identity), 0600)
}

func (s workflowStore) refreshBeat(w *workflow) {
	if w.Broker == nil {
		return
	}
	file := filepath.Join(s.folder(w.ID), "controller.beat")
	if data, e := readOwnedFile(file, 64, true); e == nil && string(data) == w.identity() {
		if st, e := os.Lstat(file); e == nil {
			w.Broker.Lease.heartbeat(st.ModTime().Unix())
		}
	}
}

func (s workflowStore) brokerRPC(id string, req M, body []byte) (M, []byte, error) {
	op, identity := str(req["op"]), str(req["identity"])
	if s.pair == nil || req["release"] != clusterRelease() || !sha256Pattern.MatchString(identity) {
		return nil, nil, errors.New("终审服务版本或请求无效")
	}
	if op == "fleet-workflow-heartbeat" {
		if len(body) != 0 {
			return nil, nil, errors.New("心跳不接受任务包")
		}
		return M{}, nil, s.controllerBeat(id, identity)
	}
	unlock, err := s.lock(id)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	w, e := s.read(id)
	if e != nil || w.identity() != identity || w.Release != clusterRelease() || w.Spec.FinalPolicy == nil || w.Spec.FinalPolicy.Mode != "auto" || w.SHA != req["sha"] || w.Checksum != req["checksum"] {
		return nil, nil, errors.New("独立终审请求已过期")
	}
	switch op {
	case "fleet-workflow-claim":
		if len(body) != 0 {
			return nil, nil, errors.New("认领不接受任务包")
		}
		s.refreshBeat(w)
		if err = w.claimFinal(time.Now().Unix(), "controller", str(req["nonce"]), str(req["actor"])); err != nil {
			return nil, nil, err
		}
		bundle, err := workflowBundle(s.folder(id), "result", w.Checksum)
		if err != nil {
			return nil, nil, err
		}
		if err = s.save(w); err != nil {
			return nil, nil, err
		}
		return M{"nonce": w.Broker.Lease.Nonce, "sha": w.SHA}, bundle, nil
	case "fleet-workflow-report":
		var r jointReport
		if len(body) > 1<<20 || json.Unmarshal(body, &r) != nil {
			return nil, nil, errors.New("终审报告无效")
		}
		if e = w.finishBrokerReview(&r, "controller"); e != nil {
			return nil, nil, e
		}
		if e = s.save(w); e != nil {
			return nil, nil, e
		}
		return M{"accepted": r.Nonce}, nil, nil
	}
	return nil, nil, fmt.Errorf("无效的终审操作")
}
