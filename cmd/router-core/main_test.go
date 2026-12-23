package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestProject(t *testing.T) {
	d := t.TempDir()
	t.Chdir(d)
	if e := exec.Command("git", "init", "-q").Run(); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile("package.json", []byte(`{"scripts":{"test":"echo test","build":"echo build"}}`), 0600); e != nil {
		t.Fatal(e)
	}
	code, e := plan(".")
	if e != nil || !strings.Contains(code, "npm run test") || !strings.Contains(code, "npm run build") {
		t.Fatal(code, e)
	}
	if project([]string{"--apply", "stale"}) == nil || regular("scripts/verify") {
		t.Fatal("stale preview")
	}
	a := []string{"--apply", fmt.Sprintf("%x", sha256.Sum256([]byte(code)))}
	if err := project(a); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("sh", "-n", "scripts/verify").Run(); err != nil {
		t.Fatal(err)
	}
	if project(a) == nil {
		t.Fatal("overwrote existing script")
	}
	if err := os.Rename("scripts", "old"); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := os.Symlink(other, "scripts"); err != nil {
		t.Fatal(err)
	}
	if project(a) == nil || regular(filepath.Join(other, "verify")) {
		t.Fatal("followed scripts symlink")
	}
}
func TestSkills(t *testing.T) {
	d := t.TempDir()
	if e := os.MkdirAll(filepath.Join(d, "skills", "test"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink("missing", filepath.Join(d, "skills", "dead")); e != nil {
		t.Fatal(e)
	}
	rows, e := catalog(d, d)
	if e != nil || len(rows) != 2 || rows[0].status != "失效链接" || rows[1].status != "缺少入口" {
		t.Fatal(rows, e)
	}
}

func TestJBotCoderSkillInstall(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_ROUTER_DISABLE_SHARED", "")
	t.Setenv("CODEX_ROUTER_SHARED_PATHS", "skills")
	const name = "jbotcoder"
	_, err := skillChange("install", name, "")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(skillsDir(), name)
	if !validSkillTarget(dir, name) || !regular(filepath.Join(dir, "agents", "openai.yaml")) {
		t.Fatal("incomplete embedded skill")
	}
	entry := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(entry, []byte("personal instructions"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := skillChange("install", name, ""); err == nil {
		t.Fatal("install accepted an existing skill")
	}
	if b, err := os.ReadFile(entry); err != nil || string(b) != "personal instructions" {
		t.Fatal("overwrote personal instructions")
	}
}
