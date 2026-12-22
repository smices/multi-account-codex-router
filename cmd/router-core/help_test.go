package main

import (
	"errors"
	"strings"
	"testing"
)

func TestClassifyHelpRouterAndNativeBoundaries(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		native bool
		topic  []string
		router bool
		pass   bool
	}{
		{name: "empty"},
		{name: "short root alias", args: []string{"-h"}, topic: []string{}, router: true},
		{name: "long root alias", args: []string{"--help"}, topic: []string{}, router: true},
		{name: "help root", args: []string{"help"}, topic: []string{}, router: true},
		{name: "help all", args: []string{"help", "all"}, topic: []string{"all"}, router: true},
		{name: "help all alias", args: []string{"help", "--all"}, topic: []string{"--all"}, router: true},
		{name: "named router help", args: []string{"help", "tasks", "add"}, topic: []string{"tasks", "add"}, router: true},
		{name: "trailing router help", args: []string{"tasks", "add", "--help"}, topic: []string{"tasks", "add"}, router: true},
		{name: "short subcommand help", args: []string{"account", "remove", "-h"}, topic: []string{"account", "remove"}, router: true},
		{name: "panel alias", args: []string{"panel", "--help"}, topic: []string{"panel"}, router: true},
		{name: "panel six alias", args: []string{"panel", "6", "--help"}, topic: []string{"tui"}, router: true},
		{name: "tui classic alias", args: []string{"tui", "--classic", "--help"}, topic: []string{"tui", "--classic"}, router: true},
		{name: "native help command", args: []string{"help", "exec"}, pass: true},
		{name: "native help command flags", args: []string{"help", "exec", "--help"}, pass: true},
		{name: "native help login", args: []string{"help", "login"}, pass: true},
		{name: "ordinary help prompt", args: []string{"help", "me", "investigate", "this"}},
		{name: "unknown command help", args: []string{"unknown", "--help"}},
		{name: "help within prompt", args: []string{"Please", "help", "inspect", "this"}},
		{name: "native exec help passes directly", args: []string{"exec", "--help"}, pass: true},
		{name: "native exec resume help shape", args: []string{"exec", "resume", "--help"}, pass: true},
		{name: "help after separator is not implicit", args: []string{"exec", "--", "--help"}},
		{name: "native parameter value", args: []string{"exec", "--model", "-h"}},
		{name: "account trailing help does not rename", args: []string{"account", "rename", "4", "--help"}, topic: []string{"account", "rename", "4"}, router: true},
		{name: "accept value", args: []string{"tasks", "add", "--accept", "-h"}, topic: []string{"tasks", "add", "--accept"}, router: true},
		{name: "task trailing help does not add", args: []string{"tasks", "add", "title", "--help"}, topic: []string{"tasks", "add", "title"}, router: true},
		{name: "task update trailing help does not update", args: []string{"tasks", "update", "4", "new", "--help"}, topic: []string{"tasks", "update", "4", "new"}, router: true},
		{name: "project confirmation help", args: []string{"project", "--apply", "-h"}, topic: []string{"project", "--apply"}, router: true},
		{name: "cluster node value", args: []string{"cluster", "status", "--node", "-h"}, topic: []string{"cluster", "status", "--node"}, router: true},
		{name: "skill digest value", args: []string{"skills", "repair-all", "DIR", "--digest", "-h"}, topic: []string{"skills", "repair-all", "DIR", "--digest"}, router: true},
		{name: "help flag after separator", args: []string{"tasks", "add", "--", "--help"}},
		{name: "router command after native separator", args: []string{"tasks", "--help"}, native: true},
		{name: "resume help uses Router guidance", args: []string{"resume", "--help"}, topic: []string{"resume"}, router: true},
		{name: "unknown command help does not bypass routing", args: []string{"foo", "--help"}},
		{name: "native root help after separator", args: []string{"--help"}, native: true, pass: true},
		{name: "native help command after separator", args: []string{"help", "exec"}, native: true, pass: true},
		{name: "native review help after separator", args: []string{"review", "--help"}, native: true, pass: true},
		{name: "native help word after separator", args: []string{"help", "me", "with", "this"}, native: true, pass: true},
		{name: "native parameter value after separator", args: []string{"exec", "--model", "-h"}, native: true},
		{name: "native help option after separator", args: []string{"exec", "--", "--help"}, native: true},
		{name: "native unknown argument before help", args: []string{"exec", "--unknown", "--help"}, native: true},
		{name: "native help after exact command", args: []string{"review", "--help"}, native: true, pass: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			topic, router, pass := classifyHelp(tt.args, tt.native)
			if router != tt.router || pass != tt.pass || strings.Join(topic, "\x00") != strings.Join(tt.topic, "\x00") {
				t.Fatalf("classifyHelp(%q, native=%t) = (%q, %t, %t), want (%q, %t, %t)", tt.args, tt.native, topic, router, pass, tt.topic, tt.router, tt.pass)
			}
		})
	}
}

