package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// fields are ordered like the columns. Multiline values live in the inspector.
type deskRow struct {
	key, title, status, tone string
	fields, lines            []string
	actions                  []option
	target, root             string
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

func pickOptions(page int, keys ...string) []option {
	items := menuItems(page)
	var result []option
	for _, key := range keys {
		for _, o := range items {
			if o.value == key {
				result = append(result, o)
				break
			}
		}
	}
	return result
}
func quotaText(x float64) string {
	if x < 0 {
		return "—"
	}
	return fmt.Sprintf("%.0f%%", x)
}
func devices(b board) deskSheet {
	s := deskSheet{title: "设备", empty: "没有设备，按 : 新增节点", stateCol: 1, columns: []deskColumn{
		{"设备", 0, 0, false}, {"状态", 8, 0, false}, {"负载/核", 9, 2, true}, {"额度", 6, 1, true}, {"账号", 17, 3, false},
	}}
	online := 0
	for i, n := range b.Nodes {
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
		if i == 0 && n.Name == "本机" {
			row.actions = pickOptions(4, "local status", "doctor", "vault check")
		} else {
			row.target = n.Name
			row.actions = []option{{"核对节点版本", "@probe", "只检查选中设备"}, {"同步此设备", "@sync-one", "核对后更新 Router 与受管工具"}}
		}
		if !n.Online {
			row.lines = append(row.lines, "检查网络和受限 SSH 入口后按 R 重试")
		}
		s.rows = append(s.rows, row)
	}
	s.summary = fmt.Sprintf("%d/%d 在线", online, len(b.Nodes))
	return s
}
func taskSheet(b board, projectOnly bool) deskSheet {
	s := deskSheet{title: "任务队列", empty: "还没有任务，按 N 新建本机任务", stateCol: 1, columns: []deskColumn{
		{"编号", 10, 1, false}, {"状态", 9, 0, false}, {"任务", 0, 0, false}, {"开发 → 审核", 19, 2, false}, {"版本", 10, 3, false},
	}}
	if projectOnly {
		s.title = "项目任务"
		s.empty = "没有任务，按 C 创建草稿或 P 切换项目"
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
		r := deskRow{key: j.ID, title: title, status: stage, tone: phaseColor(j.Phase), fields: []string{id, stage, title, roles, short}, root: j.localRoot, target: j.localKey}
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
		if j.localKey != "" {
			if !current {
				r.lines = append(r.lines, "项目  "+filepath.Base(j.localRoot))
				r.actions = []option{{"切换到此项目", "@switch-root", "在工作台中打开任务所在的项目"}}
			} else {
				if !finalPhases[j.Phase] {
					switch j.Phase {
					case "created":
						r.actions = pickOptions(2, "run ID", "@edit", "local enqueue ID --execute", "run ID --execute", "tasks pause ID")
					case "queued", "starting", "editing", "reviewing", "verifying":
						r.actions = pickOptions(2, "tasks pause ID")
					default:
						r.actions = pickOptions(2, "retry ID --execute", "@edit", "tasks checkpoint ID", "resume-task ID", "local enqueue ID --execute")
					}
					r.actions = append(r.actions, pickOptions(2, "worktree inspect ID", "tasks done ID", "tasks cancel ID")...)
				} else {
					r.actions = pickOptions(2, "worktree inspect ID", "worktree cleanup ID --confirm")
				}
			}
		} else if j.Queued && j.Phase == "passed" && !j.Offline {
			r.actions = []option{{"导入候选分支", "@import", "只创建分支，不切换或合并"}}
		}
		s.rows = append(s.rows, r)
	}
	s.summary = fmt.Sprintf("%d 进行中 · %d 异常", active, problem)
	return s
}
func accountSheet(live bool) (deskSheet, error) {
	s := deskSheet{title: "账号管理", empty: "没有登记账号，按 C 添加账号", stateCol: 2, columns: []deskColumn{
		{"编号", 6, 0, false}, {"别名", 0, 0, false}, {"路由", 9, 0, false}, {"本地认证", 10, 2, false}, {"剩余额度", 9, 1, true},
	}}
	_, all, e := readAccountConfig()
	if e != nil {
		return s, e
	}
	amounts := map[int]float64{}
	if live {
		available, e := accountCapacities(true, true)
		if e != nil {
			return s, e
		}
		for _, a := range available {
			amounts[a.id] = a.left
		}
	}
	def, active := defaultAccountID(all), 0
	for _, a := range all {
		id := strconv.Itoa(a.ID)
		status, tone, auth, q := "可路由", green, "文件存在", "—"
		if a.ID == def {
			status = "默认"
		}
		if a.Paused {
			status, tone = "已暂停", orange
		}
		valid := regular(filepath.Join(a.Home, "auth.json"))
		if !valid {
			auth, tone = "未找到", rose
			if !a.Paused {
				status = "待登录"
			}
		}
		if v, ok := amounts[a.ID]; ok {
			q = quotaText(v)
		}
		name := a.Name
		if name == "" {
			name = "未命名"
		}
		row := deskRow{key: id, title: "#" + id + "  " + name, status: status, tone: tone, target: id, fields: []string{"#" + id, name, status, auth, q}, lines: []string{"本地认证  " + auth + "    剩余额度  " + q, "按 L 查询额度，文件存在不代表登录有效"}}
		if !a.Paused && valid {
			active++
			row.actions = []option{{"本次使用此账号", "@use", "只对工作台生效"}, {"用此账号打开 Codex", "@start", "本次启动指定账号"}}
			if a.ID != def {
				row.actions = append(row.actions, pickOptions(6, "@default")...)
			}
		}
		if valid {
			row.actions = append(row.actions, option{"查询此账号额度", "@status", "访问已配置的账号服务"})
		}
		toggle := "@pause"
		if a.Paused {
			toggle = "@enable"
		}
		row.actions = append(row.actions, pickOptions(6, "@rename", toggle, "@retry", "@remove")...)
		s.rows = append(s.rows, row)
	}
	s.summary = fmt.Sprintf("%d 可路由 · %d 已登记", active, len(all))
	return s, nil
}
func skillSheet() (deskSheet, error) {
	s := deskSheet{title: "共享 Skills", empty: "没有 Skills，按 : 查看共享管理", stateCol: 1, columns: []deskColumn{
		{"Skill", 0, 0, false}, {"状态", 10, 0, false}, {"类型", 7, 1, false}, {"来源", 20, 2, false},
	}}
	all, e := skillsCatalog()
	if e != nil {
		return s, e
	}
	active, broken := 0, 0
	for _, v := range all {
		source, tone := "本机", green
		dir := skillsDir()
		if v.status == "已停用" {
			dir = dataPath("shared", "skills-disabled")
		}
		if target, e := os.Readlink(filepath.Join(dir, v.name)); e == nil {
			source = filepath.Base(filepath.Dir(target))
		}
		var change option
		switch v.status {
		case "已共享":
			active++
			change = option{"停用此 Skill", "@disable-skill", "移到停用目录，保留原内容"}
		case "已停用":
			tone = muted
			change = option{"启用此 Skill", "@enable-skill", "恢复到共享目录"}
		case "失效链接":
			broken++
			tone = rose
			change = option{"修复此链接", "@repair-skill", "指定正确的同名目录"}
		case "可安装":
			source, tone = "内置", cyan
			change = option{"安装此 Skill", "@install-skill", "从程序内置资源安装"}
		default:
			broken++
			tone = orange
		}
		row := deskRow{key: v.status + "/" + v.name, title: v.name, status: v.status, tone: tone, target: v.name, fields: []string{v.name, v.status, v.kind, source}, lines: []string{"类型  " + v.kind, "来源  " + source}}
		if change.value != "" {
			row.actions = []option{change}
		} else {
			row.lines = append(row.lines, "请补齐 SKILL.md 后刷新")
		}
		row.actions = append(row.actions, pickOptions(7, "skills check", "skills sources")...)
		s.rows = append(s.rows, row)
	}
	sort.SliceStable(s.rows, func(i, j int) bool { return strings.ToLower(s.rows[i].title) < strings.ToLower(s.rows[j].title) })
	s.summary = fmt.Sprintf("%d 已共享 · %d 异常", active, broken)
	return s, nil
}
func toolsSheet(page int, results map[string]string) deskSheet {
	s := deskSheet{title: pageNames[page-1] + "工具", stateCol: 1, columns: []deskColumn{{"操作", 0, 0, false}, {"本次结果", 10, 0, false}, {"类型", 9, 2, false}, {"说明", 27, 3, false}}}
	for _, o := range menuItems(page) {
		kind := "只读检查"
		switch {
		case strings.Contains(o.hint, "确认") || strings.HasPrefix(o.value, "@") || o.value == "vault unlock":
			kind = "交互操作"
		case strings.Contains(o.hint, "模型"):
			kind = "调用模型"
		case strings.Contains(o.hint, "脚本"):
			kind = "项目脚本"
		case strings.Contains(o.hint, "Hub"):
			kind = "在线查询"
		}
		status, tone := "未运行", muted
		if v := results[o.value]; v != "" {
			status, tone = v, green
			if v == "失败" {
				tone = rose
			}
		}
		s.rows = append(s.rows, deskRow{key: o.value, title: o.label, status: status, tone: tone, fields: []string{o.label, status, kind, o.hint}, lines: []string{o.hint}, actions: []option{o}})
	}
	s.summary = "回车运行所选操作"
	return s
}
