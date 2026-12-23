package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func jointSourceFixtureRepo(t *testing.T, root string, files map[string]jointSourceFixtureFile) string {
	t.Helper()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(root, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	for name, file := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(file.body), file.mode); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := nodeGit(root, "add", "-f", "--all"); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(root, "commit", "-qm", "joint source fixture"); err != nil {
		t.Fatal(err)
	}
	head, err := nodeGitText(root, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return head
}

type jointSourceFixtureFile struct {
	body string
	mode os.FileMode
}

func TestJointSourceWrapsTrackedTreesDeterministically(t *testing.T) {
	root := t.TempDir()
	service := filepath.Join(root, "service")
	jointSourceFixtureRepo(t, service, map[string]jointSourceFixtureFile{
		".gitignore":     {body: "ignored.txt\n*.go\n", mode: 0644},
		"main.go":        {body: "package main\n", mode: 0644},
		"scripts/verify": {body: "#!/bin/sh\nset -eu\nexit 0\n", mode: 0755},
		"tracked.go":     {body: "package fixture\n", mode: 0644},
	})
	if err := os.WriteFile(filepath.Join(service, "ignored.txt"), []byte("untracked fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".agents", "skills"), 0700); err != nil {
		t.Fatal("failed to create synthetic hidden folder")
	}
	if err := os.MkdirAll(filepath.Join(root, "notes"), 0700); err != nil {
		t.Fatal("failed to create synthetic non-Git folder")
	}
	vendor := filepath.Join(root, "vendor", "lib")
	jointSourceFixtureRepo(t, vendor, map[string]jointSourceFixtureFile{
		"lib.go": {body: "package lib\n", mode: 0644},
	})
	for _, item := range []struct{ name, target string }{
		{".agents/skills", "/private/skills"},
		{".claude/skills", "/private/claude-skills"},
	} {
		link := filepath.Join(vendor, filepath.FromSlash(item.name))
		if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(item.target, link); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := nodeGit(vendor, "add", "-f", "--all"); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeGit(vendor, "commit", "-qm", "add private link fixtures"); err != nil {
		t.Fatal(err)
	}

	inventory, err := jointInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	if !inventory.Aggregate || len(inventory.Repos) != 2 || len(inventory.Blockers) != 0 {
		t.Fatalf("unexpected inventory shape: aggregate=%t repos=%d blockers=%d", inventory.Aggregate, len(inventory.Repos), len(inventory.Blockers))
	}
	if inventory.Repos[0].Name != "service" || inventory.Repos[0].Verify != "scripts/verify" {
		t.Fatalf("custom verifier missing: name=%q verify=%q", inventory.Repos[0].Name, inventory.Repos[0].Verify)
	}
	if inventory.Repos[1].Name != "vendor/lib" || !inventory.Repos[1].ReadOnly || inventory.Repos[1].Verify != "" || !jointStringsEqual(inventory.Repos[1].Omitted, jointVendorOmittedLinks) {
		t.Fatalf("vendor dependency should be read-only with exact omissions: name=%q readOnly=%t omitted=%v", inventory.Repos[1].Name, inventory.Repos[1].ReadOnly, inventory.Repos[1].Omitted)
	}

	plan, err := discoverJoint(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), root) || strings.Contains(string(encoded), `"Path"`) || strings.Contains(string(encoded), "/private/") {
		t.Fatal("serialized plan leaked a local or omitted target path")
	}
	var restored jointPlan
	if err = json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}

	sha1, bundle1, err := jointSource(root, &restored)
	if err != nil {
		t.Fatal(err)
	}
	sha2, bundle2, err := jointSource(root, &restored)
	if err != nil {
		t.Fatal(err)
	}
	if sha1 != sha2 || len(bundle1) == 0 || len(bundle2) == 0 {
		t.Fatalf("source snapshot is not deterministic: %s != %s", sha1, sha2)
	}

	checkoutBase := filepath.Join(t.TempDir(), "private")
	if err = os.Mkdir(checkoutBase, 0700); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(checkoutBase, "checkout")
	if err = nodeCheckout(checkout, bundle1, sha1); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"service/main.go", "service/tracked.go", "service/scripts/verify", "vendor/lib/lib.go", "scripts/verify"} {
		if _, err = os.Stat(filepath.Join(checkout, filepath.FromSlash(want))); err != nil {
			t.Fatalf("snapshot missing expected tracked item: %s", want)
		}
	}
	if _, err = os.Stat(filepath.Join(checkout, "service", "ignored.txt")); !os.IsNotExist(err) {
		t.Fatal("ignored untracked file was copied")
	}
	for _, omitted := range jointVendorOmittedLinks {
		if _, err = os.Lstat(filepath.Join(checkout, "vendor", "lib", filepath.FromSlash(omitted))); !os.IsNotExist(err) {
			t.Fatalf("vendor private link was included: %s", omitted)
		}
	}
	if _, err = os.Stat(filepath.Join(checkout, "README.md")); !os.IsNotExist(err) {
		t.Fatal("unrelated root file was copied")
	}
	verifyScript, err := os.ReadFile(filepath.Join(checkout, "scripts", "verify"))
	if err != nil || !strings.Contains(string(verifyScript), "printf '%s\\n' 'service · scripts/verify'") {
		t.Fatal("generated verifier omitted safe per-repository progress")
	}
	if _, err = discoverJoint(root, []string{"vendor/lib"}); err == nil || !strings.Contains(err.Error(), "vendor") {
		t.Fatalf("vendor-only selection should be rejected: %v", err)
	}
}

