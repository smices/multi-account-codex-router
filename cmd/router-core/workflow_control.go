package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

var workflowActions = map[string]string{
	"pause": "暂停", "resume": "恢复", "cancel": "取消", "delete": "删除", "upgrade": "升级",
}

func workflowControlDigest(w *workflow) string {
	copy := *w
	// The owner and controller have different local checkout metadata.
	copy.Root, copy.Binding, copy.Imported = "", "", false
	if w.Spec.FinalPolicy != nil && w.Final != nil {
		// Local import refs, admission messages and the one-shot resource
		// grant do not change the scheduler's candidate or execution rights.
		f := *w.Final
		f.Branches, f.AdvanceUntil = nil, 0
		if w.Phase == "final_pending" {
			copy.Reason, f.Reason = "", ""
		}
		copy.Final = &f
	}
	b, _ := json.Marshal(copy)
	return clusterChecksum(b)
}

// At this boundary the pair holds an approved bundle while the controller
// is waiting for its first review of that exact candidate. Reuse the pair's
// step only, never carry a controller approval across a release change.
func (w *workflow) jointUpgradeCandidate() bool {
	if !w.Spec.Joint || w.Spec.Executor != "fleet" || len(w.Jobs) != 1 || w.Verified <= 0 || w.Imported || w.Pending != "" {
		return false
	}
	j := w.Jobs[0]
	return j.Phase == "passed" && j.SHA == w.SHA && j.Parent == w.Base &&
		j.Developer == w.Spec.Developer && j.Reviewer == w.Spec.Reviewer &&
		gitRevision.MatchString(w.SHA) && sha256Pattern.MatchString(w.Checksum)
}

func (w *workflow) awaitingFirstJointReview() bool {
	f := w.Final
	return w.Phase == "final_pending" && f != nil && f.Phase == w.Phase &&
		f.Started == 0 && f.Ended == 0 && !f.Returning && f.SHA == w.SHA &&
		f.Checksum == w.Checksum && w.jointUpgradeCandidate()
}

func workflowTransition(w *workflow, action string) error {
	if w.Pending != "" {
		return errors.New("已有操作等待本轮结束，请稍后刷新")
	}
	ok := false
	switch action {
	case "pause":
		ok = w.active()
	case "resume":
		ok = w.Phase == "paused" && w.Release == clusterRelease()
	case "cancel":
		ok = w.Final != nil && (w.Phase == "final_pending" || w.Phase == "final_blocked") || w.active() || w.Phase == "paused" || w.Phase == "blocked" || w.Phase == "unconfirmed" && w.Spec.Executor == "fleet"
	case "delete":
		ok = w.Phase == "final_blocked" || w.Phase == "passed" || w.Phase == "cancelled" || w.Phase == "blocked"
	case "upgrade":
		ok = w.Release != clusterRelease() && (w.Phase == "queued" || w.Phase == "waiting" || w.Phase == "blocked" || w.Phase == "paused" || w.awaitingFirstJointReview())
	}
	if !ok {
		return errors.New("当前状态不能执行此操作，请刷新状态并核对程序版本")
	}
	return nil
}

func (s workflowStore) pending(w *workflow) string {
	if !w.active() || s.pair == nil && w.Spec.Executor == "fleet" {
		return w.Pending
	}
	file := filepath.Join(s.folder(w.ID), "control.json")
	if !existsEntry(file) {
		return ""
	}
	m, e := readMap(file)
	if e != nil || m["identity"] != w.identity() || (m["action"] != "pause" && m["action"] != "cancel") {
		return "unknown"
	}
	return str(m["action"])
}

// A stop request has its own small mailbox. A running worker can retain its
// exclusive execution lock while the user requests a safe stopping point.
func (s workflowStore) stopAtBoundary(w *workflow) (bool, error) {
	if !w.active() {
		return false, nil
	}
	file := filepath.Join(s.folder(w.ID), "control.json")
	if !existsEntry(file) {
		return false, nil
	}
	release, err := lockFile(filepath.Join(s.folder(w.ID), ".control.lock"), false)
	if err != nil {
		return true, err
	}
	defer release()
	action := s.pending(w)
	if action == "" {
		return false, nil
	}
	if action == "unknown" {
		return true, errors.New("工作流控制记录异常，请核对后再执行")
	}
	if err = s.applyStop(w, action); err != nil {
		return true, err
	}
	if err = os.Remove(file); err != nil && !os.IsNotExist(err) {
		return true, err
	}
	return true, nil
}

