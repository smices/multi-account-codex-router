package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

func regular(path string) bool { f, e := os.Stat(path); return e == nil && f.Mode().IsRegular() }

type skill struct{ name, status, kind string }

func catalog(shared, repo string) ([]skill, error) {
	var rows []skill
	for i, base := range []string{filepath.Join(shared, "skills"), filepath.Join(shared, "skills-disabled"), filepath.Join(repo, "shared-skills")} {
		entries, err := os.ReadDir(base)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		sort.SliceStable(entries, func(i, j int) bool { return strings.ToLower(entries[i].Name()) < strings.ToLower(entries[j].Name()) })
		for _, e := range entries {
			n := e.Name()
			if strings.HasPrefix(n, ".") || strings.IndexFunc(n, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
				continue
			}
			link := e.Type()&os.ModeSymlink != 0
			if !link && !e.IsDir() {
				continue
			}
			if i == 2 {
				_, a := os.Lstat(filepath.Join(shared, "skills", n))
				_, b := os.Lstat(filepath.Join(shared, "skills-disabled", n))
				if a == nil || b == nil {
					continue
				}
			}
			p := filepath.Join(base, n)
			s := []string{"已共享", "已停用", "可安装"}[i]
			k := "目录"
			if link {
				k = "链接"
			}
			if !regular(filepath.Join(p, "SKILL.md")) {
				s = "缺少入口"
				if _, err := os.Stat(p); link && errors.Is(err, os.ErrNotExist) {
					s = "失效链接"
				}
			}
			rows = append(rows, skill{n, s, k})
		}
	}
	return rows, nil
}