func TestRouterHelpListsEveryPublicManagementCommand(t *testing.T) {
	want := []string{
		"account", "acceptance", "cluster", "config", "console", "context", "dashboard", "deck", "doctor",
		"fleet", "gate", "hooks", "local", "metrics", "project", "resume-task", "review", "retry", "router-version",
		"run", "runners", "security", "skills", "status", "tasks", "tui", "ui", "update", "vault", "verify", "workbench", "workflow", "worktree",
		"resume",
	}
	if len(routerTopics) != len(want) {
		t.Fatalf("router topic count = %d, want %d", len(routerTopics), len(want))
	}
	seen := make(map[string]bool, len(routerTopics))
	for _, topic := range routerTopics {
		if seen[topic.Name] {
			t.Errorf("duplicate topic %q", topic.Name)
		}
		seen[topic.Name] = true
		if !containsString(want, topic.Name) {
			t.Errorf("unexpected topic %q", topic.Name)
		}
		if !containsString(helpGroups, topic.Group) {
			t.Errorf("topic %q has unknown group %q", topic.Name, topic.Group)
		}
		if _, err := renderRouterHelp([]string{topic.Name}, "codex-router", 92, false); err != nil {
			t.Errorf("render %s: %v", topic.Name, err)
		}
		for _, form := range topic.Forms {
			if op := formOp(form.Syntax); op != "" {
				if _, err := renderRouterHelp([]string{topic.Name, op}, "codex-router", 92, false); err != nil {
					t.Errorf("render %s %s: %v", topic.Name, op, err)
				}
			}
		}
	}
	for _, name := range want {
		if !seen[name] {
			t.Errorf("missing public topic %q", name)
		}
	}
	if findRouterTopic("panel") != findRouterTopic("tui") {
		t.Fatal("panel compatibility alias does not resolve to tui")
	}
}

