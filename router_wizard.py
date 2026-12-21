"""Interactive planning, never dispatch while a user is still editing the plan."""
import curses
import json
import subprocess
import _codex as router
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
    if kind == "integrate":
        options = []
        for path in (fleet.ROOT / "batches").glob("*/state.json"):
            b = ops.read_json(path)
            if b["jobs"] and all(j["phase"] == "passed" for j in b["jobs"]):
                options.append((b["id"] + (" · 演练" if b["offline"] else " · 模型"), b, b["mode"]))
        b = choose(panel, "选择已通过批次", options)
        confirm(panel, "临时合并并验证", [j["sha"][:12] + " " + j["goal"] for j in b["jobs"]],
                "本机临时检出，安装依赖可能联网，执行项目脚本")
        return ["integrate", b["id"], "--execute"]
    if kind == "resume":
        options = []
        for path in (fleet.ROOT / "batches").glob("*/state.json"):
            b = ops.read_json(path)
            todo = [j for j in b["jobs"] if j["phase"] not in ("passed", "rejected")]
            if todo:
                options.append((b["id"] + (" · 演练" if b["offline"] else " · 模型"), b, f"待处理 {len(todo)} 项"))
        b = choose(panel, "选择中断批次", options)
        confirm(panel, "恢复执行", [b["base"][:12], b["reviewer"],
                *[j["phase"] + " " + j["goal"] for j in b["jobs"]]],
                "已完成项跳过，未完成阶段可能再次发送代码并调用模型")
        return ["resume", b["id"], "--execute"]
    names = list(fleet.registry())
    if kind == "status":
        name = nodes(panel, [*names, "全部节点"], "查看状态 · 选择已登记设备")
        return ["status"] if name == "全部节点" else ["status", "--node", name]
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
        ("顺序依赖 · 继承上一项成果", "chain", "前项审核通过才继续，失败后暂停后续任务"),
        ("并行  ·  两台机器交替开发与审核", "parallel", "同时最多两项，任务互不依赖，不自动合并")])
    dev = nodes(panel, names, "2/5 · 第一项开发机")
    audit = nodes(panel, [n for n in names if n != dev], "3/5 · 独立审核机")
    reviewer = "codex"
    panel.note = "逐项继承已验收提交" if mode == "chain" else "同一基准独立检出"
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
    lines = [base, {"chain":"顺序依赖", "parallel":"并行", "serial":"串行"}[mode] + " · " +
             ("离线断言，不调用模型" if offline else "Codex 开发 / " + reviewer + " 审核")]
    if not offline:
        lines.append("依赖：项目 agent-setup 或根目录 uv、常见子目录 npm 锁文件")
    for i, job in enumerate(batch["jobs"], 1):
        lines += [f"{i}  {job['developer']} → {job['auditor']}", "    " + job["goal"]]
    if kind == "rework":
        lines.append("每项允许一次自动整改和复审，将回传审查意见")
    confirm(panel, "5/5 · 执行计划", lines, "仅合成仓库，写入演练目录" if offline else
            "传送 HEAD 可达历史、执行项目脚本并调用模型，可能外发代码")
    args = ["rehearse" if offline else "dispatch", "--mode", mode, "--nodes", dev, audit]
    if not offline:
        if kind == "rework":
            args += ["--rework", "1"]
        args += ["--base", revision, "--reviewer", reviewer, "--execute", "--", *labels]
    return args


def invoke(panel, kind):
    try:
        args = build(panel, kind)
    except Cancelled:
        panel.note = "已取消，未派发"
        return
    panel.launch("集群向导", [sys.executable, str(fleet.SOURCE / "router_cluster.py"), *args])


