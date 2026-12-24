package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

func checkWorkflowProject(root, head string) error {
	top, e := repoTop()
	if e != nil || top != root {
		return errors.New("项目目录已变化，请重新选择")
	}
	tip, e := nodeGitText(root, "rev-parse", "HEAD")
	if e != nil || head != tip {
		return errors.New("基准已变化，请重新预览")
	}
	return nil
}

// A monitor takes its baseline from the selected remote branch. The
// controller's checkout may be at a different commit or on another branch.
func (w *workflow) checkProjectSource() error {
	if w.Spec.Joint {
		return w.validateJointSource()
	}
	if !w.Spec.Inspection {
		return checkWorkflowProject(w.Root, w.Base)
	}
	top, e := repoTop()
	if e != nil || top != w.Root {
		return errors.New("项目目录已变化，请重新选择")
	}
	origin, e := monitorOrigin(w.Root)
	if e != nil || digest(origin) != w.Spec.InspectionOrigin {
		return errors.New("巡检仓库地址已变化，请核对原项目")
	}
	return nil
}

func workflowSubmitPlan(spec workflowSpec) (string, func() (string, error), error) {
	return workflowSubmitPlanAs(spec, workflowSubmission{})
}
func workflowSubmitPlanAs(spec workflowSpec, submission workflowSubmission) (string, func() (string, error), error) {
	if spec.Inspection {
		return "", nil, errors.New("请从定时巡检创建检查任务")
	}
	if !isUnlocked() {
		return "", nil, errLocked
	}
	if spec.Joint {
		return submitJoint(spec, submission)
	}
	root, e := repoTop()
	if e != nil {
		return "", nil, errors.New("请先选择 Git 项目")
	}
	if e = spec.normalize(); e != nil {
		return "", nil, e
	}
	head, e := nodeGitText(root, "rev-parse", "HEAD")
	if e != nil || !gitRevision.MatchString(head) {
		return "", nil, errors.New("项目需要已有提交")
	}
	binding, e := workflowBinding(spec)
	if e != nil {
		return "", nil, e
	}
	id, e := submission.bind(root, head, binding, spec)
	if e != nil {
		return "", nil, e
	}
	where := map[string]string{"local": "本机队列", "hybrid": "本机调度，跨机执行", "fleet": "常驻双机队列"}[spec.Executor]
	roles := func(host string, n int) string {
		if host != "" {
			return host
		}
		if spec.Executor == "fleet" {
			return "自动分配节点"
		}
		if n > 0 {
			return fmt.Sprintf("本机 #%d", n)
		}
		return "本机自动选账号"
	}
	stages := "开发、快速验证、独立审查、完整验证和联合验收"
	if spec.Mode == "audit" {
		stages = "只读审计与完整验证，不创建候选分支"
	}
	var summary strings.Builder
	fmt.Fprintf(&summary, "%s · %s · 并发上限 %d\n%s\n", where, id, spec.Limit, stages)
	if spec.Offline {
		summary.WriteString("离线演练仅使用示例仓库和合成目标，不调用模型，不传送当前项目。\n")
	} else {
		fmt.Fprintf(&summary, "基准 %s。将在隔离副本运行项目脚本，发送任务上下文给已配置模型。\n", head[:12])
	}
	if spec.Executor != "local" && !spec.Offline {
		summary.WriteString("将向指定或自动分配的登记节点传送提交历史和任务要求。\n")
	}
	if spec.Executor == "fleet" {
		summary.WriteString("常驻节点确认接收后可关闭控制端。\n")
	} else {
		summary.WriteString("由本机执行，请保持本机运行。\n")
	}
	if spec.Mode != "audit" {
		fmt.Fprintf(&summary, "开发 %s · ", roles(spec.Developer, spec.Dev))
	}
	fmt.Fprintf(&summary, "审核 %s", roles(spec.Reviewer, spec.Review))
	if spec.Distinct {
		summary.WriteString("（必须使用不同账号）")
	}
	if spec.Rotate {
		summary.WriteString("（从第二项起交替开发和审核）")
	}
	if spec.Mode == "serial" {
		summary.WriteString("\n依次执行，每项使用相同基准。")
	}
	for i, step := range spec.Steps {
		fmt.Fprintf(&summary, "\n%d. %s", i+1, webFleetSafeText(step.Goal, 1000))
		for _, criterion := range step.Criteria {
			fmt.Fprintf(&summary, "\n  · %s", webFleetSafeText(criterion, 500))
		}
		if len(step.Needs) > 0 {
			fmt.Fprintf(&summary, " · 依赖 %v", step.Needs)
		}
	}
	return summary.String(), func() (string, error) {
		if !isUnlocked() {
			return "", errLocked
		}
		if e := checkWorkflowProject(root, head); e != nil {
			return "", e
		}
		current, e := workflowBinding(spec)
		if e != nil || binding != current {
			return "", errors.New("机器登记已变化，请重新预览")
		}
		release, prior, err := submission.reserve(id, root, head, binding, spec)
		if err != nil || prior != "" {
			return prior, err
		}
		defer release()
		source := clusterSource
		if spec.Offline {
			source = clusterFixture
			if spec.Mode == "audit" {
				source = func() (string, []byte, error) { return clusterFixtureWithState("ready") }
			}
		}
		base, body, e := source()
		if e != nil {
			return "", e
		}
		if !spec.Offline && head != base {
			return "", errors.New("提交已变化，请重新预览")
		}
		w := newWorkflow(id, root, binding, base, spec, body)
		if e = (workflowStore{}).dispatch(w, body); e != nil {
			return "工作流 " + id, e
		}
		if spec.Executor != "fleet" && !held(privatePath("scheduler.lock")) {
			return "已入队 " + id + "。本机未常驻，请在工作流中点「执行下一阶段」或启动本机调度器。", nil
		}
		return "工作流 " + id + " 已持久化，详情可查看执行进度。", nil
	}, nil
}
func workflowControlPlan(action, id string, step int) (string, func() (string, error), error) {
	if !isUnlocked() {
		return "", nil, errLocked
	}
	s := workflowStore{}
	w, e := s.read(id)
	if e != nil {
		return "", nil, errors.New("工作流不存在，请刷新")
	}
	if top, e := workflowRoot(w.Spec.Joint); e != nil || w.Root != top {
		return "", nil, errors.New("请在原项目处理此工作流")
	}
	if op := strings.TrimPrefix(action, "workflow-"); workflowActions[op] != "" {
		return workflowChangePlan(w, op)
	}
	digestState := func(w *workflow) string { b, _ := json.Marshal(w); return digest(string(b)) }
	before := digestState(w)
	summary := "工作流 " + id + " · "
	switch action {
	case "workflow-resend":
		if w.Phase != "unconfirmed" || w.Spec.Executor != "fleet" || w.Release != clusterRelease() {
			return "", nil, errors.New("只允许补送同版本、未确认的双机工作流")
		}
		if _, err := workflowBundle(s.folder(id), "outbox", w.Digest); err != nil {
			return "", nil, err
		}
		summary += "使用原编号、基准和任务内容补送。常驻队列已有相同记录时只取回执。"
	case "workflow-retry":
		if w.Spec.Joint && w.Final != nil && w.Phase == "final_blocked" && w.Release == clusterRelease() {
			summary += "按已确认的候选版本重试终审。请先确认原进程已停止，本次可能再次消耗模型额度。"
			break
		}
		if w.Phase != "blocked" || w.Release != clusterRelease() {
			return "", nil, errors.New("仅能重试同版本的阻塞任务，请核对版本与当前状态")
		}
		summary += "保留已通过的步骤，重试未通过的步骤或联合验证。"
		for i, j := range w.Jobs {
			if w.Spec.Joint && j.incompleteReview() {
				summary += fmt.Sprintf("第 %d 项有未核实条件，将保留候选 %.12s，重新只读审核全部条件。", i+1, j.SHA)
			} else if j.Revise {
				summary += fmt.Sprintf("第 %d 项将由开发方根据审查意见整改，再独立审核。", i+1)
			}
		}
	case "workflow-receive":
		if w.Spec.Joint && w.Imported {
			return "", nil, errors.New("整组候选已经接收，请查看各仓库分支")
		}
		if w.Spec.Offline {
			return "", nil, errors.New("演练不可接收")
		}
		name, sha, sum, err := w.artifact(step)
		if err != nil {
			return "", nil, err
		}
		if w.Spec.Executor != "fleet" {
			if _, err = workflowBundle(s.folder(id), name, sum); err != nil {
				return "", nil, err
			}
		}
		if !gitRevision.MatchString(sha) {
			return "", nil, errors.New("候选编号无效")
		}
		if err = w.checkProjectSource(); err != nil {
			return "", nil, err
		}
		summary += fmt.Sprintf("接收 %s %s 为本地候选分支，不切换、不合并、不推送。", name, sha[:12])
		if step > 0 {
			summary += " 本项仅通过了独立审核，不代表组合验证通过。"
		}
	case "workflow-advance":
		if w.Spec.Joint {
			if step != 0 || !w.canAdvanceFinal() {
				return "", nil, errors.New("仅能立即终审同版本、因内存警告等待且尚未启动终审的候选")
			}
			summary += fmt.Sprintf("立即终审候选 %.12s。本机调度器将在两分钟内尝试一次，允许在内存警告时继续。CPU 过载、内存压力严重或无法确认时仍会等待。不修改自动调度策略，不自动接收、合并或推送。", w.SHA)
			break
		}
		if w.Spec.Executor == "fleet" || !w.active() {
			return "", nil, errors.New("此工作流无法手动推进，请刷新状态")
		}
		summary += "运行一轮可执行步骤。"
	default:
		return "", nil, errors.New("未知工作流操作")
	}
	if action != "workflow-receive" {
		if w.Spec.Offline {
			summary += " 仅执行合成演练。"
		} else {
			summary += " 将按原分工运行项目脚本，可能调用模型。"
			if w.Spec.Executor != "local" {
				summary += " 涉及跨机传输任务和代码。"
			}
		}
	}
	return summary, func() (string, error) {
		if !isUnlocked() {
			return "", errLocked
		}
		unlock, err := s.lock(id)
		if err != nil {
			return "", errors.New("工作流正在执行，请稍后刷新")
		}
		defer unlock()
		cur, err := s.read(id)
		if err != nil || before != digestState(cur) {
			return "", errors.New("工作流状态已变化，请重新预览")
		}
		binding, e := workflowBinding(cur.Spec)
		if e != nil || binding != cur.Binding {
			return "", errors.New("节点登记已变化，请核对工作流")
		}
		switch action {
		case "workflow-resend":
			if !cur.Spec.Offline {
				if err = cur.checkProjectSource(); err != nil {
					return "", err
				}
			}
			body, loadErr := workflowBundle(s.folder(id), "outbox", cur.Digest)
			if loadErr != nil {
				return "", loadErr
			}
			if err = cur.send(body); err == nil {
				err = s.acknowledge(cur)
				if err == nil {
					return "已核对原编号和常驻队列回执。", nil
				}
			}
		case "workflow-advance":
			if cur.Spec.Joint {
				if !cur.canAdvanceFinal() {
					return "", errors.New("候选或终审状态已变化，请重新预览")
				}
				if err = cur.validateJointSource(); err != nil {
					return "", err
				}
				if reason := jointImmediateWait(); reason != "" {
					return "", errors.New(reason)
				}
				cur.Final.AdvanceUntil = time.Now().Unix() + jointAdvanceSeconds
				cur.finalStatus("final_pending", "已申请立即终审，等待本机调度器核对资源")
				if err = s.save(cur); err != nil {
					return "", err
				}
				return "已登记本次终审。请查看工作流进度。", nil
			}
			err = s.runLocked(cur)
			if err == nil {
				return "本轮已处理，请查看工作流内的步骤状态。", nil
			}
		case "workflow-retry":
			if cur.Spec.Joint && cur.Phase == "final_blocked" && cur.Spec.FinalPolicy != nil {
				if e := cur.validateJointSource(); e != nil {
					return "", e
				}
				err = cur.syncRemote(true)
			} else if cur.Spec.Joint && cur.Phase == "final_blocked" {
				if e := cur.validateJointSource(); e != nil {
					return "", e
				}
				cur.finalStatus("final_pending", "等待重新执行本机终审")
			} else if cur.Spec.Executor == "fleet" {
				err = cur.syncRemote(true)
			} else {
				err = cur.retry()
			}
			if err == nil {
				err = s.save(cur)
			}
			if err == nil {
				return "已重新入队。已通过的步骤不会重新调用模型。", nil
			}
		case "workflow-receive":
			if cur.Spec.FinalPolicy != nil && !cur.jointApproved() {
				return "", errors.New("常驻终审尚未通过")
			}
			if err = cur.receive(s.folder(id), step); err == nil {
				ref := "router/workflow-" + id
				if step > 0 {
					ref += "-" + stepFile(step)
				}
				if e = s.save(cur); e != nil {
					return "候选已接收为 " + ref + "。", errors.New("未能记录接收状态，请先核对本地分支")
				}
				return "已接收为 " + ref + "，原分支不变。", nil
			}
		}
		return "", err
	}, nil
}
func workflowRefresh(id string) error {
	if !isUnlocked() {
		return errLocked
	}
	s := workflowStore{}
	snapshot, e := s.read(id)
	if e != nil {
		return e
	}
	if snapshot.Spec.Executor != "fleet" || snapshot.Withdrawn || snapshot.Final != nil && snapshot.Spec.FinalPolicy == nil {
		return nil
	}
	unlock, e := s.lock(id)
	if e != nil {
		return e
	}
	defer unlock()
	w, e := s.read(id)
	if e != nil {
		return e
	}
	if w.Spec.Executor != "fleet" || w.Final != nil && w.Spec.FinalPolicy == nil {
		return nil
	}
	if e = w.syncRemote(false); e != nil {
		return e
	}
	return s.acknowledge(w)
}

