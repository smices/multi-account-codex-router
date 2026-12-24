package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func workflowBundle(dir, name, checksum string) ([]byte, error) {
	b, e := os.ReadFile(filepath.Join(dir, name+".bundle"))
	if e != nil || len(b) == 0 || clusterChecksum(b) != checksum {
		return nil, errors.New("候选或基准包已变化，请重新创建工作流")
	}
	return b, nil
}
func stepFile(n int) string { return fmt.Sprintf("step-%02d", n) }
func workflowFetch(repo, dir string, n int, j workflowJob) error {
	if _, err := workflowBundle(dir, stepFile(n), j.Checksum); err != nil {
		return err
	}
	if _, err := nodeGit(repo, "fetch", "--no-tags", filepath.Join(dir, stepFile(n)+".bundle"), "HEAD"); err != nil {
		return err
	}
	if tip, e := nodeGitText(repo, "rev-parse", "FETCH_HEAD"); e != nil || tip != j.SHA {
		return errors.New("候选提交不匹配")
	}
	return nil
}

// recheckLegacy upgrades only old candidate dependency proofs. It validates
// every affected bundle in an isolated checkout and updates no job until all
// candidates pass the same local quick/full checks.
func (w *workflow) recheckLegacy(dir string) error {
	expected := ""
	for i, job := range w.Jobs {
		if !workflowDependencyFingerprintValid(job.Deps) {
			continue
		}
		if expected == "" {
			expected = job.Deps
		} else if expected != job.Deps {
			return fmt.Errorf("现有候选的依赖环境在第 %d 项与其他步骤不一致", i+1)
		}
	}
	updates := map[int]string{}
	for i, job := range w.Jobs {
		if job.SHA == "" || workflowDependencyFingerprintValid(job.Deps) {
			continue
		}
		if !gitRevision.MatchString(job.SHA) || !gitRevision.MatchString(job.Parent) {
			return fmt.Errorf("第 %d 项候选的提交或父版本记录无效", i+1)
		}
		bundle, err := workflowBundle(dir, stepFile(i+1), job.Checksum)
		if err != nil {
			return fmt.Errorf("第 %d 项候选包校验失败：%w", i+1, err)
		}
		temp, err := os.MkdirTemp("", "router-legacy-recheck-")
		if err != nil {
			return err
		}
		repo := filepath.Join(temp, "candidate")
		checkErr := nodeCheckout(repo, bundle, job.SHA)
		if checkErr == nil {
			var tip, parent string
			tip, checkErr = nodeGitText(repo, "rev-parse", "HEAD")
			if checkErr == nil && tip != job.SHA {
				checkErr = errors.New("检出 SHA 与候选记录不一致")
			}
			if checkErr == nil {
				parent, checkErr = nodeGitText(repo, "rev-parse", "HEAD^")
				if checkErr == nil && parent != job.Parent {
					checkErr = errors.New("候选父提交与记录不一致")
				}
			}
		}
		if checkErr == nil {
			changed, changedErr := nodeProtectedChanged(repo, job.Parent)
			if changedErr != nil {
				checkErr = changedErr
			} else if changed {
				checkErr = errors.New("候选修改了受保护的依赖或验证文件")
			}
		}
		method := ""
		if checkErr == nil {
			method, checkErr = nodePrepare(repo, w.Spec.Offline)
		}
		deps := ""
		if checkErr == nil {
			deps, checkErr = jointFingerprint(repo, w.Spec.Offline, method, w.Spec.Plan)
		}
		if checkErr == nil {
			checkErr = nodeRequireClean(repo)
		}
		for _, level := range []string{"quick", "full"} {
			if checkErr != nil {
				break
			}
			before, fingerprintErr := nodeFingerprint(repo)
			if fingerprintErr != nil {
				checkErr = fingerprintErr
				break
			}
			if checkErr = nodeVerifyStage(repo, level, level == "quick"); checkErr != nil {
				break
			}
			after, fingerprintErr := nodeFingerprint(repo)
			if fingerprintErr != nil || before != after {
				checkErr = errors.New("验证期间候选文件发生变化")
				break
			}
			verifiedDeps, fingerprintErr := jointFingerprint(repo, w.Spec.Offline, method, w.Spec.Plan)
			if fingerprintErr != nil || verifiedDeps != deps {
				checkErr = errors.New("验证期间依赖环境发生变化")
				break
			}
			if checkErr = nodeRequireClean(repo); checkErr != nil {
				break
			}
		}
		if checkErr == nil {
			tip, tipErr := nodeGitText(repo, "rev-parse", "HEAD")
			parent, parentErr := nodeGitText(repo, "rev-parse", "HEAD^")
			if tipErr != nil || parentErr != nil || tip != job.SHA || parent != job.Parent {
				checkErr = errors.New("复验期间候选提交或父版本发生变化")
			}
		}
		if removeErr := os.RemoveAll(temp); checkErr == nil && removeErr != nil {
			checkErr = removeErr
		}
		if checkErr != nil {
			return fmt.Errorf("第 %d 项旧候选复验失败：%w", i+1, checkErr)
		}
		if expected != "" && expected != deps {
			return fmt.Errorf("第 %d 项旧候选依赖环境与其他步骤不一致", i+1)
		}
		expected = deps
		updates[i] = deps
	}
	for i, deps := range updates {
		w.Jobs[i].Deps = deps
	}
	return nil
}

