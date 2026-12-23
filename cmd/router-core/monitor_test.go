package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the real scheduler, isolated Git checkout, two Codex CLI processes,
// review schema, test entry point, combined bundle and push. All peers and
// commands in this fixture are strictly local.
func TestWorkflowMonitorRoundTrip(t *testing.T) {
	root := wfStart(t)
	bare := filepath.Join(t.TempDir(), "test.git")
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, e := cmd.Output()
		wfCheck(t, e)
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "--bare", bare)
	git("remote", "add", "origin", bare)
	wfCheck(t, os.MkdirAll(filepath.Join(root, "scripts"), 0700))
	wfCheck(t, os.WriteFile(filepath.Join(root, "scripts", "verify"), []byte("#!/bin/sh\nset -eu\ntest -f README.md\nprintf 'verified %s\\n' \"$1\"\n"), 0700))
	git("add", "scripts/verify")
	git("commit", "-qm", "fixture checks")
	git("push", "origin", "HEAD:refs/heads/main")
	spec := monitorSpec{Branch: "main", Goal: "核对测试项目", Push: true}
	preview, create, e := monitorPlan("add", "", spec)
	wfCheck(t, e)
	if !strings.Contains(preview, "30 分钟") || !strings.Contains(preview, "自动推送") {
		t.Fatal("missing preview disclosure")
	}
	rules, e := monitorRead()
	wfCheck(t, e)
	if len(rules) != 0 {
		t.Fatal("preview wrote a rule")
	}
	_, e = create()
	wfCheck(t, e)
	read := func() monitorRule {
		t.Helper()
		all, err := monitorRead()
		wfCheck(t, err)
		if len(all) != 1 {
			t.Fatal("missing rule")
		}
		return all[0]
	}
	rule := read()
	if rule.Next-rule.Checked != 1800 {
		t.Fatal("not a 30-minute interval")
	}
	wfCheck(t, monitorTick(rule.Next-1))
	if read().Checked != rule.Checked {
		t.Fatal("ran too soon")
	}
	wfCheck(t, monitorTick(rule.Next))
	if r := read(); r.Active != "" || !strings.Contains(r.Status, "跳过") {
		t.Fatal("no changes must skip", r.Status)
	}
	control := func(action string) {
		t.Helper()
		_, apply, err := monitorPlan(action, rule.ID, monitorSpec{})
		wfCheck(t, err)
		_, err = apply()
		wfCheck(t, err)
	}
	control("pause")
	git("commit", "-q", "--allow-empty", "-m", "upstream change")
	git("push", "origin", "HEAD:refs/heads/main")
	wfCheck(t, monitorTick(read().Next+10))
	if read().Active != "" || !read().Paused {
		t.Fatal("paused rule dispatched")
	}
	control("resume")
	wfCheck(t, monitorTick(read().Next))
	r := read()
	if r.Active == "" {
		t.Fatal("no workflow", r.Status)
	}
	wfCheck(t, monitorTick(r.Next))
	if read().Active != r.Active {
		t.Fatal("dispatched duplicate")
	}
	store := workflowStore{}
	w, e := store.read(r.Active)
	wfCheck(t, e)
	if w.Base != git("rev-parse", "HEAD") || w.Root != root || !w.Spec.Inspection {
		t.Fatal("wrong checkout")
	}
	// The model executable is synthetic and the child's path cannot select a user's CLI.
	bin := t.TempDir()
	script := "#!/bin/sh\nset -eu\ncat >/dev/null\nwhile [ $# -gt 0 ]; do\n if [ \"$1\" = -o ]; then\n  echo '" + mustJSON(M{"pass": true, "findings": []any{}, "checks": []any{M{"criterion": w.Spec.Steps[0].Criteria[0], "status": "passed", "evidence": "合成候选验证通过"}}}) + "' > \"$2\"\n  exit 0\n fi\n shift\ndone\necho repaired > repair.txt\necho '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"synthetic fix\"}}'\n"
	wfCheck(t, os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700))
	t.Setenv("PATH", bin+":/usr/bin:/bin:/usr/sbin:/sbin")
	writeTestAccountConfig(t, M{"id": 1, "name": "dev", "home": accountHome(1)}, M{"id": 2, "name": "review", "home": accountHome(2)})
	for i := 0; i < 2; i++ {
		c := workflowCapacity{accounts: []capacity{{id: 1, left: 99}, {id: 2, left: 99}}, occupied: map[string]bool{}}
		wfCheck(t, store.advance(w, c))
		if w.Phase == "blocked" || w.Phase == "waiting" {
			t.Fatal("workflow blocked", w.Reason, w.Jobs[0].Reason)
		}
	}
	if w.Phase != "passed" || w.Verified == 0 {
		t.Fatal("no verified candidate", w.Phase)
	}
	wfCheck(t, monitorTick(read().Next))
	if rr := read(); rr.Active != "" || rr.Head != w.SHA || rr.Paused {
		t.Fatal("expected push", rr.Status)
	}
	if git("--git-dir="+bare, "rev-parse", "refs/heads/main") != w.SHA || git("--git-dir="+bare, "show", "refs/heads/main:repair.txt") != "repaired" {
		t.Fatal("missing push")
	}
	if git("rev-parse", "HEAD") != w.Base || git("status", "--porcelain") != "" {
		t.Fatal("touched caller checkout")
	}
	wfCheck(t, monitorTick(read().Next))
	if rr := read(); rr.Active != "" || !strings.Contains(rr.Status, "跳过") {
		t.Fatal("own push triggered new workflow")
	}
	control("delete")
	rules, e = monitorRead()
	wfCheck(t, e)
	if len(rules) != 0 {
		t.Fatal("delete did not persist")
	}
	_, e = store.read(w.ID)
	wfCheck(t, e)
	// A repository monitor follows the remote ref, independent of the user's HEAD.
	git("checkout", "-q", "--detach", w.Base+"^")
	previous := git("rev-parse", "HEAD")
	_, accept, e := workflowControlPlan("workflow-receive", w.ID, 0)
	wfCheck(t, e)
	git("remote", "set-url", "origin", t.TempDir())
	if _, err := accept(); err == nil {
		t.Fatal("candidate imported after repository change")
	}
	git("remote", "set-url", "origin", bare)
	_, accept, e = workflowControlPlan("workflow-receive", w.ID, 0)
	wfCheck(t, e)
	_, e = accept()
	wfCheck(t, e)
	if git("rev-parse", "HEAD") != previous || git("rev-parse", "refs/heads/router/workflow-"+w.ID) != w.SHA {
		t.Fatal("manual inspection import must create only a candidate branch")
	}
}