var workflowLocalRelease = sync.OnceValue(clusterRelease)

func workflowView(w *workflow) M {
	var m M
	if unpackRow(w, &m) != nil {
		return M{}
	}
	delete(m, "broker")
	delete(m, "root")
	delete(m, "consoleKey")
	delete(m, "release")
	delete(m, "binding")
	delete(m, "digest")
	delete(m, "checksum")
	if f := obj(m["final"]); f != nil {
		delete(f, "checksum")
		delete(f, "gitFinal")
		delete(f, "advanceUntil")
		f["reason"] = webFleetSafeText(str(f["reason"]), 180)
		for i, val := range list(f["feedback"]) {
			list(f["feedback"])[i] = webFleetSafeText(str(val), 240)
		}
	}
	m["project"] = cleanUI(filepath.Base(w.Root))
	for _, v := range list(obj(m["spec"])["steps"]) {
		step := obj(v)
		step["goal"] = webFleetSafeText(str(step["goal"]), 1000)
		for i, v := range list(step["criteria"]) {
			list(step["criteria"])[i] = webFleetSafeText(str(v), 500)
		}
	}
	for i, v := range list(m["jobs"]) {
		job := obj(v)
		delete(job, "gitReview")
		j := w.Jobs[i]
		if j.Phase == "running" && len(j.Attempts) > 0 {
			a := j.Attempts[len(j.Attempts)-1]
			if a.Status == "running" && a.At > 0 {
				// Fleet snapshots can lag. Measure only up to the most
				// recent acknowledgement, not the browser's local clock.
				at := time.Now().Unix()
				if w.Spec.Executor == "fleet" {
					at = max(w.Updated, a.At)
				}
				job["progress"] = M{"stage": a.Stage, "started": a.At, "updated": max(a.At, w.Updated), "elapsed": max(int64(0), at-a.At), "attempt": len(j.Attempts), "round": len(j.Attempts)}
			}
		}
		for _, k := range []string{"source", "receipt", "checksum", "deps"} {
			delete(job, k)
		}
		job["reason"] = webFleetSafeText(str(job["reason"]), 180)
		redactWorkflowEvidence(job, "findings")
		for _, a := range list(job["attempts"]) {
			event := obj(a)
			event["reason"] = webFleetSafeText(str(event["reason"]), 180)
			redactWorkflowEvidence(event, "review")
		}
	}
	m["reason"] = webFleetSafeText(w.Reason, 200)
	m["compatible"] = w.Release == workflowLocalRelease()
	if w.canAdvanceFinal() {
		m["canAdvanceFinal"] = true
	}
	if w.awaitingFirstJointReview() && w.Release != workflowLocalRelease() {
		m["upgradePendingFinal"] = true
		m["reason"] = "程序已更新，请先升级工作流，再恢复组合验证和终审"
	}
	return m
}
func (w *workbench) workflowState(state M) {
	if !isUnlocked() {
		return
	}
	// Listing local work must never trigger a remote connection.
	viewer := state["readOnly"] == true
	if !viewer {
		if nodes, e := registeredNames(); e == nil {
			state["workflowNodes"] = nodes
		}
	}
	if !existsEntry((workflowStore{}).folder("")) {
		return
	}
	rows, e := (workflowStore{}).list()
	if e != nil {
		state["workflowError"] = true
		return
	}
	out := []M{}
	for i := len(rows) - 1; i >= 0; i-- {
		row := workflowView(rows[i])
		if !viewer {
			row["projectId"] = w.rememberProject(rows[i].Root)
		}
		row["storageBytes"] = (workflowStore{}).usage(rows[i].ID)
		out = append(out, row)
	}
	state["workflows"] = out
}
func loadWorkflowStatus(id string) (*workflow, error) {
	if err := workflowRefresh(id); err != nil {
		return nil, err
	}
	return (workflowStore{}).read(id)
}

