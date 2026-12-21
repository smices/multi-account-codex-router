package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"
)

const (
	rule      = "38;5;67"
	fieldHead = "1;38;5;153"
)

var pageIcons = []string{"🏠", "📋", "✅", "🔧", "🌐", "👤", "🧩"}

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
func beside(a, b []string) []string {
	for i := range a {
		a[i] += " " + b[i]
	}
	return a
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
func tableLine(sheet deskSheet, cols []sizedColumn, row *deskRow, sel bool, order int, desc, color bool) string {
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
		if row == nil {
			if size.index+1 == order {
				if desc {
					value += "↓"
				} else {
					value += "↑"
				}
				style = cyan
			}
		} else {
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
func gridBox(sheet deskSheet, pos, w, h, order int, desc, focus, color bool, query string) []string {
	inner := w - 4
	cols := tableColumns(sheet.columns, inner)
	count := len(sheet.rows)
	visible := max(1, h-4)
	start := viewStart(pos, count, visible)
	body := []string{tableLine(sheet, cols, nil, false, order, desc, color), paint(color, rule, strings.Repeat("─", inner))}
	if count == 0 {
		if visible >= 4 {
			body = append(body, "")
		}
		msg := sheet.empty
		if query != "" {
			msg = "没有匹配项，按 Esc 清除筛选"
		}
		body = append(body, paint(color, muted, trimCells("  "+msg, inner)))
	}
	for i := start; i < min(count, start+visible); i++ {
		body = append(body, tableLine(sheet, cols, &sheet.rows[i], pos == i, order, desc, color))
	}
	badge := fmt.Sprintf("%d/%d", min(pos+1, count), count)
	if pos < 0 {
		badge = sheet.summary
	}
	if count > visible && pos >= 0 {
		badge = fmt.Sprintf("%d–%d / %d", start+1, min(count, start+visible), count)
	}
	title := sheet.title
	if query != "" {
		title += "  / " + trimCells(query, max(4, inner-26))
	} else if pos >= 0 && w >= 64 && sheet.summary != "" {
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
func detailBox(row deskRow, w, h, offset int, full, color bool) []string {
	lines := detailLines(row, w-4, color)
	offset = min(offset, max(0, len(lines)-h+2))
	heading := "详情"
	if row.status != "" {
		heading += " · " + row.status
	}
	badge := ""
	if len(lines) > h-2 {
		badge = "↵ 展开"
		if full {
			badge = fmt.Sprintf("↑↓ %d/%d", offset+1, len(lines)-h+3)
		}
	}
	return panelFrame(heading, badge, lines[offset:], w, h, full, color)
}
func dangerous(v string) bool {
	return v == "@remove" || v == "tasks cancel ID" || v == "tasks done ID" || strings.Contains(v, "cleanup") || v == "@lock" || v == "@disable-skill"
}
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
func (m desk) sidebar(w, h int, color bool) []string {
	var nav []string
	for i, title := range pageNames {
		s := fmt.Sprintf(" %d  %s%s", i+1, glyph(pageIcons[i]+" ", ""), title)
		if m.page == i+1 {
			s = "▸" + s[1:]
			s = paint(color, highlight, cell(s, w-4))
		}
		nav = append(nav, s)
	}
	context := []string{paint(color, muted, "项目  P"), paint(color, primary, trimCells(m.project, w-4)), "", paint(color, muted, "临时账号  A"), "自动路由"}
	if m.account > 0 {
		context[4] = paint(color, cyan, "#"+strconv.Itoa(m.account))
	}
	if h >= 21 {
		context = append(context, "", paint(color, muted, "调度范围  F"), m.scope())
	}
	if h >= 26 {
		context = append(context, "", paint(color, muted, "上次刷新"), m.clock)
	}
	return append(panelFrame("导航", "1–7", nav, w, 9, false, color), panelFrame("当前上下文", "", context, w, h-9, false, color)...)
}
func (m desk) render(width, height int, color bool) string {
	if width < 46 || height < 13 {
		return trimCells("  请扩大终端至 46×13 · Q 退出", max(0, width-1))
	}
	w, h := width-2, height-1
	wide := w >= 97 && h >= 21
	strip := func(s string) string { return paint(color, muted, cleanUI(s)) }
	logo := glyph("🚀 ", "") + "CODEX ROUTER"
	status := m.data.Service
	if status == "" {
		status = "本机"
	}
	status = strings.ReplaceAll(status, "已解锁", glyph("🔓 ", "")+"已解锁")
	tone := green
	if strings.Contains(status, "未") || strings.Contains(status, "等待") || strings.Contains(status, "离线") {
		tone = orange
	}
	if m.err != "" {
		status = "读取失败 · R 重试"
		tone = rose
	}
	if m.busy {
		status = "刷新中…"
		tone = cyan
	}
	clock := ""
	if w >= 76 {
		clock = m.clock
	}
	if !wide && w < 65 {
		logo = "Router"
	}
	brand := paint(color, cyan, logo) + "  " + paint(color, tone, trimCells(status, w-uniseg.StringWidth(logo)-len(clock)-4))
	if !wide && w >= 66 && m.project != "" {
		brand = across(brand, strip(trimCells(m.project, min(20, w/4))), w-len(clock)-3)
	}
	rows := []string{across(brand, strip(clock), w)}
	if !wide {
		rows = append(rows, tabs(w, m.page, color))
	}
	bodyH := h - len(rows) - 2
	bodyW := w
	if wide {
		bodyW -= 23
	}
	main := m.content(bodyW, bodyH, color)
	if wide {
		main = beside(m.sidebar(22, bodyH, color), main)
	}
	rows = append(rows, main...)
	rows = append(rows, m.footer(w, color)...)
	for i := range rows {
		rows[i] = " " + padInk(rows[i], w)
	}
	return strings.Join(rows, "\n")
}
func (m desk) content(w, h int, color bool) []string {
	if m.mode == "help" || m.mode == "output" {
		return m.scrollBox(w, h, color)
	}
	if m.mode == "commands" || m.mode == "palette" {
		opts := m.options()
		title := "操作 · " + pageNames[m.page-1]
		if m.mode == "palette" {
			title = "本页命令  / " + m.find
			if m.global {
				title = "全部命令  / " + m.find
			}
		}
		if len(opts) == 0 {
			return panelFrame(title, "", []string{"没有匹配项，请更换关键词"}, w, h, true, color)
		}
		return actionBox(title, opts, m.action, w, h, true, color)
	}
	current, ok := m.selected()
	if m.mode == "detail" && ok {
		return detailBox(current, w, h, m.offset, true, color)
	}
	var top []string
	if m.page == 1 && h >= 16 && len(m.data.Nodes) > 0 {
		nodes := devices(m.data)
		nh := min(len(nodes.rows)+4, h-11, 8)
		top = gridBox(nodes, -1, w, nh, 0, false, false, color, "")
	}
	left := h - len(top)
	details := 0
	if left >= 10 {
		details = min(9, max(4, left/3))
		if left >= 12 {
			details = max(6, details)
		}
	}
	if !ok && m.mode == "" && m.cursor().query == "" && m.err == "" && !m.busy && (m.page == 1 && !m.fleet || m.page == 2) {
		quick := m.options()
		if left > 8 {
			lines := []string{paint(color, muted, trimCells(m.sheet.empty, w-4))}
			lines = append(lines, paint(color, rule, strings.Repeat("─", w-4)))
			for _, it := range quick {
				prefix := map[string]string{"@local": "N", "@add": "2 C", "@projectdir": "P", "@pick": "A", "@accounts": "6", "@skills": "7"}[it.value]
				if prefix == "" {
					continue
				}
				key := paint(color, cyan, cell(prefix, 5))
				text := it.label
				if w > 66 {
					text = cell(text, 24) + paint(color, muted, trimCells(it.hint, w-34))
				}
				lines = append(lines, key+text)
			}
			return append(top, panelFrame(m.sheet.title, "0 项", lines, w, left, true, color)...)
		}
	}
	if m.mode == "actions" && (details < 4 || w < 68) {
		return actionBox("可用操作", m.options(), m.action, w, h, true, color)
	}
	v := m.cursor()
	sheet := m.sheet
	if m.page == 3 || m.page == 4 || m.page >= 6 {
		sheet.summary = "" // Already shown in the status line.
	}
	grid := gridBox(sheet, v.pos, w, left-details, v.sort, v.desc, m.mode != "actions", color, v.query)
	top = append(top, grid...)
	if details == 0 {
		return top
	}
	if !ok {
		current = deskRow{title: m.sheet.empty, lines: []string{"按 : 打开本页命令，按 ? 查看帮助"}}
		if v.query != "" {
			current.title = "没有匹配项"
			current.lines = []string{"按 Esc 清除筛选"}
		}
		if m.err != "" {
			current.title = "读取失败"
			current.lines = []string{m.err}
		}
	}
	if w < 68 {
		return append(top, detailBox(current, w, details, 0, false, color)...)
	}
	actions := m.options()
	right := min(38, max(27, w/3))
	info := detailBox(current, w-right-1, details, 0, false, color)
	controls := actionBox("操作", actions, m.action, right, details, m.mode == "actions", color)
	return append(top, beside(info, controls)...)
}
func (m desk) footer(w int, color bool) []string {
	a, b := "↑↓ 选择   ↵ 详情   Tab 操作   / 筛选   s 排序   : 命令   ? 帮助", "N 新建   M 设备   F 看板   L 额度   R 刷新   P 项目   A 账号"
	if w < 72 {
		a = "↑↓ 选择  ↵ 详情  Tab 操作  / 筛选  ? 帮助"
		b = "1–7 导航  : 命令  N 新建  R 刷新"
		switch m.page {
		case 2:
			b = "C 新建草稿  N 向导  : 命令  R 刷新"
		case 6:
			b = "C 添加账号  L 额度  : 命令  R 刷新"
		case 7:
			b = "C 共享管理  : 命令  R 刷新"
		}
	}
	if w >= 86 {
		a += "   Ctrl+P 全部命令"
	}
	if len(m.sheet.rows) == 0 {
		a = "Tab 可用操作   : 命令搜索   ? 帮助"
	}
	if m.page == 3 || m.page == 4 {
		a = strings.Replace(a, "详情", "执行", 1)
	}
	if m.page == 6 && w >= 72 {
		b = "C 添加账号   L 查询额度   A 临时账号   R 刷新   1–7 导航"
	}
	if m.page == 7 && w >= 72 {
		b = "C 共享管理   / 搜索名称或状态   R 刷新   1–7 导航"
	}
	if m.page == 2 && w >= 72 {
		b = "C 新建草稿   N 任务向导   P 切换项目   R 刷新   1–7 导航"
	}
	if m.mode == "filter" {
		a = "筛选  / " + m.cursor().query + "▏"
		b = "↵ 应用   Esc 取消"
	}
	if m.mode == "actions" || m.mode == "commands" || m.mode == "palette" {
		a = "↑↓ 选择   ↵ 执行   Esc 返回"
		if m.mode == "palette" {
			a = "输入关键词   ↑↓ 选择   ↵ 执行   Esc 返回"
		}
		b = ""
		if opts := m.options(); m.action < len(opts) {
			b = opts[m.action].hint
		}
	}
	if m.mode == "detail" || m.mode == "help" || m.mode == "output" {
		a = "↑↓ 滚动   PgUp/PgDn 翻页   Esc 返回"
		b = ""
		if m.mode == "detail" {
			b = "Tab 可用操作"
		}
	}
	if m.mode == "" {
		if m.err != "" {
			a = m.err
			b = "R 重试   : 命令   ? 帮助"
		} else if m.note != "" {
			b = m.note
		}
	}
	style := cyan
	if m.err != "" {
		style = rose
	}
	exit := "Q 退出"
	if m.mode != "" {
		exit = "Esc 返回"
	}
	return []string{paint(color, style, trimCells(a, w)), across(paint(color, muted, trimCells(b, w-10)), paint(color, violet, exit), w)}
}
