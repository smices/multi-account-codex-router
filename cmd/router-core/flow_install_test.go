package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

type installFixture struct {
	project string
	home    string
	bin     string
	trace   string
}

func newInstallFixture(t *testing.T) installFixture {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate Go installer tests")
	}
	sourceRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))
	root := t.TempDir()
	f := installFixture{
		project: filepath.Join(root, "checkout"),
		home:    filepath.Join(root, "home"),
		bin:     filepath.Join(root, "bin"),
		trace:   filepath.Join(root, "trace"),
	}
	for _, dir := range []string{f.project, f.home, f.bin, filepath.Join(f.project, "cmd", "router-core"), filepath.Join(f.project, "presets", "sol-luna", "agents")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	copyFile := func(source, target string, mode os.FileMode) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(sourceRoot, source))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(target, data, mode); err != nil {
			t.Fatal(err)
		}
	}
	copyFile("install.sh", filepath.Join(f.project, "install.sh"), 0755)
	for _, name := range []string{"go.mod"} {
		copyFile(name, filepath.Join(f.project, name), 0600)
	}
	for _, name := range []string{"main.go", "dispatch.go", "common.go"} {
		copyFile(filepath.Join("cmd", "router-core", name), filepath.Join(f.project, "cmd", "router-core", name), 0600)
	}
	copyFile("codex.sh", filepath.Join(f.project, "codex.sh"), 0755)
	for _, name := range []string{"AGENTS.md", "RTK.md", "config.toml", "efficient.config.toml", "quality.config.toml", "agents/luna-worker.toml", "agents/sol-general.toml"} {
		target := filepath.Join(f.project, "presets", "sol-luna", name)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("fixture\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeExecutable := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	writeExecutable("codex", "exit 0")
	writeExecutable("rtk", `if [ "$1" = --version ]; then exit 0; fi
if [ "$1" = gain ] && [ "$2" = --help ]; then exit 0; fi
exit 1`)
	writeExecutable("go", `if [ "${GO_FAIL:-}" = 1 ]; then exit 17; fi
out=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = -o ]; then shift; out="$1"; fi
  shift
done
[ -n "$out" ] || exit 18
printf '#!/bin/sh\nprintf "binary:%%s\\n" "$*" >> "$TRACE"\n' > "$out"
chmod +x "$out"`)
	return f
}

func (f installFixture) run(t *testing.T, args ...string) (string, string, error) {
	return f.runEnv(t, nil, args...)
}

func (f installFixture) runEnv(t *testing.T, extra map[string]string, args ...string) (string, string, error) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{filepath.Join(f.project, "install.sh")}, args...)...)
	values := map[string]string{
		"HOME":  f.home,
		"PATH":  f.bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"TRACE": f.trace,
	}
	env := make(map[string]string)
	for _, pair := range os.Environ() {
		if index := strings.IndexByte(pair, '='); index > 0 {
			env[pair[:index]] = pair[index+1:]
		}
	}
	for key, value := range values {
		env[key] = value
	}
	for key, value := range extra {
		env[key] = value
	}
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		cmd.Env = append(cmd.Env, key+"="+env[key])
	}
	output, err := cmd.CombinedOutput()
	return string(output), f.trace, err
}

func TestGoInstallHelpDoesNotBuildOrTouchHome(t *testing.T) {
	f := newInstallFixture(t)
	output, _, err := f.run(t, "--help")
	if err != nil || !strings.Contains(output, "Go 1.24+") || !strings.Contains(output, "atomically update the Go runtime") {
		t.Fatalf("help: err=%v output=%q", err, output)
	}
	if _, _, err = f.run(t, "--force", "extra"); err == nil {
		t.Fatal("accepted multiple install options")
	}
	if _, err = os.Stat(filepath.Join(f.project, ".router-core")); !os.IsNotExist(err) {
		t.Fatalf("help or invalid args built the runtime: %v", err)
	}
	entries, err := os.ReadDir(f.home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("help or invalid args touched home: %v %v", entries, err)
	}
}

func TestGoInstallProgramOnlyBuildsWithoutInstallingLauncher(t *testing.T) {
	f := newInstallFixture(t)
	output, _, err := f.run(t, "--program-only")
	if err != nil {
		t.Fatalf("install: %v\n%s", err, output)
	}
	if !strings.Contains(output, "Built Go runtime: .router-core") {
		t.Fatalf("missing runtime result: %q", output)
	}
	info, err := os.Stat(filepath.Join(f.project, ".router-core"))
	if err != nil || info.Mode().Perm()&0111 == 0 {
		t.Fatalf("runtime is not executable: %v %v", info, err)
	}
	if _, err := os.Lstat(filepath.Join(f.home, "codex.sh")); !os.IsNotExist(err) {
		t.Fatalf("program-only changed the home launcher: %v", err)
	}
	if _, err := os.Stat(f.trace); !os.IsNotExist(err) {
		t.Fatalf("program-only executed the binary: %v", err)
	}
}

func TestGoInstallCreatesCompatibilityLinkAndAppliesOnlyMissingPreset(t *testing.T) {
	f := newInstallFixture(t)
	output, _, err := f.run(t, "--force")
	if err != nil {
		t.Fatalf("install: %v\n%s", err, output)
	}
	launcher := filepath.Join(f.home, "codex.sh")
	link, err := os.Readlink(launcher)
	wantLink, wantErr := filepath.EvalSymlinks(filepath.Join(f.project, "codex.sh"))
	if err != nil || wantErr != nil || link != wantLink {
		t.Fatalf("compatibility launcher = %q, %v", link, err)
	}
	trace, err := os.ReadFile(f.trace)
	if err != nil || string(trace) != "binary:config apply\n" {
		t.Fatalf("binary invocation = %q, %v", trace, err)
	}
	shared := filepath.Join(f.home, ".codex-router", "shared")
	if err = os.MkdirAll(shared, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(shared, "AGENTS.md"), []byte("personal\n"), 0600); err != nil {
		t.Fatal(err)
	}
	output, _, err = f.run(t, "--force")
	if err != nil {
		t.Fatalf("reinstall: %v\n%s", err, output)
	}
	trace, err = os.ReadFile(f.trace)
	if err != nil || string(trace) != "binary:config apply\n" {
		t.Fatalf("existing preset was replaced or reapplied: %q, %v", trace, err)
	}
	if data, e := os.ReadFile(filepath.Join(shared, "AGENTS.md")); e != nil || string(data) != "personal\n" {
		t.Fatalf("personal preset changed: %q %v", data, e)
	}
}

func TestGoInstallBuildFailurePreservesCurrentRuntimeAndLauncher(t *testing.T) {
	f := newInstallFixture(t)
	current := filepath.Join(f.project, ".router-core")
	if err := os.WriteFile(current, []byte("old runtime\n"), 0700); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(f.home, "codex.sh")
	if err := os.WriteFile(launcher, []byte("personal launcher\n"), 0600); err != nil {
		t.Fatal(err)
	}
	output, _, err := f.runEnv(t, map[string]string{"GO_FAIL": "1"}, "--program-only")
	if err == nil || !strings.Contains(output, "Go runtime build failed") {
		t.Fatalf("expected build failure: %v %q", err, output)
	}
	if data, e := os.ReadFile(current); e != nil || string(data) != "old runtime\n" {
		t.Fatalf("failed build replaced runtime: %q %v", data, e)
	}
	if data, e := os.ReadFile(launcher); e != nil || string(data) != "personal launcher\n" {
		t.Fatalf("failed build replaced launcher: %q %v", data, e)
	}
}
