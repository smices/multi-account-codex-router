package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const jointReturnLimit = 2
const jointAdvanceSeconds = 120

var jointImmediateWait = func() string {
	return resourceWaitReason(hostLoad(), hostMemoryPressure(), true)
}

// Strict workflows own final evidence locally. A transferable workflow
// accepts a decision only from its original scheduler for the same candidate.
type jointFinal struct {
	GitFinal     *jointGitReceipt  `json:"gitFinal,omitempty"`
	Node         string            `json:"node,omitempty"`
	Account      int               `json:"account,omitempty"`
	Model        string            `json:"model,omitempty"`
	AdvanceUntil int64             `json:"advanceUntil,omitempty"`
	Files        map[string]int    `json:"files,omitempty"`
	Phase        string            `json:"phase"`
	SHA          string            `json:"sha"`
	Checksum     string            `json:"checksum"`
	Round        int               `json:"round"`
	Reason       string            `json:"reason,omitempty"`
	Tokens       int               `json:"tokens,omitempty"`
	Feedback     []string          `json:"feedback,omitempty"`
	Branches     map[string]string `json:"branches,omitempty"`
	Returning    bool              `json:"returning,omitempty"`
	Seq          int64             `json:"seq,omitempty"`
	Started      int64             `json:"started,omitempty"`
	Ended        int64             `json:"ended,omitempty"`
	Checks       []workflowCheck   `json:"checks,omitempty"`
}

func (w *workflow) canAdvanceFinal() bool {
	return (w.Spec.FinalPolicy == nil || w.Spec.FinalPolicy.Mode == "auto") && w.awaitingFirstJointReview() && w.Release == workflowLocalRelease() &&
		w.Reason == memoryWarningWait && w.Final.AdvanceUntil == 0
}

// The grant belongs only to this encrypted local receipt, never the pair.
// Consume it on the scheduler's next attempt, including a failed admission.
func (w *workflow) takeFinalAdvance(now int64) bool {
	until := w.Final.AdvanceUntil
	w.Final.AdvanceUntil = 0
	return until > now && until <= now+jointAdvanceSeconds && w.awaitingFirstJointReview()
}

func (w *workflow) jointApproved() bool {
	if w.Spec.Plan != nil && w.Spec.Plan.Tagged && (len(w.Jobs) != 1 || !w.Jobs[0].GitReview.valid() || w.Final == nil || !w.Final.GitFinal.valid()) {
		return false
	}
	return (w.Spec.FinalPolicy == nil || w.validBrokerApproval()) && w.Final != nil && w.Phase == "passed" && w.Final.Phase == "passed" && w.Final.SHA == w.SHA && w.Final.Checksum == w.Checksum && w.Final.Ended > 0 && w.Verified > 0
}
func (w *workflow) attachRemote(remote *workflow) error {
	if w.Spec.FinalPolicy != nil {
		return w.attachBroker(remote)
	}
	if remote.Final != nil {
		return errors.New("节点不可提供本机终审结果")
	}
	remote.Root, remote.Binding, remote.Imported = w.Root, w.Binding, w.Imported
	remote.consoleSecret = w.consoleSecret
	if remote.Spec.Joint && remote.Phase == "passed" {
		j := remote.Jobs[0]
		if j.Phase != "passed" || j.Developer != remote.Spec.Developer || j.Reviewer != remote.Spec.Reviewer || j.SHA != remote.SHA || j.Parent != remote.Base || remote.Verified <= 0 || !gitRevision.MatchString(remote.SHA) || !sha256Pattern.MatchString(remote.Checksum) {
			return errors.New("联合开发回执与分工或候选不一致")
		}
		f := w.Final
		if f == nil || f.SHA != remote.SHA || f.Checksum != remote.Checksum {
			f = &jointFinal{Phase: "final_pending", SHA: remote.SHA, Checksum: remote.Checksum, Round: j.FinalReturns + 1, Reason: "双机已通过，等待本机终审"}
		}
		remote.Final, remote.Phase, remote.Reason = f, f.Phase, f.Reason
	}
	*w = *remote
	return nil
}
func (w *workflow) finalStatus(phase, reason string) {
	if phase != "final_pending" {
		w.Final.AdvanceUntil = 0
	}
	w.Phase, w.Reason = phase, reason
	w.Final.Phase, w.Final.Reason = phase, reason
}

