package main

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/rivo/uniseg"
)

type pageCursor struct {
	pos, sort  int
	desc       bool
	query, key string
}
type desk struct {
	page, w, h, account, generation int
	fleet, busy                     bool
	project, clock, note, err       string
	mode, find, prior               string
	global                          bool
	liveUntil                       time.Time
	offset, action                  int
	data                            board
	source, sheet                   deskSheet
	cursors                         [8]pageCursor
	results                         map[string]string
	output, title                   string
}
type deskResult struct {
	generation int
	project    string
	data       board
	sheet      deskSheet
	err        error
}
type deskTick time.Time

func newDesk(account int) desk {
	return desk{account: account, page: 1, busy: true, results: map[string]string{}, sheet: deskSheet{title: "任务队列", empty: "正在读取…"}}
}
func (m *desk) cursor() *pageCursor { return &m.cursors[m.page] }
func (m desk) scope() string {
	if m.page == 5 || m.page == 1 && m.fleet {
		return "多机"
	}
	return "本机"
}
func (m desk) selected() (deskRow, bool) {
	i := m.cursor().pos
	if i >= 0 && i < len(m.sheet.rows) {
		return m.sheet.rows[i], true
	}
	return deskRow{}, false
}
func (m desk) options() []option {
	if m.mode == "palette" || m.mode == "commands" {
		items := menuItems(m.page)
		if m.mode == "commands" {
			return items
		}
		if m.global {
			items = nil
			for page, group := range pageNames {
				for _, it := range menuItems(page + 1) {
					it.label = group + " · " + it.label
					items = append(items, it)
				}
			}
		}
		var out []option
		for _, o := range items {
			if matches(m.find, o.label+" "+o.hint+" "+o.value) {
				out = append(out, o)
			}
		}
		return out
	}
	if r, ok := m.selected(); ok && len(r.actions) > 0 {
		return r.actions
	}
	if m.page == 1 && m.fleet {
		return menuItems(5)
	}
	if m.page == 1 || m.page == 2 {
		return append(pickOptions(1, "@local", "@add", "@projectdir", "@pick", "@codex"), option{"查看账号", "@accounts", "查看账号状态与额度"}, option{"浏览 Skills", "@skills", "共享和修复"})
	}
	return menuItems(m.page)
}
func matches(query, text string) bool {
	text = strings.ToLower(text)
	for _, k := range strings.Fields(strings.ToLower(query)) {
		if !strings.Contains(text, k) {
			return false
		}
	}
	return true
}
func (m *desk) rebuild() {
	c := m.cursor()
	m.sheet = m.source
	m.sheet.rows = nil
	for _, r := range m.source.rows {
		if matches(c.query, strings.Join(r.fields, " ")+" "+strings.Join(r.lines, " ")) {
			m.sheet.rows = append(m.sheet.rows, r)
		}
	}
	rows := m.sheet.rows
	if c.sort > 0 && c.sort <= len(m.sheet.columns) {
		column := c.sort - 1
		sort.SliceStable(rows, func(i, j int) bool {
			a, b := rows[i].fields[column], rows[j].fields[column]
			if c.desc {
				a, b = b, a
			}
			number := func(s string) (float64, error) {
				return strconv.ParseFloat(strings.Trim(strings.TrimSpace(s), "#%"), 64)
			}
			x, e := number(a)
			y, f := number(b)
			if e == nil && f == nil {
				return x < y
			}
			if e == nil || f == nil {
				return e == nil
			}
			return strings.ToLower(a) < strings.ToLower(b)
		})
	}
	c.pos = min(c.pos, max(0, len(rows)-1))
	for i, r := range rows {
		if r.key == c.key {
			c.pos = i
			break
		}
	}
	if r, ok := m.selected(); ok {
		c.key = r.key
	}
}
func (m *desk) move(pos int) {
	c := m.cursor()
	c.pos = max(0, min(len(m.sheet.rows)-1, pos))
	if r, ok := m.selected(); ok {
		c.key = r.key
	}
	m.action = 0
}
func (m desk) fetch(live bool) tea.Cmd {
	m.results = maps.Clone(m.results)
	return func() tea.Msg {
		r := deskResult{generation: m.generation, project: "未选项目"}
		if p, e := repoTop(); e == nil {
			r.project = filepath.Base(p)
		}
		switch m.page {
		case 6:
			r.sheet, r.err = accountSheet(live)
		case 7:
			r.sheet, r.err = skillSheet()
		case 3, 4:
			r.sheet = toolsSheet(m.page, m.results)
		default:
			fn := localOverview
			if m.page == 5 || m.page == 1 && m.fleet {
				fn = fleetOverview
			}
			r.data, r.err = fn(live)
			if r.err == nil {
				if m.page == 5 {
					r.sheet = devices(r.data)
				} else {
					r.sheet = taskSheet(r.data, m.page == 2)
					if m.page == 1 && m.fleet {
						r.sheet.empty = "暂无多机任务，按 Tab 打开多机操作"
					}
				}
			}
		}
		if m.page >= 6 || m.page == 3 || m.page == 4 {
			r.data.Service = pageNames[m.page-1] + " · " + r.sheet.summary
		}
		return r
	}
}
func (m *desk) reload(live bool) tea.Cmd {
	m.busy = true
	m.generation++
	if live {
		m.liveUntil = time.Now().Add(time.Minute)
	} else {
		m.liveUntil = time.Time{}
	}
	m.err = ""
	return m.fetch(live)
}
func (m *desk) switchPage(page int) tea.Cmd {
	m.page = page
	m.output = ""
	m.mode, m.note, m.find, m.err = "", "", "", ""
	m.action, m.offset = 0, 0
	m.data = board{}
	m.source = deskSheet{title: pageNames[page-1], empty: "正在读取…"}
	m.sheet = m.source
	return m.reload(false)
}
func deskTimer() tea.Cmd {
	return tea.Tick(10*time.Second, func(t time.Time) tea.Msg { return deskTick(t) })
}
func (m desk) Init() tea.Cmd { return tea.Batch(m.fetch(false), deskTimer()) }
func (m desk) View() string  { return m.render(m.w, m.h, ansiEnabled()) }
func (m desk) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = v.Width, v.Height
		m.clampOffset()
	case deskResult:
		if v.generation != m.generation {
			return m, nil
		}
		m.busy = false
		m.clock = time.Now().Format("15:04:05")
		if v.err != nil {
			m.err = cleanUI(v.err.Error())
			m.data = board{}
			m.source = deskSheet{title: pageNames[m.page-1], empty: "读取失败，按 R 重试"}
		} else {
			m.source, m.data, m.project = v.sheet, v.data, v.project
		}
		m.rebuild()
	case deskTick:
		if !m.busy && m.mode == "" && (m.page == 1 || m.page == 2 || m.page == 5) && m.err == "" && time.Now().After(m.liveUntil) {
			return m, tea.Batch(m.reload(false), deskTimer())
		}
		return m, deskTimer()
	case operationResult:
		if v.generation != m.generation {
			return m, nil
		}
		if v.selectFirst {
			m.cursors[m.page] = pageCursor{}
		}
		m.mode, m.note, m.offset, m.action = "", "", 0, 0
		if v.account != nil {
			m.account = *v.account
		}
		if v.key == "@lock" && v.err == nil {
			m.data, m.source, m.sheet = board{}, deskSheet{}, deskSheet{}
			m.output = ""
			m.cursors = [8]pageCursor{}
		}
		if v.projectChanged {
			m.cursors = [8]pageCursor{}
			m.results = map[string]string{}
			m.data = board{}
			m.sheet = deskSheet{title: pageNames[m.page-1], empty: "正在读取…"}
		}
		if !errors.Is(v.err, uiCancel) {
			status := "完成"
			if v.err != nil {
				status = "失败"
			}
			m.note = v.label + " · " + status
			if v.key != "" {
				m.results[v.key] = status
			}
			if v.output != "" || v.err != nil {
				m.title, m.output, m.mode = m.note, v.output, "output"
				if v.err != nil {
					m.output += "\n" + cleanUI(v.err.Error())
				}
			}
		}
		return m, m.reload(false)
	case tea.KeyMsg:
		cmd := m.key(v)
		return m, cmd
	}
	return m, nil
}
func eraseLast(s string) string {
	g := uniseg.NewGraphemes(s)
	last := 0
	for g.Next() {
		last, _ = g.Positions()
	}
	return s[:last]
}
func editQuery(v tea.KeyMsg, q string) string {
	if v.Type == tea.KeyBackspace {
		return eraseLast(q)
	}
	if v.Type == tea.KeyCtrlU {
		return ""
	}
	if v.Type == tea.KeyRunes || v.Type == tea.KeySpace {
		s := cleanUI(string(v.Runes))
		if v.Type == tea.KeySpace {
			s = " "
		}
		if len(q)+len(s) <= 512 {
			return q + s
		}
	}
	return q
}
func (m *desk) key(v tea.KeyMsg) tea.Cmd {
	if v.Paste && m.mode != "filter" && m.mode != "palette" {
		return nil
	}
	k := v.String()
	c := m.cursor()
	if k == "ctrl+c" {
		return tea.Quit
	}
	if m.w < 46 || m.h < 13 {
		if k == "q" || k == "esc" || k == "Q" {
			return tea.Quit
		}
		return nil
	}
	if m.mode == "filter" {
		switch k {
		case "enter":
			m.mode = ""
		case "esc":
			c.query = m.prior
			m.mode = ""
		default:
			c.query = editQuery(v, c.query)
		}
		m.rebuild()
		return nil
	}
	if m.mode == "actions" || m.mode == "commands" || m.mode == "palette" {
		opts := m.options()
		switch k {
		case "esc", "tab", "shift+tab", "left":
			m.mode = ""
			m.action = 0
		case "up":
			m.action = max(0, m.action-1)
		case "down":
			m.action = min(max(0, len(opts)-1), m.action+1)
		case "pgdown":
			m.action = min(max(0, len(opts)-1), m.action+5)
		case "pgup":
			m.action = max(0, m.action-5)
		case "home":
			m.action = 0
		case "end":
			m.action = max(0, len(opts)-1)
		case "enter":
			if m.action < len(opts) {
				var target deskRow
				if m.mode == "actions" {
					target, _ = m.selected()
					if len(target.actions) == 0 {
						target = deskRow{}
					}
				}
				return m.execute(opts[m.action], target)
			}
		default:
			if m.mode == "palette" {
				m.find = editQuery(v, m.find)
				m.action = 0
				return nil
			}
			switch k {
			case "q":
				m.mode = ""
				m.action = 0
			case "j":
				m.action = min(max(0, len(opts)-1), m.action+1)
			case "k":
				m.action = max(0, m.action-1)
			case "/":
				m.find = ""
				m.global = false
				m.mode = "palette"
				m.action = 0
			}
		}
		return nil
	}
	if m.mode != "" {
		switch k {
		case "esc", "q", "enter", "?":
			m.mode = ""
			m.offset = 0
			m.output = ""
		case "up", "k":
			m.offset = max(0, m.offset-1)
		case "down", "j":
			m.offset++
		case "pgup":
			m.offset = max(0, m.offset-max(1, m.h-7))
		case "pgdown":
			m.offset += max(1, m.h-7)
		case "home":
			m.offset = 0
		case "end":
			m.offset = 1 << 24
		case "tab", " ":
			if m.mode == "detail" {
				m.mode = "actions"
				m.action = 0
			}
		}
		m.clampOffset()
		return nil
	}
	m.note = ""
	switch k {
	case "q", "Q":
		return tea.Quit
	case "esc":
		if c.query != "" {
			c.query = ""
			m.rebuild()
		} else if m.page != 1 {
			return m.switchPage(1)
		} else {
			return tea.Quit
		}
	case "1", "2", "3", "4", "5", "6", "7":
		return m.switchPage(num(k))
	case "left", "h":
		return m.switchPage((m.page+5)%7 + 1)
	case "right":
		return m.switchPage(m.page%7 + 1)
	case "up", "k":
		m.move(c.pos - 1)
	case "down", "j":
		m.move(c.pos + 1)
	case "pgup":
		m.move(c.pos - max(1, m.h/3))
	case "pgdown":
		m.move(c.pos + max(1, m.h/3))
	case "home", "g":
		m.move(0)
	case "end", "G":
		m.move(len(m.sheet.rows) - 1)
	case "/":
		m.mode = "filter"
		m.prior = c.query
	case "s", "S":
		if len(m.sheet.columns) > 0 {
			if k == "S" && c.sort > 0 {
				c.desc = !c.desc
			} else {
				c.sort = (c.sort + 1) % (len(m.sheet.columns) + 1)
				c.desc = false
			}
			m.rebuild()
			m.note = "按默认顺序显示"
			if c.sort > 0 {
				dir := "升序"
				if c.desc {
					dir = "降序"
				}
				m.note = m.sheet.columns[c.sort-1].label + " · " + dir + "   S 反向排序"
			}
		}
	case "?":
		m.mode = "help"
		m.offset = 0
	case ":", "ctrl+p":
		m.global = k == "ctrl+p"
		m.mode = "palette"
		m.action = 0
		m.find = ""
	case "tab", " ", "shift+tab":
		if m.busy {
			return nil
		}
		m.mode = "actions"
		m.action = 0
	case "enter":
		if m.busy {
			return nil
		}
		if r, ok := m.selected(); ok {
			if (m.page == 3 || m.page == 4) && len(r.actions) > 0 {
				return m.execute(r.actions[0], r)
			}
			m.mode = "detail"
			m.offset = 0
		} else {
			if c.query != "" {
				c.query = ""
				m.rebuild()
			} else if !m.busy && m.err == "" {
				m.mode = "actions"
				m.action = 0
			}
		}
	case "m", "M":
		return m.switchPage(5)
	case "f", "F":
		if m.page == 5 {
			m.fleet = true
		} else {
			m.fleet = !m.fleet
		}
		return m.switchPage(1)
	case "r", "R", "l", "L":
		if !m.busy {
			if (k == "l" || k == "L") && (m.page == 3 || m.page == 4 || m.page == 7) {
				m.switchPage(6)
				return m.reload(true)
			}
			return m.reload(k == "l" || k == "L")
		}
	case "c", "C":
		if m.page == 2 {
			return m.execute(pickOptions(2, "@add")[0], deskRow{})
		}
		if m.page == 6 {
			return m.execute(pickOptions(6, "account add")[0], deskRow{})
		}
		m.mode = "commands"
		m.action = 0
	case "i", "I":
		if r, ok := m.selected(); ok && r.target == "" && len(r.actions) == 1 && r.actions[0].value == "@import" {
			return m.execute(r.actions[0], r)
		}
		m.note = "请选择已通过审核的正式队列任务"
	case "p", "P", "a", "A", "n", "N", "x", "X", "u", "U", "e", "E":
		o := map[string]option{"p": {"切换项目", "@projectdir", ""}, "a": {"临时账号", "@pick", ""}, "n": {"本机任务向导", "@local", ""}, "u": {"解锁", "vault unlock", ""}, "x": {"锁定", "@lock", ""}, "e": {"项目验收", "acceptance full", "执行项目脚本"}}[strings.ToLower(k)]
		return m.execute(o, deskRow{})
	}
	return nil
}
func (m desk) dimensions() (int, int) {
	if m.w >= 99 && m.h >= 22 {
		return m.w - 25, m.h - 4
	}
	return m.w - 2, m.h - 5
}
func (m *desk) clampOffset() {
	w, h := m.dimensions()
	if w < 10 || h < 3 {
		return
	}
	text := m.output
	if m.mode == "help" {
		text = deskHelp
	}
	n := len(wrapped(text, w-4))
	if m.mode == "detail" {
		r, _ := m.selected()
		n = len(detailLines(r, w-4, false))
	}
	m.offset = max(0, min(m.offset, n-h+2))
}

