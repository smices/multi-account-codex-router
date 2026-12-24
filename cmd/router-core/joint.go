package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func workflowRoot(joint bool) (string, error) {
	if !joint {
		return repoTop()
	}
	dir, e := os.Getwd()
	if e != nil {
		return "", e
	}
	dir, e = filepath.EvalSymlinks(dir)
	if e != nil {
		return "", e
	}
	if top, err := nodeGitText(dir, "rev-parse", "--show-toplevel"); err == nil && top != "" {
		return top, nil
	}
	return dir, nil
}

func (w *workflow) validateJointSource() error {
	if w.Spec.Plan == nil {
		return errors.New("联合开发缺少仓库清单")
	}
	plan, err := discoverJoint(w.Root, w.Spec.Selected)
	if err != nil {
		return err
	}
	plan.Tagged = w.Spec.Plan.Tagged
	if mustJSON(plan) != mustJSON(w.Spec.Plan) {
		return errors.New("仓库、链接目标、基准或验证方式已变化，请重新预览联合开发")
	}
	return nil
}

// The browser and CLI may choose names. Only the controller resolves the
// repositories, verification entry points and revisions in the approval.
func submitJoint(spec workflowSpec, submission workflowSubmission) (string, func() (string, error), error) {
	if spec.Plan != nil {
		return "", nil, errors.New("联合开发清单只能由本机生成")
	}
	if spec.Executor == "" {
		spec.Executor = "fleet"
	}
	if spec.Mode == "" {
		spec.Mode = "parallel"
	}
	if spec.Limit == 0 {
		spec.Limit = 1
	}
	if spec.Developer == "" && spec.Reviewer == "" {
		names, e := registeredNames()
		if e != nil || len(names) != 2 {
			return "", nil, errors.New("联合开发需要两台已登记的执行节点")
		}
		spec.Developer, spec.Reviewer = names[0], names[1]
	}
	root, e := workflowRoot(true)
	if e != nil {
		return "", nil, e
	}
	plan, e := discoverJoint(root, spec.Selected)
	if e != nil {
		return "", nil, e
	}
	plan.Tagged = true
	spec.Plan = plan
	if e = spec.normalize(); e != nil {
		return "", nil, e
	}
	binding, e := workflowBinding(spec)
	if e != nil {
		return "", nil, e
	}
	pin := digest(mustJSON(plan))
	id, e := submission.bind(root, pin, binding, spec)
	if e != nil {
		return "", nil, e
	}
	var text strings.Builder
	kind := "单仓库"
	if plan.Aggregate {
		kind = "聚合项目"
	}
	fmt.Fprintf(&text, "联合开发 · %s · %s\n%s 开发 → %s 独立审核 → ", kind, id, spec.Developer, spec.Reviewer)
	if p := spec.FinalPolicy; p != nil {
		model := p.Model
		if model == "" {
			model = "账号默认模型"
		}
		if p.Mode == "auto" {
			text.WriteString("本机优先，控制端失联满 10 分钟后允许接管。")
		} else {
			text.WriteString("指定节点终审。")
		}
		account := "自动选择独立账号"
		if p.Account > 0 {
			account = fmt.Sprintf("独立账号 #%d", p.Account)
		}
		fmt.Fprintf(&text, "常驻调度器授权 %s（%s，%s）完整验证并只读终审。仅执行已确认快照，离线也可调用模型。账号与开发或审核重复时不执行。\n", p.Node, account, model)
	} else {
		text.WriteString("本机完整验证和 Codex 终审\n")
	}
	for _, r := range plan.Repos {
		role := "可修改"
		if r.ReadOnly {
			role = "只读依赖"
			if r.Verify == "" {
				r.Verify = "由使用方验证"
			}
		}
		fmt.Fprintf(&text, "%s · %s · %.12s · %s\n", r.Name, role, r.Base, r.Verify)
		if len(r.Omitted) > 0 {
			fmt.Fprintf(&text, "  不传送本机技能链接 %s\n", strings.Join(r.Omitted, "、"))
		}
		for _, m := range r.Modules {
			fmt.Fprintf(&text, "  只读子模块 %s · %.12s\n", m.Name, m.Base)
		}
	}
	fmt.Fprintln(&text, webFleetSafeText(spec.Steps[0].Goal, 1000))
	for _, c := range spec.Steps[0].Criteria {
		fmt.Fprintln(&text, "·", webFleetSafeText(c, 500))
	}
	text.WriteString("确认后向两台节点发送上列仓库的已提交快照和任务要求。各阶段用 Git 标签交接，审核和终审单独提交回执。准备依赖、执行项目脚本并调用模型，模型可能收到项目内容。审核和终审各最多自动退回两次。终审通过后仍须单独接收候选分支，不自动合并或推送。")
	return text.String(), func() (string, error) {
		if !isUnlocked() {
			return "", errLocked
		}
		if b, e := workflowBinding(spec); e != nil || b != binding {
			return "", errors.New("调度节点已变化，请重新预览")
		}
		if dir, err := workflowRoot(true); err != nil || dir != root {
			return "", errors.New("项目目录已变化，请重新预览")
		}
		w := &workflow{Root: root, Spec: spec}
		if err := w.validateJointSource(); err != nil {
			return "", err
		}
		base, body, err := jointSource(root, plan)
		if err != nil {
			return "", err
		}
		if err = w.validateJointSource(); err != nil {
			return "", err
		}
		release, prior, err := submission.reserve(id, root, base, binding, spec)
		if err != nil || prior != "" {
			return prior, err
		}
		defer release()
		w = newWorkflow(id, root, binding, base, spec, body)
		if err = (workflowStore{}).dispatch(w, body); err != nil {
			return "", err
		}
		if w.Spec.FinalPolicy != nil {
			return "联合开发 " + id + " 已交给常驻调度器。可按已确认策略在控制端离线时完成终审。", nil
		}
		return "联合开发 " + id + " 已交给双机。请保持本机调度器可在解锁后执行终审。", nil
	}, nil
}

// finish records the job SHA and bundle only after accepting a quick receipt.
// Reuse that receipt for the same candidate at both review stages.
func (w *workflow) jointReviewGoal(sha string) string {
	goal := w.Spec.Steps[0].Goal
	if !w.Spec.Joint || w.Spec.Offline || len(w.Jobs) != 1 || !gitRevision.MatchString(sha) {
		return goal
	}
	j := &w.Jobs[0]
	if j.SHA != sha || !sha256Pattern.MatchString(j.Checksum) || !workflowDependencyFingerprintPattern.MatchString(j.Deps) {
		return goal
	}
	return goal + fmt.Sprintf("\nRouter 已核对开发端 %.12s 的回执，候选内容通过了 scripts/verify quick。", sha)
}

func jointInstructions(p *jointPlan) string {
	if !p.Aggregate && len(p.Repos) == 1 && !p.Repos[0].ReadOnly {
		return "这是单仓库快照。只可修改 " + p.Repos[0].Name + " 目录内任务允许的文件，验证入口只读。核对仓内接口、调用方和任务明确要求的外部契约。不要再次派单。\n"
	}
	var names []string
	for _, r := range p.Repos {
		if !r.ReadOnly {
			names = append(names, r.Name)
		}
	}
	return "这是同一份跨仓库快照。只可修改以下目录中的业务代码和测试：" + strings.Join(names, "、") + "。其他仓库与验证入口只读。核对跨仓库接口和调用方兼容性。不要再次派单。\n"
}