func TestRouterHelpRenderingAndNarrowWidth(t *testing.T) {
	root, err := renderRouterHelp(nil, "codex-router", 92, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(root, "codex-router [路由选项]") || !strings.Contains(root, "codex-router help exec") {
		t.Fatalf("root help is missing usage or native-help guidance:\n%s", root)
	}
	root, err = renderRouterHelp(nil, "codex-router", 32, false)
	if err != nil {
		t.Fatal(err)
	}
	assertLinesFit(t, "root", root, 32)
	root, err = renderRouterHelp(nil, "codex-router", 84, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(root, "review") || strings.Contains(root, "re\nview") {
		t.Fatalf("root help split a command name while wrapping:\n%s", root)
	}
	if !strings.Contains(root, "默认启动") || !strings.Contains(root, "codex-router [命令或提示词]") {
		t.Fatalf("common entry labels look like extra commands:\n%s", root)
	}
	assertLinesFit(t, "84-column root", root, 84)

	all, err := renderRouterHelp([]string{"all"}, "codex-router", 32, false)
	if err != nil {
		t.Fatal(err)
	}
	assertLinesFit(t, "all commands", all, 32)

	for _, topic := range routerTopics {
		out, err := renderRouterHelp([]string{topic.Name}, "codex-router", 32, false)
		if err != nil {
			t.Fatalf("render narrow %s: %v", topic.Name, err)
		}
		assertLinesFit(t, topic.Name, out, 32)
	}
}

func TestRouterHelpUsesFullExamplesAndNativeCommandWording(t *testing.T) {
	tasks, err := renderRouterHelp([]string{"tasks", "add"}, "codex-router", 92, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tasks, "codex-router tasks add TASK [--accept TEXT]") || !strings.Contains(tasks, `codex-router tasks add "补充空结果测试" --accept "空数据用例通过"`) {
		t.Fatalf("task help lost its full syntax or full CLI example:\n%s", tasks)
	}

	root, err := renderRouterHelp(nil, "codex-router", 92, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(root, "查看 Codex 原生 exec 用法") || !strings.Contains(root, "-- --help") {
		t.Fatalf("root help does not distinguish native command help and native options:\n%s", root)
	}
}

func TestRouterHelpRowsAlignCJKColumns(t *testing.T) {
	page := &helpPage{width: 40}
	page.row("短", "说明甲", 12)
	page.row("长命令", "说明乙", 12)
	for _, line := range strings.Split(strings.TrimSuffix(page.String(), "\n"), "\n") {
		idx := strings.Index(line, "说明")
		if idx < 0 {
			t.Fatalf("description not rendered in %q", line)
		}
		if got := inkWidth(line[:idx]); got != 12 {
			t.Errorf("description column = %d for %q, want 12", got, line)
		}
	}
}

func TestRouterHelpErrorsAreActionable(t *testing.T) {
	for _, args := range [][]string{{"not-a-router-command"}, {"tasks", "not-a-task-operation"}} {
		_, err := renderRouterHelp(args, "codex-router", 80, false)
		if err == nil {
			t.Errorf("renderRouterHelp(%q) succeeded", args)
			continue
		}
		var exit interface{ ExitCode() int }
		if !errors.As(err, &exit) || exit.ExitCode() != 2 {
			t.Errorf("renderRouterHelp(%q) error = %v, want exit code 2", args, err)
		}
		if !strings.Contains(err.Error(), "codex-router help") {
			t.Errorf("error does not suggest help: %v", err)
		}
	}
}

func assertLinesFit(t *testing.T, label, text string, width int) {
	t.Helper()
	for i, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if got := inkWidth(line); got > width {
			t.Errorf("%s line %d has display width %d > %d: %q", label, i+1, got, width, line)
		}
	}
}

func TestRouterHelpChineseLineBreaks(t *testing.T) {
	for _, cols := range []int{72, 80, 84, 92, 100, 114} {
		text, err := renderRouterHelp([]string{"workbench"}, "~/codex.sh", cols, false)
		if err != nil {
			t.Fatal(err)
		}
		assertLinesFit(t, "workbench", text, cols)
		if !strings.Contains(text, "6 位数字配对码") || !strings.Contains(text, "Web 控制台") {
			t.Errorf("missing pairing instructions at width %d", cols)
		}
		for _, part := range strings.Split(text, "\n") {
			if strings.HasPrefix(strings.TrimSpace(part), "。") {
				t.Errorf("orphan punctuation at width %d", cols)
			}
		}
	}
	mixed := wrapHelp("先运行 workbench --no-open 获取配对码，再在浏览器打开 Web 控制台。", 26)
	if !strings.Contains(strings.Join(mixed, "\n"), "--no-open") || len(mixed) < 2 || inkWidth(mixed[0]) < 20 {
		t.Fatalf("unexpected line breaks: %q", mixed)
	}
}