const deskHelp = `导航
1 工作台   2 任务   3 质量   4 环境   5 多机   6 账号   7 Skills
← → 切换页面    Esc 清除筛选或返回    Q 退出
表格
↑↓ 或 J/K 移动    PgUp/PgDn 翻页    Home/End 首尾
/ 筛选（空格分隔多个条件）    Ctrl+U 清空输入
s 切换排序列    Shift+S 反向排序    R 刷新
↵ 展开详情或运行工具    Tab 打开当前行操作    : 搜索本页命令
Ctrl+P 跨页搜索全部命令    输入命令名或说明中的关键词
工作流
P 切换项目    A 选择临时账号    N 创建本机任务
C 打开页面命令（任务页新建草稿，账号页添加账号）
M 设备表    F 本机/多机队列    L 在线查询额度
E 隔离验收    I 导入正式候选    U 解锁    X 锁定
所有修改操作仍需遵守原命令的确认和权限要求。`

func (m desk) scrollBox(w, h int, color bool) []string {
	text, title := m.output, m.title
	if m.mode == "help" {
		text, title = deskHelp, "快捷键"
	}
	lines := wrapped(text, w-4)
	pos := min(m.offset, max(0, len(lines)-h+2))
	for i, s := range lines {
		if s == "导航" || s == "表格" || s == "工作流" {
			lines[i] = paint(color, cyan, s)
		}
	}
	return panelFrame(title, fmt.Sprintf("%d/%d", pos+1, max(1, len(lines)-h+3)), lines[pos:], w, h, true, color)
}
func drawBoard(b board, selected, width, height int, color bool, note string) string {
	m := newDesk(0)
	m.data = b
	m.busy = false
	m.note = note
	m.source = taskSheet(b, false)
	m.rebuild()
	m.move(selected)
	m.fleet = strings.HasPrefix(b.Service, "多机")
	return m.render(width, height, color) + "\n"
}
