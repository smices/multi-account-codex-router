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
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type option struct{ label, value, hint string }
type chooser struct {
	title             string
	items             []option
	index, w, h, page int
	done              bool
	filter            string
	search            bool
	nextPage          int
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
	color := ansiEnabled()
	w := c.w - 4
	items := c.filtered()
	count := fmt.Sprintf("%d / %d", min(c.index+1, len(items)), len(items))
	heading := glyph("🧭", "◆") + "  " + c.title
	rows := []string{paint(color, cyan, cell(heading, w-len(count))) + paint(color, muted, count)}
	if c.page > 0 {
		rows = append(rows, tabs(w, c.page, color))
	}
	if c.h >= 15 {
		rows = append(rows, "")
	}
	if c.search || c.filter != "" {
		rows = append(rows, paint(color, orange, "/ "+trimCells(c.filter, w-2)))
	}
	visible := max(1, c.h-len(rows)-5)
	start := max(0, min(c.index-visible/2, len(items)-visible))
	for i := start; i < min(len(items), start+visible); i++ {
		it := items[i]
		line := " " + it.label
		if w >= 82 && it.hint != "" {
			left := min(38, w/2)
			line = cell(line, left) + trimCells(it.hint, w-4-left)
		}
		if c.index == i {
			rows = append(rows, paint(color, highlight, cell(" ▸ "+line, w)))
		} else {
			if w >= 82 && it.hint != "" {
				left := min(38, w/2)
				rows = append(rows, "   "+cell(" "+it.label, left)+paint(color, muted, trimCells(it.hint, w-4-left)))
			} else {
				rows = append(rows, "   "+trimCells(line, w-3))
			}
		}
	}
	if len(items) == 0 {
		rows = append(rows, paint(color, orange, "  没有匹配项，按 Esc 清除筛选"))
	}
	for len(rows) < c.h-4 {
		rows = append(rows, "")
	}
	hint := ""
	if c.index < len(items) {
		hint = items[c.index].hint
	}
	rows = append(rows, paint(color, orange, trimCells(hint, w)))
	help := "↑↓ 选择   ↵ 确认   / 筛选   Esc 返回"
	if c.page > 0 && w >= 60 {
		help += "   ←→ 切换分组"
	}
	if c.page > 0 && w >= 89 {
		help += "   P 项目   A 账号   T 任务"
	}
	if c.search {
		help = "输入关键词   ↵ 应用筛选   Esc 清除"
	}
	rows = append(rows, paint(color, muted, trimCells(help, w)))
	return "  " + strings.Join(rows, "\n  ")
}
func (c chooser) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		c.w, c.h = v.Width, v.Height
	case tea.KeyMsg:
		k := v.String()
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
					_, size := utf8.DecodeLastRuneInString(c.filter)
					c.filter = c.filter[:len(c.filter)-size]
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
		case "p", "a", "t":
			if c.page > 0 {
				c.nextPage = map[string]int{"p": 8, "a": 9, "t": 10}[k]
				return c, tea.Quit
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
		case "left", "h", "right", "l", "tab", "1", "2", "3", "4", "5", "6", "7":
			if c.page > 0 {
				switch k {
				case "left", "h":
					c.nextPage = (c.page+5)%7 + 1
				case "right", "l", "tab":
					c.nextPage = c.page%7 + 1
				default:
					c.nextPage = num(k)
				}
				return c, tea.Quit
			}
		}
	}
	return c, nil
}

var uiCancel = errors.New("已取消")

func chooseScreen(title string, items []option, page, index int) (int, int, error) {
	if len(items) == 0 {
		return 0, 0, errors.New("没有可选项目")
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Println(title)
		for i, it := range items {
			fmt.Println(i+1, it.label)
		}
		n := num(askText("请选择编号"))
		if n < 1 || n > len(items) {
			return 0, 0, uiCancel
		}
		return n - 1, 0, nil
	}
	result, e := tea.NewProgram(chooser{title: title, items: items, page: page, index: index}, tea.WithAltScreen()).Run()
	if e != nil {
		return 0, 0, e
	}
	end := result.(chooser)
	if end.nextPage > 0 {
		return 0, end.nextPage, nil
	}
	if !end.done {
		return 0, 0, uiCancel
	}
	it := end.filtered()[end.index]
	for i, v := range items {
		if v == it {
			return i, 0, nil
		}
	}
	return 0, 0, uiCancel
}
func pickUI(title string, items []option) (string, error) {
	index, _, e := chooseScreen(title, items, 0, 0)
	if e != nil {
		return "", e
	}
	return items[index].value, nil
}
func validGoal(v string) bool {
	return strings.TrimSpace(v) != "" && utf8.RuneCountInString(v) <= 500 && strings.IndexFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}