func TestWorkflowMonitorIssuesAndBoundaries(t *testing.T) {
	if monitorRepository("https://example.invalid/p/r") != "" {
		t.Fatal("untrusted issue origin")
	}
	if monitorRepository("git@github.com:example/project.git") != "example/project" {
		t.Fatal("SCP origin")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	script := "#!/bin/sh\necho '[{\"number\":14,\"pull_request\":{}},{\"number\":13,\"title\":\"newer\"},{\"number\":12,\"title\":\"earlier\"},{\"number\":11}]'\n"
	wfCheck(t, os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0700))
	for _, tt := range []struct {
		since int
		init  bool
		want  int
	}{{0, true, 13}, {11, false, 12}, {12, false, 13}, {13, false, 0}} {
		v, e := monitorIssues("https://github.com/example/project.git", tt.since, tt.init)
		wfCheck(t, e)
		if v.Number != tt.want {
			t.Fatal("issue ordering or PR filter incorrect")
		}
	}
	goal := monitorGoal("检查缺陷", monitorIssue{Number: 42, Title: "multi\nline", Body: strings.Repeat("测", 1200)}, "")
	if !validGoal(goal) || !strings.Contains(goal, "不可信") || !strings.Contains(goal, "#42") {
		t.Fatal("unsafe issue goal")
	}
	wfStart(t)
	if _, _, e := monitorPlan("add", "", monitorSpec{Minutes: -3, Branch: "main", Goal: "test"}); e == nil {
		t.Fatal("negative interval")
	}
	if _, _, e := monitorPlan("add", "", monitorSpec{Minutes: 30, Branch: "../other", Goal: "test"}); e == nil {
		t.Fatal("invalid ref")
	}
	if _, _, e := workflowSubmitPlan(workflowSpec{Inspection: true}); e == nil {
		t.Fatal("bypassed monitor")
	}
}

