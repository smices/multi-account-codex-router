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

func TestSharedSyncPreservesAccountAgentsAndMovesConfig(t *testing.T) {
	_, first, _ := setupRoutedAccounts(t)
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
	if err := syncSharedForAccount(first, false); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(localAgents); err != nil || string(data) != "account local" {
		t.Fatalf("account AGENTS.md changed: %q err %v", data, err)
	}
	if info, err := os.Lstat(localConfig); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("config.toml was not linked: %v %v", info, err)
	}
	if data, err := os.ReadFile(filepath.Join(sharedHome(), "config.toml")); err != nil || string(data) != "model = 'local'\n" {
		t.Fatalf("shared config = %q err %v", data, err)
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