func askText(label string) string {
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
func confirmUI(label string) bool { return strings.EqualFold(askText(label+" [y/N]"), "y") }
func uiExec(args ...string) error {
	cmd := exec.Command(selfPath(), args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
func uiPause(e error) {
	if errors.Is(e, uiCancel) {
		return
	}
	if e != nil {
		fmt.Println(paint(ansiEnabled(), rose, "  "+cleanUI(e.Error())))
	}
	if term.IsTerminal(int(os.Stdin.Fd())) {
		askText("按回车返回")
	}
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
func selectAccount(title string, auto, paused bool) (string, error) {
	_, accounts, e := readAccountConfig()
	if e != nil {
		return "", e
	}
	var options []option
	if auto {
		options = append(options, option{"自动选择", "", "使用可用账号，优先保留独立审核"})
	}
	def := defaultAccountID(accounts)
	for _, a := range accounts {
		if a.Paused && !paused {
			continue
		}
		hint := "可路由"
		if a.ID == def {
			hint = "默认账号"
		}
		if a.Paused {
			hint = "已暂停"
		}
		if !regular(filepath.Join(a.Home, "auth.json")) {
			hint += " · 缺少授权文件"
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
	if e = os.Chdir(root); e != nil {
		return e
	}
	_, e = repoTop()
	return e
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
		d, e = selectAccount("选择开发账号", true, false)
		if e != nil {
			return e
		}
		r, e = selectAccount("选择只读审核账号", true, false)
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
func chooseTask() (string, error) {
	root, e := repoTop()
	if e != nil {
		return "", e
	}
	m, e := loadProject(localProjectPath(root))
	if e != nil {
		return "", e
	}
	options := []option{}
	for k, t := range obj(m["tasks"]) {
		item := obj(t)
		options = append(options, option{"#" + k + "   " + str(item["label"]), k, stageText(str(item["phase"]))})
	}
	sort.Slice(options, func(i, j int) bool { return num(options[i].value) > num(options[j].value) })
	return pickUI("选择当前项目任务", options)
}
func uiAction(args []string) error {
	if len(args) == 0 {
		return uiCancel
	}
	switch args[0] {
	case "m":
		return machineSelector()
	case "n":
		return localWizard()
	case "u":
		return vaultCommand([]string{"unlock"})
	case "x":
		if confirmUI("锁定将中断正在运行的本机任务，确认？") {
			return vaultCommand([]string{"lock"})
		}
	case "e":
		if confirmUI("确认信任项目并执行隔离验收？") {
			return uiExec("acceptance", "full")
		}
	case "i":
		if len(args) == 2 && confirmUI("在当前项目新建候选分支，不切换或合并？") {
			return fleetReceive(args[1])
		}
	case "?":
		fmt.Println("  1 工作台   2 任务   3 质量   4 环境   5 多机   6 账号   7 Skills\n  N 本机任务   M 已登记设备   F 切换看板   E 项目验收   I 导入候选\n  ↑↓ 选择   ↵ 详情   R 刷新   L 实时额度   U 解锁   X 锁定   Q 返回\n  功能菜单内用 / 筛选，← → 切换分组。")
		return nil
	}
	return uiCancel
}
func detailUI(fleet, id string) error {
	fn := localOverview
	if fleet == "true" {
		fn = fleetOverview
	}
	b, e := fn(false)
	if e != nil {
		return e
	}
	for _, j := range b.Jobs {
		if j.ID == id {
			fmt.Println(paint(ansiEnabled(), primary, "  "+cleanUI(j.Title)))
			fmt.Println("  " + stageText(j.Phase) + "  ·  " + cleanUI(j.Developer+" → "+j.Auditor) + "   " + cleanUI(j.Sha))
			if j.Error != "" {
				fmt.Println("  " + cleanUI(j.Error))
			}
			for _, d := range j.Details {
				fmt.Println("  " + cleanUI(d.Severity+"  "+d.Detail))
			}
			if strings.HasPrefix(id, "本项目-") {
				return uiExec("tasks", "show", strings.TrimPrefix(id, "本项目-"))
			}
			return nil
		}
	}
	return errors.New("任务已变化，请刷新")
}
func panelCommand(a []string, initial int) error {
	if len(a) >= 2 && a[0] == "action" {
		uiPause(uiAction(a[1:]))
		return nil
	}
	if len(a) == 3 && a[0] == "detail" {
		uiPause(detailUI(a[1], a[2]))
		return nil
	}
	page := 1
	if len(a) > 0 {
		page = num(a[0])
	}
	if page < 1 || page > 7 {
		return errors.New("无效分组")
	}
	idx := 0
	account := ""
	if initial > 0 {
		account = strconv.Itoa(initial)
	}
	for {
		items := menuItems(page)
		title := "CODEX ROUTER  /  " + pageNames[page-1]
		if account != "" {
			title += " · #" + account
		}
		i, next, e := chooseScreen(title, items, page, idx)
		if e != nil {
			if errors.Is(e, uiCancel) {
				return nil
			}
			return e
		}
		if next > 7 {
			switch next {
			case 8:
				if e := selectProject(); e != nil {
					uiPause(e)
				}
			case 9:
				if v, e := selectAccount("本次面板使用的账号", true, false); e == nil {
					account = v
				} else {
					uiPause(e)
				}
			case 10:
				uiPause(runMenu(option{value: "tasks show ID"}, account))
			}
			continue
		}
		if next != 0 {
			page, idx = next, 0
			continue
		}
		idx = i
		entry := items[i]
		if entry.value == "@pick" {
			v, e := selectAccount("本次面板使用的账号", true, false)
			if e == nil {
				account = v
			}
			continue
		}
		if entry.value == "@projectdir" {
			if e := selectProject(); e != nil {
				uiPause(e)
			}
			continue
		}
		uiPause(runMenu(entry, account))
	}
}
