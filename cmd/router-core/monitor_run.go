package main

import (
	"errors"
	"fmt"
	"time"
)

func monitorLoop(stop <-chan struct{}) {
	timer := time.NewTicker(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-stop:
			return
		case <-timer.C:
		}
		if existsEntry(privatePath("monitors.lock")) && isUnlocked() {
			_ = monitorTick(time.Now().Unix())
		}
	}
}

// Persist the reservation before dispatch. A crash between those operations
// must not create a second paid workflow for the same trigger.
func monitorTick(now int64) error {
	if !existsEntry(privatePath("monitors.lock")) {
		return nil
	}
	unlock, e := monitorLock()
	if e != nil {
		return e
	}
	defer unlock()
	rules, e := monitorRead()
	if e != nil {
		return e
	}
	for i := range rules {
		r := &rules[i]
		if r.Paused || r.Next > now {
			continue
		}
		r.Checked, r.Next = now, now+int64(r.Spec.Minutes*60)
		if err := r.poll(now, func() error { return monitorSave(rules) }); err != nil {
			r.Status = webActionError(err)
		}
		if err := monitorSave(rules); err != nil {
			return err
		}
	}
	return nil
}

func (r *monitorRule) poll(now int64, save func() error) error {
	origin, e := r.validate()
	if e != nil {
		return e
	}
	if r.Active != "" {
		return r.follow(origin, now)
	}
	head, e := monitorTip(r.Root, origin, r.Spec.Branch)
	if e != nil {
		return e
	}
	var issue monitorIssue
	if r.Spec.Issues {
		issue, e = monitorIssues(origin, r.Issue, false)
		if e != nil {
			return e
		}
	}
	if r.Head == head && issue.Number == 0 {
		r.Status = "没有新提交或新 Issue，已跳过"
		return nil
	}
	spec := workflowSpec{Mode: "parallel", Executor: r.Spec.Executor, Limit: 1, Inspection: true, InspectionOrigin: r.OriginDigest, Steps: []workflowStep{{Goal: monitorGoal(r.Spec.Goal, issue, r.Head), Criteria: []string{"核对巡检要求和测试结果，确认缺陷已修复或有证据表明无需修改"}}}}
	if e = spec.normalize(); e != nil {
		return e
	}
	body, e := monitorSource(r.Root, origin, r.Spec.Branch, head)
	if e != nil {
		return e
	}
	if !isUnlocked() {
		return errLocked
	}
	w := newWorkflow(randomHex(8), r.Root, r.Binding, head, spec, body)
	r.Active, r.LastRun, r.PendingIssue, r.Base = w.ID, w.ID, issue.Number, head
	r.Next = now + 10
	r.Status = "已保留工作流编号，待确认派单"
	if e = save(); e != nil {
		return e
	}
	if e = (workflowStore{}).dispatch(w, body); e != nil {
		return errors.New("派单未确认，请打开原工作流核对或按原编号补送")
	}
	r.Status = "已派单，等待开发、独立审核和联合验收"
	if issue.Number > 0 {
		r.Status = fmt.Sprintf("已派单检查 Issue #%d", issue.Number)
	}
	return nil
}

func (r *monitorRule) follow(origin string, now int64) error {
	s := workflowStore{}
	if r.Spec.Executor == "fleet" {
		if e := workflowRefresh(r.Active); e != nil {
			return errors.New("双机回执未确认，请核对原工作流和节点连接")
		}
	}
	w, e := s.read(r.Active)
	if e != nil {
		return errors.New("无法核对原工作流，请检查派单或删除记录后重建规则")
	}
	if !w.Spec.Inspection || w.Spec.InspectionOrigin != r.OriginDigest || w.Spec.Offline || w.Root != r.Root || w.Base != r.Base || w.Binding != r.Binding || w.Spec.Executor != r.Spec.Executor || len(w.Jobs) != 1 {
		return errors.New("巡检与工作流记录不匹配，已停止回推")
	}
	if w.active() {
		r.Status = "工作流执行中"
		r.Next = now + 15
		return nil
	}
	if w.Phase != "passed" || w.Verified <= 0 || w.Jobs[0].Phase != "passed" || w.Jobs[0].SHA != w.SHA || w.Release != clusterRelease() {
		r.Status = "工作流未通过或版本发生变化，已暂停。处理原工作流后恢复巡检"
		r.Paused = true
		return nil
	}
	b, e := w.resultBundle(s.folder(w.ID), 0)
	if e != nil {
		return e
	}
	if !isUnlocked() {
		return errLocked
	}
	state, e := monitorPublish(r.Root, origin, r.Spec.Branch, w.Base, w.SHA, b, r.Spec.Push)
	if e != nil {
		r.Paused = true
		return fmt.Errorf("未确认回推，已暂停，请核对远端分支并恢复或重建规则。%w", e)
	}
	r.Head = r.Base
	switch state {
	case "pushed":
		r.Head = w.SHA
		r.Status = "已验收并推送 " + w.SHA[:12]
	case "candidate":
		r.Status = "已验收，候选等待手动接收"
	case "unchanged":
		r.Status = "已验收，无代码变更，未推送"
	default:
		return errors.New("提交结果未知，请复核")
	}
	if r.PendingIssue != 0 {
		r.Issue = r.PendingIssue
	}
	r.Base, r.Active, r.PendingIssue = "", "", 0
	return nil
}
