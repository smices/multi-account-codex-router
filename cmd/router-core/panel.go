package main

import (
	"errors"
	"fmt"
	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/term"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type option struct{ label, value, hint string }
type chooser struct {
	title       string
	items       []option
	index, w, h int
	done        bool
	filter      string
	search      bool
}

func (c chooser) Init() tea.Cmd { return nil }
func (c chooser) filtered() []option {
	if c.filter == "" {
		return c.items
	}
	var filtered []option
	for _, v := range c.items {
		if strings.Contains(strings.ToLower(v.label+" "+v.hint), strings.ToLower(c.filter)) {
			filtered = append(filtered, v)
		}
	}
	return filtered
}
func (c chooser) View() string {
	if c.w < 36 || c.h < 10 {
		return "  请扩大终端 · Esc 返回"
	}
	w, color := c.w-2, ansiEnabled()
	items := c.filtered()
	title := glyph("🧭 ", "") + c.title
	var rows []string
	if c.search || c.filter != "" {
		rows = append(rows, paint(color, orange, trimCells("/ "+c.filter+"▏", w)))
	}
	hint := ""
	if c.index < len(items) {
		hint = items[c.index].hint
	}
	if len(items) == 0 {
		hint = "没有匹配项，按 Esc 清除筛选"
	}
	h := c.h - 3 - len(rows)
	rows = append(rows, actionBox(title, items, c.index, w, h, true, color)...)
	help := "↑↓ 选择  ↵ 确认  / 筛选  Esc 返回"
	if c.search {
		help = "↵ 应用筛选  Esc 清除"
	}
	rows = append(rows, paint(color, orange, trimCells(hint, w)), paint(color, muted, trimCells(help, w)))
	return " " + strings.Join(rows, "\n ")
}
func (c chooser) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		c.w, c.h = v.Width, v.Height
	case tea.KeyMsg:
		k := v.String()
		if v.Paste && !c.search {
			return c, nil
		}
		if k == "ctrl+c" {
			return c, tea.Quit
		}
		if c.search {
			switch k {
			case "esc":
				c.filter = ""
				c.search = false
			case "enter":
				c.search = false
			case "backspace":
				if c.filter != "" {
					c.filter = eraseLast(c.filter)
				}
			default:
				if len(v.Runes) > 0 && len(c.filter) < 240 {
					c.filter += cleanUI(string(v.Runes))
				}
			}
			c.index = 0
			return c, nil
		}
		n := len(c.filtered())
		switch k {
		case "esc", "q":
			if c.filter != "" {
				c.filter = ""
				c.index = 0
			} else {
				return c, tea.Quit
			}
		case "/":
			c.search = true
		case "up", "k":
			if n > 0 {
				c.index = (c.index + n - 1) % n
			}
		case "down", "j":
			if n > 0 {
				c.index = (c.index + 1) % n
			}
		case "pgdown":
			c.index = min(max(n-1, 0), c.index+max(1, c.h-9))
		case "pgup":
			c.index = max(0, c.index-max(1, c.h-9))
		case "home":
			c.index = 0
		case "end":
			c.index = max(n-1, 0)
		case "enter":
			if n > 0 {
				c.done = true
				return c, tea.Quit
			}

		}
	}
	return c, nil
}

var uiCancel = errors.New("已取消")

func pickUI(title string, items []option) (string, error) {
	if len(items) == 0 {
		return "", errors.New("没有可选项目")
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Println(title)
		for i, it := range items {
			fmt.Println(i+1, it.label)
		}
		n := num(askText("请选择编号"))
		if n < 1 || n > len(items) {
			return "", uiCancel
		}
		return items[n-1].value, nil
	}
	result, e := tea.NewProgram(chooser{title: title, items: items}, tea.WithAltScreen()).Run()
	if e != nil {
		return "", e
	}
	end := result.(chooser)
	if !end.done {
		return "", uiCancel
	}
	return end.filtered()[end.index].value, nil
}

func validGoal(v string) bool {
	return strings.TrimSpace(v) != "" && utf8.RuneCountInString(v) <= 500 && strings.IndexFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}
