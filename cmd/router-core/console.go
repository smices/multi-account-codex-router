package main

import (
	"errors"
	"fmt"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/rivo/uniseg"
	"golang.org/x/term"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type machine struct {
	Name    string  `json:"name"`
	Account string  `json:"account"`
	Online  bool    `json:"online"`
	Busy    bool    `json:"busy"`
	Load    float64 `json:"load"`
	Quota   float64 `json:"quota"`
}
type taskRow struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Phase     string `json:"phase"`
	Developer string `json:"developer"`
	Auditor   string `json:"auditor"`
	Sha       string `json:"sha"`
	Error     string `json:"error"`
	Findings  int    `json:"findings"`
	Offline   bool   `json:"offline"`
	Queued    bool   `json:"queued"`
	Details   []struct {
		Severity string `json:"severity"`
		Detail   string `json:"detail"`
	} `json:"details"`
}
type board struct {
	Service string    `json:"service"`
	Nodes   []machine `json:"nodes"`
	Jobs    []taskRow `json:"jobs"`
}

const (
	cyan      = "1;38;5;81"
	violet    = "1;38;5;141"
	green     = "1;38;5;78"
	orange    = "1;38;5;215"
	rose      = "1;38;5;210"
	muted     = "38;5;246"
	primary   = "1"
	highlight = "1;38;5;230;48;5;24"
)

func ansiEnabled() bool {
	switch os.Getenv("CODEX_ROUTER_COLOR") {
	case "always":
		return true
	case "never":
		return false
	}
	return os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
}
func paint(enabled bool, style, s string) string {
	if enabled && s != "" {
		return "\x1b[" + style + "m" + s + "\x1b[0m"
	}
	return s
}
func cleanUI(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\u200d' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
}
func trimCells(s string, width int) string {
	s = cleanUI(s)
	if width < 1 {
		return ""
	}
	if uniseg.StringWidth(s) <= width {
		return s
	}
	g := uniseg.NewGraphemes(s)
	var result strings.Builder
	for g.Next() {
		if g.Width() > width-1 {
			break
		}
		result.WriteString(g.Str())
		width -= g.Width()
	}
	return result.String() + "…"
}
func cell(s string, width int) string {
	v := trimCells(s, width)
	return v + strings.Repeat(" ", max(0, width-uniseg.StringWidth(v)))
}
func stageText(phase string) string {
	names := map[string]string{"created": "待执行", "starting": "准备中", "editing": "开发中", "verifying": "验证中", "ready": "已验收", "paused": "暂停", "failed": "失败", "queued": "排队", "developing": "开发中", "candidate": "待审核", "reviewing": "审核中", "waiting": "等待资源", "passed": "通过", "rejected": "驳回", "blocked": "阻塞", "retry": "重试", "done": "完成", "cancelled": "已取消"}
	if s := names[phase]; s != "" {
		return s
	}
	return phase
}
func phaseColor(s string) string {
	switch s {
	case "passed", "done", "ready":
		return green
	case "rejected", "blocked", "failed":
		return rose
	case "paused", "waiting", "retry", "candidate":
		return orange
	case "reviewing", "verifying":
		return violet
	case "cancelled":
		return muted
	}
	return cyan
}
func glyph(emoji, plain string) string {
	if os.Getenv("CODEX_ROUTER_EMOJI") == "0" {
		return plain
	}
	return emoji
}

var pageNames = []string{"工作台", "任务", "质量", "环境", "多机", "账号", "Skills"}

