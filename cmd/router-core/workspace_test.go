package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"
)

func testDesk() desk {
	m := newDesk(0)
	m.w, m.h, m.busy = 122, 28, false
	m.project = "demo 项目"
	m.data = board{Service: "本机 · 常驻 · 空闲 · 已解锁", Nodes: []machine{{Name: "本机", Online: true, Quota: 94}, {Name: "alpha", Online: true, Quota: 85}, {Name: "beta", Quota: -1}}}
	for i := 1; i <= 33; i++ {
		m.data.Jobs = append(m.data.Jobs, taskRow{ID: fmt.Sprintf("本项目-%d", i), localKey: fmt.Sprint(i), Title: fmt.Sprintf("中文项目 %d · 👩‍💻 %s", i, strings.Repeat("测试 ", 20)), Phase: "created", Developer: "开发", Auditor: "审核", accept: "覆盖空值、复合字符与异常"})
	}
	m.source = taskSheet(m.data, false)
	m.rebuild()
	return m
}
func deskPress(m *desk, key string) tea.Cmd {
	k := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
	if kind, ok := map[string]tea.KeyType{"enter": tea.KeyEnter, "esc": tea.KeyEsc, "down": tea.KeyDown, "up": tea.KeyUp, "tab": tea.KeyTab, "end": tea.KeyEnd, "pgdown": tea.KeyPgDown, "ctrl+p": tea.KeyCtrlP}[key]; ok {
		k = tea.KeyMsg{Type: kind}
	}
	return m.key(k)
}
func TestDeskTracksSelectionAndFilter(t *testing.T) {
	m := testDesk()
	for _, key := range []string{"/", "项目 12", "enter", "tab"} {
		deskPress(&m, key)
	}
	r, ok := m.selected()
	if !ok || r.target != "12" || m.mode != "actions" || m.options()[1].value != "@edit" {
		t.Fatal("row action lost task")
	}
	deskPress(&m, "esc")
	deskPress(&m, "esc")
	deskPress(&m, "s")
	deskPress(&m, "S")
	r, _ = m.selected()
	if m.sheet.rows[0].target != "33" || r.target != "12" {
		t.Fatal("numeric sort lost focus")
	}
	deskPress(&m, "enter")
	deskPress(&m, "end")
	if !strings.Contains(m.View(), "本项目-12") {
		t.Fatal("detail missing task")
	}
	deskPress(&m, "esc")
	m.switchPage(6)
	got, _ := m.Update(deskResult{generation: m.generation - 1, err: errors.New("old")})
	if got.(desk).err != "" || !got.(desk).busy {
		t.Fatal("stale response replaced active page")
	}
	m.switchPage(1)
	got, _ = m.Update(deskResult{generation: m.generation, sheet: taskSheet(testDesk().data, false)})
	m = got.(desk)
	r, _ = m.selected()
	if r.target != "12" {
		t.Fatal("page switch lost focused row")
	}
	deskPress(&m, "ctrl+p")
	deskPress(&m, "暂停路由")
	if opts := m.options(); len(opts) != 1 || opts[0].value != "@pause" {
		t.Fatal("global palette cannot find an account action")
	}
}
func TestDeskEveryPanelFits(t *testing.T) {
	m := testDesk()
	for _, page := range []int{1, 2, 3, 4, 5, 6, 7} {
		m.page = page
		switch page {
		case 3, 4:
			m.source = toolsSheet(page, nil)
		case 5:
			m.source = devices(m.data)
		case 6, 7:
			m.source = deskSheet{title: "展示", columns: []deskColumn{{"名称", 0, 0, false}, {"状态", 10, 0, false}}, stateCol: 1, rows: []deskRow{{key: "one", fields: []string{"test 👩‍💻", "失效链接"}, title: "\x1b[2J示例", actions: menuItems(page)}}}
		default:
			m.source = taskSheet(m.data, page == 2)
		}
		m.rebuild()
		m.move(len(m.sheet.rows) - 1)
		for _, size := range [][2]int{{46, 13}, {55, 14}, {64, 19}, {80, 24}, {98, 21}, {99, 22}, {110, 28}, {148, 41}} {
			m.w, m.h = size[0], size[1]
			for _, mode := range []string{"", "actions", "detail", "commands", "help", "palette", "filter"} {
				m.mode = mode
				for _, color := range []bool{true, false} {
					screen := m.render(m.w, m.h, color)
					lines := strings.Split(screen, "\n")
					if len(lines) != m.h-1 || strings.Contains(screen, "\x1b[2J") || !color && strings.Contains(screen, "\x1b") {
						t.Fatalf("invalid view %d %dx%d %s", page, m.w, m.h, mode)
					}
					for _, line := range lines {
						if n := uniseg.StringWidth(ansi.Strip(line)); n != m.w-1 {
							t.Fatalf("bad width %d want %d (%d %s) %q", n, m.w-1, page, mode, line)
						}
					}
					if mode == "" && (!strings.Contains(screen, "▸") || !strings.Contains(screen, "╭") || !strings.Contains(screen, "╯")) {
						t.Fatal("missing cursor or border")
					}
				}
			}
		}
	}
}
func TestInventoryReadOnly(t *testing.T) {
	home, _, third := setupRoutedAccounts(t)
	if err := os.Remove(filepath.Join(third, "auth.json")); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(accountConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	accounts, e := accountSheet(false)
	if e != nil || len(accounts.rows) != 2 || accounts.rows[0].status != "默认" || accounts.rows[1].status != "待登录" || accounts.rows[1].actions[0].value == "@use" {
		t.Fatal("account state")
	}
	overview, e := localOverview(false)
	if e != nil || len(overview.Nodes) == 0 || overview.Nodes[0].Account != "可路由 1 个账号" {
		t.Fatal("overview and accounts disagree on missing credentials")
	}
	after, _ := os.ReadFile(accountConfigPath())
	if string(before) != string(after) || existsEntry(filepath.Join(home, "codex-args")) {
		t.Fatal("browsing wrote config or ran Codex")
	}
	if e := os.MkdirAll(skillsDir(), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(filepath.Join(home, "missing", "sample"), filepath.Join(skillsDir(), "sample")); e != nil {
		t.Fatal(e)
	}
	skills, e := skillSheet()
	if e != nil {
		t.Fatal(e)
	}
	for _, r := range skills.rows {
		if r.title == "sample" && r.status == "失效链接" && r.actions[0].value == "@repair-skill" {
			return
		}
	}
	t.Fatal("missing broken-link repair")
}
func TestDeskTaskScopeAndFailure(t *testing.T) {
	m := testDesk()
	m.data.Jobs = append(m.data.Jobs, taskRow{localRoot: "other", localKey: "1", ID: "other-1", Phase: "created"})
	other := taskSheet(m.data, false).rows[33]
	if len(taskSheet(m.data, true).rows) != 33 || len(other.actions) != 1 || other.actions[0].value != "@switch-root" {
		t.Fatal("cross-project mutation allowed")
	}
	if reportArgs("tasks cancel ID", "1", "") != nil || reportArgs("account add", "", "") != nil {
		t.Fatal("mutation bypasses confirmation")
	}
	if v := reportArgs("run ID", "12", "3"); strings.Join(v, " ") != "-a 3 run 12" {
		t.Fatal("preview lost account or task")
	}
	m.mode = ""
	v, _ := m.Update(deskResult{err: errors.New("无权限")})
	m = v.(desk)
	if !strings.Contains(m.View(), "无权限") || !strings.Contains(m.View(), "重试") {
		t.Fatal("missing recovery")
	}
	old, _ := os.Getwd()
	if openProject(t.TempDir()) == nil {
		t.Fatal("accepted non-project")
	}
	if cwd, _ := os.Getwd(); old != cwd {
		t.Fatal("cwd changed after failure")
	}
}
func TestFormEditingAndCancel(t *testing.T) {
	f := inlineForm{label: "输入", w: 46, before: "中👩‍💻"}
	for _, key := range []tea.KeyType{tea.KeyLeft, tea.KeyBackspace, tea.KeyEnd} {
		model, _ := f.Update(tea.KeyMsg{Type: key})
		f = model.(inlineForm)
	}
	if f.before != "👩‍💻" || f.after != "" {
		t.Fatal("split combined glyph")
	}
	f.before = strings.Repeat("长", 200)
	for _, s := range strings.Split(f.View(), "\n") {
		if inkWidth(s) >= 46 {
			t.Fatal("editor overflow")
		}
	}
	m, _ := f.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.(inlineForm).done {
		t.Fatal("escape submitted form")
	}
}

func TestDeskBusyPasteLockAndEmptyState(t *testing.T) {
	m := testDesk()
	m.busy = true
	for _, key := range []string{"tab", "enter"} {
		if deskPress(&m, key) != nil || m.mode != "" {
			t.Fatal("selected a stale row during refresh")
		}
	}
	m.busy = false
	paste := tea.KeyMsg{Type: tea.KeyRunes, Paste: true, Runes: []rune("n")}
	if m.key(paste) != nil || m.mode != "" {
		t.Fatal("paste invoked a shortcut")
	}
	f := inlineForm{confirmation: true}
	paste.Runes = []rune("y")
	got, _ := f.Update(paste)
	if got.(inlineForm).before != "" {
		t.Fatal("paste confirmed an operation")
	}
	m.fleet, m.page = true, 2
	if m.scope() != "本机" {
		t.Fatal("fleet scope leaked to project tasks")
	}
	v, _ := m.Update(operationResult{key: "@lock"})
	m = v.(desk)
	if strings.Contains(m.View(), "中文项目") || len(m.source.rows) != 0 || len(m.data.Jobs) != 0 {
		t.Fatal("locked view kept private rows")
	}
	v, _ = m.Update(deskResult{generation: m.generation, sheet: taskSheet(board{}, true)})
	m = v.(desk)
	if !strings.Contains(m.View(), "创建草稿") || deskPress(&m, "enter") != nil || m.mode != "actions" || m.options()[0].value != "@local" {
		t.Fatal("unexpected empty-state shortcut")
	}
}