func (s workflowStore) applyStop(w *workflow, action string) error {
	w.Pending, w.Next = "", 0
	w.Phase, w.Reason = "paused", "已暂停，已保存的步骤和候选仍可继续使用"
	if action == "cancel" {
		w.Phase, w.Reason = "cancelled", "已取消，不再调度后续步骤。已保存的文件仍保留"
	}
	return s.save(w)
}

func (s workflowStore) verifyUpgrade(w *workflow) error {
	dir := s.folder(w.ID)
	if _, e := workflowBundle(dir, "source", w.Digest); e != nil {
		return e
	}
	for i, j := range w.Jobs {
		if j.Phase == "running" || j.Receipt != "" && j.Phase != "passed" {
			return errors.New("还有未核实的执行回执，请在原版本先核对后再升级")
		}
		if j.Source != "" && len(w.Spec.Steps[i].Needs) > 0 {
			if _, e := workflowBundle(dir, stepFile(i+1)+"-input", j.Source); e != nil {
				return e
			}
		}
		if j.SHA != "" {
			if !workflowDependencyFingerprintValid(j.Deps) {
				w.Legacy = true
			}
			if !gitRevision.MatchString(j.SHA) {
				return errors.New("候选版本无效")
			}
			if _, e := workflowBundle(dir, stepFile(i+1), j.Checksum); e != nil {
				return e
			}
		} else if j.Phase == "passed" && w.Spec.Mode != "audit" {
			return errors.New("已通过的步骤缺少候选，请人工核对")
		}
	}
	return nil
}

func (s workflowStore) change(id, action, identity, version string) (*workflow, error) {
	unlock, err := s.lock(id)
	busy := errors.Is(err, syscall.EWOULDBLOCK)
	if err != nil && (!busy || action != "pause" && action != "cancel") {
		return nil, errors.New("工作流执行中，请稍后刷新")
	}
	if err == nil {
		defer unlock()
	}
	ctl, err := lockFile(filepath.Join(s.folder(id), ".control.lock"), false)
	if err != nil {
		return nil, err
	}
	defer ctl()
	w, err := s.read(id)
	if err != nil {
		return nil, err
	}
	if w.identity() != identity || workflowControlDigest(w) != version {
		return nil, errors.New("工作流已变化，请刷新后重新预览")
	}
	if action == "upgrade" && s.pair != nil && w.Phase == "passed" && w.Release != clusterRelease() && w.Final == nil && w.jointUpgradeCandidate() {
		// Only a matching controller receipt may reopen a completed pair.
		if _, err = workflowBundle(s.folder(id), "result", w.Checksum); err != nil {
			return nil, err
		}
	} else if err = workflowTransition(w, action); err != nil {
		return nil, err
	}
	if busy {
		if !w.active() {
			return nil, errors.New("终审分配中，请刷新后再操作")
		}
		msg := M{"identity": identity, "action": action}
		if err = writeMap(filepath.Join(s.folder(id), "control.json"), msg); err != nil {
			return nil, err
		}
		w.Pending = action
		return w, nil
	}
	switch action {
	case "pause", "cancel":
		err = s.applyStop(w, action)
	case "resume":
		if w.Legacy {
			if err = w.recheckLegacy(s.folder(w.ID)); err != nil {
				return nil, err
			}
			w.Legacy = false
		}
		w.Phase, w.Reason, w.Next = "queued", "", 0
		err = s.save(w)
	case "upgrade":
		if w.Spec.FinalPolicy != nil && w.awaitingFirstJointReview() {
			if _, err = workflowBundle(s.folder(id), "result", w.Checksum); err != nil {
				return nil, err
			}
		}
		if err = s.verifyUpgrade(w); err != nil {
			return nil, err
		}
		w.Release = clusterRelease()
		if w.Spec.FinalPolicy != nil {
			w.Final = nil
			if w.Broker != nil {
				w.Broker.Lease = jointLease{}
			}
		}
		w.Verified, w.SHA, w.Checksum = 0, "", ""
		w.Phase, w.Reason, w.Next = "paused", "已核对版本与候选。请确认分工后恢复，未通过的步骤仍需单独重试", 0
		err = s.save(w)
	case "delete":
		err = s.deleteWorkflow(w)
	}
	return w, err
}