func TestJointInventoryReportsBlockersAndPinsLinkedTargets(t *testing.T) {
	root := t.TempDir()
	goodTarget := filepath.Join(t.TempDir(), "good-target")
	goodHead := jointSourceFixtureRepo(t, goodTarget, map[string]jointSourceFixtureFile{
		"go.mod":  {body: "module fixture\n\ngo 1.22\n", mode: 0644},
		"main.go": {body: "package fixture\n", mode: 0644},
	})
	linked := filepath.Join(root, "good")
	if err := os.Symlink(goodTarget, linked); err != nil {
		t.Fatal(err)
	}

	blocked := filepath.Join(root, "unknown")
	jointSourceFixtureRepo(t, blocked, map[string]jointSourceFixtureFile{
		"README.md": {body: "no recognized tests\n", mode: 0644},
	})

	inventory, err := jointInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(inventory.Blockers) != 1 || !strings.Contains(inventory.Blockers[0], "unknown") || !strings.Contains(inventory.Blockers[0], "验证入口") {
		t.Fatalf("unrecognized project blocker missing: %#v", inventory.Blockers)
	}
	if inventory.Repos[0].Base != goodHead || inventory.Repos[0].Target == "" || strings.Contains(inventory.Repos[0].Target, goodTarget) {
		t.Fatalf("linked checkout identity was not pinned safely: name=%q baseMatches=%t targetIsDigest=%t", inventory.Repos[0].Name, inventory.Repos[0].Base == goodHead, inventory.Repos[0].Target != "" && !strings.Contains(inventory.Repos[0].Target, goodTarget))
	}
	if _, err = discoverJoint(root, nil); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("empty selection must report blockers: %v", err)
	}
	plan, err := discoverJoint(root, []string{"good"})
	if err != nil || len(plan.Repos) != 1 {
		t.Fatalf("explicit good subset should be selectable: err=%v", err)
	}

	otherTarget := filepath.Join(t.TempDir(), "other-target")
	jointSourceFixtureRepo(t, otherTarget, map[string]jointSourceFixtureFile{
		"go.mod":  {body: "module fixture\n\ngo 1.22\n", mode: 0644},
		"main.go": {body: "package fixture\n", mode: 0644},
	})
	if err = os.Remove(linked); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(otherTarget, linked); err != nil {
		t.Fatal(err)
	}
	if _, _, err = jointSource(root, plan); err == nil || !strings.Contains(err.Error(), "身份") {
		t.Fatalf("changed linked target should invalidate the plan: %v", err)
	}
}

