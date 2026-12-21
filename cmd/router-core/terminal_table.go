package main

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"
)

const (
	rule      = "38;5;67"
	fieldHead = "1;38;5;153"
)

func inkWidth(s string) int { return uniseg.StringWidth(ansi.Strip(s)) }
func padInk(s string, w int) string {
	if inkWidth(s) > w {
		s = ansi.Truncate(s, w, "")
	}
	return s + strings.Repeat(" ", max(0, w-inkWidth(s)))
}
func across(left, right string, w int) string {
	if inkWidth(right)+2 >= w {
		return padInk(left, w)
	}
	return padInk(left, w-inkWidth(right)) + right
}
func panelFrame(title, badge string, body []string, w, h int, active, color bool) []string {
	edge, head := "╭─", ""
	frameStyle, titleStyle := rule, fieldHead
	if active {
		frameStyle, titleStyle = cyan, cyan
		edge = "╭━"
	}
	edge = paint(color, frameStyle, edge)
	title = trimCells(title, w-7)
	head = edge + paint(color, titleStyle, " "+title+" ")
	if badge != "" && inkWidth(head)+uniseg.StringWidth(cleanUI(badge))+6 <= w {
		badge = paint(color, muted, " "+cleanUI(badge)+" ")
	} else {
		badge = ""
	}
	line := func(s string) string { return paint(color, frameStyle, s) }
	head += line(strings.Repeat("─", max(0, w-inkWidth(head)-inkWidth(badge)-2))) + badge + line("─╮")
	out := []string{head}
	for i := 0; i < h-2; i++ {
		v := ""
		if i < len(body) {
			v = body[i]
		}
		out = append(out, line("│")+" "+padInk(v, w-4)+" "+line("│"))
	}
	return append(out, line("╰"+strings.Repeat("─", w-2)+"╯"))
}
func viewStart(pos, count, visible int) int { return max(0, min(pos-visible/2, count-visible)) }

type sizedColumn struct{ index, width int }

func tableColumns(cols []deskColumn, width int) []sizedColumn {
	// Reserve a cursor cell and consistent gutters. Hide optional columns
	// by priority before shrinking the text column, never cut a header in half.
	for p := 3; p >= 0; p-- {
		var shown []sizedColumn
		used, flex := 2, -1
		for i, c := range cols {
			if c.priority > p {
				continue
			}
			if len(shown) > 0 {
				used += 2
			}
			if c.width == 0 {
				flex = len(shown)
			}
			shown = append(shown, sizedColumn{i, c.width})
			used += c.width
		}
		if flex >= 0 && (width-used >= 15 || p == 0) {
			shown[flex].width = max(1, width-used)
			return shown
		}
	}
	return nil
}
func tableLine(sheet deskSheet, cols []sizedColumn, row *deskRow, sel bool, color bool) string {
	line := "  "
	if sel {
		line = "▸ "
	}
	for n, size := range cols {
		if n > 0 {
			line += "  "
		}
		c := sheet.columns[size.index]
		value, style := c.label, fieldHead
		if row != nil {
			value, style = row.fields[size.index], ""
			if size.index == sheet.stateCol {
				style = row.tone
				value = "● " + value
			} else if c.numeric {
				style = cyan
			} else if c.width != 0 {
				style = muted
			}
		}
		text := cell(value, size.width)
		if c.numeric {
			v := trimCells(value, size.width)
			text = strings.Repeat(" ", size.width-uniseg.StringWidth(v)) + v
		}
		line += paint(color && !sel && style != "", style, text)
	}
	return paint(color && sel, highlight, line)
}
func gridBox(sheet deskSheet, pos, w, h int, focus, color bool) []string {
	inner := w - 4
	cols := tableColumns(sheet.columns, inner)
	count := len(sheet.rows)
	visible := max(1, h-4)
	start := viewStart(pos, count, visible)
	body := []string{tableLine(sheet, cols, nil, false, color), paint(color, rule, strings.Repeat("─", inner))}
	if count == 0 {
		if visible >= 4 {
			body = append(body, "")
		}
		msg := sheet.empty
		body = append(body, paint(color, muted, trimCells("  "+msg, inner)))
	}
	for i := start; i < min(count, start+visible); i++ {
		body = append(body, tableLine(sheet, cols, &sheet.rows[i], pos == i, color))
	}
	badge := fmt.Sprintf("%d/%d", min(pos+1, count), count)
	if pos < 0 {
		badge = sheet.summary
	}
	if count > visible && pos >= 0 {
		badge = fmt.Sprintf("%d–%d / %d", start+1, min(count, start+visible), count)
	}
	title := sheet.title
	if pos >= 0 && w >= 64 && sheet.summary != "" {
		title += "  ·  " + sheet.summary
	}
	return panelFrame(title, badge, body, w, h, focus, color)
}

func wrapped(s string, w int) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		g := uniseg.NewGraphemes(cleanUI(line))
		var b strings.Builder
		used := 0
		for g.Next() {
			if used > 0 && used+g.Width() > w {
				out = append(out, b.String())
				b.Reset()
				used = 0
			}
			b.WriteString(g.Str())
			used += g.Width()
		}
		out = append(out, b.String())
	}
	return out
}
func detailLines(row deskRow, w int, color bool) []string {
	var lines []string
	for _, v := range wrapped(row.title, w) {
		lines = append(lines, paint(color, primary, v))
	}
	for _, line := range row.lines {
		tone := muted
		if strings.HasPrefix(line, "异常") || strings.HasPrefix(line, "high") {
			tone = rose
		}
		for _, v := range wrapped(line, w) {
			lines = append(lines, paint(color, tone, v))
		}
	}
	return lines
}
func dangerous(v string) bool { return v == "pause" || v == "@sync" || v == "@pair" || v == "@enroll" }

func actionBox(title string, actions []option, pos, w, h int, focused, color bool) []string {
	visible := h - 2
	start := viewStart(pos, len(actions), visible)
	var lines []string
	for i := start; i < min(len(actions), start+visible); i++ {
		o := actions[i]
		prefix := "  "
		tone := ""
		if dangerous(o.value) {
			tone = rose
		}
		if focused && i == pos {
			prefix = "▸ "
			tone = highlight
		}
		label := prefix + o.label
		if w >= 63 {
			l := min(34, w/2)
			label = cell(label, l) + " " + trimCells(o.hint, w-l-5)
		}
		lines = append(lines, paint(color && tone != "", tone, cell(label, w-4)))
	}
	badge := "Tab"
	if focused || len(actions) > visible {
		badge = fmt.Sprintf("%d/%d", min(pos+1, len(actions)), len(actions))
	}
	return panelFrame(title, badge, lines, w, h, focused, color)
}