// Join just the requested heads, never the caller's checkout. The resulting
// bundle is also the actual input consumed by downstream development.
func (w *workflow) combine(dir string, needs []int, final bool, emitters ...consoleEmit) (string, []byte, error) {
	if len(needs) == 0 {
		b, e := workflowBundle(dir, "source", w.Digest)
		return w.Base, b, e
	}
	temp, e := os.MkdirTemp("", "router-join-")
	if e != nil {
		return "", nil, e
	}
	defer os.RemoveAll(temp)
	repo := filepath.Join(temp, "project")
	for index, n := range needs {
		j := w.Jobs[n-1]
		if j.Phase != "passed" || !gitRevision.MatchString(j.SHA) {
			return "", nil, errors.New("前序任务未通过审核")
		}
		if index == 0 {
			b, err := workflowBundle(dir, stepFile(n), j.Checksum)
			if err != nil {
				return "", nil, err
			}
			if w.Spec.Plan != nil && w.Spec.Plan.Tagged {
				if e = nodeCheckoutTag(repo, b, j.SHA, "develop", j.SHA, ""); e == nil {
					e = importJointReceipt(repo, "review", j.SHA, j.Deps, j.GitReview)
				}
			} else {
				e = nodeCheckout(repo, b, j.SHA)
			}
			if e != nil {
				return "", nil, e
			}
		} else if e = workflowFetch(repo, dir, n, j); e != nil {
			return "", nil, e
		}
		if actual, err := nodeGitText(repo, "rev-parse", j.SHA+"^"); err != nil || actual != j.Parent {
			return "", nil, errors.New("上游提交的父版本不一致")
		}
		if _, err := nodeGit(repo, "merge-base", "--is-ancestor", w.Base, j.SHA); err != nil {
			return "", nil, errors.New("上游提交已偏离项目基准")
		}
		if index != 0 {
			if _, err := nodeGit(repo, "merge", "--no-edit", j.SHA); err != nil {
				return "", nil, fmt.Errorf("合并第 %d 项时发生冲突，请分别接收候选并解决冲突", n)
			}
		}
	}
	tip, e := nodeGitText(repo, "rev-parse", "HEAD")
	if e != nil {
		return "", nil, e
	}
	if w.Spec.Joint {
		if e = jointGuard(repo, w.Base, tip, w.Spec.Plan); e != nil {
			return "", nil, e
		}
	}
	if final {
		method, prepareErr := nodePrepare(repo, w.Spec.Offline)
		if prepareErr != nil {
			return "", nil, prepareErr
		}
		deps, fingerprintErr := jointFingerprint(repo, w.Spec.Offline, method, w.Spec.Plan)
		if fingerprintErr != nil {
			return "", nil, fingerprintErr
		}
		for i, job := range w.Jobs {
			if !workflowDependencyFingerprintValid(job.Deps) {
				return "", nil, fmt.Errorf("第 %d 项候选的依赖证据为旧格式或缺失，无法确认环境一致，请重新创建候选", i+1)
			}
			if job.Deps != deps {
				return "", nil, fmt.Errorf("最终联合验证依赖环境与第 %d 项候选阶段不一致（锁文件、准备脚本或工具链版本不同）", i+1)
			}
		}
		if e = nodeVerify(repo, "full", emitters...); e != nil {
			return "", nil, errors.New("联合完整验证失败，请核对各项组合后再重验")
		}
		verifiedDeps, verifyFingerprintErr := jointFingerprint(repo, w.Spec.Offline, method, w.Spec.Plan)
		if verifyFingerprintErr != nil || verifiedDeps != deps {
			return "", nil, errors.New("联合验证期间依赖环境发生变化")
		}
		if nodeRequireClean(repo) != nil {
			return "", nil, errors.New("联合验证修改了文件，无法交付")
		}
		if now, err := nodeGitText(repo, "rev-parse", "HEAD"); err != nil || now != tip {
			return "", nil, errors.New("联合验证期间提交发生变化")
		}
	}
	var refs []string
	if w.Spec.Plan != nil && w.Spec.Plan.Tagged {
		refs = []string{jointTag("review", tip)}
	}
	b, e := nodeBundle(repo, refs...)
	return tip, b, e
}
func (w *workflow) input(dir string, i int) ([]byte, error) {
	j := &w.Jobs[i]
	if len(w.Spec.Steps[i].Needs) == 0 {
		j.Parent = w.Base
		j.Source = w.Digest
		return workflowBundle(dir, "source", w.Digest)
	}
	name := stepFile(i+1) + "-input"
	if j.Source != "" {
		return workflowBundle(dir, name, j.Source)
	}
	tip, b, e := w.combine(dir, w.Spec.Steps[i].Needs, false)
	if e != nil {
		return nil, e
	}
	if e = atomicWrite(filepath.Join(dir, name+".bundle"), b, 0600); e != nil {
		return nil, e
	}
	j.Parent, j.Source = tip, clusterChecksum(b)
	return b, nil
}
func (w *workflow) integrate(dir string, emitters ...consoleEmit) error {
	w.SHA, w.Checksum, w.Verified = "", "", 0
	if w.Spec.Mode == "audit" {
		w.SHA, w.Verified = w.Base, time.Now().Unix()
		return nil
	}
	// Merge descendants before ancestors where possible. Validate all parents,
	// including non-leaf steps, even when the merge would be a no-op.
	needs := make([]int, 0, len(w.Jobs))
	for i := len(w.Jobs); i > 0; i-- {
		needs = append(needs, i)
	}
	sha, b, e := w.combine(dir, needs, true, emitters...)
	if e != nil {
		return e
	}
	if e = atomicWrite(filepath.Join(dir, "result.bundle"), b, 0600); e != nil {
		return e
	}
	w.SHA, w.Checksum, w.Verified = sha, clusterChecksum(b), time.Now().Unix()
	return nil
}
func (w *workflow) artifact(n int) (string, string, string, error) {
	if w.Spec.Joint && (n != 0 || (w.Root != "" || w.Spec.FinalPolicy != nil) && !w.jointApproved()) {
		return "", "", "", errors.New("联合开发只可接收终审通过的整组候选")
	}
	if n > 0 && n <= len(w.Jobs) && w.Jobs[n-1].Phase == "passed" && w.Spec.Mode != "audit" {
		j := w.Jobs[n-1]
		return stepFile(n), j.SHA, j.Checksum, nil
	}
	if n == 0 && w.Phase == "passed" && w.Verified > 0 && w.Spec.Mode != "audit" {
		return "result", w.SHA, w.Checksum, nil
	}
	return "", "", "", errors.New("尚未取得有效验收结果")
}
func (w *workflow) resultBundle(dir string, n int) ([]byte, error) {
	name, _, sum, e := w.artifact(n)
	if e != nil {
		return nil, e
	}
	var b []byte
	if w.Spec.Executor == "fleet" {
		_, b, e = fleetRemote("workflow-result", M{"id": w.ID, "identity": w.identity(), "step": n, "checksum": sum}, nil)
	} else {
		b, e = workflowBundle(dir, name, sum)
	}
	if e != nil {
		return nil, e
	}
	if clusterChecksum(b) != sum {
		return nil, errors.New("接收内容校验失败")
	}
	return b, nil
}
func (w *workflow) receive(dir string, n int) error {
	if w.Spec.Offline {
		return errors.New("离线演练不可导入")
	}
	name, sha, _, e := w.artifact(n)
	if e != nil {
		return e
	}
	if !gitRevision.MatchString(sha) {
		return errors.New("候选版本无效")
	}
	if w.Spec.Joint {
		if !w.jointApproved() {
			return errors.New("尚未取得终审通过回执")
		}
		b, err := w.resultBundle(dir, n)
		if err != nil {
			return err
		}
		plan, err := discoverJoint(w.Root, w.Spec.Selected)
		if err == nil && w.Spec.Plan != nil {
			plan.Tagged = w.Spec.Plan.Tagged
		}
		if err != nil || mustJSON(plan) != mustJSON(w.Spec.Plan) {
			return errors.New("工作区已变化，请重新预览")
		}
		refs, err := jointReceive(w.Root, w.ID, w.Base, sha, b, plan, w)
		if err != nil {
			return err
		}
		w.Final.Branches, w.Imported = refs, true
		return nil
	}
	if w.Spec.Inspection {
		if err := w.checkProjectSource(); err != nil {
			return err
		}
	} else if head, err := nodeGitText(w.Root, "rev-parse", "HEAD"); err != nil || head != w.Base {
		return errors.New("项目基准变化，请在原基准重新接收")
	}
	b, e := w.resultBundle(dir, n)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp("", "router-receive-*.bundle")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(b)
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	if _, e = nodeGit(w.Root, "fetch", "--no-write-fetch-head", "--no-tags", f.Name(), "HEAD"); e != nil {
		return e
	}
	if _, e = nodeGit(w.Root, "merge-base", "--is-ancestor", w.Base, sha); e != nil {
		return errors.New("候选提交与原基准不符")
	}
	ref := "refs/heads/router/workflow-" + w.ID
	if n > 0 {
		ref += "-" + name
	}
	if _, e = nodeGit(w.Root, "update-ref", ref, sha, strings.Repeat("0", 40)); e != nil {
		return errors.New("候选分支已存在或无法导入，请检查本地分支")
	}
	if n == 0 {
		w.Imported = true
	}
	return nil
}
