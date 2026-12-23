package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func monitorTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + homeDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("local Git fixture failed: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func monitorGitFixture(t *testing.T) (string, string, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	root := filepath.Join(t.TempDir(), "project")
	bare := filepath.Join(t.TempDir(), "remote.git")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	monitorTestGit(t, root, "init", "-q")
	monitorTestGit(t, root, "config", "user.name", "Monitor Fixture")
	monitorTestGit(t, root, "config", "user.email", "monitor@example.invalid")
	if err := os.Mkdir(filepath.Join(root, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "scripts", "verify"), []byte("#!/bin/sh\nset -eu\ntest -f README.md\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	monitorTestGit(t, root, "add", ".")
	monitorTestGit(t, root, "commit", "-q", "-m", "base")
	monitorTestGit(t, root, "branch", "-M", "main")
	if err := os.Mkdir(bare, 0700); err != nil {
		t.Fatal(err)
	}
	monitorTestGit(t, bare, "init", "-q", "--bare")
	monitorTestGit(t, root, "remote", "add", "origin", bare)
	monitorTestGit(t, root, "push", "-q", "origin", "HEAD:refs/heads/main")
	base := monitorTestGit(t, root, "rev-parse", "HEAD")
	return root, bare, base
}

func monitorTestCommit(t *testing.T, root, path, content, message string) string {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	monitorTestGit(t, root, "add", "--", path)
	monitorTestGit(t, root, "commit", "-q", "-m", message)
	return monitorTestGit(t, root, "rev-parse", "HEAD")
}

func TestMonitorGitLocalSourceAndCompareAndSwapPublish(t *testing.T) {
	root, bare, base := monitorGitFixture(t)
	origin, err := monitorOrigin(root)
	if err != nil || origin != bare {
		t.Fatalf("origin=%q err=%v", origin, err)
	}
	if tip, e := monitorTip(root, origin, "main"); e != nil || tip != base {
		t.Fatalf("tip=%q expected=%q err=%v", tip, base, e)
	}
	source, err := monitorSource(root, origin, "main", base)
	if err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(t.TempDir(), "private")
	if err = os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(private, "source")
	if err = nodeCheckout(checkout, source, base); err != nil {
		t.Fatal(err)
	}
	if head := nodeGitTextValue(t, checkout, "rev-parse", "HEAD"); head != base {
		t.Fatalf("source bundle HEAD=%s, expected %s", head, base)
	}
	sha := monitorTestCommit(t, root, "repair.txt", "fixed\n", "fix")
	bundle, err := nodeBundle(root)
	if err != nil {
		t.Fatal(err)
	}
	if got, e := monitorPublish(root, origin, "main", base, sha, bundle, false); e != nil || got != "candidate" {
		t.Fatalf("preview result=%q err=%v", got, e)
	}
	if tip := monitorTestGit(t, bare, "rev-parse", "refs/heads/main"); tip != base {
		t.Fatal("preview changed the remote branch")
	}
	if got, e := monitorPublish(root, origin, "main", base, sha, bundle, true); e != nil || got != "pushed" {
		t.Fatalf("publish result=%q err=%v", got, e)
	}
	if got, e := monitorPublish(root, origin, "main", base, sha, bundle, true); e != nil || got != "pushed" {
		t.Fatalf("idempotent publish result=%q err=%v", got, e)
	}
	empty := monitorTestGit(t, root, "commit", "-q", "--allow-empty", "-m", "empty tree change")
	empty = monitorTestGit(t, root, "rev-parse", "HEAD")
	emptyBundle, err := nodeBundle(root)
	if err != nil {
		t.Fatal(err)
	}
	if got, e := monitorPublish(root, origin, "main", sha, empty, emptyBundle, true); e != nil || got != "unchanged" {
		t.Fatalf("empty tree result=%q err=%v", got, e)
	}
	if tip := monitorTestGit(t, bare, "rev-parse", "refs/heads/main"); tip != sha {
		t.Fatal("unchanged candidate updated the remote branch")
	}
}

func nodeGitTextValue(t *testing.T, repo string, args ...string) string {
	t.Helper()
	value, err := nodeGitText(repo, args...)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestMonitorGitRejectsUnsafeOriginAndBranch(t *testing.T) {
	root, _, _ := monitorGitFixture(t)
	monitorTestGit(t, root, "config", "--local", "remote.origin.pushurl", filepath.Join(t.TempDir(), "different.git"))
	if _, err := monitorOrigin(root); err == nil {
		t.Fatal("different push URL accepted")
	}
	monitorTestGit(t, root, "config", "--local", "--unset-all", "remote.origin.pushurl")
	monitorTestGit(t, root, "config", "--local", "credential.helper", "!touch /tmp/should-not-run")
	if _, err := monitorOrigin(root); err == nil {
		t.Fatal("shell credential helper accepted")
	}
	monitorTestGit(t, root, "config", "--local", "--unset-all", "credential.helper")
	monitorTestGit(t, root, "config", "--local", "remote.origin.url", "https://user:secret@example.invalid/org/repo.git")
	if _, err := monitorOrigin(root); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("embedded credentials accepted or disclosed: %v", err)
	}

	for _, origin := range []string{"https://github.com/example/repo.git", "ssh://git@github.com/example/repo.git", "git@github.com:example/repo.git", "/tmp/local repository.git", "file:///tmp/local%20repository.git"} {
		if err := monitorValidateOrigin(origin); err != nil {
			t.Fatalf("safe origin %q rejected: %v", origin, err)
		}
	}
	for _, origin := range []string{"https://token@example.invalid/r.git", "ext::sh -c true", "-oProxyCommand=evil", "relative/repo.git"} {
		if err := monitorValidateOrigin(origin); err == nil {
			t.Fatalf("unsafe origin %q accepted", origin)
		}
	}
	if err := monitorValidateBranch(root, "-oProxyCommand=evil"); err == nil {
		t.Fatal("option-like branch accepted")
	}
}

func TestMonitorGitAllowsOnlyPinnedGitHubCredentialHelper(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	bin := filepath.Join(t.TempDir(), "bin with spaces")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	gh := filepath.Join(bin, "gh")
	marker := filepath.Join(t.TempDir(), "gh-ran")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	trustedGH, err := filepath.EvalSymlinks(gh)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	config := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"config", "--global"}, args...)...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("global Git fixture failed: %v: %s", err, out)
		}
	}
	config("--add", "credential.helper", "osxkeychain")
	config("--add", "credential.https://github.com.helper", "!gh auth git-credential")
	helpers, err := monitorCredentialHelpers()
	if err != nil || len(helpers.actions) != 2 || helpers.actions[0] != (monitorCredentialAction{key: "credential.helper", value: "osxkeychain"}) || !strings.HasPrefix(helpers.actions[1].value, "!'"+trustedGH+"'") {
		t.Fatalf("safe helper selection=%+v err=%v", helpers, err)
	}
	if existsEntry(marker) {
		t.Fatal("credential helper was executed during configuration inspection")
	}
	config("--unset-all", "credential.https://github.com.helper")
	config("--add", "credential.https://github.com.helper", "!\""+gh+"\" auth git-credential")
	helpers, err = monitorCredentialHelpers()
	if err != nil || len(helpers.actions) != 2 || !strings.HasPrefix(helpers.actions[1].value, "!'"+trustedGH+"'") {
		t.Fatalf("quoted absolute gh helper selection=%+v err=%v", helpers, err)
	}
	config("--unset-all", "credential.https://github.com.helper")
	config("--add", "credential.https://github.com.helper", "")
	helpers, err = monitorCredentialHelpers()
	if err != nil || len(helpers.actions) != 2 || helpers.actions[1] != (monitorCredentialAction{key: "credential.https://github.com.helper", value: ""}) {
		t.Fatalf("empty credential reset was lost: %+v err=%v", helpers, err)
	}
	config("--unset-all", "credential.https://github.com.helper")
	config("--add", "credential.https://github.com.helper", "!gh auth login")
	if _, err = monitorCredentialHelpers(); err == nil {
		t.Fatal("unapproved gh command accepted")
	}
	if existsEntry(marker) {
		t.Fatal("unapproved credential helper was executed")
	}
}

func TestMonitorGitRejectsProtectedAndMergeCandidates(t *testing.T) {
	root, _, base := monitorGitFixture(t)
	origin, err := monitorOrigin(root)
	if err != nil {
		t.Fatal(err)
	}
	workflow := monitorTestCommit(t, root, ".github/workflows/publish.yml", "name: changed\n", "workflow change")
	workflowBundle, err := nodeBundle(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = monitorPublish(root, origin, "main", base, workflow, workflowBundle, false); err == nil {
		t.Fatal("workflow edit accepted")
	}

	monitorTestGit(t, root, "reset", "--hard", base)
	monitorTestGit(t, root, "checkout", "-q", "-b", "side")
	side := monitorTestCommit(t, root, "side.txt", "side\n", "side")
	monitorTestGit(t, root, "checkout", "-q", "main")
	merge := monitorTestGit(t, root, "merge", "--no-ff", "-m", "merge", side)
	mergeBundle, err := nodeBundle(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = monitorPublish(root, origin, "main", monitorTestGit(t, root, "rev-parse", "HEAD^1"), merge, mergeBundle, false); err == nil {
		t.Fatal("merge candidate accepted as a single-step commit")
	}
}
