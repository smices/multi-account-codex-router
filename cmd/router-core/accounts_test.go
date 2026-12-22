package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func accountTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_ROUTER_DISABLE_SHARED", "")
	t.Setenv("CODEX_ROUTER_SHARED_PATHS", "")
	return home
}

func writeTestAccountConfig(t *testing.T, accounts ...M) {
	t.Helper()
	rows := make([]any, 0, len(accounts))
	for _, account := range accounts {
		rows = append(rows, account)
	}
	if err := writeMap(accountConfigPath(), M{"accounts": rows, "last_used": 0, "sessions": M{}}); err != nil {
		t.Fatal(err)
	}
}

func setupRoutedAccounts(t *testing.T) (string, string, string) {
	t.Helper()
	home := accountTestHome(t)
	first, third := accountHome(1), accountHome(3)
	for _, path := range []string{first, third} {
		if err := os.MkdirAll(filepath.Join(path, "sessions"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "auth.json"), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(defaultCodexHome(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(first, "auth.json"), filepath.Join(defaultCodexHome(), "auth.json")); err != nil {
		t.Fatal(err)
	}
	writeTestAccountConfig(t,
		M{"id": 1, "name": "primary", "home": first},
		M{"id": 3, "name": "work", "home": third},
	)
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	stub := "#!/bin/sh\nprintf '%s\\n' \"$CODEX_HOME\" > \"$CAPTURE_HOME\"\nprintf '%s\\n' \"$@\" > \"$CAPTURE_ARGS\"\nexit \"${CODEX_STUB_EXIT:-0}\"\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(stub), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CAPTURE_HOME", filepath.Join(home, "selected-home"))
	t.Setenv("CAPTURE_ARGS", filepath.Join(home, "codex-args"))
	return home, first, third
}

func readArgumentCapture(t *testing.T, home string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, "codex-args"))
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func useStubCodexExec(t *testing.T) {
	t.Helper()
	old := codexProcessExec
	codexProcessExec = func(path string, argv, env []string) error {
		cmd := exec.Command(path, argv[1:]...)
		cmd.Env = env
		cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
		return cmd.Run()
	}
	t.Cleanup(func() { codexProcessExec = old })
}

func TestAccountCommandDirectCodexDefaultAndNativePassthrough(t *testing.T) {
	home, first, _ := setupRoutedAccounts(t)
	useStubCodexExec(t)
	if err := accountCommand([]string{"-q"}); err != nil {
		t.Fatal(err)
	}
	selected, err := os.ReadFile(filepath.Join(home, "selected-home"))
	if err != nil || string(selected) != first+"\n" {
		t.Fatalf("default CODEX_HOME = %q, err %v", selected, err)
	}
	want := []string{"-c", `cli_auth_credentials_store="file"`}
	if got := readArgumentCapture(t, home); !reflect.DeepEqual(got, want) {
		t.Fatalf("default args = %#v, want %#v", got, want)
	}
	if err := accountCommand([]string{"-q", "--", "--profile", "quality", "a prompt with spaces"}); err != nil {
		t.Fatal(err)
	}
	selected, err = os.ReadFile(filepath.Join(home, "selected-home"))
	if err != nil || string(selected) != first+"\n" {
		t.Fatalf("native sentinel changed account selection: %q, err %v", selected, err)
	}
	want = []string{"-c", `cli_auth_credentials_store="file"`, "--profile", "quality", "a prompt with spaces"}
	if got := readArgumentCapture(t, home); !reflect.DeepEqual(got, want) {
		t.Fatalf("passthrough args = %#v, want %#v", got, want)
	}
}

func TestAccountCommandForcedSelectionAndNativeArgsPreserveChildExit(t *testing.T) {
	home, _, third := setupRoutedAccounts(t)
	useStubCodexExec(t)
	t.Setenv("CODEX_STUB_EXIT", "23")
	err := accountCommand([]string{"-a", "3", "-q", "--", "-a", "never", "--json", "prompt text"})
	if err == nil {
		t.Fatal("expected child exit status")
	}
	var status interface{ ExitCode() int }
	if !errors.As(err, &status) || status.ExitCode() != 23 {
		t.Fatalf("child exit status not preserved: %T %v", err, err)
	}
	selected, readErr := os.ReadFile(filepath.Join(home, "selected-home"))
	if readErr != nil || string(selected) != third+"\n" {
		t.Fatalf("forced CODEX_HOME = %q, err %v", selected, readErr)
	}
	want := []string{"-c", `cli_auth_credentials_store="file"`, "-a", "never", "--json", "prompt text"}
	if got := readArgumentCapture(t, home); !reflect.DeepEqual(got, want) {
		t.Fatalf("forced passthrough args = %#v, want %#v", got, want)
	}
}

func TestRouterChooseResumeAndPausedDefaultFallback(t *testing.T) {
	_, _, third := setupRoutedAccounts(t)
	if err := os.WriteFile(filepath.Join(third, "sessions", "0123456789abcdef.jsonl"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	account, mode, err := chooseAccount([]string{"resume", "0123456789abcdef"}, false)
	if err != nil || account.ID != 3 || mode != "resume" {
		t.Fatalf("resume selected %#v mode %q err %v", account, mode, err)
	}
	if err := withConfigLock(func() error {
		cfg, _, err := readAccountConfig()
		if err != nil {
			return err
		}
		for _, raw := range list(cfg["accounts"]) {
			row := obj(raw)
			if num(row["id"]) == 1 {
				row["paused"] = true
			}
		}
		return saveAccountConfig(cfg)
	}); err != nil {
		t.Fatal(err)
	}
	if account, mode, err = chooseAccount([]string{"exec"}, false); err != nil || account.ID != 3 || mode != "rotate" {
		t.Fatalf("paused default fallback selected %#v mode %q err %v", account, mode, err)
	}
	if err := withConfigLock(func() error {
		cfg, _, err := readAccountConfig()
		if err != nil {
			return err
		}
		obj(cfg["sessions"])["0123456789abcdef"] = 1
		return saveAccountConfig(cfg)
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := chooseAccount([]string{"resume", "0123456789abcdef"}, false); err == nil || !strings.Contains(err.Error(), "已暂停") {
		t.Fatalf("paused remembered session should fail, got %v", err)
	}
}

func TestSharedSyncPreviewsAndConfirmsWithoutReplacingPersonalAgents(t *testing.T) {
	_, first, third := setupRoutedAccounts(t)
	if err := os.MkdirAll(sharedHome(), 0700); err != nil {
		t.Fatal(err)
	}
	localAgents := filepath.Join(first, "AGENTS.md")
	if err := os.WriteFile(localAgents, []byte("account local"), 0600); err != nil {
		t.Fatal(err)
	}
	localConfig := filepath.Join(first, "config.toml")
	if err := os.WriteFile(localConfig, []byte("model = 'local'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	sharedConfig := filepath.Join(sharedHome(), "config.toml")
	if err := os.WriteFile(sharedConfig, []byte("model = 'shared'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := syncSharedForAccount(first); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(localAgents); err != nil || string(data) != "account local" {
		t.Fatalf("account AGENTS.md changed: %q err %v", data, err)
	}
	if info, err := os.Lstat(localConfig); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("account config was silently replaced: %v %v", info, err)
	}
	plan, err := sharedSyncPlanFor([]routerAccount{{ID: 1, Home: first}, {ID: 3, Home: third}})
	if err != nil || plan.conflicts != 1 {
		t.Fatalf("expected one local config conflict, got %#v err=%v", plan, err)
	}
	if err := syncShared([]string{"--preview"}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(localConfig); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("preview changed local config: %v %v", info, err)
	}
	if err := syncShared([]string{"--apply", plan.digest}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(localConfig); err != nil || string(data) != "model = 'shared'\n" {
		t.Fatalf("confirmed config = %q err %v", data, err)
	}
	backups, err := filepath.Glob(localConfig + ".shared-backup*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("local config conflict was not backed up: %v err=%v", backups, err)
	}
	if data, err := os.ReadFile(backups[0]); err != nil || string(data) != "model = 'local'\n" {
		t.Fatalf("local config backup = %q err %v", data, err)
	}
	if data, err := os.ReadFile(localAgents); err != nil || string(data) != "account local" {
		t.Fatalf("confirmed sync changed personal AGENTS.md: %q err %v", data, err)
	}
}

func TestSharedPathsRejectPrivateStateAndNestedAliases(t *testing.T) {
	accountTestHome(t)
	for _, value := range []string{
		"auth.json", "auth.json.bak", "sessions", "nested/archived_sessions", "session_index.jsonl", "history.jsonl", "state_5.sqlite", "logs_codex.sqlite",
		"models_cache.json", "nested/model-cache.json", "nested/credentials.json", "nested/.cache/models",
		"Nested/SESSIONS/private.jsonl", "sub.AGENTS.md", "AGENTS.override.md",
	} {
		t.Setenv("CODEX_ROUTER_SHARED_PATHS", value)
		if _, err := routerSharedItems(); err == nil {
			t.Errorf("private shared path accepted: %q", value)
		}
	}
	for _, value := range []string{"design-tokens", "state-machine", "state-machine.json"} {
		t.Setenv("CODEX_ROUTER_SHARED_PATHS", value)
		if _, err := routerSharedItems(); err != nil {
			t.Errorf("ordinary path was rejected as private state: %q: %v", value, err)
		}
	}
	t.Setenv("CODEX_ROUTER_SHARED_PATHS", "workspace")
	account := accountHome(1)
	if err := os.MkdirAll(filepath.Join(account, "workspace", "sessions"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(account, "workspace", "sessions", "private.jsonl"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(account, "shared"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := sharedSyncPlanFor([]routerAccount{{ID: 1, Home: account}}); err == nil {
		t.Fatal("nested private state did not fail closed")
	}
}

func TestPersonalAgentsCaseAliasesArePreserved(t *testing.T) {
	accountTestHome(t)
	account := accountHome(1)
	if err := os.MkdirAll(account, 0700); err != nil {
		t.Fatal(err)
	}
	actual := filepath.Join(account, "agents.md")
	if err := os.WriteFile(actual, []byte("personal"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := existingSharePath(account, "AGENTS.md"); got != actual {
		t.Fatalf("case-insensitive personal AGENTS alias resolved to %q, want %q", got, actual)
	}
	if !isPersonalAgentsSharePath("agents.override.md") || !isPersonalAgentsSharePath("sub.AGENTS.md") {
		t.Fatal("Codex AGENTS variants were not protected")
	}
}

func TestSharedSyncPreviewAcceptsUnrelatedSkillSymlinksWithoutChangingThem(t *testing.T) {
	accountTestHome(t)
	t.Setenv("CODEX_ROUTER_SHARED_PATHS", "skills")
	account := accountHome(1)
	linkTarget := filepath.Join(t.TempDir(), "design-tokens")
	if err := os.MkdirAll(linkTarget, 0700); err != nil {
		t.Fatal(err)
	}
	skills := filepath.Join(account, "skills")
	if err := os.MkdirAll(skills, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(skills, "design-tokens")
	if err := os.Symlink(linkTarget, link); err != nil {
		t.Fatal(err)
	}
	plan, err := sharedSyncPlanFor([]routerAccount{{ID: 1, Home: account}})
	if err != nil || plan.conflicts == 0 {
		t.Fatalf("valid skills symlink blocked sync preview: plan=%#v err=%v", plan, err)
	}
	if target, err := os.Readlink(link); err != nil || target != linkTarget {
		t.Fatalf("sync preview modified existing skills symlink: %q err=%v", target, err)
	}
}

func TestSharedSyncPreviewRejectsNestedPrivateSymlinkAlias(t *testing.T) {
	accountTestHome(t)
	t.Setenv("CODEX_ROUTER_SHARED_PATHS", "workspace")
	account := accountHome(1)
	if err := os.MkdirAll(filepath.Join(account, "workspace"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(account, "sessions"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(account, "sessions"), filepath.Join(account, "workspace", "session-data")); err != nil {
		t.Fatal(err)
	}
	if _, err := sharedSyncPlanFor([]routerAccount{{ID: 1, Home: account}}); err == nil {
		t.Fatal("nested symlink alias to private sessions was accepted")
	}
}

func TestIsolateModelsOnlyRemovesExactSharedCacheLinks(t *testing.T) {
	accountTestHome(t)
	if err := os.MkdirAll(sharedHome(), 0700); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(sharedHome(), "models_cache.json")
	if err := os.WriteFile(shared, []byte(`{"models":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "models_cache.json")
	if err := os.WriteFile(outside, []byte(`{"models":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	for id, target := range map[int]string{1: shared, 2: filepath.Join("..", "shared", "models_cache.json"), 3: outside} {
		home := accountHome(id)
		if err := os.MkdirAll(home, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(home, "models_cache.json")); err != nil {
			t.Fatal(err)
		}
	}
	writeTestAccountConfig(t,
		M{"id": 1, "name": "one", "home": accountHome(1)},
		M{"id": 2, "name": "two", "home": accountHome(2)},
		M{"id": 3, "name": "three", "home": accountHome(3)},
	)
	if err := isolateModels(false); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{1, 2, 3} {
		if _, err := os.Lstat(filepath.Join(accountHome(id), "models_cache.json")); err != nil {
			t.Fatalf("preview changed account %d cache link: %v", id, err)
		}
	}
	if err := isolateModels(true); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{1, 2} {
		if _, err := os.Lstat(filepath.Join(accountHome(id), "models_cache.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("legacy shared cache link for account %d remained: %v", id, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(accountHome(3), "models_cache.json")); err != nil {
		t.Fatalf("unrelated cache link was removed: %v", err)
	}
	if _, err := os.Stat(shared); err != nil {
		t.Fatalf("shared cache file was modified or removed: %v", err)
	}
}

func TestRoutingLeavesAccountLocalSettingsAndSymlinksUntouched(t *testing.T) {
	_, first, third := setupRoutedAccounts(t)
	if err := os.WriteFile(filepath.Join(third, "sessions", "0123456789abcdef.jsonl"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, home := range []string{first, third, defaultCodexHome()} {
		if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("model = 'personal'\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, "AGENTS.md"), []byte("personal agent rules"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, route := range [][]string{{"exec"}, {"--account", "3"}, {"resume", "0123456789abcdef"}} {
		if _, _, err := chooseAccount(route, false); err != nil {
			t.Fatalf("route %v failed: %v", route, err)
		}
	}
	for _, home := range []string{first, third, defaultCodexHome()} {
		for _, name := range []string{"config.toml", "AGENTS.md"} {
			info, err := os.Lstat(filepath.Join(home, name))
			if err != nil || info.Mode()&os.ModeSymlink != 0 {
				t.Fatalf("route changed %s in %s: %v %v", name, home, info, err)
			}
			data, err := os.ReadFile(filepath.Join(home, name))
			if err != nil || string(data) != "personal agent rules" && name == "AGENTS.md" || string(data) != "model = 'personal'\n" && name == "config.toml" {
				t.Fatalf("route changed %s: %q err %v", name, data, err)
			}
		}
	}
}

func TestPresetMergeIsIdempotentAndPreservesUnmanagedTOML(t *testing.T) {
	input := "# local header\nmodel = \"other\"\n\n[agents]\ncustom = \"keep\"\n\n[custom]\nvalue = 7\n"
	merged, err := mergeSolLunaConfig(input)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(merged, "[custom]\nvalue = 7") || !strings.Contains(merged, `agents.custom = "keep"`) {
		t.Fatalf("unmanaged TOML was lost or legacy table wasn't lifted:\n%s", merged)
	}
	second, err := mergeSolLunaConfig(merged)
	if err != nil || second != merged {
		t.Fatalf("preset merge is not idempotent: err=%v", err)
	}
	parsed, err := parseTOML(merged)
	if err != nil {
		t.Fatal(err)
	}
	if got := dottedValue(parsed, "model"); got != "gpt-6.1-sol" {
		t.Fatalf("managed model = %#v", got)
	}
}

func TestRemainingQuotaUsesMinimumAndClampsWindows(t *testing.T) {
	cases := []struct {
		name string
		data M
		want float64
	}{
		{"primary", M{"rateLimitsByLimitId": M{"codex": M{"primary": M{"usedPercent": float64(25)}}}}, 75},
		{"minimum secondary", M{"rateLimitsByLimitId": M{"codex": M{"primary": M{"usedPercent": float64(20)}, "secondary": M{"usedPercent": float64(95)}}}}, 5},
		{"exhausted", M{"rateLimits": M{"primary": M{"usedPercent": float64(100)}}}, 0},
		{"clamped", M{"rateLimits": M{"primary": M{"usedPercent": float64(130)}}}, 0},
		{"unknown", M{}, -1},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := remainingQuota(test.data); got != test.want {
				t.Fatalf("remainingQuota = %v, want %v", got, test.want)
			}
		})
	}
}

func TestAppServerQuotaProtocolAndAPIKeyUnknown(t *testing.T) {
	home := accountTestHome(t)
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	server := "#!/bin/sh\nwhile IFS= read -r line; do\n  case \"$line\" in\n    *'\"id\":1'*) printf '%s\\n' '{\"id\":1,\"result\":{}}' ;;\n    *'\"id\":2'*) if [ -n \"$STUB_API_KEY\" ]; then printf '%s\\n' '{\"id\":2,\"result\":{\"account\":{\"type\":\"apiKey\"},\"requiresOpenaiAuth\":true}}'; else printf '%s\\n' '{\"id\":2,\"result\":{\"account\":{\"type\":\"chatgpt\",\"email\":\"test@example.invalid\"}}}'; fi ;;\n    *'\"id\":3'*) printf '%s\\n' '{\"id\":3,\"result\":{\"rateLimitsByLimitId\":{\"codex\":{\"primary\":{\"usedPercent\":20},\"secondary\":{\"usedPercent\":70}}}}}' ;;\n  esac\ndone\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(server), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	quota, err := accountQuota(filepath.Join(home, "isolated-home"))
	if err != nil || quota != 30 {
		t.Fatalf("quota = %v, err %v", quota, err)
	}
	t.Setenv("STUB_API_KEY", "1")
	quota, err = accountQuota(filepath.Join(home, "isolated-home"))
	if err != nil || quota != -1 {
		t.Fatalf("API key quota = %v, err %v", quota, err)
	}
}

func TestParseRouterArgsOnlyConsumesLeadingOptions(t *testing.T) {
	parsed, err := parseAccountRouterArgs([]string{"-a", "3", "-q", "exec", "--", "-a", "never"})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.accountID != 3 || !parsed.quiet || parsed.native || !reflect.DeepEqual(parsed.codexArgs, []string{"exec", "--", "-a", "never"}) {
		t.Fatalf("unexpected parse: %#v", parsed)
	}
	parsed, err = parseAccountRouterArgs([]string{"-a", "3", "--", "-a", "never"})
	if err != nil || !parsed.native || !reflect.DeepEqual(parsed.codexArgs, []string{"-a", "never"}) {
		t.Fatalf("native separator parse = %#v, err %v", parsed, err)
	}
	if _, err := parseAccountRouterArgs([]string{"-a", "0"}); err == nil {
		t.Fatal("accepted invalid account ID")
	}
}

func TestPresetChangeRequiresCurrentToken(t *testing.T) {
	accountTestHome(t)
	if err := os.MkdirAll(sharedHome(), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(sharedHome(), "efficient.config.toml")
	if err := os.WriteFile(path, []byte("local config\n"), 0600); err != nil {
		t.Fatal(err)
	}
	old, target, token, err := presetChange("efficient.config.toml", false)
	if err != nil || string(old) != "local config\n" || len(target) == 0 || token == "" {
		t.Fatalf("presetChange: old=%q target=%q token=%q err=%v", old, target, token, err)
	}
	if err := configChoice("adopt", "efficient.config.toml", strings.Repeat("0", 64)); err == nil {
		t.Fatal("accepted stale preset token")
	}
	if err := configChoice("adopt", "efficient.config.toml", token); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(actual, target) {
		t.Fatalf("adopted content = %q err %v", actual, err)
	}
}

func TestSharedSeedKeepsPersonalLinksAndRequiresCurrentPreview(t *testing.T) {
	_, one, other := setupRoutedAccounts(t)
	t.Setenv("CODEX_ROUTER_SHARED_PATHS", "skills")
	path := filepath.Join(one, "skills")
	wfCheck(t, os.MkdirAll(path, 0700))
	personal := filepath.Join(path, "independent")
	origin := t.TempDir()
	wfCheck(t, os.Symlink(origin, personal))
	data := filepath.Join(path, "readme.txt")
	wfCheck(t, os.WriteFile(data, []byte("version 1"), 0600))
	_, accounts, e := readAccountConfig()
	wfCheck(t, e)
	plan, e := sharedSyncPlanFor(accounts)
	wfCheck(t, e)
	wfCheck(t, os.WriteFile(data, []byte("version 2"), 0600))
	if e = syncShared([]string{"--apply", plan.digest}); e == nil || lexists(filepath.Join(other, "skills")) {
		t.Fatal("outdated or partial confirmation accepted")
	}
	plan, e = sharedSyncPlanFor(accounts)
	wfCheck(t, e)
	t.Setenv("CODEX_ROUTER_DISABLE_SHARED", "1")
	if e = syncShared([]string{"--apply", plan.digest}); e == nil || lexists(filepath.Join(other, "skills")) {
		t.Fatal("disabled synchronization applied a plan")
	}
	t.Setenv("CODEX_ROUTER_DISABLE_SHARED", "")
	wfCheck(t, syncShared([]string{"--apply", plan.digest}))
	if target, e := os.Readlink(personal); e != nil || target != origin {
		t.Fatal("personal skill link lost")
	}
	if st, e := os.Lstat(path); e != nil || !st.IsDir() {
		t.Fatal("directory with personal links replaced")
	}
	if content, e := os.ReadFile(filepath.Join(other, "skills", "readme.txt")); e != nil || string(content) != "version 2" {
		t.Fatal("regular files not connected on missing account")
	}
	if lexists(filepath.Join(other, "skills", "independent")) {
		t.Fatal("private external link was copied")
	}
	t.Setenv("CODEX_ROUTER_SHARED_PATHS", "skills,skills/conflict")
	if _, e := routerSharedItems(); e == nil {
		t.Fatal("overlapping targets accepted")
	}
}
