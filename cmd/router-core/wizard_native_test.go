package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestWizardArgumentOrder(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if e := writeMap(clusterRegistryPath(), M{"one": "test@one", "two": "test@two"}); e != nil {
		t.Fatal(e)
	}
	if e := clusterCommand([]string{"dispatch", "--mode", "parallel", "--nodes", "one", "two", "--reviewer", "codex", "--", "test 1", "--literal"}); e != nil {
		t.Fatal(e)
	}
	for _, args := range [][]string{{"resume", "invalid", "--execute"}, {"integrate", "invalid", "--execute"}, {"enroll", "bad name", "invalid", "--apply"}} {
		if e := clusterCommand(args); e == nil || strings.Contains(e.Error(), "用法") || strings.Contains(e.Error(), "请增加") {
			t.Fatalf("confirmation parse: %v", e)
		}
	}
}

func TestBootstrapIsolatedNode(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS signed worker")
	}
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "HAPI-Work"), 0700); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(selfPath())
	if err != nil {
		t.Fatal(err)
	}
	script := enrollmentScript("ssh-ed25519 mock-pubkey router-minis", clusterChecksum(b))
	run := func(data []byte) error {
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		cmd.Stdin = bytes.NewReader(data)
		return cmd.Run()
	}
	if run([]byte("bad")) == nil {
		t.Fatal("corrupt installer accepted")
	}
	for i := 0; i < 2; i++ {
		if e := run(b); e != nil {
			t.Fatal(e)
		}
	}
	rows, e := os.ReadFile(filepath.Join(home, ".ssh", "authorized_keys"))
	if e != nil || strings.Count(string(rows), "restrict,command=") != 1 || !strings.Contains(string(rows), "current/router node") {
		t.Fatal("invalid restricted entry")
	}
	exe, e := os.ReadFile(filepath.Join(home, ".local/share/router-cluster/current/router"))
	if e != nil || !bytes.Equal(b, exe) {
		t.Fatal("wrong program installed")
	}
}

func TestTerminalPreferences(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("CODEX_ROUTER_COLOR", "")
	t.Setenv("CODEX_ROUTER_EMOJI", "0")
	if ansiEnabled() || strings.Contains((picker{w: 100, h: 18}).View(), "👤") {
		t.Fatal("terminal preferences ignored")
	}
	t.Setenv("CODEX_ROUTER_COLOR", "always")
	if !ansiEnabled() || !strings.Contains((picker{w: 100, h: 18}).View(), "\x1b[") {
		t.Fatal("color override ignored")
	}
	if !deckCommand.MatchString(deckStandalone+" -a 3") || deckCommand.MatchString(deckStandalone+"; exit") {
		t.Fatal("standalone command filter")
	}
}

func TestLocalWorkerRefresh(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	source := filepath.Join(home, "program")
	for _, v := range []string{"first", "second", "second"} {
		if err := os.WriteFile(source, []byte(v), 0700); err != nil {
			t.Fatal(err)
		}
		if err := stageLocalWorker(source); err != nil {
			t.Fatal(err)
		}
	}
	current, e := os.ReadFile(localWorker())
	prior, err := os.ReadFile(privatePath("worker.previous"))
	if err != nil || e != nil || string(current) != "second" || string(prior) != "first" {
		t.Fatal("worker replacement or rollback failed")
	}
	if err := os.Remove(localWorker()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(source, localWorker()); err != nil {
		t.Fatal(err)
	}
	if stageLocalWorker(source) == nil {
		t.Fatal("followed symlink")
	}
}

func TestCompatibilityLauncherThroughBinary(t *testing.T) {
	home, first, third := setupRoutedAccounts(t)
	install := filepath.Join(home, "install")
	if err := os.Mkdir(install, 0700); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("../../codex.sh")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(install, "codex.sh"), script, 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(selfPath(), filepath.Join(install, ".router-core")); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(home, "codex.sh")
	if err = os.Symlink("install/codex.sh", launcher); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(home, "bin")+":/usr/bin:/bin")
	t.Setenv("CODEX_ROUTER_DISABLE_SHARED", "1")
	t.Setenv("CODEX_STUB_EXIT", "37")
	t.Setenv("ROUTER_STUB_CLI", "1")
	for _, test := range []struct {
		args        []string
		want, extra string
	}{
		{nil, first, ""}, {[]string{"-a", "3"}, third, ""}, {[]string{"-a", "3", "--", "-a", "never", "a b"}, third, "-a\nnever\na b\n"},
	} {
		cmd := exec.Command(launcher, test.args...)
		cmd.Dir = home
		err = cmd.Run()
		if err == nil || cmd.ProcessState.ExitCode() != 37 {
			t.Fatalf("lost exit status %v", err)
		}
		selected, e := os.ReadFile(filepath.Join(home, "selected-home"))
		args, e2 := os.ReadFile(filepath.Join(home, "codex-args"))
		if e != nil || e2 != nil || string(selected) != test.want+"\n" || string(args) != "-c\ncli_auth_credentials_store=\"file\"\n"+test.extra {
			t.Fatal("account or argv changed")
		}
	}
}

