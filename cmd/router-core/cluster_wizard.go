package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

func clusterWizard() error {
	items := []option{
		{"查看已登记机器状态", "@machines", "选择一台或全部设备，无需手输 SSH"}, {"常驻队列 · 新建任务", "fleet wizard", "提交后由常开设备接管"}, {"常驻队列 · 双机演练", "fleet rehearse", "只发送示例仓库，不调用模型"}, {"查看多机队列", "fleet status", "查看所有节点和队列"},
		{"新建多机任务", "@dispatch", "串行、并行或接力，可选一次整改"}, {"双机离线演练", "@rehearse", "使用示例项目"},
		{"查看批次进度", "cluster history", "保存在本机的批次"}, {"恢复中断批次", "@resume", "跳过已完成阶段"}, {"批次联合验证", "@integrate", "临时合并并验证"}, {"导入已审核候选", "@receive", "仅创建候选分支"}, {"同步节点版本", "@sync", "选择已登记的目标设备"}, {"新增执行节点", "@enroll", "仅新增时输入 SSH 目标"}, {"安装双机调度服务", "@pair", "登记受限密钥和启动服务"},
	}
	key, err := pickUI("多机向导", items)
	if err != nil {
		return err
	}
	switch key {
	case "@machines":
		return machineSelector()
	case "fleet rehearse":
		if !confirmUI("只发送示例仓库进行双机演练？") {
			return uiCancel
		}
	case "fleet wizard", "fleet status", "cluster history":
	default:
		return multiWizard(key)
	}
	return uiExec(strings.Fields(key)...)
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