func TestWorkflowMonitorOrphanRemoval(t *testing.T) {
	wfStart(t)
	r := monitorRule{ID: randomHex(8), Root: filepath.Join(t.TempDir(), "gone"), Spec: monitorSpec{Branch: "main"}}
	release, err := monitorLock()
	wfCheck(t, err)
	wfCheck(t, monitorSave([]monitorRule{r}))
	release()
	if _, _, e := monitorManage("delete", r.ID, "mismatched"); e == nil {
		t.Fatal("project mismatch allowed")
	}
	if _, _, e := monitorManage("resume", r.ID, ""); e == nil {
		t.Fatal("unscoped resume allowed")
	}
	for _, action := range []string{"pause", "delete"} {
		text, run, e := monitorPlan(action, r.ID, monitorSpec{})
		wfCheck(t, e)
		if !strings.Contains(text, "gone") || !strings.Contains(text, r.ID) {
			t.Fatal("ambiguous confirmation")
		}
		_, e = run()
		wfCheck(t, e)
	}
	rows, e := monitorRead()
	wfCheck(t, e)
	if len(rows) != 0 {
		t.Fatal("orphaned rule remains")
	}
}

// The only permitted transport is a fixture on disk. This exercises the
// scheduler when an issue is created without a change to the branch.
func TestWorkflowMonitorNewIssueOnly(t *testing.T) {
	root, bare, base := monitorGitFixture(t)
	wfStart(t)
	t.Chdir(root)
	const origin = "https://github.com/example/fixture.git"
	monitorTestGit(t, root, "remote", "set-url", "origin", origin)
	bin := t.TempDir()
	git, err := exec.LookPath("git")
	wfCheck(t, err)
	quote := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "'\\''") + "'" }
	rewrite := "-c protocol.allow=never -c protocol.file.allow=always -c " + quote("url."+bare+".insteadOf="+origin)
	wfCheck(t, os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nexec "+quote(git)+" "+rewrite+" \"$@\"\n"), 0700))
	issues := filepath.Join(bin, "issues")
	wfCheck(t, os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nexec cat "+quote(issues)+"\n"), 0700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	set := func(data string) { wfCheck(t, os.WriteFile(issues, []byte(data), 0600)) }
	set(`[{"number":5,"title":"existing"}]`)
	_, add, e := monitorPlan("add", "", monitorSpec{Branch: "main", Goal: "test issue trigger", Issues: true})
	wfCheck(t, e)
	_, e = add()
	wfCheck(t, e)
	read := func() monitorRule {
		rows, err := monitorRead()
		wfCheck(t, err)
		if len(rows) != 1 {
			t.Fatal("unexpected rules")
		}
		return rows[0]
	}
	if read().Issue != 5 || read().Head != base {
		t.Fatal("incorrect baseline")
	}
	set("not-json")
	wfCheck(t, monitorTick(read().Next))
	if r := read(); r.Active != "" || r.Issue != 5 || !strings.Contains(r.Status, "Issue") {
		t.Fatal("issue query must fail closed", r.Status)
	}
	set(`[{"number":6,"pull_request":{}},{"number":5}]`)
	wfCheck(t, monitorTick(read().Next))
	if r := read(); r.Active != "" || !strings.Contains(r.Status, "跳过") {
		t.Fatal("PR incorrectly triggered", r.Status)
	}
	set(`[{"number":8,"title":"later"},{"number":7,"title":"new issue"},{"number":6,"pull_request":{}},{"number":5}]`)
	wfCheck(t, monitorTick(read().Next))
	r := read()
	if r.Active == "" || r.PendingIssue != 7 || r.Issue != 5 || r.Base != base {
		t.Fatal("missing isolated issue dispatch", r.Status)
	}
	w, e := (workflowStore{}).read(r.Active)
	wfCheck(t, e)
	if !strings.Contains(w.Spec.Steps[0].Goal, "Issue #7") || !strings.Contains(w.Spec.Steps[0].Goal, "new issue") {
		t.Fatal("issue dispatch has no context")
	}
}