func dashboard(root string, rows []skill) error {
	var cfg struct{ Accounts []struct{ Paused bool } }
	if b, err := os.ReadFile(filepath.Join(root, "config.json")); err == nil {
		if json.Unmarshal(b, &cfg) != nil {
			return errors.New("账号登记格式错误")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	paused := 0
	for _, a := range cfg.Accounts {
		if a.Paused {
			paused++
		}
	}
	counts := map[string]int{}
	for _, r := range rows {
		counts[r.status]++
	}
	fmt.Printf("账号  登记 %d  暂停 %d  ·  实时额度见「账号」\n", len(cfg.Accounts), paused)
	fmt.Printf("Skills  共享 %d  停用 %d  异常 %d  ·  修复见「Skills」\n", counts["已共享"], counts["已停用"], counts["失效链接"]+counts["缺少入口"])
	states, err := filepath.Glob(filepath.Join(root, "cluster", "batches", "*", "state.json"))
	if err != nil {
		return err
	}
	var total, passed, rejected, blocked, offline, invalid, encrypted int
	for _, p := range states {
		var b struct {
			Offline bool
			Jobs    []struct{ Phase string }
		}
		data, e := os.ReadFile(p)
		if string(data) == "Router encrypted task v1\n" {
			encrypted++
			continue
		}
		if e != nil || json.Unmarshal(data, &b) != nil {
			invalid++
			continue
		}
		if b.Offline {
			offline++
			continue
		}
		for _, j := range b.Jobs {
			total++
			switch j.Phase {
			case "passed":
				passed++
			case "rejected":
				rejected++
			case "blocked":
				blocked++
			}
		}
	}
	fmt.Printf("多机任务  通过 %d/%d  驳回 %d  阻塞 %d  其他 %d  ·  演练 %d 批  记录异常 %d\n", passed, total, rejected, blocked, total-passed-rejected-blocked, offline, invalid)
	if encrypted > 0 {
		fmt.Printf("另有 %d 个加密批次，解锁后按 F 查看\n", encrypted)
	}
	if !regular("scripts/verify") {
		fmt.Println("当前目录缺少 scripts/verify · 在项目根目录打开「质量 → 项目接入向导」")
	}
	return nil
}

func plan(root string) (string, error) {
	var steps []string
	dirs := []string{".", "backend", "frontend", "web", "server", "api"}
	safe := regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.-]*$")
	for _, parent := range []string{"services", "apps"} {
		base := filepath.Join(root, parent)
		if st, e := os.Lstat(base); e != nil || !st.IsDir() {
			continue
		}
		entries, e := os.ReadDir(base)
		if e != nil {
			return "", e
		}
		for _, entry := range entries {
			if entry.IsDir() && safe.MatchString(entry.Name()) {
				dirs = append(dirs, filepath.Join(parent, entry.Name()))
			}
		}
	}
	for _, dir := range dirs {
		base := filepath.Join(root, dir)
		if f, e := os.Lstat(base); e != nil || !f.IsDir() {
			continue
		}
		run := func(cmd string) { steps = append(steps, "(cd "+dir+" && "+cmd+")") }
		if regular(filepath.Join(base, "go.mod")) {
			run("go test ./...")
		}
		if regular(filepath.Join(base, "pom.xml")) {
			run("mvn -B test")
		}
		if regular(filepath.Join(base, "phpunit.xml")) {
			run("vendor/bin/phpunit")
		}
		if regular(filepath.Join(base, "Cargo.toml")) {
			run("cargo test --locked")
		}
		if regular(filepath.Join(base, "package.json")) {
			var pkg struct{ Scripts map[string]string }
			data, err := os.ReadFile(filepath.Join(base, "package.json"))
			if err != nil || json.Unmarshal(data, &pkg) != nil {
				return "", errors.New("无法解析 package.json")
			}
			manager := "npm"
			if regular(filepath.Join(base, "pnpm-lock.yaml")) {
				manager = "pnpm"
			} else if regular(filepath.Join(base, "yarn.lock")) {
				manager = "yarn"
			}
			for _, key := range []string{"lint", "typecheck", "test", "build"} {
				if pkg.Scripts[key] != "" {
					cmd := manager + " run " + key
					if key == "build" && (pkg.Scripts["test"] != "" || pkg.Scripts["lint"] != "" || pkg.Scripts["typecheck"] != "") {
						cmd = "if [ \"$level\" = full ]; then " + cmd + "; fi"
					}
					run(cmd)
				}
			}
		}
		tests, _ := filepath.Glob(filepath.Join(base, "tests", "test*.py"))
		if len(tests) > 0 {
			py := "python3"
			if regular(filepath.Join(base, "uv.lock")) {
				py = "uv run --locked python"
			}
			config, _ := os.ReadFile(filepath.Join(base, "pyproject.toml"))
			if strings.Contains(string(config), "pytest") || regular(filepath.Join(base, "pytest.ini")) {
				run(py + " -m pytest")
			} else {
				run(py + " -m unittest discover -s tests")
			}
		}
	}
	if len(steps) == 0 {
		return "", errors.New("没有识别出可运行的检查，请由项目维护者提供 scripts/verify")
	}
	return "#!/bin/sh\nset -eu\ncd \"$(dirname \"$0\")/..\"\nlevel=${1:-quick}\ncase \"$level\" in quick|full) ;; *) exit 2 ;; esac\n" + strings.Join(steps, "\n") + "\n", nil
}

func project(args []string) error {
	prefix, err := exec.Command("git", "rev-parse", "--show-prefix").Output()
	if err != nil || len(strings.TrimSpace(string(prefix))) != 0 {
		return errors.New("请在 Git 项目根目录操作")
	}
	if f, err := os.Lstat("scripts"); err == nil && !f.IsDir() {
		return errors.New("拒绝外部 scripts 路径")
	}
	if _, err := os.Lstat("scripts/verify"); !errors.Is(err, os.ErrNotExist) {
		return errors.New("保留现有 scripts/verify")
	}
	code, err := plan(".")
	if err != nil {
		return err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(code)))
	if len(args) == 0 {
		fmt.Print(code)
		fmt.Println("# 确认后执行 codex.sh project --apply", digest)
		return nil
	}
	if len(args) != 2 || args[0] != "--apply" || args[1] != digest {
		return errors.New("请重新预览并核对检查步骤")
	}
	if err = os.Mkdir("scripts", 0755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	dir, err := os.OpenRoot(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	f, err := dir.OpenFile("scripts/verify", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0755)
	if err != nil {
		return err
	}
	_, err = f.WriteString(code)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	fmt.Println("已生成 scripts/verify · 请审查并运行 quick 和 full 后纳入 Git")
	return nil
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("需要指定操作")
	}
	if args[0] == "vault-agent" && len(args) == 1 {
		return vaultAgent()
	}
	if args[0] == "acceptance" {
		return acceptance(args[1:])
	}
	if args[0] == "console" {
		return console(args[1:])
	}
	if args[0] == "deck" {
		return deck(args[1:])
	}
	if args[0] == "project" {
		return project(args[1:])
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	root := filepath.Join(home, ".codex-router")
	rows, err := catalog(filepath.Join(root, "shared"), filepath.Dir(exe))
	if err != nil {
		return err
	}
	if args[0] == "dashboard" && len(args) == 1 {
		return dashboard(root, rows)
	}
	if args[0] == "skills" && len(args) >= 2 && args[1] == "list" && len(args) <= 3 {
		q := ""
		if len(args) == 3 {
			q = strings.ToLower(args[2])
		}
		for _, s := range rows {
			if strings.Contains(strings.ToLower(s.name), q) {
				fmt.Println(s.status, s.name, s.kind)
			}
		}
		return nil
	}
	return errors.New("不支持的操作")
}
func main() {
	if e := run(os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
