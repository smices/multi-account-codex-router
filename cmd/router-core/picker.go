package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/term"
)

// The picker never owns a Codex process. Leave the alternate screen first,
// then use exactly the same exec path as a direct -a invocation.
type picker struct {
	ctx                   context.Context
	rows                  []routerAccount
	def, pos, w, h        int
	quotas                map[int]quotaResult
	pending               map[int]bool
	queue                 []routerAccount
	menu                  bool
	item                  int
	confirm, action, note string
}

type quotaResult struct {
	id                            int
	status, first, second, detail string
	invalid                       bool
}

func loadPicker(id int) (picker, error) {
	_, rows, err := readAccountConfig()
	if err != nil {
		return picker{}, err
	}
	m := picker{rows: rows, def: defaultAccountID(rows), quotas: map[int]quotaResult{}, pending: map[int]bool{}}
	focus := id
	if focus == 0 {
		focus = m.def
	}
	for i, a := range rows {
		if a.ID == focus {
			m.pos = i
			return m, nil
		}
	}
	if id != 0 {
		return picker{}, fmt.Errorf("账号 #%d 未登记", id)
	}
	return m, nil
}

func (m picker) current() routerAccount {
	if m.pos < 0 || m.pos >= len(m.rows) {
		return routerAccount{}
	}
	return m.rows[m.pos]
}
func (m picker) blocked(a routerAccount) string {
	if a.ID == 0 {
		return "按 A 添加账号"
	}
	if a.Paused {
		return "已暂停，按 M 恢复路由"
	}
	if !hasAuth(a) || m.quotas[a.ID].invalid {
		return "待登录，按 L 重新登录"
	}
	return ""
}
func hasAuth(a routerAccount) bool { return regular(filepath.Join(a.Home, "auth.json")) }

func (m picker) choices() []option {
	a := m.current()
	opts := []option{}
	if m.blocked(a) == "" && a.ID != m.def {
		opts = append(opts, option{"设为默认", "default", "用于以后启动"})
	}
	opts = append(opts, option{"修改别名", "rename", "仅更新本机名称"})
	if a.Paused {
		opts = append(opts, option{"恢复路由", "enable", "允许后续启动"})
	} else {
		opts = append(opts, option{"暂停路由", "pause", "不终止已运行的会话"})
	}
	return append(opts, option{"查询全部额度", "all", "联网查询所有已登录账号"})
}
func (m picker) Init() tea.Cmd { return nil }
func (m picker) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = v.Width, v.Height
	case tea.KeyMsg:
		cmd = m.key(v)
	case quotaResult:
		if m.pending[v.id] {
			m.quotas[v.id] = v
			delete(m.pending, v.id)
			cmd = m.nextQuery()
		}
	}
	return m, cmd
}

func (m *picker) nextQuery() tea.Cmd {
	if len(m.queue) == 0 {
		return nil
	}
	a := m.queue[0]
	m.queue = m.queue[1:]
	ctx := m.ctx
	return func() tea.Msg {
		details, err := appServerRequestContext(ctx, a.Home)
		return summarizeQuota(a.ID, details, err)
	}
}
func (m *picker) query(all bool) tea.Cmd {
	accounts := m.rows
	if !all {
		accounts = []routerAccount{m.current()}
	}
	for _, a := range accounts {
		if hasAuth(a) {
			m.pending[a.ID] = true
			m.queue = append(m.queue, a)
		}
	}
	if len(m.queue) == 0 {
		m.note = "缺少认证文件，请先登录"
		return nil
	}
	var cmds []tea.Cmd
	for len(m.queue) > 0 && len(cmds) < 4 {
		cmds = append(cmds, m.nextQuery())
	}
	return tea.Batch(cmds...)
}
func (m *picker) key(v tea.KeyMsg) tea.Cmd {
	if v.Paste {
		return nil
	}
	k := v.String()
	if k == "ctrl+c" {
		return tea.Quit
	}
	if m.w < 38 || m.h < 11 {
		if k == "q" || k == "esc" {
			return tea.Quit
		}
		return nil
	}
	a := m.current()
	if m.confirm != "" {
		switch k {
		case "y", "Y":
			m.action = m.confirm
			return tea.Quit
		case "esc", "n", "N", "q", "enter":
			m.confirm = ""
		}
		return nil
	}
	m.note = ""
	if m.menu {
		opts := m.choices()
		switch k {
		case "esc", "q", "m", "M", "tab":
			m.menu = false
		case "up", "k":
			m.item = (m.item + len(opts) - 1) % len(opts)
		case "down", "j":
			m.item = (m.item + 1) % len(opts)
		case "enter":
			op := opts[m.item].value
			m.menu = false
			if op == "all" {
				return m.query(true)
			}
			if op == "rename" {
				m.action = op
				return tea.Quit
			}
			m.confirm = op
		}
		return nil
	}
	switch k {
	case "esc", "q", "Q":
		return tea.Quit
	case "up", "k":
		m.pos = max(0, m.pos-1)
	case "down", "j":
		m.pos = min(max(0, len(m.rows)-1), m.pos+1)
	case "home":
		m.pos = 0
	case "end":
		m.pos = max(0, len(m.rows)-1)
	case "pgup":
		m.pos = max(0, m.pos-max(1, m.h-11))
	case "pgdown":
		m.pos = min(max(0, len(m.rows)-1), m.pos+max(1, m.h-11))
	default:
		if len(m.pending) > 0 {
			m.note = "正在查询额度，按 Q 可退出"
			return nil
		}
		if k == "a" || k == "A" {
			m.confirm = "add"
			return nil
		}
		if a.ID == 0 {
			return nil
		}
		switch k {
		case "m", "M", "tab":
			m.menu = true
			m.item = 0
		case "l", "L":
			m.confirm = "retry"
		case "r":
			return m.query(false)
		case "R":
			return m.query(true)
		case "d", "D", "enter":
			if why := m.blocked(a); why != "" {
				m.note = why
				return nil
			}
			if k == "enter" {
				m.confirm = "start"
			} else if a.ID != m.def {
				m.confirm = "default"
			} else {
				m.note = "已是默认账号"
			}
		}
	}
	return nil
}

