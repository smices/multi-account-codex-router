package main

import (
	"fmt"
	"strings"
)

func (m picker) View() string { return m.render(ansiEnabled()) }
func (m picker) render(color bool) string {
	w := min(m.w-2, 108)
	if w < 36 || m.h < 11 {
		return trimCells("请扩大终端至 38×11 · Q 退出", max(m.w-1, 0))
	}
	a := m.current()
	title := paint(color, cyan, glyph("👤 ", "")+"Codex 账号")
	rows := []string{across(title, paint(color, muted, fmt.Sprintf("%d 个账号", len(m.rows))), w)}
	tall := m.h >= 14
	extra := 0
	if tall {
		extra = 1
	}
	h := min(m.h-5-extra, max(7, len(m.rows)+4))
	hint := "本地状态 · 按 r 查询当前账号"
	if len(m.rows) == 0 {
		hint = "首次使用，按 A 开始官方登录"
	}
	if m.menu {
		opts := m.choices()
		rows = append(rows, actionBox(fmt.Sprintf("管理 #%d · %s", a.ID, a.Name), opts, m.item, w, h, true, color)...)
		hint = opts[m.item].hint
	} else {
		sheet := deskSheet{title: "选择账号", empty: "暂无账号，按 A 添加", stateCol: 2, columns: []deskColumn{
			{"编号", 6, 0, false}, {"别名", 0, 0, false}, {"状态", 10, 0, false}, {"主额度", 11, 1, true}, {"次额度", 11, 2, true},
		}}
		for _, v := range m.rows {
			q := m.quotas[v.ID]
			state, tone := q.status, green
			if q.status == "" {
				state, tone = "未查询", muted
			}
			if state == "查询失败" || state == "超时" || state == "未知" || state == "已耗尽" {
				tone = orange
			}
			if m.pending[v.ID] {
				state, tone = "查询中", cyan
			}
			if !hasAuth(v) || q.invalid {
				state, tone = "待登录", rose
			}
			if v.Paused {
				state, tone = "已暂停", orange
			}
			name := v.Name
			if v.ID == m.def {
				name = "默认 · " + name
			}
			if q.first == "" {
				q.first = "—"
				q.second = "—"
			}
			sheet.rows = append(sheet.rows, deskRow{fields: []string{fmt.Sprintf("#%d", v.ID), name, state, q.first, q.second}, tone: tone})
		}
		rows = append(rows, gridBox(sheet, m.pos, w, h, true, color)...)
		if q := m.quotas[a.ID]; q.detail != "" {
			hint = q.detail
		}
		if why := m.blocked(a); why != "" {
			hint = why
		}
	}
	if len(m.pending) > 0 {
		hint = fmt.Sprintf("正在查询额度 · 剩余 %d 个账号", len(m.pending))
	}
	if m.note != "" {
		hint = m.note
	}
	line1, line2 := "↑↓ 选择   Enter 启动一次   A 添加   L 重新登录", "r 查额度   Shift+R 查全部   M 管理   D 设默认   Q 退出"
	if w < 56 {
		line1 = "↑↓ 选  ↵ 启动  A 添加  L 登录"
		line2 = "r 额度  R 全部  M 管理  Q 退出"
	}
	if m.menu {
		line1, line2 = "↑↓ 选择   Enter 确认   Esc 返回", ""
	}
	tone := muted
	if m.confirm != "" {
		hint = map[string]string{"add": "添加账号并打开官方登录？", "retry": "重新登录此账号？将更新本机认证", "default": "设为默认账号？影响后续启动", "pause": "暂停新路由？保留已启动的会话", "enable": "恢复此账号的路由？", "start": "启动 Codex？仅本次使用"}[m.confirm]
		line1 = fmt.Sprintf("#%d · %s", a.ID, a.Name)
		if m.confirm == "add" {
			line1 = "请在官方页面完成授权"
		}
		line2 = "Y 确认   Esc 取消"
		tone = orange
	}
	if tall {
		rows = append(rows, "")
	}
	rows = append(rows, paint(color, tone, trimCells(hint, w)), paint(color, cyan, trimCells(line1, w)), paint(color, muted, trimCells(line2, w)))
	return " " + strings.Join(rows, "\n ")
}

// console --once is a static report, so it must not advertise interactive actions.
func drawBoard(b board, selected, width, height int, color bool, note string) string {
	if width < 46 || height < 13 {
		return trimCells("请扩大终端至 46×13", max(0, width-1)) + "\n"
	}
	w, h := width-2, height-3
	s := taskSheet(b, false)
	selected = min(max(selected, 0), max(len(s.rows)-1, 0))
	rows := []string{paint(color, cyan, trimCells("Codex Router · "+b.Service, w))}
	if len(b.Nodes) > 0 && h >= 15 {
		n := min(8, len(b.Nodes)+4, h-10)
		rows = append(rows, gridBox(devices(b), -1, w, n, false, color)...)
		h -= n
	}
	detail := 0
	if len(s.rows) > 0 && h >= 11 {
		detail = min(9, h-5, max(6, h/3))
	}
	rows = append(rows, gridBox(s, selected, w, h-detail, true, color)...)
	if detail > 0 {
		r := s.rows[selected]
		rows = append(rows, panelFrame("详情 · "+r.status, "", detailLines(r, w-4, color), w, detail, false, color)...)
	}
	if note != "" {
		rows = append(rows, trimCells(note, w))
	}
	return " " + strings.Join(rows, "\n ") + "\n"
}
