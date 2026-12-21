package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func captureDiagnostics(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stdout
	os.Stdout = writer
	callErr := fn()
	_ = writer.Close()
	os.Stdout = previous
	output, readErr := io.ReadAll(reader)
	_ = reader.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(output), callErr
}

func setupDiagnosticAccounts(t *testing.T, ids ...int) (string, []string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_ROUTER_DISABLE_SHARED", "")
	t.Setenv("CODEX_ROUTER_SHARED_PATHS", "config.toml")
	var accountHomes []string
	accounts := make([]M, 0, len(ids))
	for _, id := range ids {
		accountPath := accountHome(id)
		if err := os.MkdirAll(accountPath, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(accountPath, "auth.json"), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(accountPath, "config.toml"), []byte("model = \"test\"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		accounts = append(accounts, M{"id": id, "name": "fixture", "home": accountPath})
		accountHomes = append(accountHomes, accountPath)
	}
	writeTestAccountConfig(t, accounts...)
	shared := sharedHome()
	if err := os.MkdirAll(shared, 0700); err != nil {
		t.Fatal(err)
	}
	sharedConfig := filepath.Join(shared, "config.toml")
	if err := os.WriteFile(sharedConfig, []byte("model = \"shared\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, accountPath := range accountHomes {
		localConfig := filepath.Join(accountPath, "config.toml")
		if err := os.Remove(localConfig); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(sharedConfig, localConfig); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"codex", "rtk"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return home, accountHomes
}

func makeValidHooks(t *testing.T, path string) {
	t.Helper()
	data := []byte(`{"hooks":{"Stop":[{"matcher":"","hooks":[{"type":"command","command":"true"}]}]}}`)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestDiagnosticDoctorSyncsOnlyMissingHooksLinks(t *testing.T) {
	_, homes := setupDiagnosticAccounts(t, 1, 2)
	source := filepath.Join(sharedHome(), "hooks.json")
	makeValidHooks(t, source)
	output, err := captureDiagnostics(t, func() error {
		return diagnosticCommand([]string{"doctor", "--all", "--sync-hooks"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, "新增 Hooks 链接 2") || !strings.Contains(output, "账号 #1 OK") || !strings.Contains(output, "账号 #2 OK") {
		t.Fatalf("unexpected doctor output: %s", output)
	}
	for _, home := range homes {
		if !sameFile(filepath.Join(home, "hooks.json"), source) {
			t.Fatalf("Hooks link missing for %s", home)
		}
	}
	output, err = captureDiagnostics(t, func() error {
		return diagnosticCommand([]string{"doctor", "--all", "--sync-hooks"})
	})
	if err != nil || !strings.Contains(output, "新增 Hooks 链接 0") {
		t.Fatalf("idempotent sync output %q err %v", output, err)
	}
}

func TestSyncHooksRejectsInvalidSourceAndIndependentAccountFile(t *testing.T) {
	_, homes := setupDiagnosticAccounts(t, 1, 2)
	source := filepath.Join(sharedHome(), "hooks.json")
	if err := os.WriteFile(source, []byte(`{"hooks":{"Stop":[]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := syncHookLinks(homes, source); err == nil {
		t.Fatal("accepted invalid shared hooks")
	}
	for _, home := range homes {
		if lexists(filepath.Join(home, "hooks.json")) {
			t.Fatalf("invalid source created a link for %s", home)
		}
	}
	makeValidHooks(t, source)
	if err := os.WriteFile(filepath.Join(homes[1], "hooks.json"), []byte("independent"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := syncHookLinks(homes, source); err == nil {
		t.Fatal("overwrote an independent Hooks file")
	}
	if lexists(filepath.Join(homes[0], "hooks.json")) {
		t.Fatal("partial sync occurred before validation completed")
	}
}

func TestHookStaticCheckDoesNotExecuteCommands(t *testing.T) {
	if result := hookExecutable("definitely-missing-router-command"); result == nil || *result {
		t.Fatalf("missing command classification = %v", result)
	}
	if result := hookExecutable("if true; then echo ok; fi"); result != nil {
		t.Fatalf("shell syntax should require manual review, got %v", *result)
	}
	if words, ok := splitHookCommand(`printf '%s' "a b"`); !ok || len(words) != 3 || words[2] != "a b" {
		t.Fatalf("quoted command parse = %#v, valid %v", words, ok)
	}
}

func TestSecurityDoctorReportsStaticRisksWithoutLeakingConfig(t *testing.T) {
	_, homes := setupDiagnosticAccounts(t, 4)
	if err := os.WriteFile(filepath.Join(homes[0], "config.toml"), []byte("sandbox_mode = \"danger-full-access\"\napproval_policy = \"never\"\n[sandbox_workspace_write]\nnetwork_access = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(homes[0], "auth.json"), 0644); err != nil {
		t.Fatal(err)
	}
	output, err := captureDiagnostics(t, securityDoctor)
	var status interface{ ExitCode() int }
	if !errors.As(err, &status) || status.ExitCode() != 1 {
		t.Fatalf("expected security exit 1, got %v", err)
	}
	for _, want := range []string{"完全访问", "不请求审批", "工作区沙箱可联网", "凭据文件权限过宽"} {
		if !strings.Contains(output, want) {
			t.Fatalf("missing %q in output: %s", want, output)
		}
	}
}

func TestContextInventoryOmitsProviderValues(t *testing.T) {
	accountTestHome(t)
	if err := os.MkdirAll(sharedHome(), 0700); err != nil {
		t.Fatal(err)
	}
	config := "[mcp_servers.local]\ncommand = \"private-command-secret\"\n\n[model_providers.custom]\nenabled = false\napi_key = \"private-token-secret\"\n"
	if err := os.WriteFile(filepath.Join(sharedHome(), "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := captureDiagnostics(t, contextInventory)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output, "private-command-secret") || strings.Contains(output, "private-token-secret") || !strings.Contains(output, "已禁用") {
		t.Fatalf("inventory output leaked values or omitted disabled state: %s", output)
	}
}

func TestContextDoctorUsesGitTrackedAndUntrackedInstructions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configHome := filepath.Join(home, "codex-home")
	if err := os.Mkdir(configHome, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configHome, "config.toml"), []byte("project_doc_max_bytes = 3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", configHome)
	repo := filepath.Join(home, "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "init", "-q", repo).Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("aa"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "child", "AGENTS.override.md"), []byte("bb"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	output, err := captureDiagnostics(t, contextDoctor)
	var status interface{ ExitCode() int }
	if !errors.As(err, &status) || status.ExitCode() != 1 {
		t.Fatalf("expected context budget failure, got %v", err)
	}
	if !strings.Contains(output, "指令目录 2") || !strings.Contains(output, "超限 1") {
		t.Fatalf("unexpected context output: %s", output)
	}
}

func TestValidateHubURLRejectsPlaintextRemoteAndCredentials(t *testing.T) {
	for _, good := range []string{"https://hub.example.invalid", "http://localhost:9010", "http://127.0.0.1:9010", "http://[::1]:9010"} {
		if _, err := validateHubURL(good); err != nil {
			t.Errorf("rejected allowed URL %q: %v", good, err)
		}
	}
	for _, bad := range []string{"http://hub.example.invalid", "https://user@hub.example.invalid", "https://hub.example.invalid/?token=x", "https://hub.example.invalid/#fragment"} {
		if _, err := validateHubURL(bad); err == nil {
			t.Errorf("accepted unsafe URL %q", bad)
		}
	}
}

func TestRunnersUsesInjectedHubAndStoresOnlyDigests(t *testing.T) {
	home := accountTestHome(t)
	machines := []any{M{"id": "private-machine-name", "metadata": M{"workspaceRoots": []any{"/private/workspace", "/another/root"}}}}
	oldFactory := hubAPICallFactory
	hubAPICallFactory = func() (hubCall, error) {
		return func(path string, body M) (M, error) {
			if path == "machines" {
				return M{"machines": machines}, nil
			}
			if strings.HasSuffix(path, "/list-directory") && body["includeHidden"] == false {
				return M{"success": true}, nil
			}
			return nil, errors.New("unexpected fake Hub request")
		}, nil
	}
	t.Cleanup(func() { hubAPICallFactory = oldFactory })
	output, err := captureDiagnostics(t, func() error { return runnersCommand(true) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output, "private-machine-name") || strings.Contains(output, "/private/workspace") {
		t.Fatalf("runner output leaked identifiers: %s", output)
	}
	baselinePath := dataPath("runner-baseline.json")
	baseline, err := os.ReadFile(baselinePath)
	if err != nil || bytes.Contains(baseline, []byte("private-machine-name")) || bytes.Contains(baseline, []byte("/private/workspace")) {
		t.Fatalf("unsafe baseline %q, err %v", baseline, err)
	}
	if !strings.Contains(output, digest("private-machine-name")[:8]) || !strings.Contains(output, "可浏览 2/2") {
		t.Fatalf("unexpected runner summary: %s", output)
	}
	machines = []any{M{"id": "private-machine-name", "metadata": M{"workspaceRoots": []any{"/private/workspace"}}}}
	before := append([]byte(nil), baseline...)
	_, err = captureDiagnostics(t, func() error { return runnersCommand(true) })
	var status interface{ ExitCode() int }
	if !errors.As(err, &status) || status.ExitCode() != 1 {
		t.Fatalf("expected runner baseline rejection, got %v", err)
	}
	after, readErr := os.ReadFile(baselinePath)
	if readErr != nil || !bytes.Equal(before, after) {
		t.Fatalf("failed runner check changed baseline: err %v", readErr)
	}
	_ = home
}