func TestWizardTaskLabelIsLiteral(t *testing.T) {
	for _, args := range [][]string{{"--accept", "pass", "--", "导出 🔧"}, {"--accept=pass", "--", "导出", "🔧"}, {"导出 🔧", "--accept", "pass"}} {
		label, accept, e := flowParseLabel(args, true)
		if e != nil || label != "导出 🔧" || accept != "pass" {
			t.Fatalf("label=%q accept=%q err=%v", label, accept, e)
		}
	}
	label, accept, e := flowParseLabel([]string{"--", "--accept", "标题"}, true)
	if e != nil || label != "--accept 标题" || accept != "" {
		t.Fatal("literal text treated as options")
	}
	if _, _, e = flowParseLabel([]string{"--accept=one", "--accept", "two", "task"}, true); e == nil {
		t.Fatal("duplicate option accepted")
	}
}

func TestCompatibilityLauncherClusterGitScope(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("GIT_EXEC_PATH", "original-exec")
	t.Setenv("GIT_TEMPLATE_DIR", "original-templates")
	launcher := filepath.Join(home, "codex.sh")
	script, err := os.ReadFile("../../codex.sh")
	wfCheck(t, err)
	wfCheck(t, os.WriteFile(launcher, script, 0700))
	core := "#!/bin/sh\nprintf '%s\\n' \"$(command -v git)\" \"$GIT_EXEC_PATH\" \"$GIT_TEMPLATE_DIR\" \"$@\"\n"
	wfCheck(t, os.WriteFile(filepath.Join(home, ".router-core"), []byte(core), 0700))
	check := func(usePrivate bool, args ...string) {
		t.Helper()
		out, err := exec.Command(launcher, args...).Output()
		wfCheck(t, err)
		want := []string{"/usr/bin/git", "original-exec", "original-templates"}
		if usePrivate {
			rt := dataPath("cluster", "git-runtime")
			want = []string{filepath.Join(rt, "bin/git"), filepath.Join(rt, "libexec/git-core"), filepath.Join(rt, "share/git-core/templates")}
		}
		if string(out) != strings.Join(append(want, args...), "\n")+"\n" {
			t.Fatal("unexpected Git runtime or argument handling", args)
		}
	}
	check(false, "cluster", "status")
	release := filepath.Join(home, "Dedicated Git")
	for _, entry := range []string{"bin", "libexec/git-core", "share/git-core/templates"} {
		wfCheck(t, os.MkdirAll(filepath.Join(release, entry), 0700))
	}
	wfCheck(t, os.MkdirAll(clusterRoot(), 0700))
	wfCheck(t, os.Symlink(release, dataPath("cluster", "git-runtime")))
	check(false, "workbench", "status")
	wfCheck(t, os.WriteFile(filepath.Join(release, "bin", "git"), []byte("#!/bin/sh\nexit 0\n"), 0700))
	for _, op := range []string{"cluster", "workbench", "fleet", "workflow"} {
		check(true, op, "status")
	}
	check(false)
	check(false, "-a", "3")
	check(false, "--", "cluster", "status")
	check(false, "exec", "keep my settings")
}