func tabs(w, current int, color bool) string {
	var parts []string
	sep := "  "
	for i, n := range pageNames {
		key := strconv.Itoa(i + 1)
		if w < 62 {
			sep = " "
			n = []string{"工作", "任务", "质量", "环境", "多机", "账号", "技能"}[i]
		}
		if w < 43 {
			n = []string{"台", "任务", "质", "环境", "多机", "账号", "技能"}[i]
		}
		if w < 38 {
			n = []string{"台", "任", "质", "环", "机", "号", "技"}[i]
		}
		if w >= 91 {
			n = glyph([]string{"🏠", "📋", "✅", "🔧", "🌐", "👤", "🧩"}[i]+" ", "") + n
		}
		gap := " "
		if w < 50 {
			gap = ""
		}
		if current == i+1 {
			parts = append(parts, paint(color, highlight, key+gap+n))
		} else {
			parts = append(parts, paint(color, violet, key)+paint(color, muted, gap+n))
		}
	}
	return strings.Join(parts, sep)
}
func drawBoard(b board, selected, width, height int, color bool, note string) string {
	if width < 46 || height < 13 {
		return "  请扩大终端至 46×13  ·  Q 退出\n"
	}
	w := width - 4
	var rows []string
	add := func(line string) { rows = append(rows, "  "+line) }
	ink := func(style, v string) string { return paint(color, style, trimCells(v, w)) }
	title := glyph("🚀", "◆") + "  CODEX ROUTER"
	mode := "本机"
	if strings.HasPrefix(b.Service, "多机") {
		mode = "多机"
	}
	clock := time.Now().Format("15:04:05")
	title += "  /  " + mode + "调度中心"
	add(paint(color, cyan, cell(title, w-8)) + paint(color, muted, clock))
	add(tabs(w, 0, color))
	if height >= 21 {
		add("")
	}
	line := b.Service
	if strings.Contains(line, "已解锁") {
		line = strings.ReplaceAll(line, "已解锁", glyph("🔓", "◇")+" 已解锁")
	}
	if strings.Contains(line, "等待解锁") {
		line = strings.ReplaceAll(line, "等待解锁", glyph("🔒", "◆")+" 等待解锁")
	}
	tone := green
	if strings.Contains(line, "失败") || strings.Contains(line, "异常") || strings.Contains(line, "离线") || strings.Contains(line, "等待") || strings.Contains(line, "未") {
		tone = orange
	}
	maxNodes := max(1, min(len(b.Nodes), height-12))
	if len(b.Nodes) > maxNodes {
		extra := fmt.Sprintf("  +%d 台 · M 查看", len(b.Nodes)-maxNodes)
		line = trimCells(line, w-2-uniseg.StringWidth(extra)) + extra
	}
	add(ink(tone, "● "+line))
	if height >= 20 && len(b.Nodes) > 0 && w >= 66 {
		add(ink(muted, cell("设备", 16)+cell("状态", 10)+cell("负载 / 核", 13)+cell("额度", 10)+"账号"))
	}
	for i, n := range b.Nodes {
		if i >= maxNodes {
			break
		}
		state, style := "空闲", green
		if n.Busy {
			state, style = "忙碌", orange
		}
		quota, load := "—", fmt.Sprintf("%.2f", n.Load)
		if n.Quota >= 0 {
			quota = fmt.Sprintf("%.0f%%", n.Quota)
		}
		if !n.Online {
			state, style, load, quota = "离线", rose, "—", "—"
		}
		if w < 66 || height < 20 {
			add(ink(style, cell(n.Name, 13)+cell(state, 8)+"CPU "+load+"  额度 "+quota))
		} else {
			add(paint(color, primary, cell(n.Name, 16)) + paint(color, style, cell(state, 10)) + cell(load, 13) + paint(color, cyan, cell(quota, 10)) + ink(muted, trimCells(n.Account, w-49)))
		}
	}
	if height >= 19 {
		add("")
	}
	if selected >= len(b.Jobs) || selected < 0 {
		selected = 0
	}
	cur := 0
	if len(b.Jobs) > 0 {
		cur = selected + 1
	}
	counter := fmt.Sprintf("%d / %d", cur, len(b.Jobs))
	heading := glyph("📋", "≡") + "  任务队列"
	add(paint(color, violet, cell(heading, w-uniseg.StringWidth(counter))) + paint(color, muted, counter))
	idw := 12
	if w > 88 {
		idw = 18
	}
	rolew := 0
	if w >= 66 {
		rolew = min(w/3, 30)
	}
	header := "   " + cell("状态", 11) + cell("任务编号", idw)
	if rolew > 0 {
		header += cell("开发 → 审核", rolew)
	}
	titlew := w - uniseg.StringWidth(header)
	if height >= 17 {
		add(ink(muted, header+"任务"))
	}
	footer := 3
	details := 0
	if len(b.Jobs) > 0 {
		details = 1
		if height >= 18 {
			details = 2
		}
	}
	visible := max(1, height-len(rows)-footer-details-1)
	begin := max(0, min(selected-visible/2, len(b.Jobs)-visible))
	if len(b.Jobs) == 0 {
		if visible >= 4 {
			add("")
		}
		add(ink(muted, "   还没有任务，按 N 新建本机任务"))
		if visible >= 5 {
			add(ink(muted, "   按 M 查看已登记设备，按 F 切换多机看板"))
		}
	}
	for i := begin; i < min(len(b.Jobs), begin+visible); i++ {
		j := b.Jobs[i]
		stage := cell(stageText(j.Phase), 11)
		rest := cell(j.ID, idw)
		if rolew > 0 {
			rest += cell(j.Developer+" → "+j.Auditor, rolew)
		}
		rest += cell(j.Title, titlew)
		if selected == i {
			add(paint(color, highlight, " ▸ "+stage+rest))
		} else {
			add("   " + paint(color, phaseColor(j.Phase), stage) + rest)
		}
	}
	for len(rows) < height-footer-details-1 {
		add("")
	}
	if details > 0 {
		j := b.Jobs[selected]
		summary := fmt.Sprintf("候选 %.12s   审核发现 %d 项", j.Sha, j.Findings)
		if strings.HasPrefix(j.ID, "本项目-") {
			summary = fmt.Sprintf("基准 %.10s · %s", j.Sha, stageText(j.Phase))
		}
		if w < 55 {
			summary = "任务 " + j.ID
		}
		if j.Sha == "" {
			summary = "任务 " + j.ID
		}
		add(ink(cyan, summary+"   "+j.Developer+" → "+j.Auditor))
		if details > 1 {
			s, style := j.Title, primary
			if len(j.Details) > 0 {
				s, style = j.Details[0].Severity+" · "+j.Details[0].Detail, orange
			}
			if j.Error != "" {
				s, style = j.Error, rose
			}
			add(ink(style, s))
		}
	}
	if note == "" {
		note = "↑↓ 选择   ↵ 详情   R 刷新   L 查额度   ? 帮助"
		if w < 48 {
			note = "↑↓ 选择  ↵ 详情  R 刷新  L 额度  ? 帮助"
		}
	}
	add(ink(muted, note))
	if w >= 68 {
		add(ink(cyan, "N 新建任务    M 设备状态    F 切换看板    E 验收    I 导入"))
		add(ink(violet, "U 解锁        X 锁定        1–7 功能菜单            Q 退出"))
	} else {
		add(ink(cyan, "N 新任务  M 设备  F 看板  U 解锁  X 锁定"))
		add(ink(violet, "1–7 菜单  E 验收  I 导入  ? 帮助  Q 退出"))
	}
	return strings.Join(rows, "\n") + "\n"
}

