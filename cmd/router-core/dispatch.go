package main

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
)

//go:embed usage.txt
var usage string

func run(args []string) (err error) {
	defer catchCancel(&err)
	p, e := parseAccountRouterArgs(args)
	if e != nil {
		return e
	}
	a := p.codexArgs
	if len(a) == 0 || p.native {
		return accountCommand(args)
	}
	op, rest := a[0], a[1:]
	if op == "--help" || op == "-h" || op == "account" && len(rest) == 0 {
		fmt.Print(usage)
		return nil
	}
	management := slices.Contains([]string{"account", "config", "status", "update", "router-version", "workbench", "vault", "local", "fleet", "cluster", "doctor", "tasks", "worktree", "dashboard", "acceptance", "deck", "tui", "console", "security", "context", "hooks", "skills", "project", "metrics", "resume-task", "run", "retry", "runners", "gate", "verify", "review"}, op)
	if management {
		for _, arg := range rest {
			if arg == "--" {
				break
			}
			if arg == "-h" || arg == "--help" {
				fmt.Print(usage)
				return nil
			}
		}
	}
	if p.accountID > 0 && management && !slices.Contains([]string{"status", "run", "retry", "review", "doctor", "resume-task", "tui"}, op) {
		return commandError(2, "此管理命令不接受 -a")
	}
	scoped := a
	if p.accountID > 0 {
		scoped = append([]string{"-a", strconv.Itoa(p.accountID)}, a...)
	}
	switch op {
	case "node":
		return nodeCommand(rest)
	case "vault-agent":
		if len(rest) != 0 {
			return errors.New("内部参数无效")
		}
		return vaultAgent()
	case "vault":
		return vaultCommand(rest)
	case "console":
		return console(rest, p)
	case "tui", "panel":
		if len(rest) == 1 && ((op == "tui" && rest[0] == "--classic") || (op == "panel" && rest[0] == "6")) {
			rest = nil
		}
		if len(rest) != 0 {
			return commandError(2, "用法：tui。工程操作请使用对应 CLI 命令")
		}
		return accountPicker(p)
	case "gemini-stdio":
		if len(rest) != 0 || p.accountID > 0 || p.gemini {
			return errors.New("Gemini 工具不接受附加参数")
		}
		return geminiServe(os.Stdin, os.Stdout)
	case "workbench":
		return workbenchCommand(rest)
	case "router-version":
		if len(rest) != 0 {
			return commandError(2, "router-version 不接受额外参数")
		}
		hash := clusterRelease()
		if hash == "" {
			return errors.New("无法读取 Router 版本")
		}
		fmt.Println("Codex Router · SHA256", hash)
		return nil
	case "local":
		return localCommand(rest)
	case "fleet":
		return fleetCommand(rest)
	case "cluster":
		if len(rest) == 1 && rest[0] == "wizard" {
			return clusterWizard()
		}
		if len(rest) > 0 && slices.Contains([]string{"rehearse", "dispatch", "integrate", "resume"}, rest[0]) {
			defer keepAwake()()
		}
		return clusterCommand(rest)
	case "acceptance":
		defer keepAwake()()
		return acceptance(rest)
	case "deck":
		return deck(rest)
	case "project":
		return project(rest)
	case "dashboard":
		if len(rest) != 0 {
			return errors.New("dashboard 不接受额外参数")
		}
		rows, e := skillsCatalog()
		if e != nil {
			return e
		}
		return dashboard(routerRoot(), rows)
	case "skills":
		return skillsCommand(rest)
	case "doctor", "hooks", "security", "context", "runners":
		return diagnosticCommand(scoped)
	case "run", "retry", "gate", "verify", "review", "worktree", "tasks", "resume-task", "metrics":
		if slices.Contains([]string{"run", "retry", "gate", "verify", "review"}, op) {
			defer keepAwake()()
		}
		return flowCommand(scoped)
	case "login":
		return commandError(2, "请使用 account add 或 account retry")
	case "update":
		if len(rest) != 0 {
			return commandError(2, "update 不接受额外参数")
		}
		script := filepath.Join(filepath.Dir(selfPath()), "update.sh")
		if !regular(script) {
			return errors.New("独立安装请替换二进制文件，源码更新需要 Git checkout")
		}
		return syscall.Exec("/bin/bash", []string{"bash", script}, os.Environ())
	case "status":
		if len(rest) != 0 {
			return commandError(2, "status 不接受位置参数，请使用 -a <id> status 指定账号")
		}
		fmt.Fprintln(os.Stderr, "正在读取账号额度...")
	case "exec":
		defer keepAwake()()
	}
	if op == "help" || len(rest) == 1 && (rest[0] == "--help" || rest[0] == "-h") {
		exe, e := exec.LookPath("codex")
		if e != nil {
			return e
		}
		return syscall.Exec(exe, append([]string{"codex", "-c", "cli_auth_credentials_store=\"file\""}, a...), os.Environ())
	}
	return accountCommand(args)
}
func main() {
	if e := run(os.Args[1:]); e != nil {
		if errors.Is(e, uiCancel) {
			return
		}
		var status interface{ ExitCode() int }
		code := 1
		if errors.As(e, &status) && status.ExitCode() > 0 {
			code = status.ExitCode()
		}
		if os.Args[0] != "" {
			fmt.Fprintln(os.Stderr, e)
		}
		os.Exit(code)
	}
}
