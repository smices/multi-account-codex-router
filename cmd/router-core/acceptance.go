package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type evidence struct {
	Commit string    `json:"commit"`
	Mode   string    `json:"mode"`
	Time   time.Time `json:"time"`
	Passed bool      `json:"passed"`
	Stage  string    `json:"stage"`
}

func gitAt(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "commit.gpgSign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("Git %s 失败，需有效的本地 Git 仓库", args[0])
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

func unchanged(repo, sha string) error {
	head, e := gitAt(repo, "rev-parse", "HEAD")
	status, err := gitAt(repo, "status", "--porcelain", "--untracked-files=normal")
	if e != nil || err != nil || head != sha || status != "" {
		return errors.New("提交或工作区发生变化，验收无效")
	}
	return nil
}

func checkEntry(repo, name string) error {
	for _, path := range []string{"scripts", "scripts/" + name} {
		f, e := os.Lstat(filepath.Join(repo, path))
		if e != nil || f.Mode()&os.ModeSymlink != 0 || (path == "scripts" && !f.IsDir()) || (path != "scripts" && (!f.Mode().IsRegular() || f.Mode()&0111 == 0)) {
			return fmt.Errorf("需要受 Git 管理的可执行文件 scripts/%s，路径不得为符号链接", name)
		}
	}
	return nil
}

func verifyAction(repo, home, name, mode string) error {
	if e := checkEntry(repo, name); e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	args := []string{}
	if name == "verify" {
		args = append(args, mode)
	}
	cmd := exec.CommandContext(ctx, filepath.Join(repo, "scripts", name), args...)
	cmd.Dir = repo
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "LANG=en_US.UTF-8", "CI=1", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GOTOOLCHAIN=local"}
	if py := os.Getenv("CODEX_ROUTER_PYTHON"); filepath.IsAbs(py) {
		cmd.Env = append(cmd.Env, "CODEX_ROUTER_PYTHON="+py)
	}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("scripts/%s 未通过 (%w)", name, err)
	}
	return nil
}

func verifySnapshot(root, sha string, ev *evidence) error {
	tmp, e := os.MkdirTemp("", "router-verify-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	repo, home, pack := filepath.Join(tmp, "checkout"), filepath.Join(tmp, "home"), filepath.Join(tmp, "input.bundle")
	if e = os.Mkdir(home, 0700); e != nil {
		return e
	}
	if _, e = gitAt(root, "bundle", "create", pack, "HEAD"); e != nil {
		return e
	}
	if _, e = gitAt(tmp, "init", "-q", repo); e != nil {
		return e
	}
	if _, e = gitAt(repo, "fetch", "--no-tags", pack, "HEAD"); e != nil {
		return e
	}
	if _, e = gitAt(repo, "checkout", "--detach", "FETCH_HEAD"); e != nil {
		return e
	}
	if e = unchanged(repo, sha); e != nil {
		return e
	}
	if e = checkEntry(repo, "verify"); e != nil {
		return e
	}
	for _, name := range []string{"agent-setup", "verify"} {
		if _, e := os.Lstat(filepath.Join(repo, "scripts", name)); name == "agent-setup" && os.IsNotExist(e) {
			continue
		}
		ev.Stage = name
		if e = verifyAction(repo, home, name, ev.Mode); e != nil {
			return e
		}
		if e = unchanged(repo, sha); e != nil {
			return e
		}
	}
	ev.Stage = "final"
	return unchanged(root, sha)
}

func acceptance(args []string) error {
	if len(args) != 1 || (args[0] != "quick" && args[0] != "full" && args[0] != "status") {
		return errors.New("用法 acceptance quick|full|status")
	}
	root, e := gitAt(".", "rev-parse", "--show-toplevel")
	if e != nil {
		return e
	}
	sha, e := gitAt(root, "rev-parse", "--verify", "HEAD")
	if e != nil {
		return e
	}
	if e = unchanged(root, sha); e != nil {
		return e
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return e
	}
	dir := filepath.Join(home, ".codex-router", "acceptance", fmt.Sprintf("%x", sha256.Sum256([]byte(root))), sha)
	if args[0] == "status" {
		full := false
		for _, kind := range []string{"quick", "full"} {
			data, err := os.ReadFile(filepath.Join(dir, kind+".json"))
			var ev evidence
			if err != nil || json.Unmarshal(data, &ev) != nil || ev.Commit != sha || ev.Mode != kind {
				fmt.Println(kind, "无本提交记录")
				continue
			}
			if kind == "full" {
				full = ev.Passed
			}
			fmt.Println(kind, sha[:12], ev.Time.Format(time.RFC3339), map[bool]string{true: "通过", false: "失败"}[ev.Passed], ev.Stage)
		}
		if !full {
			return errors.New("本提交尚未通过完整验收")
		}
		return nil
	}
	if e = os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	lock, e := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	defer lock.Close()
	if e = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		return errors.New("正在验收该提交")
	}
	ev := evidence{Commit: sha, Mode: args[0], Stage: "checkout"}
	fmt.Println("隔离检出", sha[:12], ev.Mode, "· 执行受信任的项目脚本")
	result := verifySnapshot(root, sha, &ev)
	ev.Time = time.Now().UTC()
	ev.Passed = result == nil
	tmp, e := os.CreateTemp(dir, ".evidence")
	if e != nil {
		return e
	}
	defer os.Remove(tmp.Name())
	if e = json.NewEncoder(tmp).Encode(ev); e != nil {
		tmp.Close()
		return e
	}
	if e = tmp.Close(); e != nil {
		return e
	}
	if e = os.Rename(tmp.Name(), filepath.Join(dir, ev.Mode+".json")); e != nil {
		return e
	}
	if result == nil {
		fmt.Println("验收通过", sha[:12], ev.Mode)
	}
	return result
}