// A return is conditional on the exact reviewed candidate. Lost responses
// are reconciled via status before another attempt, never by creating a job.
func (w *workflow) returnCandidate(req M) error {
	if !w.Spec.Joint || w.Phase != "passed" || req["rejected"] != w.SHA || w.Jobs[0].SHA != w.SHA || w.Checksum != req["checksum"] || w.Jobs[0].FinalReturns >= jointReturnLimit {
		return errors.New("终审候选已变化或已达到整改上限")
	}
	var feedback []string
	if unpackRow(req["feedback"], &feedback) != nil || len(feedback) > 20 {
		return errors.New("终审意见无效")
	}
	for i, s := range feedback {
		feedback[i] = workflowSafeEvidence(s)
	}
	seq, ok := webProgressInteger(req["after"])
	if !ok || int64(seq) < w.JointSeq || seq > 1<<52 {
		return errors.New("终审记录位置无效")
	}
	w.JointSeq = int64(seq)
	j := &w.Jobs[0]
	j.FinalReturns++
	j.Revise, j.Feedback, j.Phase, j.Reason, j.Receipt = true, feedback, "queued", "终审退回整改", ""
	w.Phase, w.Reason, w.Next, w.Verified, w.SHA, w.Checksum = "queued", "", 0, 0, "", ""
	return nil
}
func (s workflowStore) deliverReturn(w *workflow) error {
	f := w.Final
	if err := w.syncRemote(false); err != nil {
		return s.blockFinal(w, err)
	}
	if w.Final != f || !f.Returning {
		return s.save(w)
	}
	_, raw, err := fleetRemote("workflow-retry", M{"id": w.ID, "identity": w.identity(), "updated": w.Updated, "rejected": f.SHA, "checksum": f.Checksum, "feedback": f.Feedback, "after": f.Seq}, nil)
	if err != nil {
		return s.blockFinal(w, err)
	}
	var m M
	if len(raw) > 1<<20 || json.Unmarshal(raw, &m) != nil {
		return s.blockFinal(w, errors.New("整改回执未确认"))
	}
	remote, err := decodeWorkflow(w.ID, m)
	if err != nil || remote.identity() != w.identity() || remote.ConsoleKey != w.ConsoleKey || remote.Jobs[0].FinalReturns != f.Round || remote.Phase != "queued" {
		return s.blockFinal(w, errors.New("整改回执不匹配"))
	}
	if err = w.attachRemote(remote); err != nil {
		return err
	}
	return s.save(w)
}

func (s workflowStore) blockFinal(w *workflow, err error) error {
	w.finalStatus("final_blocked", webActionError(err))
	return s.save(w)
}

