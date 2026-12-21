package main

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/rivo/uniseg"
)

// These prompts run after Bubble Tea has yielded the terminal. Keep them
// inline so a confirmation never hides the preceding plan or comparison.
type inlineForm struct {
	label, before, after string
	w                    int
	done, confirmation   bool
}

func (f inlineForm) Init() tea.Cmd { return nil }
func splitFirst(s string) (string, string) {
	g := uniseg.NewGraphemes(s)
	if !g.Next() {
		return "", ""
	}
	_, n := g.Positions()
	return s[:n], s[n:]
}
func (f inlineForm) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		f.w = v.Width
	case tea.KeyMsg:
		if f.confirmation && v.Paste {
			return f, nil
		}
		switch v.String() {
		case "esc", "ctrl+c":
			return f, tea.Quit
		case "enter":
			f.done = true
			return f, tea.Quit
		case "home", "ctrl+a":
			f.after = f.before + f.after
			f.before = ""
		case "end", "ctrl+e":
			f.before += f.after
			f.after = ""
		case "left", "ctrl+b":
			s := eraseLast(f.before)
			f.after = f.before[len(s):] + f.after
			f.before = s
		case "right", "ctrl+f":
			s, tail := splitFirst(f.after)
			f.before += s
			f.after = tail
		case "backspace":
			f.before = eraseLast(f.before)
		case "delete", "ctrl+d":
			_, f.after = splitFirst(f.after)
		case "ctrl+u":
			f.before = ""
		case "ctrl+k":
			f.after = ""
		default:
			if v.Type == tea.KeyRunes || v.Type == tea.KeySpace {
				input := cleanUI(strings.ReplaceAll(string(v.Runes), "\n", " "))
				if v.Type == tea.KeySpace {
					input = " "
				}
				if len(f.before)+len(f.after)+len(input) <= 8192 {
					f.before += input
				}
			}
		}
	}
	return f, nil
}
func (f inlineForm) View() string {
	if f.done {
		return ""
	}
	w := max(14, min(96, f.w-2))
	if f.w == 0 {
		w = 60
	}
	color := ansiEnabled()
	hint, style := "↵ 提交   Esc 取消", cyan
	if f.confirmation {
		hint, style = "输入 y 确认  ·  回车或 Esc 取消", orange
	}
	left := f.before
	if uniseg.StringWidth(left) > w-11 {
		var end []string
		g := uniseg.NewGraphemes(left)
		for g.Next() {
			end = append(end, g.Str())
		}
		used, i := 0, len(end)
		for i > 0 && used+uniseg.StringWidth(end[i-1]) <= w-12 {
			i--
			used += uniseg.StringWidth(end[i])
		}
		left = "…" + strings.Join(end[i:], "")
	}
	content := left + paint(color, cyan, "▏") + trimCells(f.after, w-7-uniseg.StringWidth(left))
	body := wrapped(f.label, w-4)
	body = append(body, paint(color, style, "› ")+content, paint(color, muted, trimCells(hint, w-4)))
	title := "输入"
	if f.confirmation {
		title = "确认操作"
	}
	return " " + strings.Join(panelFrame(title, "", body, w, len(body)+2, true, color), "\n ")
}
func interactiveText(label string, confirm bool) string {
	return readForm(label, "", confirm)
}
func editField(label, value string) string {
	return readForm(label, value, false)
}
func readForm(label, value string, confirm bool) string {
	model, err := tea.NewProgram(inlineForm{label: label, before: value, confirmation: confirm}).Run()
	if err != nil || !model.(inlineForm).done {
		// Unwind even an optional wizard field without accepting its default.
		panic(uiCancel)
	}
	f := model.(inlineForm)
	return strings.TrimSpace(f.before + f.after)
}
func catchCancel(err *error) {
	if r := recover(); r != nil {
		if r != uiCancel {
			panic(r)
		}
		*err = uiCancel
	}
}

func eraseLast(s string) string {
	g := uniseg.NewGraphemes(s)
	last := 0
	for g.Next() {
		last, _ = g.Positions()
	}
	return s[:last]
}
