package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"
)

func workflowBinding(spec workflowSpec) (string, error) {
	if spec.Executor == "local" {
		return "", nil
	}
	reg, e := clusterRegistry()
	if e != nil {
		return "", e
	}
	for _, name := range []string{spec.Developer, spec.Reviewer} {
		if name != "" && reg[name] == "" {
			return "", errors.New("请从已登记的执行节点中选择")
		}
	}
	primary := ""
	if spec.Executor == "fleet" {
		cfg, e := readMap(dataPath("cluster", "scheduler.json"))
		primary = str(cfg["primary"])
		if e != nil || len(reg) != 2 || reg[primary] == "" {
			return "", errors.New("请先配置双机常驻调度器")
		}
	}
	b, e := json.Marshal([]any{reg, primary})
	if e != nil {
		return "", e
	}
	return digest(string(b)), nil
}
func (s workflowStore) run(id string) error {
	unlock, e := s.lock(id)
	if e != nil {
		return e
	}
	defer unlock()
	w, e := s.read(id)
	if e != nil {
		return e
	}
	return s.runLocked(w)
}
func (s workflowStore) runLocked(w *workflow) error {
	if s.pair != nil && w.Spec.FinalPolicy != nil && (w.Phase == "final_pending" || w.Phase == "final_running") {
		return s.runFleetFinal(w)
	}
	if stopped, err := s.stopAtBoundary(w); err != nil || stopped {
		return err
	}
	if !w.active() || w.Next > time.Now().Unix() {
		return nil
	}
	if (s.pair != nil) != (w.Spec.Executor == "fleet") {
		return errors.New("工作流调度归属不一致")
	}
	if w.Release != clusterRelease() {
		w.Phase, w.Reason = "blocked", "程序已更新。请核对并升级工作流，确认后恢复"
		return s.save(w)
	}
	if s.pair == nil {
		binding, e := workflowBinding(w.Spec)
		if e != nil || binding != w.Binding {
			w.Phase, w.Reason = "blocked", "节点登记变化，请核对机器后重新建立工作流"
			return s.save(w)
		}
		if !w.Spec.Offline && !w.Spec.Inspection {
			if head, e := nodeGitText(w.Root, "rev-parse", "HEAD"); e != nil || head != w.Base {
				w.Phase, w.Reason = "blocked", "项目基准变化，请恢复原基准或重新创建工作流"
				return s.save(w)
			}
		}
	}
	defer keepAwake()()
	c, e := s.resources(w)
	if e != nil {
		w.Phase, w.Reason, w.Next = "waiting", webActionError(e), time.Now().Unix()+20
		return s.save(w)
	}
	return s.advance(w, c)
}

var jointPollCursor atomic.Uint64

// Each service runs at most one bounded wave at a time. A waiting workflow
// must not hold a slot needed by a different, runnable project.
func (s workflowStore) tick() (string, error) {
	if !existsEntry(s.folder("")) {
		return "", nil
	}
	all, e := s.list()
	if e != nil {
		return "", e
	}
	waiting := ""
	var jointIDs []string
	for _, w := range all {
		if s.pair == nil && w.Spec.Joint && w.Release == clusterRelease() && (w.active() || w.Phase == "final_pending" || w.Phase == "final_running") {
			jointIDs = append(jointIDs, w.ID)
			continue
		}
		if s.pair != nil && w.Spec.FinalPolicy != nil && w.Release == clusterRelease() && (w.Phase == "final_pending" || w.Phase == "final_running") {
			jointIDs = append(jointIDs, w.ID)
			continue
		}
		if !w.active() || s.pair == nil && w.Spec.Executor == "fleet" {
			continue
		}
		if w.Pending == "" && w.Next > time.Now().Unix() {
			waiting = "工作流等待资源"
			continue
		}
		if e = s.run(w.ID); errors.Is(e, syscall.EWOULDBLOCK) {
			continue
		} else if e != nil {
			return "", e
		}
		return "已处理一项", nil
	}
	if len(jointIDs) > 0 {
		// A disconnected controller receipt must not starve other projects.
		index := (jointPollCursor.Add(1) - 1) % uint64(len(jointIDs))
		run := s.runJointFinal
		if s.pair != nil {
			run = s.run
		}
		if err := run(jointIDs[index]); err != nil && !errors.Is(err, syscall.EWOULDBLOCK) {
			return "", err
		}
		return "已处理一项", nil
	}
	return waiting, nil
}
func workflowAfterLocal(status string) (string, error) {
	next, e := (workflowStore{}).tick()
	if e != nil {
		return "", e
	}
	if next != "" && (status == "空闲" || next == "已处理一项") {
		return next, nil
	}
	return status, nil
}

