package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

func menuItems(page int) []option {
	const model = "调用模型并发送任务上下文"
	const script = "运行当前项目脚本"
	const change = "修改本机设置，执行前确认"
	pages := [][]option{
		{
			{"打开 Codex", "@codex", model}, {"本机任务向导", "@local", "草稿、立即执行或后台队列"}, {"切换项目目录", "@projectdir", "只影响当前面板"}, {"选择临时账号", "@pick", "不修改默认账号"},
			{"新建持久会话", "@deck-new", "选择账号和独立工作区"}, {"接回持久会话", "@deck-attach", "选择本机受管会话"},
			{"新建任务", "@add", "保存检查点，不执行模型"}, {"选择任务并查看进度", "tasks show ID", "包含验收条件、基准及结果"}, {"预览执行计划", "run ID", "不执行模型"},
			{"开始隔离执行", "run ID --execute", model}, {"继续上次任务", "retry ID --execute", model}, {"本地运行概览", "dashboard", "账号、Skills 和批次摘要"}, {"工程统计", "metrics", "本项目用量与运行时长"},
		},
		{
			{"未完成任务", "tasks list", "仅当前项目"}, {"新建任务", "@add", "只创建草稿"}, {"编辑任务", "@edit", "修改目标并重置审查结果"}, {"查看进度", "tasks show ID", "任务详情"},
			{"加入本机后台队列", "local enqueue ID --execute", model}, {"预览执行计划", "run ID", "独立工作区"}, {"前台执行", "run ID --execute", model}, {"继续上次任务", "retry ID --execute", model}, {"查看检查点", "resume-task ID", "预览，不发送内容"}, {"从检查点开启新会话", "resume-task ID --run", model},
			{"暂停", "tasks pause ID", "保留工作区"}, {"接管已核对的变更", "tasks checkpoint ID", "先人工确认工作区修改"}, {"取消任务", "tasks cancel ID", "停止任务并保留工作区"}, {"标记完成", "tasks done ID", "清除任务描述并保留工作区"},
			{"创建独立工作区", "worktree create ID", "创建 Git 分支与工作区"}, {"查看工作区", "worktree inspect ID", "查看状态"}, {"列出工作区", "worktree list", "当前项目"}, {"清理工作区", "worktree cleanup ID --confirm", "仅清理已结束任务的干净工作区"},
		},
		{
			{"项目接入向导", "@project", "预览验证脚本，保留已有文件"}, {"隔离工程验收", "acceptance full", script}, {"当前提交验收记录", "acceptance status", "查看上次结果"}, {"快速验证", "verify quick", script}, {"完整验证", "verify full", script}, {"只读审查", "review", model}, {"结构化审查", "review --structured", model}, {"快速门禁", "gate", script}, {"发布前门禁", "gate --release", script}, {"任务发布前门禁", "gate --task ID --release", script}, {"工程统计", "metrics", "当前项目"},
		},
		{
			{"本机调度状态", "local status", "查看队列及服务"}, {"加密库校验", "vault check", "检查密文和数据库完整性"}, {"解锁新任务", "vault unlock", "本机共享解锁会话"}, {"锁定新任务", "@lock", "运行中任务可能中断"}, {"安装本机常驻服务", "local install", change},
			{"当前账号诊断", "doctor", "静态检查"}, {"全部账号诊断", "doctor --all", "静态检查"}, {"检查 HAPI Runner", "runners", "连接已配置的 Hub"}, {"保存 Runner 基线", "runners --save-baseline", change},
			{"MCP 与供应商清单", "context inventory", "不打印凭据"}, {"权限诊断", "security doctor", "本地检查"}, {"项目指令预算", "context doctor", "检查 AGENTS 文件"},
			{"Hooks 列表", "hooks list", "不执行脚本"}, {"Hooks 静态检测", "hooks test", "查找重复与缺失命令"}, {"Hooks 诊断", "hooks doctor", "同时检查账号"}, {"补齐 Hooks", "hooks sync", change},
			{"本机与仓库预设差异", "config preview", "只预览"}, {"检查预设", "config status", "不改变个性化规则"}, {"补齐缺失预设", "config apply", change}, {"采用指定预设", "@adopt", "核对差异后单独替换"}, {"恢复单个预设", "@restore", "核对后恢复备份"},
			{"持久会话工具检查", "deck doctor", "Agent Deck 与 tmux"}, {"安装 Agent Deck", "deck install --apply", change}, {"更新 Agent Deck", "deck upgrade --apply", change},
		},
		{
			{"查看已登记机器状态", "@machines", "选择一台或全部设备，无需手输 SSH"}, {"常驻队列 · 新建任务", "fleet wizard", "提交后由常开设备接管"}, {"常驻队列 · 双机演练", "fleet rehearse", "只发送示例仓库，不调用模型"}, {"查看多机看板", "fleet status", "查看所有节点和队列"},
			{"新建多机任务", "@dispatch", "串行、并行或接力，可选一次整改"}, {"双机离线演练", "@rehearse", "使用示例项目"},
			{"查看批次进度", "cluster history", "保存在本机的批次"}, {"恢复中断批次", "@resume", "跳过已完成阶段"}, {"批次联合验证", "@integrate", "临时合并并验证"}, {"导入已审核候选", "@receive", "仅创建候选分支"}, {"同步节点版本", "@sync", "选择已登记的目标设备"}, {"新增执行节点", "@enroll", "仅新增时输入 SSH 目标"}, {"安装双机调度服务", "@pair", "登记受限密钥和启动服务"},
		},
		{
			{"账号列表与管理", "@accounts", "选择账号后管理状态和登录"}, {"实时可用性与额度", "status", "调用账号服务，不修改默认账号"}, {"临时选择或恢复自动路由", "@pick", "仅在本面板生效"}, {"设为默认账号", "@default", change}, {"修改别名", "@rename", change}, {"暂停路由", "@pause", change}, {"恢复路由", "@enable", change}, {"添加账号", "account add", "启动官方登录"}, {"重新登录", "@retry", "启动官方登录"}, {"移除登记", "@remove", "保留登录凭据及历史"}, {"同步共享项", "account sync-shared", change},
		},
		{
			{"浏览和管理 Skills", "@skills", "按 / 筛选，Tab 查看可用操作"}, {"共享状态", "skills check", "检查各账号共享链接"}, {"补齐缺失共享链接", "skills link", change}, {"来源与版本", "skills sources", "检查来源仓库"}, {"修复失效链接", "@broken", "选择失效项和正确目录"}, {"批量修复预览", "@repair-all", "先预览，核对后应用"},
		},
	}
	return pages[page-1]
}
func runMenu(it option, account string) error {
	return runBound(it, account, "")
}
func runBound(it option, account, target string) error {
	task := func() (string, error) {
		if target != "" {
			return target, nil
		}
		return chooseTask()
	}
	key := it.value
	if strings.HasPrefix(key, "@") {
		switch key {
		case "@local":
			return localWizard()
		case "@lock":
			return uiAction([]string{"x"})
		case "@machines":
			return machineSelector()
		case "@codex":
			if !confirmUI("启动 Codex？后续对话会发送到配置的模型服务。") {
				return uiCancel
			}
			a := []string{}
			if account != "" {
				a = append(a, "-a", account)
			}
			return uiExec(a...)
		case "@add", "@edit":
			a := []string{"tasks", "add"}
			if key == "@edit" {
				id, e := task()
				if e != nil {
					return e
				}
				a = []string{"tasks", "update", id}
			}
			label := askText("任务描述（不填写凭据）")
			if !validGoal(label) {
				return uiCancel
			}
			accept := askText("验收条件（可留空）")
			if accept != "" {
				a = append(a, "--accept", accept)
			}
			return uiExec(append(a, "--", label)...)
		case "@project":
			if e := project(nil); e != nil {
				return e
			}
			s, e := plan(".")
			if e != nil {
				return e
			}
			if !confirmUI("只新建上述 scripts/verify 文件？") {
				return uiCancel
			}
			return project([]string{"--apply", digest(s)})
		case "@deck-new":
			id, e := selectAccount("选择账号", true, false)
			if e != nil {
				return e
			}
			a := []string{"deck", "new"}
			if id != "" {
				a = append(a, "--account", id)
			}
			if name := askText("独立工作区名称（可留空）"); name != "" {
				a = append(a, "--worktree", name)
			}
			title := askText("会话标题")
			if title == "" || !confirmUI("启动持久会话？") {
				return uiCancel
			}
			return uiExec(append(a, "--", title)...)
		case "@deck-attach":
			b, e := queryDeck("list", "--json")
			if e != nil {
				return e
			}
			rows, e := deckRows(b)
			if e != nil {
				return e
			}
			var items []option
			for _, row := range rows {
				items = append(items, option{row.Title, row.ID, row.Status})
			}
			id, e := pickUI("接回持久会话", items)
			if e != nil {
				return e
			}
			return uiExec("deck", "attach", id)
		case "@adopt", "@restore":
			opts := []option{}
			for _, file := range presetFiles() {
				opts = append(opts, option{file, file, "本机预设单独管理"})
			}
			file, e := pickUI("选择预设", opts)
			if e != nil {
				return e
			}
			old, target, token, e := presetChange(file, key == "@restore")
			if e != nil {
				return e
			}
			fmt.Printf("本机 %d 字节 · %s   目标 %d 字节 · %s\n", len(old), digest(string(old))[:12], len(target), digest(string(target))[:12])
			if !confirmUI("确认备份并更新 " + file + "？") {
				return uiCancel
			}
			return configChoice(key[1:], file, token)
		case "@skills", "@broken", "@repair-all":
			return manageSkills(key)
		case "@machines-list", "@sync", "@pair", "@enroll", "@dispatch", "@rehearse", "@integrate", "@resume", "@receive":
			return multiWizard(key)
		default:
			id := target
			var e error
			if id == "" {
				id, e = selectAccount(it.label, false, true)
			}
			if e != nil {
				return e
			}
			if key == "@accounts" {
				action, e := pickUI("账号 #"+id, []option{{"显示额度", "@status", "在线查询"}, {"设为默认", "@default", "以后直接启动使用此账号"}, {"修改别名", "@rename", "仅保存到本机"}, {"暂停路由", "@pause", "保留授权"}, {"恢复路由", "@enable", "允许新任务使用"}, {"重新登录", "@retry", "启动官方授权"}, {"移除登记", "@remove", "保留本地认证与历史"}})
				if e != nil {
					return e
				}
				key = action
			}
			if key == "@status" {
				return uiExec("-a", id, "status")
			}
			a := []string{"account", key[1:], id}
			if key == "@rename" {
				name := askText("账号别名")
				if name == "" {
					return uiCancel
				}
				a = append(a, name)
			}
			name := map[string]string{"@default": "设为默认账号", "@pause": "暂停路由", "@enable": "恢复路由", "@rename": "修改别名", "@retry": "重新登录", "@remove": "移除登记，保留认证与历史"}[key]
			if name == "" {
				return errors.New("未知账号操作")
			}
			if !confirmUI("账号 #" + id + " · " + name + "？") {
				return uiCancel
			}
			return uiExec(a...)
		}
	}
	args := strings.Fields(key)
	for i, a := range args {
		if a == "ID" {
			id, e := task()
			if e != nil {
				return e
			}
			args[i] = id
		}
	}
	if account != "" && (args[0] == "run" || args[0] == "retry" || args[0] == "review" || args[0] == "resume-task" || key == "doctor") {
		args = append([]string{"-a", account}, args...)
	}
	if strings.Contains(key, "--execute") || strings.Contains(key, "--run") || strings.HasPrefix(key, "verify") || strings.HasPrefix(key, "gate") || strings.HasPrefix(key, "review") || key == "acceptance full" || strings.Contains(key, "--confirm") || strings.Contains(it.hint, "执行前确认") || key == "account add" || key == "fleet rehearse" || key == "tasks done ID" || key == "tasks cancel ID" || key == "tasks checkpoint ID" || key == "worktree create ID" {
		label := it.label
		if target != "" {
			label += " #" + target
		}
		if !confirmUI(label + " · " + it.hint + "？") {
			return uiCancel
		}
	}
	return uiExec(args...)
}

