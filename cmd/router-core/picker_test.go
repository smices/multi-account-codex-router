package main

import (
	"context"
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

func fixturePicker(t *testing.T) picker {
	t.Helper()
	setupRoutedAccounts(t)
	m, e := loadPicker(0)
	if e != nil {
		t.Fatal(e)
	}
	m.w, m.h, m.ctx = 88, 22, context.Background()
	return m
}
func pressPicker(m *picker, s string) tea.Cmd {
	k := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
	if key, ok := map[string]tea.KeyType{"enter": tea.KeyEnter, "esc": tea.KeyEsc, "up": tea.KeyUp, "down": tea.KeyDown, "tab": tea.KeyTab, "ctrl+p": tea.KeyCtrlP, "end": tea.KeyEnd}[s]; ok {
		k = tea.KeyMsg{Type: key}
	}
	return m.key(k)
}
func TestDeskTracksSelectionAndFilter(t *testing.T) {
	m := fixturePicker(t)
	if m.current().ID != 1 {
		t.Fatal("default focus")
	}
	for _, key := range []string{"1", "2", "3", "4", "5", "6", "7", ":", "ctrl+p", "n", "x", "u", "f", "i", "e", "p", "/", "s"} {
		if pressPicker(&m, key) != nil || m.menu || m.confirm != "" || m.current().ID != 1 {
			t.Fatal("legacy action", key)
		}
	}
	if m.Init() != nil {
		t.Fatal("opened a service on entry")
	}
	pressPicker(&m, "down")
	pressPicker(&m, "tab")
	if !m.menu || len(m.choices()) != 4 {
		t.Fatal("missing management")
	}
	for _, it := range m.choices() {
		switch it.value {
		case "default", "rename", "pause", "all":
		default:
			t.Fatal("unexpected action", it.value)
		}
	}
	pressPicker(&m, "esc")
	pressPicker(&m, "enter")
	if m.confirm != "start" || m.current().ID != 3 {
		t.Fatal("wrong target")
	}
	pressPicker(&m, "y")
	if m.action != "start" {
		t.Fatal("confirmed launch")
	}
	initial, e := loadPicker(3)
	if e != nil || initial.current().ID != 3 {
		t.Fatal("forced selection")
	}
	if _, e = loadPicker(99); e == nil {
		t.Fatal("unknown account fell back")
	}
	if len((chooser{items: m.choices(), filter: "别名"}).filtered()) != 1 {
		t.Fatal("filter changed")
	}
}
func TestDeskEveryPanelFits(t *testing.T) {
	m := fixturePicker(t)
	for i := 0; i < 33; i++ {
		a := m.rows[0]
		a.ID = i + 5
		a.Name = "长 👩‍💻 测试 \x1b[2J" + strings.Repeat("中文", 40)
		m.rows = append(m.rows, a)
	}
	pressPicker(&m, "end")
	for _, size := range [][2]int{{38, 11}, {46, 13}, {55, 14}, {64, 19}, {80, 24}, {98, 21}, {99, 22}, {110, 28}, {148, 41}} {
		m.w, m.h = size[0], size[1]
		for _, mode := range []string{"", "menu", "start", "default", "add", "retry", "enable", "pause"} {
			m.menu, m.confirm = mode == "menu", ""
			if !m.menu {
				m.confirm = mode
			}
			for _, color := range []bool{true, false} {
				screen := m.render(color)
				if strings.Contains(screen, "\x1b[2J") || !strings.Contains(screen, "▸") || strings.Count(screen, "\n") >= m.h || !strings.Contains(screen, "╯") {
					t.Fatalf("bad layout %v %s", size, mode)
				}
				for _, line := range strings.Split(screen, "\n") {
					if uniseg.StringWidth(ansi.Strip(line)) >= m.w {
						t.Fatalf("wide %v %q", size, line)
					}
				}
				for _, removed := range []string{"Skills", "工作台", "任务队列", "移除登记", "多机", "项目验收"} {
					if strings.Contains(screen, removed) {
						t.Fatal(removed)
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
	before, _ := os.ReadFile(accountConfigPath())
	m, err := loadPicker(3)
	if err != nil {
		t.Fatal(err)
	}
	m.w, m.h = 90, 24
	if !strings.Contains(m.View(), "待登录") || pressPicker(&m, "enter") != nil || m.confirm != "" {
		t.Fatal("missing credentials")
	}
	if pressPicker(&m, "r") != nil {
		t.Fatal("queried missing credentials")
	}
	pressPicker(&m, "l")
	if m.confirm != "retry" {
		t.Fatal("missing re-login")
	}
	overview, e := localOverview(false)
	if e != nil || len(overview.Nodes) == 0 || overview.Nodes[0].Account != "可路由 1 个账号" {
		t.Fatal("inconsistent inventory")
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
	rows, e := skillsCatalog()
	if e != nil {
		t.Fatal(e)
	}
	for _, s := range rows {
		if s.name == "sample" && s.status == "失效链接" {
			return
		}
	}
	t.Fatal("CLI missing broken link")
}
func TestDeskTaskScopeAndFailure(t *testing.T) {
	b := board{Jobs: []taskRow{{ID: "本项目-1", localKey: "1"}, {ID: "other-1", localRoot: "other", localKey: "1"}}}
	if len(taskSheet(b, true).rows) != 1 || len(taskSheet(b, false).rows) != 2 {
		t.Fatal("project scope")
	}
	for _, args := range [][]string{{"panel", "action", "x"}, {"panel", "5"}, {"panel", "detail", "true", "1"}, {"tui", "5"}, {"tui", "--once"}} {
		if run(args) == nil {
			t.Fatal("legacy entry", args)
		}
	}
	for _, op := range []string{"remove", "sync-shared", "tasks", "@lock"} {
		if pickerAction(op, routerAccount{}) == nil {
			t.Fatal("non-account action", op)
		}
	}
	old, _ := os.Getwd()
	if openProject(t.TempDir()) == nil {
		t.Fatal("accepted non-project")
	}
	if cwd, _ := os.Getwd(); old != cwd {
		t.Fatal("cwd changed after failure")
	}
}
func TestDeskBusyPasteLockAndEmptyState(t *testing.T) {
	m := fixturePicker(t)
	pressPicker(&m, "d")
	if m.confirm != "" {
		t.Fatal("changed existing default")
	}
	m.pending[1] = true
	if pressPicker(&m, "enter") != nil || m.confirm != "" {
		t.Fatal("action while busy")
	}
	paste := tea.KeyMsg{Type: tea.KeyRunes, Paste: true, Runes: []rune("y")}
	f := inlineForm{confirmation: true}
	got, _ := f.Update(paste)
	if got.(inlineForm).before != "" {
		t.Fatal("paste confirmed form")
	}
	delete(m.pending, 1)
	pressPicker(&m, "enter")
	m.key(paste)
	if m.action != "" {
		t.Fatal("paste confirmed operation")
	}
	pressPicker(&m, "esc")
	m.rows = nil
	if pressPicker(&m, "enter") != nil || m.confirm != "" || !strings.Contains(m.View(), "按 A") {
		t.Fatal("empty picker command")
	}
	pressPicker(&m, "a")
	if m.confirm != "add" {
		t.Fatal("add unreachable")
	}
}
func TestQuotaWindowsAndErrors(t *testing.T) {
	d := appServerDetails{Limits: M{"rateLimitsByLimitId": M{"codex": M{"primary": M{"usedPercent": float64(30), "windowDurationMins": float64(300), "resetsAt": float64(2000000000)}, "secondary": M{"usedPercent": float64(105), "windowDurationMins": float64(10080)}}}}}
	q := summarizeQuota(3, d, nil)
	if q.first != "5h 70%" || q.second != "周 0%" || q.status != "已耗尽" || !strings.Contains(q.detail, formatResetTime(float64(2000000000))) {
		t.Fatal(q)
	}
	if !summarizeQuota(3, d, errAccountExpired).invalid || summarizeQuota(3, d, errors.New("读取超时")).invalid || summarizeQuota(3, appServerDetails{}, nil).status != "未知" {
		t.Fatal("quota classification")
	}
	m := fixturePicker(t)
	if pressPicker(&m, "R") == nil || len(m.pending) != 2 {
		t.Fatal("batch query")
	}
	got, _ := m.Update(q)
	m = got.(picker)
	if m.current().ID != 1 || m.quotas[3].first != "5h 70%" || !m.pending[1] {
		t.Fatal("quota result applied to wrong account")
	}
	got, _ = m.Update(quotaResult{id: 1, invalid: true})
	m = got.(picker)
	pressPicker(&m, "enter")
	if m.confirm != "" {
		t.Fatal("expired account launched")
	}
}
func TestPickerManagement(t *testing.T) {
	m := fixturePicker(t)
	a := m.rows[1]
	for _, op := range []string{"default", "pause", "enable"} {
		if e := pickerAction(op, a); e != nil {
			t.Fatal(e)
		}
		after, e := loadPicker(a.ID)
		if e != nil || after.def != a.ID || after.current().Paused != (op == "pause") {
			t.Fatalf("unexpected %s", op)
		}
		if op == "pause" {
			after.w, after.h = 88, 21
			pressPicker(&after, "enter")
			if after.confirm != "" {
				t.Fatal("paused launch")
			}
		}
	}
	if err := loginRename(a.ID, fmt.Sprintf("测试 %d", a.ID)); err != nil {
		t.Fatal(err)
	}
	after, _ := loadPicker(a.ID)
	if after.current().Name != "测试 3" {
		t.Fatal("rename")
	}
}