def local_wizard(panel, kind):
    launcher = ["bash", str(fleet.SOURCE / "codex.sh")]
    try:
        if kind == "project":
            result = subprocess.run([*launcher, "project"], text=True, capture_output=True)
            ops.require(result.returncode == 0, result.stderr.strip()[:120])
            lines = result.stdout.splitlines()
            confirm(panel, "新建 scripts/verify", lines[:-1], "仅创建文件，未安装依赖或运行项目代码")
            return panel.launch("项目接入", [*launcher, "project", "--apply", lines[-1].split()[-1]])
        import difflib
        options = []
        for name in router.preset_files():
            try:
                old, new, token = router.preset_change(name, kind == "restore")
            except router.RouterError:
                continue
            if old is not None and old != new:
                options.append((name, (name, old, new, token), "保留未选文件，旧版本会备份"))
        name, old, new, token = choose(panel, "选择文件", options)
        if name == "config.toml":
            left, right = (router.tomllib.loads(v.decode()) for v in (old, new))
            changes = [key for key in router.PRESET_CONFIG_KEYS
                       if router._dotted_value(left, key) != router._dotted_value(right, key)]
            lines = ["变更受管字段（隐藏值）", *changes, "文件格式或旧受管段也可能变化"]
        else:
            lines = list(difflib.unified_diff(old.decode().splitlines(), new.decode().splitlines(),
                                              fromfile="当前本机", tofile="目标版本", n=1))
        confirm(panel, ("恢复 " if kind == "restore" else "采用仓库版本 ") + name,
                lines or ["换行符差异"], "替换所选文件，保留其他本机配置")
        panel.launch("配置管理", [*launcher, "config", kind, name, token])
    except Cancelled:
        panel.note = "已取消，未写入"
    except router.RouterError:
        panel.note = "配置不可用，请先检查差异"


def deck_wizard(panel, create):
    from router_tui import account_options
    cli = ["bash", str(fleet.SOURCE / "codex.sh"), "deck"]
    try:
        if not create:
            result = subprocess.run([*cli, "list", "--json"], capture_output=True, text=True)
            ops.require(result.returncode == 0, "无法读取会话，请到「环境」检查会话工具")
            rows = json.loads(result.stdout)
            options = []
            for row in rows:
                account = "#" + row["account"] if row["account"] else "自动路由"
                options.append((row["status"] + " · " + row["title"], row["id"],
                                account + " · " + row["id"] + " · Ctrl+Q 脱离并保留会话"))
            ops.require(options, "尚无持久会话，请先新建")
            ident = choose(panel, "接回本机会话", options)
            return panel.launch("接回持久会话", [*cli, "attach", ident])

        cfg = router.load_config()
        accounts = [("自动路由", None, "启动时按默认账号和轮换规则选择")]
        accounts.extend(row for row, account in zip(account_options(cfg, panel.account), cfg["accounts"])
                        if not account.get("paused") and (Path(account["home"]) / "auth.json").is_file())
        if panel.account is not None:
            accounts.sort(key=lambda x: x[1] != panel.account)
        ident = choose(panel, "1/3 · 本次使用的账号", accounts)
        tree = choose(panel, "2/3 · 选择工作目录", [
            ("当前目录 · " + Path.cwd().name, False, "共享当前文件，请避免多会话同时修改"),
            ("独立 Git 工作区", True, "从提交新建分支，可能执行仓库定义的初始化脚本")])
        args = [*cli, "new", "--attach"]
        if ident is not None:
            args.extend(["--account", str(ident)])
        lines = [Path.cwd().name, "账号 #" + str(ident) if ident else "自动路由"]
        if tree:
            name = ask(panel, "工作区短名 · 英文、数字、短横线或下划线")
            ops.require(name, "需要工作区名称")
            lines.extend(["新建分支和工作区 · " + name, "不含未提交内容，可能执行仓库初始化脚本"])
            args.extend(["--worktree", name])
        title = ask(panel, "会话名 · 1 到 80 字，保存在本机，请勿填写凭据")
        ops.require(title, "需要会话名")
        confirm(panel, "3/3 · 新建持久会话", [*lines, title, "Ctrl+Q 脱离，稍后可从工作台接回"],
                "启动 Codex，模型请求可发送上下文；本机保留终端会话")
        panel.launch("持久会话", [*args, "--", title])
    except Cancelled:
        panel.note = "已取消，未启动"
    except router.RouterError:
        panel.note = "无法读取本地账号配置"