func multiWizard(k string) error {
	if k == "@enroll" {
		n := askText("新设备名称")
		if n == "" {
			return uiCancel
		}
		target := askText("SSH 目标（用户@主机，不输入密码）")
		if target == "" || !confirmUI("确认登记受限公钥并同步 Router？") {
			return uiCancel
		}
		return uiExec("cluster", "enroll", n, target, "--apply")
	}
	if k == "@sync" || k == "@pair" {
		n, e := selectMachine("选择目标设备", k == "@sync", "")
		if e != nil {
			return e
		}
		if k == "@pair" {
			if !confirmUI("确认在所选主节点安装常驻服务并登记受限密钥？") {
				return uiCancel
			}
			return uiExec("fleet", "install", n, "--apply")
		}
		a := []string{"cluster", "sync"}
		if n != "" {
			a = append(a, "--node", n)
		}
		if !confirmUI("确认更新所选设备上的 Router 和受管依赖？") {
			return uiCancel
		}
		return uiExec(append(a, "--apply")...)
	}
	if k == "@resume" || k == "@integrate" || k == "@receive" {
		files, _ := filepath.Glob(dataPath("cluster", "batches", "*", "state.json"))
		sort.Strings(files)
		items := []option{}
		for _, file := range files {
			m, e := readMap(file)
			if e != nil {
				return e
			}
			id := str(m["id"])
			pending, passed := false, true
			for _, raw := range list(m["jobs"]) {
				j := obj(raw)
				p := str(j["phase"])
				if p != "passed" {
					passed = false
				}
				if p != "passed" && p != "rejected" {
					pending = true
				}
				if k == "@receive" && p == "passed" && m["offline"] == false {
					items = append(items, option{id + " · " + str(j["goal"]), id + " " + str(j["job"]), str(j["sha"])})
				}
			}
			if k == "@resume" && pending || k == "@integrate" && passed {
				items = append(items, option{id, id, str(m["mode"])})
			}
		}
		id, e := pickUI("选择批次", items)
		if e != nil {
			return e
		}
		if !confirmUI("确认操作？恢复可能重新调用模型，集成会执行项目脚本。") {
			return uiCancel
		}
		a := append([]string{"cluster", k[1:]}, strings.Fields(id)...)
		if k != "@receive" {
			a = append(a, "--execute")
		}
		return uiExec(a...)
	}
	mode, e := pickUI("调度模式", []option{{"串行", "serial", "依次处理，各自独立开发"}, {"并行", "parallel", "在两台机器间交替分配开发和审核"}, {"接力", "chain", "以前一项通过的候选为基础"}})
	if e != nil {
		return e
	}
	dev, e := selectMachine("选择第一项开发机", false, "")
	if e != nil {
		return e
	}
	review, e := selectMachine("选择独立审核机", false, dev)
	if e != nil {
		return e
	}
	args := []string{"cluster", k[1:], "--mode", mode, "--nodes", dev, review}
	if k == "@dispatch" {
		base, e := gitAt(".", "rev-parse", "HEAD")
		if e != nil {
			return e
		}
		args = append(args, "--base", base)
		reviewer, e := pickUI("选择审核模型", []option{{"Codex", "codex", "审核机本地账号"}, {"其他已配置供应商", "custom", "需要另行确认外发代码"}})
		if e != nil {
			return e
		}
		if reviewer == "custom" {
			reviewer = askText("已配置的 DeepSeek 模型标识")
			if !strings.HasPrefix(reviewer, "deepseek/") {
				return errors.New("模型标识无效")
			}
		}
		args = append(args, "--reviewer", reviewer)
		if confirmUI("审核驳回后允许一次整改和复审？") {
			args = append(args, "--rework", "1")
		}
		args = append(args, "--execute", "--")
		count := 0
		for count < 12 {
			goal := askText("任务和验收条件（留空结束）")
			if goal == "" {
				break
			}
			if !validGoal(goal) {
				return errors.New("任务描述无效")
			}
			args = append(args, goal)
			count++
		}
		if count == 0 {
			return uiCancel
		}
		fmt.Println("  共", strconv.Itoa(count), "项，发送 Git 历史、运行脚本并调用模型", reviewer)
	}
	if !confirmUI("确认 " + mode + " · " + dev + " → " + review + "？") {
		return uiCancel
	}
	return uiExec(args...)
}
