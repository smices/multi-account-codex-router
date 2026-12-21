"""Interactive planning, never dispatch while a user is still editing the plan."""
import curses
import sys
from pathlib import Path

import router_cluster as fleet
import router_ops as ops


class Cancelled(Exception):
    pass


def choose(panel, title, options):
    index = 0
    ops.require(options, "没有可选项")
    while True:
        rows = [(label, "@choose", hint) for label, _, hint in options]
        ready = panel.draw(rows, index, title + "  ·  Esc 取消")
        key = panel.w.get_wch()
        if key in ("q", "\x1b"):
            raise Cancelled()
        if not ready:
            continue
        if key in ("\n", "\r", curses.KEY_ENTER):
            return options[index][1]
        if key in (curses.KEY_UP, "k"):
            index = (index - 1) % len(rows)
        elif key in (curses.KEY_DOWN, "j"):
            index = (index + 1) % len(rows)


def ask(panel, title):
    answer = panel.ask(title)
    if answer is None:
        raise Cancelled()
    return answer


def confirm(panel, title, lines, hint):
    rows = [(line, "@confirm", hint) for line in lines]
    rows.append(("确认执行", "@confirm", hint))
    i = 0
    while True:
        visible = panel.draw(rows, i, title + " · 逐项核对，Esc 取消")
        key = panel.w.get_wch()
        if key in ("q", "\x1b"):
            raise Cancelled()
        if not visible:
            continue
        if key in ("j", curses.KEY_DOWN, "\r", "\n", curses.KEY_ENTER):
            if i == len(rows)-1 and key in ("\r", "\n", curses.KEY_ENTER):
                if ask(panel, "输入 y 确认，其他输入取消") not in ("Y", "y"):
                    raise Cancelled()
                return
            i = min(len(rows)-1, i+1)
        elif key in ("k", curses.KEY_UP):
            i = max(0, i-1)


def nodes(panel, names, title):
    return choose(panel, title, [(name, name, "使用目标机本地默认账号") for name in names])


def build(panel, kind):
    if kind == "enroll":
        name = ask(panel, "1/3 · 节点别名（英文、数字、短横线）")
        target = ask(panel, "2/3 · SSH 目标（登录名@主机，不要输入密码）")
        confirm(panel, "3/3 · 添加受信任的 Mac", [name, "要求 HAPI 工作区、Homebrew Python 3.11+ 和 Git",
                "登记专用公钥，安装 Router 并对齐工具"], "需核对 SSH 指纹，使用目标机的本地凭据")
        return ["enroll", name, target, "--apply"]
    names = list(fleet.registry())
    if kind == "sync":
        name = nodes(panel, ["全部节点", *names], "1/2 · 选择需要对齐的设备")
        targets = names if name == "全部节点" else [name]
        panel.note = "正在读取本机工具版本…"
        versions = fleet.baseline()
        confirm(panel, "2/2 · 同步预览", ["目标  " + " / ".join(targets),
                "Router  " + fleet.checksum(fleet.release())[:10],
                *[f"{k}  {v}" for k, v in versions.items()]],
                "只更新节点专用目录，不覆盖用户配置或复制凭据")
        return ["sync", "--apply", *([] if name == "全部节点" else ["--node", name])]
    if kind == "receive":
        choices = []
        for file in sorted((fleet.ROOT / "batches").glob("*/state.json"), key=lambda p: p.stat().st_mtime, reverse=True):
            batch = ops.read_json(file)
            if not batch["offline"]:
                for job in batch["jobs"]:
                    if job["phase"] == "passed":
                        choices.append((job["sha"][:10] + " " + job["goal"],
                                        [batch["id"], job["job"]], "仅导入新分支，不切换工作区"))
        ids = choose(panel, "1/2 · 选择审核通过的候选提交", choices)
        confirm(panel, "2/2 · 导入", [Path.cwd().name, *ids], "原分支不变，不推送")
        return ["receive", *ids]
    offline = kind == "rehearse"
    ops.require(len(names) >= 2, "请先登记两台节点")
    mode = choose(panel, "1/5 · 选择调度方式", [
        ("串行  ·  固定开发机和审核机", "serial", "依次执行独立任务，全部从同一基准出发"),
        ("并行  ·  两台机器交替开发与审核", "parallel", "同时最多两项，任务互不依赖，不自动合并")])
    dev = nodes(panel, names, "2/5 · 第一项开发机")
    audit = nodes(panel, [n for n in names if n != dev], "3/5 · 独立审核机")
    reviewer = "codex"
    panel.note = "基准一致，每项任务独立检出，不会自动合并"
    if offline:
        labels = ["离线演练 A", "离线演练 B"]
        base = "临时仓库，不读取项目内容"
    else:
        engine = choose(panel, "4/5 · 审核模型", [
            ("Codex · 审核机默认账号", "codex", "独立进程，只读审查"),
            ("DeepSeek · 经 OpenCode", "deepseek", "需要在审核机预先授权，缺少授权将停止")])
        if engine == "deepseek":
            reviewer = "deepseek/" + ask(panel, "输入 DeepSeek 模型 ID（不含供应商前缀或密钥）")
        root, _ = ops.project()
        revision = ops.git("rev-parse", "HEAD")
        base = root.name + "  " + revision[:10]
        panel.draw([("每次输入一个任务，留空结束", "@input", "后续会显示完整分配计划")],
                   0, "4/5 · 填写任务")
        labels = []
        while len(labels) < 12:
            label = ask(panel, f"任务 {len(labels)+1} · 需求与验收条件（留空结束）")
            if not label:
                break
            labels.append(label)
        ops.require(labels, "没有填写任务")
    batch = fleet.plan(labels, [dev, audit], mode, reviewer, offline)
    lines = [base, ("串行" if mode == "serial" else "并行") + " · " +
             ("离线断言，不调用模型" if offline else "Codex 开发 / " + reviewer + " 审核")]
    if not offline:
        lines.append("依赖：项目 agent-setup 或根目录 uv/npm 锁文件")
    for i, job in enumerate(batch["jobs"], 1):
        lines += [f"{i}  {job['developer']} → {job['auditor']}", "    " + job["goal"]]
    confirm(panel, "5/5 · 执行计划", lines, "仅合成仓库，写入演练目录" if offline else
            "传送 HEAD 可达历史、执行项目脚本并调用模型，可能外发代码")
    args = ["rehearse" if offline else "dispatch", "--mode", mode, "--nodes", dev, audit]
    if not offline:
        args += ["--base", revision, "--reviewer", reviewer, "--execute", "--", *labels]
    return args


def invoke(panel, kind):
    try:
        args = build(panel, kind)
    except Cancelled:
        panel.note = "已取消，未派发"
        return
    panel.launch("集群向导", [sys.executable, str(fleet.SOURCE / "router_cluster.py"), *args])