type dashboardModel struct {
	data        board
	pos, w, h   int
	fleet, busy bool
	note        string
	generation  int
	account     int
}
type boardResult struct {
	b          board
	err        error
	generation int
}
type boardTick time.Time
type panelReturn struct{ err error }

func refreshTimer() tea.Cmd {
	return tea.Tick(10*time.Second, func(t time.Time) tea.Msg { return boardTick(t) })
}
func (m dashboardModel) fetch(live bool) tea.Cmd {
	return func() tea.Msg {
		fn := localOverview
		if m.fleet {
			fn = fleetOverview
		}
		b, e := fn(live)
		return boardResult{b, e, m.generation}
	}
}
func (m dashboardModel) Init() tea.Cmd { return tea.Batch(m.fetch(false), refreshTimer()) }
func (m dashboardModel) View() string {
	return strings.TrimSuffix(drawBoard(m.data, m.pos, m.w, m.h, ansiEnabled(), m.note), "\n")
}
func (m dashboardModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := message.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
	case boardResult:
		if msg.generation != m.generation {
			return m, nil
		}
		m.busy = false
		m.note = ""
		if msg.err != nil {
			m.data = board{Service: "读取失败"}
			m.note = msg.err.Error()
			m.pos = 0
			return m, nil
		}
		selected := ""
		if m.pos < len(m.data.Jobs) {
			selected = m.data.Jobs[m.pos].ID
		}
		m.data = msg.b
		m.pos = 0
		for i, j := range m.data.Jobs {
			if j.ID == selected {
				m.pos = i
				break
			}
		}
	case boardTick:
		if m.busy {
			return m, refreshTimer()
		}
		m.busy = true
		return m, tea.Batch(refreshTimer(), m.fetch(false))
	case panelReturn:
		m.data = board{Service: "正在读取"}
		m.pos = 0
		m.generation++
		m.busy = true
		if msg.err != nil {
			m.note = "操作未完成"
		}
		return m, m.fetch(false)
	case tea.KeyMsg:
		key := strings.ToLower(msg.String())
		var action []string
		switch key {
		case "ctrl+c", "esc", "q":
			return m, tea.Quit
		case "k", "up":
			m.pos = max(0, m.pos-1)
		case "j", "down":
			m.pos = min(max(0, len(m.data.Jobs)-1), m.pos+1)
		case "home", "g":
			m.pos = 0
		case "end":
			m.pos = max(0, len(m.data.Jobs)-1)
		case "f", "r", "l":
			if key == "f" {
				m.fleet = !m.fleet
				m.data = board{Service: "正在读取"}
				m.pos = 0
			} else if m.busy {
				return m, nil
			}
			m.busy = true
			m.note = "正在刷新…"
			m.generation++
			return m, m.fetch(key == "l")
		case "1", "2", "3", "4", "5", "6", "7":
			action = []string{"panel", key}
			if m.account > 0 {
				action = append([]string{"-a", strconv.Itoa(m.account)}, action...)
			}
		case "n", "m", "x", "u", "e", "?":
			action = []string{"panel", "action", key}
		case "i":
			if m.fleet && m.pos < len(m.data.Jobs) {
				j := m.data.Jobs[m.pos]
				if j.Phase == "passed" && !j.Offline && j.Queued {
					action = []string{"panel", "action", "i", j.ID}
				}
			}
			if action == nil {
				m.note = "请选择多机队列中已通过审核的正式候选"
			}
		case "enter":
			if m.pos < len(m.data.Jobs) {
				action = []string{"panel", "detail", strconv.FormatBool(m.fleet), m.data.Jobs[m.pos].ID}
			}
		}
		if len(action) > 0 {
			return m, tea.ExecProcess(exec.Command(selfPath(), action...), func(e error) tea.Msg { return panelReturn{e} })
		}
	}
	return m, nil
}
func console(args []string, account int) error {
	if len(args) == 1 && args[0] == "--once" {
		b, e := localOverview(false)
		if e != nil {
			return e
		}
		fmt.Print(drawBoard(b, 0, 120, max(21, len(b.Nodes)+len(b.Jobs)+17), false, ""))
		return nil
	}
	if len(args) != 0 {
		return errors.New("console [--once]")
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("请使用交互终端，或执行 console --once")
	}
	_, e := tea.NewProgram(dashboardModel{account: account, data: board{Service: "正在读取"}, busy: true}, tea.WithAltScreen()).Run()
	return e
}
