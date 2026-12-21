package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Agent Deck owns terminal persistence. Keep routing, credentials and model
// selection in the existing launcher, even when the upstream binary changes.
const deckProfile = "codex-router"
const deckStandalone = `"$HOME/.local/bin/codex-router"`
const deckLauncher = `bash "$HOME/codex.sh"`

var deckID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,95}$`)
var deckCommand = regexp.MustCompile("^(?:" + regexp.QuoteMeta(deckLauncher) + "|" + regexp.QuoteMeta(deckStandalone) + ")" + `(?: -a ([1-9][0-9]*))?$`)

type session struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	Account string `json:"account"`
}

func printable(s string) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 80 && strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}

func deckRows(data []byte) ([]session, error) {
	var raw []struct {
		ID, Title, Profile, Command, Status string
		Archived                            bool
	}
	if json.Unmarshal(data, &raw) != nil || raw == nil {
		return nil, errors.New("Agent Deck 列表格式不兼容，请检查版本")
	}
	rows := []session{}
	for _, r := range raw {
		match := deckCommand.FindStringSubmatch(r.Command)
		if r.Profile != deckProfile || r.Archived || match == nil || !deckID.MatchString(r.ID) {
			continue
		}
		if !printable(r.Title) {
			r.Title = "未命名"
		}
		if !printable(r.Status) {
			r.Status = "unknown"
		}
		rows = append(rows, session{r.ID, r.Title, r.Status, match[1]})
	}
	return rows, nil
}

func deckProcess(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "agent-deck", append([]string{"-p", deckProfile}, args...)...)
	env := []string{}
	for _, v := range os.Environ() {
		k, _, _ := strings.Cut(v, "=")
		if strings.HasPrefix(k, "AGENTDECK_") || k == "CODEX_HOME" || k == "CODEX_ROUTER_SCRIPT" || k == "CODEX_ROUTER_PYTHON" {
			continue
		}
		env = append(env, v)
	}
	cmd.Env = append(env, "DO_NOT_TRACK=1", "AGENTDECK_TELEMETRY=0")
	return cmd
}

func queryDeck(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := deckProcess(ctx, args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("Agent Deck 操作失败，请检查 deck doctor 和本机版本 (%w)", err)
	}
	return out, nil
}

func standaloneLauncher() bool {
	exe, err := os.Stat(selfPath())
	if err != nil {
		return false
	}
	link, err := os.Stat(filepath.Join(homeDir(), ".local", "bin", "codex-router"))
	return err == nil && link.Mode().IsRegular() && os.SameFile(link, exe)
}
func checkLauncher() error {
	if standaloneLauncher() {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	a, e1 := os.Stat(filepath.Join(home, "codex.sh"))
	b, e2 := os.Stat(filepath.Join(filepath.Dir(exe), "codex.sh"))
	if e1 != nil || e2 != nil || !a.Mode().IsRegular() || !os.SameFile(a, b) {
		return errors.New("本机 codex.sh 与当前 Router 不一致，请核对启动链接")
	}
	return nil
}

func deckDoctor() error {
	ok := true
	for _, name := range []string{"agent-deck", "tmux"} {
		arg := "version"
		if name == "tmux" {
			arg = "-V"
		}
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		cmd := exec.CommandContext(ctx, name, arg)
		cmd.Env = append(os.Environ(), "DO_NOT_TRACK=1", "AGENTDECK_TELEMETRY=0")
		out, e := cmd.Output()
		cancel()
		version := regexp.MustCompile(`[0-9]+\.[0-9]+(?:\.[0-9]+)?[a-z]?`).Find(out)
		if e != nil || version == nil {
			fmt.Println(name, "未安装或不可用")
			ok = false
		} else {
			fmt.Println(name, string(version))
		}
	}
	if err := checkLauncher(); err != nil {
		return err
	}
	if !ok {
		return errors.New("请运行 deck doctor 检查会话工具，按需使用 deck install --apply 安装")
	}
	for _, check := range []struct{ args, options []string }{
		{[]string{"add", "--help"}, []string{"-cmd", "-json", "-title-lock", "-no-identity", "-no-parent", "-worktree", "-new-branch", "-location"}},
		{[]string{"session", "start", "--help"}, []string{"-attach"}},
	} {
		help, err := queryDeck(check.args...)
		if err != nil {
			return err
		}
		for _, opt := range check.options {
			if !strings.Contains(string(help), opt) {
				return fmt.Errorf("Agent Deck 未提供所需参数 %s，请核对版本", opt)
			}
		}
	}
	fmt.Println("Router 启动链接和会话参数正常 · 不启动 Web 服务 · 已禁用使用遥测")
	return nil
}

func manageDeck(action string) error {
	if _, err := exec.LookPath("brew"); err != nil {
		return errors.New("需要 Homebrew")
	}
	args := []string{action, "agent-deck"}
	if action == "install" {
		if _, err := exec.LookPath("tmux"); err != nil {
			args = append(args, "tmux")
		}
	}
	cmd := exec.Command("brew", args...)
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	cmd.Env = append(os.Environ(), "HOMEBREW_NO_INSTALL_CLEANUP=1", "HOMEBREW_NO_ANALYTICS=1")
	if err := cmd.Run(); err != nil {
		return err
	}
	return deckDoctor()
}

func runTerminal(args ...string) error {
	cmd := deckProcess(context.Background(), args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func checkWorktree(original, target, base string) error {
	if original == target || !regular(filepath.Join(target, ".git")) {
		return errors.New("未检出独立工作区")
	}
	common := func(dir string) (string, error) {
		out, err := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
		if err != nil {
			return "", err
		}
		return filepath.EvalSymlinks(strings.TrimSuffix(string(out), "\n"))
	}
	root, e1 := common(original)
	sibling, e2 := common(target)
	if e1 != nil || e2 != nil || root != sibling {
		return errors.New("工作区不属于原仓库，未启动")
	}
	head, e := exec.Command("git", "-C", target, "rev-parse", "--verify", "HEAD").Output()
	if e != nil || string(head) != base {
		return errors.New("工作区基准变化，未启动，请核对 Git 工作区")
	}
	return nil
}

func newSession(args []string) error {
	flags := flag.NewFlagSet("deck new", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	account := flags.String("account", "", "")
	attach := flags.Bool("attach", false, "")
	tree := flags.String("worktree", "", "")
	if flags.Parse(args) != nil || flags.NArg() != 1 || !printable(strings.TrimSpace(flags.Arg(0))) {
		return errors.New("用法 deck new [--account ID] [--worktree NAME] [--attach] -- 标题（1 到 80 字）")
	}
	title := strings.TrimSpace(flags.Arg(0))
	command := deckLauncher
	if standaloneLauncher() {
		command = deckStandalone
	}
	if *account != "" {
		id, err := strconv.Atoi(*account)
		if err != nil || id < 1 || strconv.Itoa(id) != *account {
			return errors.New("无效账号编号")
		}
		command += " -a " + *account
	}
	if err := checkLauncher(); err != nil {
		return err
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		return errors.New("请先安装 tmux")
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	create := []string{"add", dir, "--title", title, "--cmd", command, "--no-identity", "--no-parent", "--title-lock", "--json"}
	var base string
	if *tree != "" {
		if !regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,47}$").MatchString(*tree) {
			return errors.New("工作区名称需为英文、数字、短横线或下划线，最长 48 字符")
		}
		head, e := exec.Command("git", "rev-parse", "--verify", "HEAD").Output()
		if e != nil {
			return errors.New("工作区模式需要有提交的 Git 仓库")
		}
		base = string(head)
		create = append(create, "--worktree", "router-deck/"+*tree, "--new-branch", "--location", "sibling")
	}
	data, err := queryDeck(create...)
	if err != nil {
		return err
	}
	type response struct {
		ID, Profile, Command, Path string
		Resolved                   string `json:"resolved_command"`
		Success, Started           bool
	}
	var result response
	if json.Unmarshal(data, &result) != nil || !result.Success || result.Started || result.Profile != deckProfile || result.Command != command || result.Resolved != command || !deckID.MatchString(result.ID) {
		return errors.New("创建结果与 Router 启动计划不一致，未请求启动，请核对会话列表")
	}
	fmt.Println("已登记会话", result.ID)
	original, e1 := filepath.EvalSymlinks(dir)
	target, e2 := filepath.EvalSymlinks(result.Path)
	if e1 != nil || e2 != nil || !filepath.IsAbs(target) {
		return errors.New("无法确认会话工作目录，未启动")
	}
	if *tree == "" {
		if original != target {
			return errors.New("会话目录与选择不一致，未启动")
		}
	} else if err := checkWorktree(original, target, base); err != nil {
		return err
	}
	start := []string{"session", "start", result.ID}
	if *attach {
		start = append(start, "--attach")
	}
	return runTerminal(start...)
}

func deck(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch args[0] {
	case "doctor":
		if len(args) == 1 {
			return deckDoctor()
		}
	case "install", "upgrade":
		if len(args) == 2 && args[1] == "--apply" {
			return manageDeck(args[0])
		}
		return errors.New("将通过 Homebrew 安装或更新本机工具，确认执行请加 --apply")
	case "new":
		return newSession(args[1:])
	case "list", "attach":
		attach := args[0] == "attach"
		if attach && (len(args) != 2 || !deckID.MatchString(args[1])) {
			return errors.New("需要完整会话 ID")
		}
		if !attach && !(len(args) == 1 || len(args) == 2 && args[1] == "--json") {
			return errors.New("用法 deck list [--json]")
		}
		out, err := queryDeck("list", "--json")
		if err != nil {
			return err
		}
		rows, err := deckRows(out)
		if err != nil {
			return err
		}
		if attach {
			for _, r := range rows {
				if r.ID == args[1] {
					return runTerminal("session", "attach", r.ID)
				}
			}
			return errors.New("未找到对应的 Router 会话")
		}
		if len(args) == 2 {
			return json.NewEncoder(os.Stdout).Encode(rows)
		}
		for _, r := range rows {
			fmt.Println(r.ID, r.Status, r.Title)
		}
		if len(rows) == 0 {
			fmt.Println("暂无 Router 托管会话")
		}
		return nil
	}
	return errors.New("deck 支持 doctor、install、upgrade、new、list、attach")
}
