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

// Join just the requested heads, never the caller's checkout. The resulting
// bundle is also the actual input consumed by downstream development.
func (w *workflow) combine(dir string, needs []int, final bool) (string, []byte, error) {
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
			if e = nodeCheckout(repo, b, j.SHA); e != nil {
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
	if final {
		if _, e = nodePrepare(repo, w.Spec.Offline); e != nil {
			return "", nil, e
		}
		if e = nodeVerify(repo, "full"); e != nil {
			return "", nil, errors.New("联合完整验证失败，请核对各项组合后再重验")
		}
		if nodeRequireClean(repo) != nil {
			return "", nil, errors.New("联合验证修改了文件，无法交付")
		}
		if now, err := nodeGitText(repo, "rev-parse", "HEAD"); err != nil || now != tip {
			return "", nil, errors.New("联合验证期间提交发生变化")
		}
	}
	b, e := nodeBundle(repo)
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
func (w *workflow) integrate(dir string) error {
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
	sha, b, e := w.combine(dir, needs, true)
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
	if n > 0 && n <= len(w.Jobs) && w.Jobs[n-1].Phase == "passed" && w.Spec.Mode != "audit" {
		j := w.Jobs[n-1]
		return stepFile(n), j.SHA, j.Checksum, nil
	}
	if n == 0 && w.Phase == "passed" && w.Verified > 0 && w.Spec.Mode != "audit" {
		return "result", w.SHA, w.Checksum, nil
	}
	return "", "", "", errors.New("尚未取得有效验收结果")
}
func (w *workflow) receive(dir string, n int) error {
	if w.Spec.Offline {
		return errors.New("离线演练不可导入")
	}
	name, sha, sum, e := w.artifact(n)
	if e != nil {
		return e
	}
	if !gitRevision.MatchString(sha) {
		return errors.New("候选版本无效")
	}
	if head, err := nodeGitText(w.Root, "rev-parse", "HEAD"); err != nil || head != w.Base {
		return errors.New("项目基准变化，请在原基准重新接收")
	}
	var b []byte
	if w.Spec.Executor == "fleet" {
		_, b, e = fleetRemote("workflow-result", M{"id": w.ID, "identity": w.identity(), "step": n, "checksum": sum}, nil)
	} else {
		b, e = workflowBundle(dir, name, sum)
	}
	if e != nil {
		return e
	}
	if clusterChecksum(b) != sum {
		return errors.New("接收内容校验失败")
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
