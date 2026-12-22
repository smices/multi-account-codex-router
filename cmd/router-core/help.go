package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/rivo/uniseg"
	"golang.org/x/term"
)

type helpTopic struct {
	Name, Group, Summary string
	Forms                []helpForm
	Notes                []string
}
type helpForm struct{ Syntax, Description, Example string }

func findRouterTopic(name string) *helpTopic {
	if name == "panel" {
		name = "tui"
	}
	for i := range routerTopics {
		if routerTopics[i].Name == name {
			return &routerTopics[i]
		}
	}
	return nil
}

func helpProgram() string {
	if filepath.Base(os.Args[0]) == ".router-core" {
		return "~/codex.sh"
	}
	return "codex-router"
}

func helpFlag(arg string) bool { return arg == "-h" || arg == "--help" }

var nativeHelpCommands = map[string]bool{
	"app-server": true, "apply": true, "cloud": true, "completion": true,
	"debug": true, "exec": true, "features": true, "fork": true,
	"login": true, "logout": true, "mcp": true, "mcp-server": true,
	"resume": true, "review": true, "sandbox": true, "update": true,
	"version": true,
}

func explicitNativeHelp(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if helpFlag(args[0]) || args[0] == "help" {
		return true
	}
	if !nativeHelpCommands[args[0]] {
		return false
	}
	if len(args) == 2 && helpFlag(args[1]) {
		return true
	}
	return len(args) == 3 && args[0] == "exec" && args[1] == "resume" && helpFlag(args[2])
}

// Only interpret flags in the Router segment. After --, even a command
// whose name also exists in Router is owned by the native CLI.
func classifyHelp(args []string, native bool) (topic []string, router, pass bool) {
	if len(args) == 0 {
		return
	}
	if native {
		return nil, false, explicitNativeHelp(args)
	}
	first, rest := args[0], args[1:]
	if helpFlag(first) {
		return rest, true, false
	}
	if first == "help" {
		if len(rest) == 0 || rest[0] == "all" || rest[0] == "--all" || rest[0] == "help" || helpFlag(rest[0]) || findRouterTopic(rest[0]) != nil {
			return rest, true, false
		}
		if nativeHelpCommands[rest[0]] {
			return nil, false, true
		}
		return
	}
	// Keep both help flags side-effect free on management commands,
	// even after a flag that would otherwise consume a value.
	if first == "panel" && len(rest) > 1 && rest[0] == "6" {
		for i, arg := range rest[1:] {
			if arg == "--" {
				break
			}
			if helpFlag(arg) {
				return append([]string{"tui"}, rest[i+2:]...), true, false
			}
		}
		return
	}
	if findRouterTopic(first) != nil {
		if len(rest) == 0 && first == "account" {
			return args, true, false
		}
		if len(rest) > 0 && rest[0] == "help" {
			return append([]string{first}, rest[1:]...), true, false
		}
		for i, arg := range rest {
			if arg == "--" {
				break
			}
			if helpFlag(arg) {
				return args[:i+1], true, false
			}
		}
		return
	}
	if explicitNativeHelp(args) {
		return nil, false, true
	}
	return
}

type helpPage struct {
	strings.Builder
	program string
	width   int
	color   bool
}

// Use Unicode line breaks for Chinese prose while keeping CLI flags,
// paths and hyphenated command names intact whenever they fit.
func wrapHelp(text string, width int) []string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		for inkWidth(line) > width {
			g := uniseg.NewGraphemes(line)
			cells, end, split := 0, 0, 0
			for g.Next() {
				if cells+g.Width() > width {
					break
				}
				cells += g.Width()
				end += len(g.Str())
				if g.LineBreak() == uniseg.LineDontBreak {
					continue
				}
				if end < len(line) && line[end-1] > ' ' && line[end-1] < 128 && line[end] > ' ' && line[end] < 128 {
					continue
				}
				split = end
			}
			if split == 0 || (end < len(line) && line[end] == ' ') {
				split = end
			}
			if split == 0 {
				break
			}
			lines = append(lines, strings.TrimSpace(line[:split]))
			line = strings.TrimSpace(line[split:])
		}
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func (h *helpPage) line(text string) {
	h.WriteString(text)
	h.WriteByte('\n')
}
func (h *helpPage) paragraph(prefix, text, style string) {
	for _, line := range wrapHelp(text, max(12, h.width-inkWidth(prefix))) {
		h.line(prefix + paint(h.color, style, line))
	}
}
func (h *helpPage) section(title string) {
	if h.Len() != 0 {
		h.line("")
	}
	h.paragraph("", title, cyan)
}
func (h *helpPage) row(left, right string, column int) {
	w := inkWidth(left)
	if right == "" || column+16 > h.width || w+4 > column {
		h.paragraph("  ", left, primary)
		if right != "" {
			h.paragraph("    ", right, "")
		}
		return
	}
	pad := strings.Repeat(" ", column)
	for i, s := range wrapHelp(right, h.width-column) {
		if i == 0 {
			h.line("  " + paint(h.color, primary, left) + pad[:column-w-2] + s)
		} else {
			h.line(pad + s)
		}
	}
}