func workflowNodeControl(req M, body []byte) (M, []byte, error) {
	pair, e := readMap(fleetDir("pair.json"))
	if e != nil {
		return nil, nil, errors.New("常驻调度器未配置")
	}
	s := workflowStore{pair: pair}
	id := str(req["id"])
	if !fleetID.MatchString(id) {
		return nil, nil, errors.New("工作流编号无效")
	}
	op := str(req["op"])
	if op == "fleet-workflow-heartbeat" || op == "fleet-workflow-claim" || op == "fleet-workflow-report" {
		return s.brokerRPC(id, req, body)
	}
	if op == "fleet-workflow-control" {
		return s.controlRPC(id, req)
	}
	if op == "fleet-workflow-submit" {
		var spec workflowSpec
		if req["release"] != clusterRelease() || unpackRow(req["spec"], &spec) != nil || spec.Executor != "fleet" {
			return nil, nil, errors.New("请核对调度器版本与工作流配置")
		}
		if e = spec.normalize(); e != nil {
			return nil, nil, e
		}
		for _, name := range []string{spec.Developer, spec.Reviewer} {
			if name != "" && name != pair["primary"] && name != pair["secondary"] {
				return nil, nil, errors.New("调度节点不匹配")
			}
		}
		w := newWorkflow(id, "", "", str(req["base"]), spec, body)
		w.ConsoleKey = str(req["consoleKey"])
		if w.ConsoleKey != "" && !sha256Pattern.MatchString(w.ConsoleKey) {
			return nil, nil, errConsole
		}
		if e = s.create(w, body); e != nil {
			return nil, nil, e
		}
		current, err := s.read(id)
		if err != nil {
			return nil, nil, err
		}
		raw, err := json.Marshal(current)
		return M{"accepted": current.identity()}, raw, err
	}
	if op == "fleet-workflow-retry" {
		release, err := s.lock(id)
		if err != nil {
			return nil, nil, err
		}
		defer release()
	}
	w, e := s.read(id)
	if e != nil {
		return nil, nil, errors.New("请检查工作流编号和提交回执")
	}
	if req["identity"] != w.identity() {
		return nil, nil, errors.New("调度记录不匹配")
	}
	switch op {
	case "fleet-workflow-console":
		after, ok := webProgressInteger(req["after"])
		if !ok || after > 1<<53-1 || len(body) != 0 {
			return nil, nil, errConsole
		}
		page, err := readConsolePage(s.folder(id), int64(after), !w.active(), w.ConsoleLost)
		if err != nil {
			return nil, nil, errConsole
		}
		raw, err := json.Marshal(page)
		return M{}, raw, err
	case "fleet-workflow-result":
		if w.Spec.Offline {
			return nil, nil, errors.New("演练不可接收")
		}
		name, _, sum, err := w.artifact(num(req["step"]))
		if err != nil || sum != req["checksum"] {
			return nil, nil, errors.New("候选已变化，请刷新状态再接收")
		}
		b, e := workflowBundle(s.folder(id), name, sum)
		return M{}, b, e
	case "fleet-workflow-retry":
		if num(req["updated"]) != int(w.Updated) {
			return nil, nil, errors.New("工作流已发生变化，请重新预览")
		}
		if w.Spec.FinalPolicy != nil && req["rejected"] != nil {
			return nil, nil, errors.New("终审决定须由常驻调度器核对")
		}
		if w.Spec.FinalPolicy != nil && w.Phase == "final_blocked" && w.Release == clusterRelease() {
			w.beginBrokerReview()
		} else if req["rejected"] != nil {
			e = w.returnCandidate(req)
		} else {
			e = w.retry()
		}
		if e != nil {
			return nil, nil, e
		}
		if e = s.save(w); e != nil {
			return nil, nil, e
		}
	case "fleet-workflow-status":
	default:
		return nil, nil, errors.New("未知工作流操作")
	}
	raw, e := json.Marshal(w)
	return M{}, raw, e
}

