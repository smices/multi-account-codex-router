package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// A receipt is an incremental Git bundle with just one new commit and its tag.
// Its prerequisite is the exact candidate. The reviewed tree never changes.
type jointGitReceipt struct {
	Commit string `json:"commit"`
	Bundle []byte `json:"bundle"`
}

var errJointTag = errors.New("联合开发 Git 标签缺失或与候选、验收回执不一致")

func jointTag(stage, sha string) string {
	return "refs/tags/jbot/" + stage + "/" + sha
}

func createJointTag(repo, stage, sha, target string) (string, error) {
	if !gitRevision.MatchString(sha) || !gitRevision.MatchString(target) {
		return "", errJointTag
	}
	ref := jointTag(stage, sha)
	if _, err := nodeGit(repo, "update-ref", ref, target, strings.Repeat("0", 40)); err != nil {
		return "", errJointTag
	}
	return ref, nil
}

func jointCodeBundle(repo, stage, sha string, tagged bool) ([]byte, error) {
	if !tagged {
		return nodeBundle(repo)
	}
	ref, err := createJointTag(repo, stage, sha, sha)
	if err != nil {
		return nil, err
	}
	return nodeBundle(repo, ref)
}

func jointReceiptMessage(stage, sha, deps string) string {
	return fmt.Sprintf("JBotCoder %s passed\n\nCandidate: %s\nEnvironment: %s\nFull: passed", stage, sha, deps)
}

func makeJointReceipt(repo, stage, sha, deps string) (*jointGitReceipt, error) {
	if !gitRevision.MatchString(sha) || !workflowDependencyFingerprintPattern.MatchString(deps) {
		return nil, errJointTag
	}
	commit, err := nodeGitText(repo, "commit-tree", sha+"^{tree}", "-p", sha, "-m", jointReceiptMessage(stage, sha, deps))
	if err != nil {
		return nil, err
	}
	ref, err := createJointTag(repo, stage, sha, commit)
	if err != nil {
		return nil, err
	}
	data, err := nodeBundleRefs(repo, ref, "^"+sha)
	if err != nil {
		return nil, err
	}
	r := &jointGitReceipt{Commit: commit, Bundle: data}
	if !r.valid() {
		return nil, errJointTag
	}
	return r, nil
}

func (r *jointGitReceipt) valid() bool {
	return r != nil && gitRevision.MatchString(r.Commit) && len(r.Bundle) > 0 && len(r.Bundle) <= 8192
}

func readJointReceipt(v any) (*jointGitReceipt, error) {
	var r jointGitReceipt
	if unpackRow(v, &r) != nil || !r.valid() {
		return nil, errJointTag
	}
	return &r, nil
}

// Fetch only the expected ref into a fresh checkout. Never force a tag update.
func importJointReceipt(repo, stage, sha, deps string, r *jointGitReceipt) error {
	if !r.valid() || !gitRevision.MatchString(sha) {
		return errJointTag
	}
	file, err := os.CreateTemp(filepath.Dir(repo), ".receipt-*.bundle")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(r.Bundle)
	if e := file.Close(); err != nil || e != nil {
		return errJointTag
	}
	if _, err = nodeGit(repo, "bundle", "verify", file.Name()); err != nil {
		return errJointTag
	}
	ref := jointTag(stage, sha)
	if _, err = nodeGit(repo, "fetch", "--no-tags", "--no-write-fetch-head", file.Name(), ref+":"+ref); err != nil {
		return errJointTag
	}
	return checkoutJointTag(repo, stage, sha, r.Commit, deps)
}

