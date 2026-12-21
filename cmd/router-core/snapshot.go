package main

import (
	"fmt"
	"path/filepath"
	"strings"
)

// fields are ordered like the columns. Multiline values live in the inspector.
type deskRow struct {
	key, title, status, tone string
	fields, lines            []string
}
type deskColumn struct {
	label           string
	width, priority int
	numeric         bool
}
type deskSheet struct {
	title, empty, summary string
	columns               []deskColumn
	rows                  []deskRow
	stateCol              int
}

func quotaText(x float64) string {
	if x < 0 {
		return "—"
	}
	return fmt.Sprintf("%.0f%%", x)
}
func devices(b board) deskSheet {
	s := deskSheet{title: "设备", empty: "没有设备", stateCol: 1, columns: []deskColumn{
		{"设备", 0, 0, false}, {"状态", 8, 0, false}, {"负载/核", 9, 2, true}, {"额度", 6, 1, true}, {"账号", 17, 3, false},
	}}
	online := 0
	for _, n := range b.Nodes {
		status, tone, load, quota := "空闲", green, fmt.Sprintf("%.2f", n.Load), quotaText(n.Quota)
		if n.Busy {
			status, tone = "忙碌", orange
		}
		if !n.Online {
			status, tone, load, quota = "离线", rose, "—", "—"
		} else {
			online++
		}
		acct := map[string]string{"unmanaged": "本机默认", "ready": "就绪", "auth-error": "授权异常", "paused": "已暂停", "invalid": "配置异常", "unknown": "未知", "exhausted": "额度耗尽"}[n.Account]
		if acct == "" {
			acct = n.Account
		}
		if acct == "" {
			acct = "—"
		}
		row := deskRow{key: n.Name, title: n.Name, status: status, tone: tone, fields: []string{n.Name, status, load, quota, acct}, lines: []string{"每核负载  " + load + "    剩余额度  " + quota, "账号  " + acct}}
		if !n.Online {
			row.lines = append(row.lines, "请检查网络和受限 SSH 入口")
		}
		s.rows = append(s.rows, row)
	}
	s.summary = fmt.Sprintf("%d/%d 在线", online, len(b.Nodes))
	return s
}
func taskSheet(b board, projectOnly bool) deskSheet {
	s := deskSheet{title: "任务队列", empty: "还没有任务，可运行 local wizard", stateCol: 1, columns: []deskColumn{
		{"编号", 10, 1, false}, {"状态", 9, 0, false}, {"任务", 0, 0, false}, {"开发 → 审核", 19, 2, false}, {"版本", 10, 3, false},
	}}
	if projectOnly {
		s.title = "项目任务"
		s.empty = "当前项目没有任务"
	}
	active, problem := 0, 0
	for _, j := range b.Jobs {
		current := j.localKey != "" && strings.HasPrefix(j.ID, "本项目-")
		if projectOnly && !current {
			continue
		}
		id, title, stage, roles := j.ID, j.Title, stageText(j.Phase), j.Developer+" → "+j.Auditor
		if current {
			id = "#" + j.localKey
		}
		if title == "" {
			title = "（描述已清除）"
		}
		if stage == "" {
			stage = "待确认"
		}
		if activePhase(j.Phase) || j.Phase == "queued" || j.Phase == "developing" {
			active++
		}
		if phaseColor(j.Phase) == rose {
			problem++
		}
		if j.Offline {
			title = "演练 · " + strings.TrimPrefix(title, "离线")
		}
		short := j.Sha[:min(len(j.Sha), 10)]
		r := deskRow{key: j.ID, title: title, status: stage, tone: phaseColor(j.Phase), fields: []string{id, stage, title, roles, short}}
		if j.Error != "" {
			r.lines = append(r.lines, "异常  "+j.Error)
		}
		for _, d := range j.Details {
			r.lines = append(r.lines, d.Severity+" · "+d.Detail)
		}
		r.lines = append(r.lines, "分工  "+roles)
		if j.accept != "" {
			r.lines = append(r.lines, "验收  "+j.accept)
		}
		if j.Sha != "" {
			label := "候选"
			if j.localKey != "" {
				label = "基准"
			}
			r.lines = append(r.lines, label+"  "+j.Sha)
		}
		r.lines = append(r.lines, "编号  "+j.ID)
		if j.Findings > 0 {
			r.lines = append(r.lines, fmt.Sprintf("审核发现 %d 项", j.Findings))
		}
		if j.localKey != "" && !current {
			r.lines = append(r.lines, "项目  "+filepath.Base(j.localRoot))
		}
		s.rows = append(s.rows, r)
	}
	s.summary = fmt.Sprintf("%d 进行中 · %d 异常", active, problem)
	return s
}