func workflowChangePlan(w *workflow, action string) (string, func() (string, error), error) {
	if err := workflowTransition(w, action); err != nil {
		return "", nil, err
	}
	s := workflowStore{}
	version := workflowControlDigest(w)
	location := "本机"
	if w.Spec.Executor == "fleet" {
		location = "本机和常驻调度节点"
	}
	desc := map[string]string{
		"pause":   "本轮正在执行的步骤会先结束，暂停后不会启动后续步骤。",
		"cancel":  "本轮完成后停止调度。保留已经生成的候选和记录，取消后不能恢复。",
		"resume":  "按原分工继续调度，已通过的步骤不会重跑。",
		"upgrade": "核对原始提交包与候选摘要，切换到当前程序版本并保持暂停，不启动模型。",
		"delete":  "永久移除该工作流记录和专属 Git 包。已接收分支、项目和其他任务不变。无法撤销。",
	}[action]
	if action == "cancel" && w.Phase == "unconfirmed" {
		desc = "先按原编号核对常驻节点。尚未收到时撤销派单并释放本机暂存包。已经接收时只同步进度，请核对后再确认取消。无法连接时保留原记录。"
	}
	if action == "upgrade" && w.awaitingFirstJointReview() {
		desc += " 保留双机已审核的提交，恢复后重新运行组合验证，再按原策略终审。"
	}
	if action == "resume" && w.Legacy {
		desc += " 将在临时副本检出旧候选并重新运行快速与完整验证，检查依赖环境；验证失败时继续暂停。"
	}
	if action == "resume" && !w.Spec.Offline {
		desc += " 将运行项目脚本和调用模型。"
		if w.Spec.Executor != "local" {
			desc += " 将向已登记节点传送任务和代码。"
		}
	}
	if action == "delete" {
		desc += fmt.Sprintf(" 本机工作流文件共 %d 字节。", s.usage(w.ID))
	}
	summary := fmt.Sprintf("%s工作流 %s · %s\n%s", workflowActions[action], w.ID, location, desc)
	return summary, func() (string, error) {
		if !isUnlocked() {
			return "", errLocked
		}
		if action == "upgrade" || action == "resume" {
			if !w.Spec.Offline {
				if e := w.checkProjectSource(); e != nil {
					return "", e
				}
			}
		}
		binding, e := workflowBinding(w.Spec)
		if (e != nil || binding != w.Binding) && (w.Spec.Executor == "fleet" || action == "upgrade" || action == "resume") {
			return "", errors.New("节点登记已变化，请先核对执行机器")
		}
		var result *workflow
		if w.Spec.Executor == "fleet" {
			result, e = s.changeRemote(w, action, version)
		} else {
			result, e = s.change(w.ID, action, w.identity(), version)
		}
		if e != nil {
			return "", e
		}
		if w.Phase == "unconfirmed" && action == "cancel" && !result.Withdrawn {
			return "常驻节点已收到原派单。已同步实际进度，未停止远端任务，请核对后再确认取消。", nil
		}
		if result.Pending != "" {
			return "已登记" + workflowActions[action] + "请求，本轮结束后生效。", nil
		}
		if action == "upgrade" {
			return "已升级并暂停，请核对后恢复。", nil
		}
		return "工作流已" + workflowActions[action] + "。", nil
	}, nil
}