func askText(label string) string {
	if term.IsTerminal(int(os.Stdin.Fd())) && label != "按回车返回" {
		return interactiveText(label, false)
	}
	fmt.Print(paint(ansiEnabled(), cyan, "  › "+cleanUI(label)) + "  ")
	var b strings.Builder
	var buf [1]byte
	for {
		if _, e := io.ReadFull(os.Stdin, buf[:]); e != nil {
			return ""
		}
		if buf[0] == '\n' || buf[0] == '\r' {
			break
		}
		if b.Len() < 8192 {
			b.WriteByte(buf[0])
		}
	}
	return strings.TrimSpace(b.String())
}
func confirmUI(label string) bool {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		return strings.EqualFold(interactiveText(label, true), "y")
	}
	return strings.EqualFold(askText(label+" [y/N]"), "y")
}
func uiExec(args ...string) error {
	cmd := exec.Command(selfPath(), args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
func selectMachine(title string, all bool, omit string) (string, error) {
	names, e := registeredNames()
	if e != nil {
		return "", e
	}
	var items []option
	for _, n := range names {
		if n != omit {
			items = append(items, option{n, n, "已登记设备 · 使用本机默认账号"})
		}
	}
	if all {
		items = append(items, option{"全部设备", "", "依次显示各台设备的状态"})
	}
	return pickUI(title, items)
}
func machineSelector() error {
	name, e := selectMachine("查看已登记设备", true, "")
	if e != nil {
		return e
	}
	args := []string{"status"}
	if name != "" {
		args = append(args, "--node", name)
	}
	return clusterCommand(args)
}
func selectAccount(title string) (string, error) {
	_, accounts, e := readAccountConfig()
	if e != nil {
		return "", e
	}
	options := []option{{"自动选择", "", "使用可用账号，优先保留独立审核"}}
	def := defaultAccountID(accounts)
	for _, a := range accounts {
		if a.Paused || !hasAuth(a) {
			continue
		}
		hint := "可路由"
		if a.ID == def {
			hint = "默认账号"
		}
		options = append(options, option{fmt.Sprintf("#%d   %s", a.ID, a.Name), strconv.Itoa(a.ID), hint})
	}
	return pickUI(title, options)
}
func selectProject() error {
	choices := []option{{"输入本机目录", "", "支持 ~ 和相对路径"}}
	if isUnlocked() {
		seen := map[string]bool{}
		rows, e := localRecords()
		if e != nil {
			return e
		}
		for _, j := range rows {
			if !seen[j.root] {
				seen[j.root] = true
				choices = append(choices, option{filepath.Base(j.root), j.root, j.root})
			}
		}
	}
	root := ""
	var e error
	if len(choices) > 1 {
		root, e = pickUI("选择项目", choices)
		if e != nil {
			return e
		}
	}
	if root == "" {
		root = askText("本机 Git 项目目录")
		if root == "" {
			return uiCancel
		}
		root = expandUser(root)
	}
	return openProject(root)
}
func expandUser(s string) string {
	if s == "~" {
		return homeDir()
	}
	if strings.HasPrefix(s, "~/") {
		return filepath.Join(homeDir(), s[2:])
	}
	return s
}
func localWizard() error {
	if !isUnlocked() {
		op := "enable"
		if enabledVault() {
			op = "unlock"
		}
		if e := vaultCommand([]string{op}); e != nil {
			return e
		}
	}
	if _, e := repoTop(); e != nil {
		if e = selectProject(); e != nil {
			return e
		}
	}
	root, e := repoTop()
	if e != nil {
		return e
	}
	mode, e := pickUI("本机任务 · "+filepath.Base(root), []option{
		{"保存草稿", "save", "只保存到本机加密库，不调用模型"},
		{"立即执行", "run", "创建独立工作区，前台开发和只读审核"},
		{"后台队列", "queue", "批量添加，按负载与可用额度依序运行"},
	})
	if e != nil {
		return e
	}
	d, r := "", ""
	if mode != "save" {
		d, e = selectAccount("选择开发账号")
		if e != nil {
			return e
		}
		r, e = selectAccount("选择只读审核账号")
		if e != nil {
			return e
		}
	}
	fmt.Println("  项目", cleanUI(root))
	var jobs [][2]string
	for len(jobs) < 12 {
		label := askText("任务描述（不填写凭据）")
		if !validGoal(label) {
			return uiCancel
		}
		accept := askText("验收条件（留空使用项目验证）")
		if accept != "" && !validGoal(accept) {
			return errors.New("验收条件无效")
		}
		jobs = append(jobs, [2]string{label, accept})
		if mode == "run" || len(jobs) == 12 || !confirmUI("再添加一项？") {
			break
		}
	}
	if mode != "save" {
		fmt.Println("  将运行项目脚本并把任务上下文发送至已配置的模型服务。")
	}
	if !confirmUI(fmt.Sprintf("确认创建 %d 项？", len(jobs))) {
		return uiCancel
	}
	for _, j := range jobs {
		id, e := flowAdd(j[0], j[1])
		if e != nil {
			return e
		}
		if mode == "queue" {
			if e = queueLocal(id, num(d), num(r)); e != nil {
				return e
			}
		}
		if mode == "run" {
			all, e := currentAccounts(true)
			if e != nil {
				return e
			}
			dev, review, ok := rolePair(all, num(d), num(r))
			if !ok {
				return errors.New("暂时没有可用账号，任务已保留")
			}
			return execLocal(root, id, dev, review, false, false)
		}
	}
	return nil
}

func openProject(root string) error {
	old, e := os.Getwd()
	if e != nil {
		return e
	}
	if e = os.Chdir(root); e != nil {
		return e
	}
	if _, e = repoTop(); e != nil {
		if restore := os.Chdir(old); restore != nil {
			return restore
		}
		return e
	}
	return nil
}