func TestJointInventorySingleGitAndSubmoduleBlocker(t *testing.T) {
	root := filepath.Join(t.TempDir(), "single")
	jointSourceFixtureRepo(t, root, map[string]jointSourceFixtureFile{
		"go.mod":  {body: "module single\n\ngo 1.22\n", mode: 0644},
		"main.go": {body: "package single\n", mode: 0644},
	})
	plan, err := discoverJoint(root, nil)
	if err != nil || plan.Aggregate || len(plan.Repos) != 1 || plan.Repos[0].Name != "single" || !strings.Contains(plan.Repos[0].Verify, "go test ./...") {
		repoCount := 0
		if plan != nil {
			repoCount = len(plan.Repos)
		}
		t.Fatalf("single Git root should be wrapped and verified: repos=%d err=%v", repoCount, err)
	}
	makeUnit := filepath.Join(t.TempDir(), "make-unit")
	jointSourceFixtureRepo(t, makeUnit, map[string]jointSourceFixtureFile{
		"Makefile": {body: "test-unit:\n\t@true\n", mode: 0644},
	})
	unitInventory, err := jointInventorySingle(makeUnit)
	if err != nil || len(unitInventory.Blockers) != 1 || !strings.Contains(unitInventory.Blockers[0], "验证入口") {
		t.Fatal("Makefile test-unit alone must not count as a test target")
	}
	makeTest := filepath.Join(t.TempDir(), "make-test")
	jointSourceFixtureRepo(t, makeTest, map[string]jointSourceFixtureFile{
		"Makefile": {body: "test:\n\t@true\n", mode: 0644},
	})
	makePlan, err := jointInventorySingle(makeTest)
	if err != nil || len(makePlan.Blockers) != 0 || makePlan.Repos[0].Verify != "make test" {
		t.Fatal("exact Makefile test target should be recognized")
	}

	submoduleRoot := filepath.Join(t.TempDir(), "submodule")
	jointSourceFixtureRepo(t, submoduleRoot, map[string]jointSourceFixtureFile{
		"go.mod":  {body: "module submodule\n\ngo 1.22\n", mode: 0644},
		"main.go": {body: "package submodule\n", mode: 0644},
	})
	nested := filepath.Join(submoduleRoot, "nested")
	jointSourceFixtureRepo(t, nested, map[string]jointSourceFixtureFile{
		"module.txt": {body: "initialized module\n", mode: 0644},
	})
	if _, err = nodeGit(submoduleRoot, "add", "-f", "nested"); err != nil {
		t.Fatal(err)
	}
	if _, err = nodeGit(submoduleRoot, "commit", "-qm", "add gitlink"); err != nil {
		t.Fatal(err)
	}
	modulePlan, err := discoverJoint(submoduleRoot, nil)
	if err != nil || len(modulePlan.Repos) != 1 || len(modulePlan.Repos[0].Modules) != 1 || modulePlan.Repos[0].Modules[0].Name != "nested" {
		repoCount := 0
		moduleCount := 0
		if modulePlan != nil && len(modulePlan.Repos) > 0 {
			repoCount = len(modulePlan.Repos)
			moduleCount = len(modulePlan.Repos[0].Modules)
		}
		t.Fatalf("initialized gitlink should be expanded: repos=%d modules=%d err=%v", repoCount, moduleCount, err)
	}
	sha, bundle, err := jointSource(submoduleRoot, modulePlan)
	if err != nil {
		t.Fatal(err)
	}
	moduleCheckoutBase := filepath.Join(t.TempDir(), "private")
	if err = os.Mkdir(moduleCheckoutBase, 0700); err != nil {
		t.Fatal(err)
	}
	moduleCheckout := filepath.Join(moduleCheckoutBase, "checkout")
	if err = nodeCheckout(moduleCheckout, bundle, sha); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(moduleCheckout, "submodule", "nested", "module.txt")); err != nil {
		t.Fatal("expanded gitlink content missing")
	}
	if _, err = os.Stat(filepath.Join(moduleCheckout, "submodule", "nested", ".git")); !os.IsNotExist(err) {
		t.Fatal("submodule metadata should not be included")
	}
	if err = os.RemoveAll(nested); err != nil {
		t.Fatal(err)
	}
	blockedPlan, err := jointInventory(submoduleRoot)
	if err != nil || blockedPlan == nil || len(blockedPlan.Blockers) == 0 || !strings.Contains(blockedPlan.Blockers[0], "子模块未初始化") {
		blockers := 0
		if blockedPlan != nil {
			blockers = len(blockedPlan.Blockers)
		}
		t.Fatalf("uninitialized gitlink should fail closed: blockers=%d err=%v", blockers, err)
	}
}