// The controller queue runs only after unlock. A process interrupted while
// calling a model cannot know the result; require an explicit retry then.
func (s workflowStore) runJointFinal(id string) error {
	unlock, err := s.lock(id)
	if err != nil {
		return err
	}
	defer unlock()
	w, err := s.read(id)
	if err != nil {
		return err
	}
	if s.pair != nil || !w.Spec.Joint || w.Release != clusterRelease() {
		return nil
	}
	if w.Spec.FinalPolicy != nil {
		return s.tickControllerFinal(w)
	}
	if w.Final == nil {
		if !w.active() && w.Phase != "unconfirmed" {
			return nil
		}
		if err = w.syncRemote(false); err != nil {
			return err
		}
		if err = s.acknowledge(w); err != nil {
			return err
		}
	}
	if w.Phase == "final_running" {
		return s.blockFinal(w, errors.New("本机终审中断，请核对后重试"))
	}
	if w.Phase != "final_pending" || w.Final == nil {
		return nil
	}
	if b, e := workflowBinding(w.Spec); e != nil || b != w.Binding {
		return s.blockFinal(w, errors.New("执行节点登记变化，需重新核对"))
	}
	if err = w.validateJointSource(); err != nil {
		return s.blockFinal(w, err)
	}
	f := w.Final
	if f.Returning {
		return s.deliverReturn(w)
	}
	if w.SHA != f.SHA || w.Checksum != f.Checksum {
		return s.blockFinal(w, errors.New("候选已变化"))
	}
	_, accounts, e := readAccountConfig()
	a, ok := accountByID(accounts, defaultAccountID(accounts))
	if e != nil || !ok || a.Paused || !hasAuth(a) {
		return s.blockFinal(w, errors.New("本机默认账号不可用，请核对登录后重试终审"))
	}
	check := localWaitResource
	hadRequest := f.AdvanceUntil != 0
	if w.takeFinalAdvance(time.Now().Unix()) {
		check = jointImmediateWait
	}
	if reason := check(); reason != "" {
		if !hadRequest && w.Reason == reason {
			return nil
		}
		w.finalStatus("final_pending", reason)
		return s.save(w)
	}
	if hadRequest {
		w.finalStatus("final_pending", "正在核对本机终审候选")
		if err = s.save(w); err != nil {
			return err
		}
	}
	defer keepAwake()()
	// Fetching inside the reviewer is distinct from user-facing receive.
	_, bundle, e := fleetRemote("workflow-result", M{"id": w.ID, "identity": w.identity(), "step": 0, "checksum": w.Checksum}, nil)
	if e != nil || clusterChecksum(bundle) != w.Checksum {
		return s.blockFinal(w, errors.New("本机未取得已验证的整组候选，请检查节点并重试终审"))
	}
	tmp, e := os.MkdirTemp("", "router-final-*")
	if e != nil {
		return s.blockFinal(w, e)
	}
	defer os.RemoveAll(tmp)
	// The transfer may take time. Reassess before running any project code.
	if reason := check(); reason != "" {
		w.finalStatus("final_pending", reason)
		return s.save(w)
	}
	f.Started, f.Ended = time.Now().Unix(), 0
	f.Files, f.Feedback, f.Checks = nil, nil, nil
	w.finalStatus("final_running", "本机正在运行完整验证和独立终审")
	if e = s.save(w); e != nil {
		return e
	}
	journal, _ := newConsoleJournal(s.folder(w.ID), w.ID, w.ConsoleKey)
	defer journal.close()
	if journal != nil {
		journal.seq = max(journal.seq, w.JointSeq)
	}
	step := w.Spec.Steps[0]
	req := M{"op": "review", "job": randomHex(8), "base": w.Base, "sha": w.SHA, "reviewer": "codex", "jointPlan": w.Spec.Plan,
		"goal": w.jointFinalGoal(), "criteria": step.Criteria}
	w.attachReviewTag(req)
	if emit := journal.sink(1, "final", str(req["job"]), "本机"); emit != nil {
		req["_console"] = emit
		emit(M{"kind": "status", "text": "本机开始终审"})
	}
	info, _, e := nodeJobAs(req, bundle, tmp, a.Home)
	f.Seq = w.JointSeq
	if journal != nil {
		f.Seq = journal.seq
	}
	f.Ended = time.Now().Unix()
	f.Tokens += num(info["tokens"])
	if e != nil {
		return s.blockFinal(w, e)
	}
	if e = w.validateJointSource(); e != nil {
		return s.blockFinal(w, e)
	}
	changes, err := jointDiff(filepath.Join(tmp, "RouterTasks", str(req["job"])+"-review"), w.Base, w.SHA)
	if err != nil {
		return s.blockFinal(w, errors.New("无法核对终审版本的改动"))
	}
	f.Files = make(map[string]int)
	for _, change := range changes {
		name, _, _ := strings.Cut(change.path, "/")
		f.Files[name]++
	}
	if e = w.acceptFinalReport(info); e != nil {
		return s.blockFinal(w, e)
	}
	if e = s.save(w); e != nil {
		return e
	}
	if f.Returning {
		return s.deliverReturn(w)
	}
	return nil
}

func (w *workflow) jointFinalGoal() string {
	return "你是独立终审员。按原始需求和快照范围检查候选的接口、调用方、依赖和集成测试。只读审核，不得再次派单。\n" + w.jointReviewGoal(w.SHA)
}

func (w *workflow) acceptFinalReport(info M) error {
	f := w.Final
	if info["sha"] != f.SHA || w.SHA != f.SHA || w.Checksum != f.Checksum || info["full"] != true || !workflowDependencyFingerprintValid(w.Jobs[0].Deps) || info["deps"] != w.Jobs[0].Deps {
		return errors.New("终审候选、验证结果或依赖与双机记录不一致")
	}
	passed, ok := info["passed"].(bool)
	if !ok {
		return errors.New("缺少终审结论")
	}
	criteria := w.Spec.Steps[0].Criteria
	f.Checks = workflowStoredChecks(criteria, info["checks"], w.SHA)
	if len(f.Checks) != len(criteria) {
		passed = false
	}
	for _, c := range f.Checks {
		if c.Status != "passed" || c.SHA != w.SHA {
			passed = false
		}
	}
	f.Feedback = workflowFeedback(workflowStoredFindings(info["details"]), f.Checks)
	if passed {
		if w.Spec.Plan != nil && w.Spec.Plan.Tagged {
			receipt, err := readJointReceipt(info["gitReceipt"])
			if err != nil {
				return err
			}
			f.GitFinal = receipt
		}
		w.finalStatus("passed", "")
		return nil
	}
	if w.Jobs[0].FinalReturns >= jointReturnLimit {
		return errors.New("终审仍未通过，已停止自动整改，请查看终审意见")
	}
	if len(f.Feedback) == 0 {
		f.Feedback = []string{"终审未通过，请逐项核对需求、相关接口和测试。"}
	}
	f.Returning = true
	w.finalStatus("final_pending", "终审未通过，正在退回开发整改")
	return nil
}