func (w *workflow) syncRemote(retry bool) error {
	binding, e := workflowBinding(w.Spec)
	if e != nil || binding != w.Binding {
		return errors.New("常驻节点配置已变化，请先核对登记")
	}
	op := "workflow-status"
	if retry {
		op = "workflow-retry"
	}
	_, b, e := fleetRemote(op, M{"id": w.ID, "identity": w.identity(), "updated": w.Updated}, nil)
	if e != nil {
		return e
	}
	if len(b) > 1<<20 {
		return errors.New("节点回执过大")
	}
	var m M
	if json.Unmarshal(b, &m) != nil {
		return errors.New("工作流回执解析失败")
	}
	remote, e := decodeWorkflow(w.ID, m)
	if e != nil || remote.identity() != w.identity() || remote.ConsoleKey != w.ConsoleKey {
		return errors.New("远端批次与本地不一致")
	}
	return w.attachRemote(remote)
}

func (s workflowStore) dispatch(w *workflow, body []byte) error {
	if s.pair == nil && w.ConsoleKey == "" {
		if e := w.initConsole(); e != nil {
			return e
		}
	}
	if w.Spec.Executor != "fleet" {
		return s.create(w, body)
	}
	// Save a tracking record before sending. A lost reply is reconciled using
	// the same id and digest; it must never create a second workflow.
	unlock, e := s.lock(w.ID)
	if e != nil {
		return e
	}
	defer unlock()
	w.Phase, w.Reason = "unconfirmed", "先刷新常驻节点回执，无法核对时可按原编号补送"
	outbox := filepath.Join(s.folder(w.ID), "outbox.bundle")
	if e = atomicWrite(outbox, body, 0600); e != nil {
		return e
	}
	if e = s.save(w); e != nil {
		_ = os.Remove(outbox)
		return e
	}
	if e = w.send(body); e != nil {
		return e
	}
	return s.acknowledge(w)
}

func (w *workflow) send(body []byte) error {
	request := w.Spec
	if request.Mode == "chain" {
		request.Steps = append([]workflowStep(nil), request.Steps...)
		for i := range request.Steps {
			request.Steps[i].Needs = nil
		}
	}
	resp, raw, e := fleetRemote("workflow-submit", M{"spec": request, "id": w.ID, "base": w.Base, "release": w.Release, "consoleKey": w.ConsoleKey}, body)
	if e != nil || resp["accepted"] != w.identity() {
		return errors.New("未取得常驻队列回执，请刷新该工作流，避免重复提交")
	}
	if len(raw) == 0 {
		return w.syncRemote(false)
	}
	var m M
	if len(raw) > 1<<20 || json.Unmarshal(raw, &m) != nil {
		return errors.New("常驻队列回执损坏，请刷新核对")
	}
	remote, err := decodeWorkflow(w.ID, m)
	if err != nil || remote.identity() != w.identity() || remote.ConsoleKey != w.ConsoleKey {
		return errors.New("常驻工作流版本与提交不符")
	}
	return w.attachRemote(remote)
}

func (s workflowStore) acknowledge(w *workflow) error {
	if e := s.save(w); e != nil {
		return e
	}
	_ = os.Remove(filepath.Join(s.folder(w.ID), "outbox.bundle"))
	return nil
}