func (s workflowStore) changeRemote(w *workflow, action, version string) (*workflow, error) {
	done, e := s.lock(w.ID)
	if e != nil {
		return nil, e
	}
	defer done()
	current, e := s.read(w.ID)
	if e != nil || workflowControlDigest(current) != version {
		return nil, errors.New("工作流已变化，请刷新后重新预览")
	}
	if current.Final != nil && current.Spec.FinalPolicy == nil {
		if action == "cancel" {
			current.finalStatus("cancelled", "已停止本机终审")
			return current, s.save(current)
		}
		if action == "delete" || action == "upgrade" && current.awaitingFirstJointReview() {
			// The pair still holds the approved candidate, without controller-local evidence.
			remote := *current
			remote.Phase, remote.Reason, remote.Final = "passed", "", nil
			version = workflowControlDigest(&remote)
		}
	}
	withdraw := w.Phase == "unconfirmed" && action == "cancel"
	reply, b, e := fleetRemote("workflow-control", M{"id": w.ID, "identity": w.identity(), "version": version, "action": action, "withdraw": withdraw, "release": clusterRelease(), "from": w.Release}, nil)
	if e != nil {
		return nil, fmt.Errorf("未取得常驻节点操作回执，请先刷新核对。%w", e)
	}
	if withdraw && reply["withdrawn"] == w.identity() {
		current.Withdrawn = true
		current.Phase, current.Reason = "cancelled", "常驻节点确认未接收，原编号已撤销。"
		return current, s.acknowledge(current)
	}
	if action == "delete" {
		if reply["deleted"] != w.identity() {
			return nil, errors.New("未确认常驻节点清理，已保留本机记录")
		}
		return current, s.deleteWorkflow(current)
	}
	var m M
	if len(b) > 1<<20 || json.Unmarshal(b, &m) != nil {
		return nil, errors.New("无法核对节点回执")
	}
	remote, e := decodeWorkflow(w.ID, m)
	expected := *w
	if action == "upgrade" {
		expected.Release = clusterRelease()
	}
	if e != nil || remote.identity() != expected.identity() || remote.ConsoleKey != current.ConsoleKey {
		return nil, errors.New("节点操作回执不匹配")
	}
	if action == "upgrade" {
		current.Release = expected.Release
	}
	if err := current.attachRemote(remote); err != nil {
		return nil, err
	}
	return current, s.acknowledge(current)
}

func (s workflowStore) controlRPC(id string, req M) (M, []byte, error) {
	action, identity := str(req["action"]), str(req["identity"])
	if workflowActions[action] == "" || !sha256Pattern.MatchString(identity) {
		return nil, nil, errors.New("工作流操作无效")
	}
	if action == "cancel" && req["withdraw"] == true {
		return s.withdraw(id, identity)
	}
	if action == "upgrade" && req["release"] != clusterRelease() {
		return nil, nil, errors.New("先对齐两端程序版本")
	}
	if action == "delete" && s.wasDeleted(id, identity) {
		return M{"deleted": identity}, nil, nil
	}
	if action == "upgrade" {
		if cur, e := s.read(id); e == nil && cur.Release == clusterRelease() && cur.Phase == "paused" {
			old := *cur
			old.Release = str(req["from"])
			if old.identity() == identity {
				b, e := json.Marshal(cur)
				return M{}, b, e
			}
		}
	}
	w, e := s.change(id, action, identity, str(req["version"]))
	if e != nil {
		return nil, nil, e
	}
	if action == "delete" {
		return M{"deleted": identity}, nil, nil
	}
	raw, e := json.Marshal(w)
	return M{}, raw, e
}

// The sender has no receipt and may be running a newer release. Serialize an
// absence proof with submit so even a delayed delivery cannot start later.
// When a matching job already exists, return its state without cancelling it.
func (s workflowStore) withdraw(id, identity string) (M, []byte, error) {
	unlock, e := s.lock(id)
	if e != nil {
		return nil, nil, errors.New("常驻节点正在处理，请刷新进度后重试")
	}
	defer unlock()
	dir := s.folder(id)
	if owned(dir, os.ModeDir) != nil {
		return nil, nil, errors.New("无法核对常驻节点工作流目录")
	}
	if existsEntry(filepath.Join(dir, "state.json")) {
		current, e := s.read(id)
		if e != nil || current.identity() != identity {
			return nil, nil, errors.New("节点存在其他派单，请核对原始编号")
		}
		b, e := json.Marshal(current)
		return M{}, b, e
	}
	marker := filepath.Join(dir, ".deleted")
	if existsEntry(marker) {
		if !s.wasDeleted(id, identity) {
			return nil, nil, errors.New("派单撤销记录冲突，请核对编号")
		}
	} else {
		if s.usage(id) != 0 || existsEntry(filepath.Join(dir, "control.json")) {
			return nil, nil, errors.New("节点上存在待核对的工作流数据，未撤销")
		}
		if e := atomicWrite(marker, []byte(identity), 0600); e != nil {
			return nil, nil, e
		}
	}
	return M{"withdrawn": identity}, nil, nil
}
