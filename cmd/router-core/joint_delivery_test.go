package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type jointDeliveryFixtureRepo struct {
	name string
	path string
	base string
}

func jointDeliveryGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	out, err := nodeGitText(repo, args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return out
}

func jointDeliveryRepo(t *testing.T, path string, name string) jointDeliveryFixtureRepo {
	t.Helper()
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}} {
		if _, err := nodeGit(path, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(path, "value.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(path, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(path, "commit", "-qm", "baseline"); err != nil {
		t.Fatal(err)
	}
	return jointDeliveryFixtureRepo{name: name, path: path, base: jointDeliveryGit(t, path, "rev-parse", "HEAD")}
}

func jointDeliveryTarget(t *testing.T, path string) string {
	t.Helper()
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return digest(canonical)
}

func jointDeliverySnapshot(t *testing.T, repos []jointDeliveryFixtureRepo, edit func(string) error) (string, string, []byte, string) {
	t.Helper()
	synthetic := filepath.Join(t.TempDir(), "snapshot")
	if err := os.MkdirAll(synthetic, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(synthetic, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(synthetic, "read-tree", "--empty"); err != nil {
		t.Fatal(err)
	}
	for _, r := range repos {
		if _, err := nodeGit(synthetic, "fetch", "--no-tags", "--no-write-fetch-head", r.path, r.base); err != nil {
			t.Fatalf("fetch %s: %v", r.name, err)
		}
		if _, err := nodeGit(synthetic, "read-tree", "--prefix="+r.name+"/", r.base); err != nil {
			t.Fatalf("read-tree %s: %v", r.name, err)
		}
	}
	tree := jointDeliveryGit(t, synthetic, "write-tree")
	base := jointDeliveryGit(t, synthetic, "commit-tree", tree, "-m", "source snapshot")
	if _, err := nodeGit(synthetic, "update-ref", "refs/heads/main", base); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(synthetic, "checkout", "--detach", base); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(synthetic, "checkout-index", "-a", "-f"); err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		if err := edit(synthetic); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := nodeGit(synthetic, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	tip := jointDeliveryGit(t, synthetic, "commit-tree", jointDeliveryGit(t, synthetic, "write-tree"), "-p", base, "-m", "reviewed candidate")
	if _, err := nodeGit(synthetic, "update-ref", "refs/heads/candidate", tip); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(synthetic, "checkout", "--detach", tip); err != nil {
		t.Fatal(err)
	}
	bundle, err := nodeBundle(synthetic)
	if err != nil {
		t.Fatal(err)
	}
	return synthetic, base, bundle, tip
}

func TestJointGuardCoversScopeProtectionAndSymlinks(t *testing.T) {
	root := t.TempDir()
	api := jointDeliveryRepo(t, filepath.Join(root, "api"), "api")
	readonly := jointDeliveryRepo(t, filepath.Join(root, "vendor", "lib"), "vendor/lib")
	plan := &jointPlan{Aggregate: true, Repos: []jointRepo{
		{Name: api.name, Base: api.base},
		{Name: readonly.name, Base: readonly.base, ReadOnly: true},
	}}
	makeCandidate := func(t *testing.T, edit func(string) error) (string, string) {
		t.Helper()
		synthetic, base, _, tip := jointDeliverySnapshot(t, []jointDeliveryFixtureRepo{api, readonly}, edit)
		return synthetic, base + ":" + tip
	}

	t.Run("ordinary script and removal within writable repo", func(t *testing.T) {
		synthetic, revs := makeCandidate(t, func(repo string) error {
			if err := os.MkdirAll(filepath.Join(repo, "api", "scripts"), 0700); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(repo, "api", "scripts", "helper.sh"), []byte("echo safe\n"), 0700); err != nil {
				return err
			}
			return os.Remove(filepath.Join(repo, "api", "value.txt"))
		})
		parts := strings.Split(revs, ":")
		if err := jointGuard(synthetic, parts[0], parts[1], plan); err != nil {
			t.Fatal(err)
		}
	})

	for _, tc := range []struct {
		name string
		edit func(string) error
	}{
		{"outside repository", func(repo string) error {
			return os.WriteFile(filepath.Join(repo, "README.md"), []byte("outside\n"), 0600)
		}},
		{"rename crossing repository boundary", func(repo string) error {
			return os.Rename(filepath.Join(repo, "api", "value.txt"), filepath.Join(repo, "README.md"))
		}},
		{"readonly vendor", func(repo string) error {
			return os.WriteFile(filepath.Join(repo, "vendor", "lib", "value.txt"), []byte("changed\n"), 0600)
		}},
		{"protected verify entry", func(repo string) error {
			path := filepath.Join(repo, "api", "scripts", "verify")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return err
			}
			return os.WriteFile(path, []byte("#!/bin/sh\nexit 42\n"), 0700)
		}},
		{"escaping symlink", func(repo string) error { return os.Symlink("../../outside", filepath.Join(repo, "api", "escape")) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synthetic, revs := makeCandidate(t, tc.edit)
			parts := strings.Split(revs, ":")
			if err := jointGuard(synthetic, parts[0], parts[1], plan); err == nil {
				t.Fatal("unsafe candidate was accepted")
			}
		})
	}
}

func jointDeliveryRepoWithModule(t *testing.T) (jointDeliveryFixtureRepo, jointDeliveryFixtureRepo) {
	t.Helper()
	parent := jointDeliveryRepo(t, filepath.Join(t.TempDir(), "parent"), "parent")
	if err := os.MkdirAll(filepath.Join(parent.path, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent.path, "scripts", "verify"), []byte("#!/bin/sh\nset -eu\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(parent.path, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(parent.path, "commit", "-qm", "add verifier"); err != nil {
		t.Fatal(err)
	}
	module := jointDeliveryRepo(t, filepath.Join(t.TempDir(), "module"), "module")
	if _, err := nodeGit(parent.path, "-c", "protocol.file.allow=always", "submodule", "add", "-q", module.path, "vendor/types"); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(parent.path, "commit", "-qam", "add initialized module"); err != nil {
		t.Fatal(err)
	}
	parent.base = jointDeliveryGit(t, parent.path, "rev-parse", "HEAD")
	return parent, module
}

func jointDeliveryCandidateFromBundle(t *testing.T, base string, source []byte, edit func(string) error) (string, string, []byte) {
	t.Helper()
	parent := t.TempDir()
	if err := os.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	synthetic := filepath.Join(parent, "candidate")
	if err := nodeCheckout(synthetic, source, base); err != nil {
		t.Fatal(err)
	}
	if err := edit(synthetic); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(synthetic, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(synthetic, "commit", "-qm", "reviewed candidate"); err != nil {
		t.Fatal(err)
	}
	tip := jointDeliveryGit(t, synthetic, "rev-parse", "HEAD")
	bundle, err := nodeBundle(synthetic)
	if err != nil {
		t.Fatal(err)
	}
	return synthetic, tip, bundle
}

func TestJointGuardRejectsInitializedModuleChanges(t *testing.T) {
	parent, _ := jointDeliveryRepoWithModule(t)
	plan, err := discoverJoint(parent.path, nil)
	if err != nil || len(plan.Repos) != 1 || len(plan.Repos[0].Modules) != 1 {
		t.Fatalf("initialized module was not discovered: %#v %v", plan, err)
	}
	base, source, err := jointSource(parent.path, plan)
	if err != nil {
		t.Fatal(err)
	}
	synthetic, tip, _ := jointDeliveryCandidateFromBundle(t, base, source, func(synthetic string) error {
		modulePath := filepath.Join(synthetic, filepath.FromSlash(plan.Repos[0].Name), filepath.FromSlash(plan.Repos[0].Modules[0].Name), "value.txt")
		return os.WriteFile(modulePath, []byte("modified module\n"), 0600)
	})
	if err := jointGuard(synthetic, base, tip, plan); err == nil {
		t.Fatal("initialized module changes were accepted")
	}
}

func TestJointGuardRejectsGitlinkModeChanges(t *testing.T) {
	api := jointDeliveryRepo(t, filepath.Join(t.TempDir(), "api"), "api")
	synthetic, base, _, _ := jointDeliverySnapshot(t, []jointDeliveryFixtureRepo{api}, nil)
	if _, err := nodeGit(synthetic, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("a", 40)+",api/submodule"); err != nil {
		t.Fatal(err)
	}
	tree := jointDeliveryGit(t, synthetic, "write-tree")
	plan := &jointPlan{Repos: []jointRepo{{Name: api.name, Base: api.base}}}
	if err := jointGuard(synthetic, base, tree, plan); err == nil {
		t.Fatal("changed gitlink mode was accepted")
	}
}

func TestJointReceivePreservesInitializedModuleGitlink(t *testing.T) {
	parent, module := jointDeliveryRepoWithModule(t)
	plan, err := discoverJoint(parent.path, nil)
	if err != nil {
		t.Fatal(err)
	}
	base, source, err := jointSource(parent.path, plan)
	if err != nil {
		t.Fatal(err)
	}
	_, tip, bundle := jointDeliveryCandidateFromBundle(t, base, source, func(synthetic string) error {
		return os.WriteFile(filepath.Join(synthetic, filepath.FromSlash(plan.Repos[0].Name), "value.txt"), []byte("parent candidate\n"), 0600)
	})
	branches, err := jointReceive(parent.path, "4444444444444444", base, tip, bundle, plan)
	if err != nil {
		t.Fatal(err)
	}
	commit := branches[plan.Repos[0].Name]
	if !jointSHA.MatchString(commit) {
		t.Fatalf("candidate missing: %#v", branches)
	}
	entry := jointDeliveryGit(t, parent.path, "ls-tree", commit, "--", plan.Repos[0].Modules[0].Name)
	fields := strings.Fields(strings.SplitN(entry, "\t", 2)[0])
	if len(fields) != 3 || fields[0] != "160000" || fields[1] != "commit" || fields[2] != module.base {
		t.Fatalf("candidate did not preserve the pinned gitlink: %q", entry)
	}
	if got := jointDeliveryGit(t, parent.path, "rev-parse", "HEAD"); got != parent.base {
		t.Fatal("receive moved the parent checkout")
	}
	if status := jointDeliveryGit(t, parent.path, "--no-optional-locks", "status", "--ignore-submodules=none", "--porcelain=v1", "--untracked-files=all"); status != "" {
		t.Fatalf("receive changed the parent or module worktree: %q", status)
	}
}

func TestJointReceiveSplitsAggregateAndSkipsUnchangedRepo(t *testing.T) {
	root := t.TempDir()
	api := jointDeliveryRepo(t, filepath.Join(root, "api"), "api")
	client := jointDeliveryRepo(t, filepath.Join(root, "client"), "client")
	_, base, bundle, tip := jointDeliverySnapshot(t, []jointDeliveryFixtureRepo{api, client}, func(synthetic string) error {
		return os.WriteFile(filepath.Join(synthetic, "api", "value.txt"), []byte("api candidate\n"), 0600)
	})
	plan := &jointPlan{Aggregate: true, Repos: []jointRepo{
		{Name: api.name, Base: api.base, Path: api.path, Target: jointDeliveryTarget(t, api.path)},
		{Name: client.name, Base: client.base, Path: client.path, Target: jointDeliveryTarget(t, client.path)},
	}}
	branches, err := jointReceive(root, "5555555555555555", base, tip, bundle, plan)
	if err != nil {
		t.Fatal(err)
	}
	ref := "refs/heads/router/workflow-5555555555555555"
	if len(branches) != 1 || branches[api.name] == "" || branches[client.name] != "" {
		t.Fatalf("unchanged repo was not skipped: %#v", branches)
	}
	if got := jointDeliveryGit(t, api.path, "rev-parse", ref); got != branches[api.name] {
		t.Fatalf("api branch mismatch: %s", got)
	}
	if _, err := nodeGit(client.path, "rev-parse", "--verify", ref); err == nil {
		t.Fatal("unchanged client received a candidate branch")
	}
	if got := jointDeliveryGit(t, api.path, "rev-parse", "HEAD"); got != api.base {
		t.Fatal("api worktree branch changed")
	}
	if got := jointDeliveryGit(t, client.path, "rev-parse", "HEAD"); got != client.base {
		t.Fatal("client worktree branch changed")
	}
}

func TestJointReceiveCreatesScopedCandidateAndRetriesIdempotently(t *testing.T) {
	repo := jointDeliveryRepo(t, filepath.Join(t.TempDir(), "repo"), "repo")
	synthetic, base, bundle, tip := jointDeliverySnapshot(t, []jointDeliveryFixtureRepo{repo}, func(synthetic string) error {
		return os.WriteFile(filepath.Join(synthetic, "repo", "value.txt"), []byte("candidate\n"), 0600)
	})
	plan := &jointPlan{Repos: []jointRepo{{Name: repo.name, Base: repo.base, Path: repo.path, Target: jointDeliveryTarget(t, repo.path)}}}
	before := jointDeliveryGit(t, repo.path, "rev-parse", "HEAD")
	branches, err := jointReceive(repo.path, "1234567890abcdef", base, tip, bundle, plan)
	if err != nil {
		t.Fatal(err)
	}
	commit := branches[repo.name]
	if !jointSHA.MatchString(commit) {
		t.Fatalf("candidate missing: %#v", branches)
	}
	if got := jointDeliveryGit(t, repo.path, "rev-parse", "refs/heads/router/workflow-1234567890abcdef"); got != commit {
		t.Fatalf("candidate ref mismatch: %s", got)
	}
	if got := jointDeliveryGit(t, repo.path, "rev-parse", commit+"^1"); got != repo.base {
		t.Fatalf("wrong candidate parent: %s", got)
	}
	expectedTree, err := jointSubtree(synthetic, tip, repo.name)
	if err != nil {
		t.Fatal(err)
	}
	if got := jointDeliveryGit(t, repo.path, "rev-parse", commit+"^{tree}"); got != expectedTree {
		t.Fatalf("candidate tree mismatch: %s != %s", got, expectedTree)
	}
	if got := jointDeliveryGit(t, repo.path, "rev-parse", "HEAD"); got != before {
		t.Fatal("receive changed the checked-out branch")
	}
	status := jointDeliveryGit(t, repo.path, "status", "--porcelain=v1", "--untracked-files=all")
	if status != "" {
		t.Fatalf("receive changed the worktree: %q", status)
	}
	retry, err := jointReceive(repo.path, "1234567890abcdef", base, tip, bundle, plan)
	if err != nil || retry[repo.name] != commit {
		t.Fatalf("retry was not idempotent: %#v %v", retry, err)
	}
}

func TestJointReceiveRejectsDirtyCheckoutAndRefConflict(t *testing.T) {
	repo := jointDeliveryRepo(t, filepath.Join(t.TempDir(), "repo"), "repo")
	_, base, bundle, tip := jointDeliverySnapshot(t, []jointDeliveryFixtureRepo{repo}, func(synthetic string) error {
		return os.WriteFile(filepath.Join(synthetic, "repo", "value.txt"), []byte("candidate\n"), 0600)
	})
	plan := &jointPlan{Repos: []jointRepo{{Name: repo.name, Base: repo.base, Path: repo.path, Target: jointDeliveryTarget(t, repo.path)}}}
	if err := os.WriteFile(filepath.Join(repo.path, "untracked.txt"), []byte("dirty\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := jointReceive(repo.path, "1111111111111111", base, tip, bundle, plan); err == nil {
		t.Fatal("dirty checkout was accepted")
	}
	if err := os.Remove(filepath.Join(repo.path, "untracked.txt")); err != nil {
		t.Fatal(err)
	}
	ref := "refs/heads/router/workflow-1111111111111111"
	wrong := jointDeliveryGit(t, repo.path, "commit-tree", jointDeliveryGit(t, repo.path, "rev-parse", repo.base+"^{tree}"), "-p", repo.base, "-m", "different candidate")
	if _, err := nodeGit(repo.path, "update-ref", ref, wrong); err != nil {
		t.Fatal(err)
	}
	if _, err := jointReceive(repo.path, "1111111111111111", base, tip, bundle, plan); err == nil {
		t.Fatal("conflicting candidate ref was overwritten")
	}
	if got := jointDeliveryGit(t, repo.path, "rev-parse", ref); got != wrong {
		t.Fatal("conflicting ref was changed")
	}
}

func TestJointRestoreEmptyModule(t *testing.T) {
	repo := jointDeliveryRepo(t, filepath.Join(t.TempDir(), "repo"), "repo")
	tree := jointDeliveryGit(t, repo.path, "rev-parse", "HEAD^{tree}")
	m := jointModule{Name: "vendor/empty", Base: repo.base, Tree: jointEmptyTree}
	restored, err := jointRestoreModules(repo.path, tree, []jointModule{m})
	wfCheck(t, err)
	entry := jointDeliveryGit(t, repo.path, "ls-tree", restored, "--", m.Name)
	if entry != "160000 commit "+m.Base+"\t"+m.Name {
		t.Fatal("missing gitlink for empty submodule")
	}
	if _, err = jointRestoreModules(repo.path, restored, []jointModule{m}); err == nil {
		t.Fatal("already occupied path")
	}
}