func windowText(w M) (string, string) {
	if len(w) == 0 {
		return "—", ""
	}
	label := "窗口"
	if n, ok := exactJSONInt(w["windowDurationMins"]); ok && n > 0 {
		switch {
		case n == 10080:
			label = "周"
		case n%1440 == 0:
			label = fmt.Sprintf("%d天", n/1440)
		case n%60 == 0:
			label = fmt.Sprintf("%dh", n/60)
		default:
			label = fmt.Sprintf("%dm", n)
		}
	}
	used, ok := w["usedPercent"].(float64)
	if !ok {
		return "—", ""
	}
	reset := "重置时间未知"
	if ts, ok := w["resetsAt"].(float64); ok && ts > 0 {
		reset = formatResetTime(ts) + " 重置"
	}
	left := fmt.Sprintf("%g%%", mathClamp(100-used))
	return label + " " + left, label + " " + left + " · " + reset
}
func summarizeQuota(id int, d appServerDetails, err error) quotaResult {
	q := quotaResult{id: id, first: "—", second: "—"}
	if err != nil {
		q.status = "查询失败"
		q.detail = "连接或服务错误，请稍后重试"
		if errors.Is(err, errAccountExpired) {
			q.status = "待登录"
			q.invalid = true
			q.detail = "认证失效，按 L 重新登录"
		} else if strings.Contains(err.Error(), "超时") {
			q.status = "超时"
			q.detail = "查询超时，按 r 重试"
		}
		return q
	}
	if str(d.Account["type"]) == "apiKey" {
		q.status = "API Key"
		q.detail = "此登录方式不提供订阅额度"
		return q
	}
	bucket := codexQuotaBucket(d.Limits)
	var x, y string
	q.first, x = windowText(obj(bucket["primary"]))
	q.second, y = windowText(obj(bucket["secondary"]))
	q.detail = strings.TrimSpace(x + "    " + y)
	switch remainingQuota(d.Limits) {
	case -1:
		q.status = "未知"
		q.detail = "服务未提供额度"
	case 0:
		q.status = "已耗尽"
	default:
		q.status = "可用"
	}
	return q
}

func accountPicker(p parsedRouterArgs) error {
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return errors.New("请在交互终端运行 tui，或使用 account list")
	}
	id := p.accountID
	note := ""
	for {
		m, err := loadPicker(id)
		if err != nil {
			return err
		}
		m.note = note
		ctx, cancel := context.WithCancel(context.Background())
		m.ctx = ctx
		result, err := tea.NewProgram(m, tea.WithAltScreen()).Run()
		cancel()
		if err != nil {
			return err
		}
		final := result.(picker)
		if final.action == "" {
			return nil
		}
		a := final.current()
		id = a.ID
		if final.action == "start" {
			if why := final.blocked(a); why != "" {
				return errors.New(why)
			}
			return runRoutedCodex(parsedRouterArgs{accountID: id, quiet: p.quiet, verbose: p.verbose})
		}
		if err := pickerAction(final.action, a); err != nil {
			note = "操作失败，请核对登录或账号状态"
			if errors.Is(err, uiCancel) {
				note = "已取消"
			}
		} else {
			note = "操作完成"
			if final.action == "add" {
				id = 0
			}
		}
	}
}
func pickerAction(op string, a routerAccount) (err error) {
	defer catchCancel(&err)
	switch op {
	case "rename":
		name := editField("修改账号 #"+strconv.Itoa(a.ID)+" 的别名", a.Name)
		if name == "" || name == a.Name {
			return uiCancel
		}
		return loginRename(a.ID, name)
	case "default":
		return loginSetDefault(a.ID)
	case "pause", "enable":
		return setAccountPaused(a.ID, op == "pause")
	case "retry":
		return loginRetry(a.ID)
	case "add":
		return loginAdd()
	}
	return errors.New("不支持的账号操作")
}