var helpGroups = []string{"账号与启动", "工作台与会话", "项目与任务", "检查与验收", "多机协作", "配置与维护"}

func (h *helpPage) index(all bool) {
	if all {
		h.section("Codex Router · 全部命令")
	} else {
		h.section("Codex Router  ·  " + h.program + " [路由选项] [命令或提示词]")
		h.section("常用入口")
		for _, r := range [][2]string{
			{"默认启动", h.program + " [命令或提示词]"},
			{"指定账号", h.program + " -a ID"},
			{"账号面板", h.program + " tui"},
			{"浏览器工作台", h.program + " workbench"},
			{"账号状态", h.program + " status"},
			{"项目任务", h.program + " tasks"},
		} {
			h.row(r[0], r[1], 20)
		}
		h.section("路由选项 · 放在第一个 Codex 参数前")
		h.row("-a ID", "固定本次账号，可用于 status", 23)
		h.row("-q / -v, --verbose", "隐藏启动提示 / 显示路由诊断", 23)
		h.row("--gemini", "允许本轮按需咨询 Gemini，调用前确认", 23)
		h.row("--", "后续参数交给原生 Codex，例如 -- -a never", 23)
		h.row("-h, --help, help", "查看帮助，无需登录", 23)
	}
	if !all {
		h.section("按需查找")
	}
	for _, group := range helpGroups {
		var names []string
		if all {
			h.section(group)
		}
		for _, t := range routerTopics {
			if t.Group != group {
				continue
			}
			if all {
				h.row(t.Name, t.Summary, 20)
			} else {
				names = append(names, t.Name)
			}
		}
		if !all {
			h.row(group, strings.Join(names, "  "), 17)
		}
	}
	h.section("查具体用法")
	h.paragraph("  ", h.program+" help tasks add    或    "+h.program+" tasks add --help", primary)
	h.paragraph("  ", h.program+" help all          查看命令说明", "")
	h.paragraph("  ", h.program+" help exec         查看 Codex 原生 exec 用法", "")
	h.paragraph("  ", h.program+" -- --help         查看 Codex 全部原生选项", "")
}

func formOp(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 || f[0][0] < 'a' || f[0][0] > 'z' {
		return ""
	}
	return f[0]
}

func (h *helpPage) detail(t *helpTopic, sub string) error {
	var forms []helpForm
	var hasOps bool
	for _, f := range t.Forms {
		op := formOp(f.Syntax)
		if op != "" {
			hasOps = true
		}
		if sub == "" || sub == op {
			forms = append(forms, f)
		}
	}
	if !hasOps {
		forms = t.Forms
		sub = ""
	}
	if len(forms) == 0 {
		return commandError(2, "未找到该子命令。运行 "+h.program+" help "+t.Name+" 查看可用操作。")
	}
	h.section("Codex Router · " + strings.TrimSpace(t.Name+" "+sub))
	h.paragraph("  ", t.Summary, "")
	h.section("用法")
	var examples []string
	for _, f := range forms {
		name := strings.TrimSpace(t.Name + " " + f.Syntax)
		h.row(h.program+" "+name, f.Description, min(44, h.width/2))
		if f.Example != "" && f.Example != name {
			examples = append(examples, f.Example)
		}
	}
	if len(examples) > 0 {
		h.section("示例")
		for _, s := range examples {
			h.paragraph("  ", h.program+" "+s, green)
		}
	}
	if len(t.Notes) > 0 {
		h.section("提示")
		for _, n := range t.Notes {
			h.paragraph("  ", n, "")
		}
	}
	h.line("")
	if sub != "" {
		h.paragraph("  ", h.program+" help "+t.Name+"  查看同组操作", muted)
	} else if hasOps {
		h.paragraph("  ", h.program+" help "+t.Name+" 子命令  查看单项说明", muted)
	} else {
		h.paragraph("  ", h.program+" help all  查看全部命令", muted)
	}
	return nil
}

func renderRouterHelp(args []string, program string, width int, color bool) (string, error) {
	page := &helpPage{program: program, width: min(114, max(32, width)), color: color}
	if len(args) == 0 || args[0] == "help" || helpFlag(args[0]) {
		page.index(false)
	} else if args[0] == "all" || args[0] == "--all" {
		page.index(true)
	} else {
		t := findRouterTopic(args[0])
		if t == nil {
			return "", commandError(2, "未找到该 Router 命令。运行 "+program+" help all 查看全部命令。")
		}
		sub := ""
		if len(args) > 1 && !strings.HasPrefix(args[1], "-") && args[1] != "help" {
			sub = args[1]
		}
		if err := page.detail(t, sub); err != nil {
			return "", err
		}
	}
	return page.String(), nil
}

func showRouterHelp(topic []string) error {
	width, _, e := term.GetSize(int(os.Stdout.Fd()))
	if e != nil || width <= 0 {
		width = 92
		if n, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && n > 0 {
			width = n
		}
	}
	colored := ansiEnabled() && (term.IsTerminal(int(os.Stdout.Fd())) || os.Getenv("CODEX_ROUTER_COLOR") == "always")
	s, e := renderRouterHelp(topic, helpProgram(), width, colored)
	if e == nil {
		fmt.Print(s)
	}
	return e
}