func workflowStatus(out io.Writer, args []string, load func(string) (*workflow, error)) error {
	summary := len(args) == 2 && args[1] == "--summary"
	if (len(args) != 1 && !summary) || !fleetID.MatchString(args[0]) {
		return errors.New("用法：workflow status ID [--summary]")
	}
	w, err := load(args[0])
	if err != nil {
		if summary {
			return errors.New("无法刷新或读取工作流状态")
		}
		return err
	}
	if summary {
		_, err = io.WriteString(out, workflowSummary(w))
		return err
	}
	return json.NewEncoder(out).Encode(workflowView(w))
}

func workflowCommand(a []string) error {
	if len(a) == 0 {
		return errors.New("请使用 workflow submit、status、pause、resume 等命令，详见 help workflow")
	}
	if !isUnlocked() {
		return errLocked
	}
	if len(a) == 3 && a[0] == "final-accounts" {
		options, err := jointAccountOptions(a[1], a[2])
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(options)
	}
	if len(a) == 1 && a[0] == "discover" {
		root, e := workflowRoot(true)
		if e != nil {
			return e
		}
		plan, e := jointInventory(root)
		if e != nil {
			return e
		}
		return json.NewEncoder(os.Stdout).Encode(plan)
	}
	if a[0] == "schedule" {
		return monitorCommand(a[1:])
	}
	if a[0] == "storage" && len(a) == 1 {
		return storageReport()
	}
	if a[0] == "prune" {
		return workflowPrune(a)
	}
	if a[0] == "status" {
		if len(a) > 1 {
			return workflowStatus(os.Stdout, a[1:], loadWorkflowStatus)
		}
		rows, e := (workflowStore{}).list()
		if e != nil {
			return e
		}
		for _, r := range rows {
			fmt.Println(r.ID, r.Spec.Executor, r.Phase, webFleetSafeText(r.Reason, 100))
		}
		return nil
	}
	exec := len(a) > 1 && a[len(a)-1] == "--execute"
	if exec {
		a = a[:len(a)-1]
	}
	var summary string
	var run func() (string, error)
	var err error
	switch {
	case a[0] == "joint" && len(a) == 2:
		summary, run, err = workflowSubmitPlanAs(workflowSpec{Joint: true, Steps: []workflowStep{{Goal: a[1]}}}, workflowSubmission{path: ".router-joint", execute: exec})
	case a[0] == "submit" && (len(a) == 2 || len(a) == 4 && a[2] == "--id"):
		sub := workflowSubmission{path: a[1], execute: exec}
		if len(a) == 4 {
			sub.id = a[3]
			if sub.id == "" {
				return errors.New("请提供请求编号")
			}
		}
		f, e := os.Open(a[1])
		if e != nil {
			return errors.New("无法读取计划文件")
		}
		defer f.Close()
		raw, e := io.ReadAll(io.LimitReader(f, 32769))
		if e != nil || len(raw) > 32768 {
			return errors.New("工作流计划不可读或超过 32 KiB")
		}
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		var spec workflowSpec
		if d.Decode(&spec) != nil || d.Decode(&struct{}{}) != io.EOF {
			return errors.New("工作流 JSON 格式不正确")
		}
		summary, run, err = workflowSubmitPlanAs(spec, sub)
	case a[0] == "rehearse" && len(a) <= 2:
		executor := "local"
		if len(a) == 2 {
			executor = a[1]
		}
		summary, run, err = workflowSubmitPlan(workflowSpec{Executor: executor, Offline: true, Mode: "custom", Limit: 2, Steps: []workflowStep{{Goal: "A"}, {Goal: "B", Needs: []int{1}}, {Goal: "C", Needs: []int{1}}, {Goal: "D", Needs: []int{2, 3}}}})
	case len(a) == 2 && (slices.Contains([]string{"advance", "retry", "resend", "receive"}, a[0]) || workflowActions[a[0]] != ""):
		summary, run, err = workflowControlPlan("workflow-"+a[0], a[1], 0)
	default:
		return errors.New("参数错误，请查看 help workflow")
	}
	if err != nil {
		return err
	}
	fmt.Println(summary)
	if exec {
		msg, e := run()
		if msg != "" {
			fmt.Println(msg)
		}
		return e
	}
	return nil
}

func redactWorkflowEvidence(row M, findings string) {
	for _, v := range list(row[findings]) {
		f := obj(v)
		if f != nil {
			f["detail"] = webFleetSafeText(str(f["detail"]), 400)
		}
	}
	for _, v := range list(row["checks"]) {
		check := obj(v)
		if check == nil {
			continue
		}
		for _, k := range []string{"criterion", "evidence"} {
			check[k] = webFleetSafeText(str(check[k]), 500)
		}
	}
}