// A reviewer signs off by committing the same tree with a single parent. Use
// that parent as HEAD so checks and later approvals keep the developer's SHA.
func checkoutJointTag(repo, stage, sha, target, deps string) error {
	if !gitRevision.MatchString(sha) || !gitRevision.MatchString(target) {
		return errJointTag
	}
	ref := jointTag(stage, sha)
	got, e := nodeGitText(repo, "rev-parse", "--verify", ref)
	if e != nil || got != target {
		return errJointTag
	}
	switch stage {
	case "source", "develop":
		if target != sha {
			return errJointTag
		}
	case "review", "final":
		if !workflowDependencyFingerprintPattern.MatchString(deps) {
			return errJointTag
		}
		tree, err := nodeGitText(repo, "rev-parse", sha+"^{tree}")
		record, e := nodeGitText(repo, "show", "-s", "--format=%T%n%P%n%B", ref)
		if err != nil || e != nil || record != tree+"\n"+sha+"\n"+jointReceiptMessage(stage, sha, deps) {
			return errJointTag
		}
		ref += "^1"
	default:
		return errJointTag
	}
	if _, err := nodeGit(repo, "checkout", "--detach", ref); err != nil {
		return errJointTag
	}
	head, err := nodeGitText(repo, "rev-parse", "HEAD")
	if err != nil || head != sha {
		return errJointTag
	}
	return nil
}

func (w *workflow) attachReviewTag(req M) {
	if w.Spec.Plan == nil || !w.Spec.Plan.Tagged {
		return
	}
	req["jointFinal"] = true
	if len(w.Jobs) == 1 && w.Jobs[0].GitReview.valid() {
		req["reviewCommit"] = w.Jobs[0].GitReview.Commit
		req["reviewDeps"] = w.Jobs[0].Deps
	}
}

// Keep the original handoff history in the native repo only for a single
// project. An aggregate's synthetic Git history contains other projects.
func jointHandoffRefs(synthetic, tmp string, item *jointReceiveRepo, w *workflow) error {
	prefix := "refs/tags/jbot/" + w.ID + "/"
	item.tags = map[string]string{prefix + "base": item.plan.Base, prefix + "accepted": item.commit}
	if w.Spec.Plan.Aggregate {
		return nil
	}
	base, tip := w.Base, w.SHA
	history, err := nodeGitText(synthetic, "rev-list", "--parents", "-n", "2", tip)
	if err != nil || history != tip+" "+base+"\n"+base {
		return errJointTag
	}
	refs := []string{jointTag("review", tip), jointTag("final", tip)}
	bundle := filepath.Join(tmp, "handoff.bundle")
	if _, err = nodeGit(synthetic, "bundle", "create", bundle, refs[0], refs[1]); err != nil {
		return err
	}
	if _, err = nodeGit(item.path, "fetch", "--no-write-fetch-head", "--no-tags", bundle, refs[0], refs[1]); err != nil {
		return err
	}
	item.tags[prefix+"source"] = base
	item.tags[prefix+"develop"] = tip
	item.tags[prefix+"review"] = w.Jobs[0].GitReview.Commit
	item.tags[prefix+"final"] = w.Final.GitFinal.Commit
	return nil
}

// One reference transaction publishes a branch and its tags. Replays verify
// existing references and never move them. Rollback owns only newly created refs.
func jointPublishRefs(item *jointReceiveRepo, branch string) error {
	var batch strings.Builder
	item.created = make(map[string]string)
	if item.exists {
		fmt.Fprintf(&batch, "verify %s %s\n", branch, item.commit)
	} else {
		fmt.Fprintf(&batch, "create %s %s\n", branch, item.commit)
		item.created[branch] = item.commit
	}
	for ref, want := range item.tags {
		if got, err := nodeGitText(item.path, "rev-parse", "--verify", ref); err == nil {
			if got != want {
				return errJointTag
			}
			fmt.Fprintf(&batch, "verify %s %s\n", ref, want)
		} else {
			fmt.Fprintf(&batch, "create %s %s\n", ref, want)
			item.created[ref] = want
		}
	}
	_, err := jointGitInput(item.path, []byte(batch.String()), "update-ref", "--no-deref", "--stdin")
	return err
}
