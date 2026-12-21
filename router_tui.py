"""Keyboard-operated frontend. All actions go through the same CLI as shell users."""
import curses
from concurrent.futures import ThreadPoolExecutor
import os
from pathlib import Path
import subprocess
import sys
import unicodedata

import _codex as router
from router_ops import Problem, project, state

LAUNCHER = Path(__file__).resolve().with_name("codex.sh")
MODEL = "会向当前模型提供方发送上下文"
WRITE = "将写入本地状态"
SCRIPT = "会以本机用户权限执行仓库脚本"
# Templates contain only static words. Dynamic user input is passed as one argv element.
PAGES = {
    "工作台": [
        ("打开 Codex", "@codex", MODEL),
        ("本机任务向导", "local wizard", "创建单项或批量任务，可选择账号和后台队列"),
        ("新建持久会话", "@deck-new", "Agent Deck · 选择账号和目录，可新建独立 Git 工作区"),
        ("查看 / 接回持久会话", "@deck-attach", "仅显示本机 Router 创建的会话，Ctrl+Q 脱离"),
        ("新建任务", "tasks add", WRITE),
        ("选择任务", "@select", ""),
        ("查看任务进度", "tasks show ID", ""),
        ("预览执行计划", "run ID", ""),
        ("开始隔离执行", "run ID --execute", MODEL + "，" + SCRIPT),
        ("继续上次任务", "retry ID --execute", MODEL + "，" + SCRIPT),
        ("本地运行概览", "dashboard", ""),
        ("工程统计", "metrics", ""),
    ],
    "任务": [
        ("所有未完成任务", "tasks", ""),
        ("加入本机后台队列", "local enqueue ID --execute", MODEL + "，" + SCRIPT),
        ("编辑任务", "tasks update ID", WRITE),
        ("查看检查点", "resume-task ID", ""),
        ("从描述开启新会话", "resume-task ID --run", MODEL),
        ("暂停", "tasks pause ID", WRITE),
        ("接管中断后的改动", "tasks checkpoint ID", "仅在核对任务目录的改动后确认"),
        ("取消任务", "tasks cancel ID", "终止任务，保留工作区"),
        ("标记完成", "tasks done ID", "清除任务描述，保留工作区"),
        ("创建工作区", "worktree create ID", "创建独立 Git 分支和目录"),
        ("工作区详情", "worktree inspect ID", ""),
        ("列出工作区", "worktree list", ""),
        ("清理工作区", "worktree cleanup ID --confirm", "仅删除已结束任务的干净工作区"),
    ],
    "质量": [
        ("项目接入向导", "@project", "识别工程并预览验证脚本，不覆盖已有文件"),
        ("隔离工程验收", "acceptance full", "临时检出并执行项目脚本"),
        ("当前提交验收记录", "acceptance status", ""),
        ("快速验证", "verify quick", SCRIPT),
        ("完整验证", "verify full", SCRIPT),
        ("只读审查", "review", MODEL),
        ("结构化审查", "review --structured", MODEL),
        ("快速门禁", "gate", SCRIPT),
        ("发布前门禁", "gate --release", SCRIPT + "，不发布"),
        ("任务发布前门禁", "gate --task ID --release", SCRIPT + "，不发布"),
        ("工程统计", "metrics", ""),
    ],
    "环境": [
        ("会话工具检查", "deck doctor", ""),
        ("安装会话工具", "deck install --apply", "通过 Homebrew 安装 Agent Deck 和缺少的 tmux"),
        ("更新 Agent Deck", "deck upgrade --apply", "从 Homebrew 更新本机版本，建议先结束活跃会话"),
        ("当前账号诊断", "doctor", ""),
        ("全部账号诊断", "doctor --all", ""),
        ("检查 Runner 和目录", "runners", "连接已配置的 HAPI Hub"),
        ("保存 Runner 基线", "runners --save-baseline", "确认全部预期设备已上线，保存本机摘要"),
        ("MCP 与模型供应商清单", "context inventory", ""),
        ("权限诊断", "security doctor", ""),
        ("项目指令预算", "context doctor", ""),
        ("Hooks 列表", "hooks list", ""),
        ("Hooks 静态检测", "hooks test", ""),
        ("Hooks 诊断", "hooks doctor", ""),
        ("补齐 Hooks", "hooks sync", "请先审核共享脚本。将为缺少配置的账号建立链接"),
        ("账号与用量", "status", "查询账号和在线额度，输出可能含个人信息"),
        ("本机与仓库配置差异", "config preview", ""),
        ("选择采用的仓库预设", "@adopt", "仅应用所选文件，原文件备份"),
        ("恢复上一个本机版本", "@restore", "核验备份和当前内容后恢复"),
        ("配置状态", "config status", ""),
    ],
    "集群": [
        ("查看已登记机器状态", "@status", "选择一台或全部机器，只连接所选节点"),
        ("常驻队列 · 新建任务", "fleet wizard", "提交后由调度 mini 接管"),
        ("常驻队列 · 双机演练", "fleet rehearse", "仅发送合成项目，不调用模型"),
        ("Go 调度看板", "console", ""),
        ("新增执行节点", "@enroll", "安装 SSH 受限入口并同步工具"),
        ("同步依赖向导", "@sync", "检查版本与目标，确认后才更新"),
        ("双机离线演练", "@rehearse", "使用临时仓库，不调用模型"),
        ("新建多机任务", "@dispatch", "选择模式、执行节点和验收任务"),
        ("查看批次进度", "cluster history", ""),
        ("批次联合验证", "@integrate", "临时合并所有通过的候选并执行完整测试"),
        ("恢复中断批次", "@resume", "跳过已通过项，未完成阶段可能重新调用模型"),
        ("新建多机任务 · 允许一次整改", "@rework", "驳回后最多一次整改与独立复审"),
        ("导入已审核候选", "@receive", "仅创建本地候选分支"),
    ],
    "账号": [
        ("账号列表与管理", "@accounts", "查看默认账号、路由状态和本地授权文件，回车管理"),
        ("实时可用性与额度", "@live", "主动查询全部账号的主次窗口，不自动切号"),
        ("本次使用的账号", "@pick", "仅作用于本面板，快捷键 A"),
        ("恢复自动路由", "@auto", "清除本面板的临时选择"),
        ("设为默认账号", "@default", "选择账号并确认切换"),
        ("暂停 / 恢复路由", "@toggle", "不注销账号，不影响已经在运行的会话"),
        ("添加账号", "@add", "通过 Codex 设备授权登录"),
        ("重新登录", "@retry", "选择需要重新授权的账号"),
        ("修改别名", "@rename", "本地登记名称"),
        ("移除登记", "@remove", "需要二次确认，原账号数据保留"),
    ],
    "Skills": [
        ("共享 Skills 目录", "@catalog", "选择后可停用或恢复，影响所有已链接账号"),
        ("搜索 Skills", "@search", "按目录名筛选"),
        ("已停用 · 恢复", "@disabled", "从停用目录恢复"),
        ("失效链接与缺失入口", "@broken", "指定同名新目录修复失效链接"),
        ("批量修复失效链接", "@repairall", "选定可信来源，预览同名匹配项后再确认"),
        ("仓库可安装 Skills", "@bundled", "只链接本仓库自带的 Skill"),
        ("来源版本和健康状态", "skills sources", ""),
        ("检查各账号共享情况", "skills check", ""),
        ("补齐缺失的 Skills 链接", "skills link", "只补缺失链接，保留已有目录和其他链接"),
        ("同步全部共享配置", "account sync-shared", "保留独立 AGENTS.md，其他冲突项会备份，已有链接可能被替换"),
    ],
}


def width(ch):
    if unicodedata.combining(ch):
        return 0
    return 2 if unicodedata.east_asian_width(ch) in "WF" else 1


def clip(text, limit):
    result = []
    for ch in str(text):
        if not ch.isprintable():
            ch = " "
        limit -= width(ch)
        if limit < 0:
            break
        result.append(ch)
    return "".join(result)


def argv(template, account=None, task_id=None, label=None, accept=None):
    words = template.split()
    if "ID" in words:
        if not task_id or not task_id.isascii() or not task_id.isdecimal():
            raise ValueError("请选择任务")
        words[words.index("ID")] = task_id
    if label is not None:
        if accept:
            words += ["--accept=" + accept]
        words += ["--", label]
    use_account = words[0] in ("run", "retry", "review", "status", "resume-task", "@codex") or words == ["doctor"]
    prefix = ["-a", str(account)] if account and use_account else []
    return ["bash", str(LAUNCHER), *prefix, *([] if template == "@codex" else words)]


def availability(details, error):
    """Summarize both quota windows without printing identity or raw server errors."""
    if error:
        if "重新登录" in error:
            return "需重新登录", "认证失效"
        if "API key" in error:
            return "API Key", "不提供订阅额度"
        return "查询失败", "网络或服务异常，未更改路由"
    limits = (details or {}).get("limits") or {}
    buckets = limits.get("rateLimitsByLimitId") or {}
    bucket = buckets.get("codex") or limits.get("rateLimits") or {}
    summaries = []
    resets = []
    exhausted = False
    for label, field in (("主", "primary"), ("次", "secondary")):
        win = bucket.get(field) or {}
        used = win.get("usedPercent")
        if isinstance(used, (int, float)):
            remaining = max(0, min(100, 100 - used))
            summaries.append(f"{label}余{remaining:g}%")
            exhausted |= remaining == 0
            duration = win.get("windowDurationMins")
            unit = {300: "5小时", 10080: "7天"}.get(duration, label + "窗口")
            resets.append(unit + "重置 " + router.format_reset_time(win.get("resetsAt")))
    if not summaries:
        return "额度未知", "服务端未提供通用额度"
    return ("已耗尽 " if exhausted else "") + " ".join(summaries), " · ".join(resets)


def account_options(cfg, selected, live=None):
    default = router.default_account_id(cfg)
    rows = []
    for a in cfg["accounts"]:
        ident = a["id"]
        home = Path(a["home"])
        local = "缺目录" if not home.is_dir() else ("有授权文件" if (home / "auth.json").is_file() else "缺授权文件")
        status, hint = (live or {}).get(ident, (local, "本地检查，未查询实时额度"))
        flags = ["暂停" if a.get("paused") else "启用"]
        if ident == default:
            flags.append("默认")
        if ident == selected:
            flags.append("本次")
        label = f"#{ident} {'/'.join(flags)}  {status}  {a['name']}"
        rows.append((label, ident, hint))
    return rows


def admin(panel, action):
    import router_diagnostics as diag
    from router_wizard import Cancelled, choose

    def select(title, options):
        return choose(panel, title, options)

    def confirm(text):
        if panel.ask("(y/N) " + text) not in ("y", "Y"):
            raise Cancelled()

    def invoke(title, command, warning):
        confirm(warning)
        return panel.launch(title, ["bash", str(LAUNCHER), *command])

    try:
        if action == "@repairall":
            root = panel.ask("选择可信的 Skills 父目录，仅匹配同名子目录")
            if not root:
                raise Cancelled()
            names = diag.repair_plan(root)
            if not names:
                panel.note = "没有同名且带 SKILL.md 的可修复目录"
                return
            digest = diag.repair_digest(root, names)
            options = [(name, False, "仅预览 · 选择最后一行继续") for name in names]
            options.append((f"继续修复 {len(names)} 项", True, "会影响所有已链接账号"))
            if not select("修复预览 · ↑ 跳至末行", options):
                raise Cancelled()
            return invoke("批量修复", ["skills", "repair-all", root, "--apply", "--digest", digest, "--expected", *names],
                          f"确认已审核来源并修复 {len(names)} 项？")
        if action in ("@catalog", "@search", "@broken", "@disabled", "@bundled"):
            query = panel.ask("搜索共享 Skill · 输入目录名的一部分，留空列出全部") if action == "@search" else ""
            if query is None:
                raise Cancelled()
            skills = []
            for name, kind, status, linked in diag.catalog_rows():
                if query.casefold() not in name.casefold():
                    continue
                if action == "@broken" and status not in ("失效链接", "缺少入口"):
                    continue
                if action == "@bundled" and kind != "bundled":
                    continue
                if action == "@disabled" and kind != "disabled":
                    continue
                hint = "符号链接" if linked else "本地目录"
                skills.append((f"{status}  {name}", (name, kind, status), hint + " · 仅管理当前共享目录"))
            name, kind, status = select(f"Skills · {len(skills)} 项", skills)
            if status == "失效链接" and kind == "active":
                path = panel.ask(f"指定含 SKILL.md 的新目录 · {name}")
                if not path:
                    raise Cancelled()
                return invoke("修复链接", ["skills", "repair", name, path],
                              f"备份失效链接并替换 · {name}")
            if status in ("失效链接", "缺少入口"):
                panel.note = "无法加载此项，请检查源目录。未作修改"
                return
            op, title = {"active": ("disable", "停用"), "disabled": ("enable", "恢复"),
                         "bundled": ("install", "安装仓库内的")}[kind]
            return invoke(title + " Skill", ["skills", op, name], f"对所有已链接账号{title} {name}？")

        cfg = router.load_config()
        if action == "@add":
            return invoke("添加账号", ["account", "add"], "打开设备登录，完成后登记账号")
        if action == "@auto":
            panel.account = None
            panel.note = "本面板已恢复自动路由"
            return
        live = {}
        if action == "@live":
            confirm("连接账号服务查询全部额度，不更改路由")
            panel.note = "正在查询实时额度…"
            panel.draw([("并行查询账号授权与额度", "@wait", "")], 0, "可用性")
            with ThreadPoolExecutor(max_workers=4) as pool:
                for ident, details, error in pool.map(router.account_status, cfg["accounts"]):
                    live[ident] = availability(details, error)
            panel.note = "主 / 次窗口分别显示剩余额度 · 选中查看重置时间"
        options = account_options(cfg, panel.account, live)
        if action == "@pick":
            options = [("自动路由", None, "仅清除本面板的临时选择")] + [
                row for row, a in zip(options, cfg["accounts"]) if not a.get("paused")]
        ident = select("账号 · 选择一项" if not live else "账号 · 实时可用性", options)
        if ident is None:
            panel.account = None
            panel.note = "本面板已恢复自动路由"
            return
        a = next(account for account in cfg["accounts"] if account["id"] == ident)
        if action in ("@accounts", "@live"):
            choices = [
                ("查询此账号额度", "@quota", "联网查询，仅显示额度和重置时间"),
                ("恢复路由" if a.get("paused") else "暂停路由", "@toggle", "只影响新 Router 选择，不注销账号"),
                ("重命名", "@rename", "修改本机别名"),
                ("重新登录", "@retry", "需要完成设备授权"),
                ("移除登记", "@remove", "保留原账号的认证文件和聊天记录"),
            ]
            if not a.get("paused"):
                choices[:0] = [("本次使用", "@pick", "只作用于本面板"),
                               ("设为默认账号", "@default", "同步切换本机默认认证与会话链接")]
            action = select(f"账号 #{ident} · {a['name']}", choices)
        if action == "@pick":
            panel.account = ident
            panel.note = f"本面板使用账号 #{ident}"
            return
        if action == "@quota":
            confirm(f"查询账号 #{ident} 的在线额度")
            _, details, error = router.account_status(a)
            summary, hint = availability(details, error)
            select(f"账号 #{ident}", [(summary, None, hint)])
            return
        if action == "@toggle":
            action = "@enable" if a.get("paused") else "@pause"
        title, warning = {
            "@default": ("切换默认", "修改本机默认认证和会话链接"),
            "@enable": ("恢复路由", "重新参与 Router 路由"),
            "@pause": ("暂停路由", "停止参与 Router 路由，不注销或中断会话"),
            "@retry": ("重新登录", "重新授权并更新登录凭据"),
            "@rename": ("重命名", "修改本地别名"),
            "@remove": ("移除登记", "移除登记与对应默认链接，保留原账号目录"),
        }[action]
        command = ["account", action[1:], str(ident)]
        if action == "@rename":
            name = panel.ask("新的账号别名")
            if not name:
                raise Cancelled()
            command.append(name)
        if action == "@remove" and panel.ask(f"输入编号 {ident} 确认移除该账号的登记") != str(ident):
            raise Cancelled()
        code = invoke(title, command, f"#{ident} {warning}")
        if code == 0 and action in ("@pause", "@remove") and panel.account == ident:
            panel.account = None
    except Cancelled:
        panel.note = "已返回，未修改"
    except router.RouterError:
        panel.note = "无法读取路由配置，请先运行诊断"


class Panel:
    def __init__(self, screen, account):
        self.w = screen
        self.account = account
        self.selected = None
        self.page = self.row = 0
        self.note = "就绪 · 本地菜单，不会自动连接模型"
        self.color = False
        if curses.has_colors():
            try:
                curses.start_color()
                curses.use_default_colors()
                for index, fg, bg in [(1, curses.COLOR_CYAN, -1), (2, curses.COLOR_BLACK, curses.COLOR_CYAN),
                                      (3, curses.COLOR_YELLOW, -1)]:
                    curses.init_pair(index, fg, bg)
                self.color = True
            except curses.error:
                pass
        try:
            curses.curs_set(0)
        except curses.error:
            pass
        self.w.keypad(True)

    def put(self, y, x, text, style=0):
        h, w = self.w.getmaxyx()
        if 0 <= y < h and 0 <= x < w - 1:
            attr = curses.color_pair(style) if self.color else (curses.A_REVERSE if style == 2 else 0)
            try:
                self.w.addstr(y, x, clip(text, w - x - 1), attr | (curses.A_BOLD if style else 0))
            except curses.error:
                pass

    def draw(self, items, index, title=None):
        self.w.erase()
        h, w = self.w.getmaxyx()
        if w < 44 or h < 14:
            self.put(0, 0, "请扩大终端至 44×14 · Q 退出", 3)
            self.w.refresh()
            return False
        self.put(0, 2, "CODEX  /  ROUTER", 1)
        self.put(0, 22, "账号 " + (str(self.account) if self.account else "自动") + "   任务 " +
                 ("#" + self.selected if self.selected else "未选"))
        self.put(1, 2, "项目  " + Path.cwd().name)
        if title:
            self.put(3, 2, title, 1)
        else:
            x = 2
            for i, page in enumerate(PAGES):
                if w < 62 and abs(i - self.page) > 1:
                    continue
                label = f" {i+1} {page} " if w >= 78 else f"{i+1}{page}"
                self.put(3, x, label, 2 if i == self.page else 0)
                x += sum(map(width, label)) + 1
        height = h - 10
        start = max(0, min(index - height // 2, len(items) - height))
        for y, (label, command, _) in enumerate(items[start:start+height], 5):
            active = y - 5 + start == index
            self.put(y, 2, (" › " if active else "   ") + label, 2 if active else 0)
            if w >= 70 and not title and not command.startswith("@"):
                self.put(y, 30, "codex.sh " + command, 1 if active else 0)
        if items:
            _, command, risk = items[index]
            self.put(h-5, 2, risk or ("本地选择" if command.startswith("@") else "codex.sh " + command), 3 if risk else 1)
        self.put(h-4, 2, self.note)
        self.put(h-2, 2, "↑↓ 选择   ←→ 分组   Enter 打开   Q 返回" if w < 77 else
                 "↑↓ 选择   ←→ 分组   Enter 打开   P 项目   A 账号   T 任务   ? 帮助   Q 返回", 1)
        self.w.refresh()
        return True

    def ask(self, text, value=""):
        while True:
            h, w = self.w.getmaxyx()
            for y in range(max(0, h-5), h):
                self.w.move(y, 0)
                self.w.clrtoeol()
            self.put(h-5, 2, text, 3)
            tail = "".join(reversed(clip(value[::-1], w - 8)))
            self.put(h-4, 2, "> " + tail + "▏", 1)
            self.put(h-2, 2, "Enter 确认   Esc 取消   Ctrl+U 清空")
            self.w.refresh()
            k = self.w.get_wch()
            if k == "\x1b":
                return None
            if k in ("\r", "\n", curses.KEY_ENTER):
                return value.strip()
            if k in (curses.KEY_BACKSPACE, "\x7f", "\b"):
                value = value[:-1]
            elif k == "\x15":
                value = ""
            elif isinstance(k, str) and k.isprintable() and len(value) < 500:
                value += k

    def select(self, include_finished=False):
        data = state(project()[1])["tasks"]
        items = [(f"#{n}  {item.get('phase', 'created')}  {item.get('label', '')}", n, "")
                 for n, item in reversed(list(data.items())) if include_finished or not item["done"]]
        if not items:
            self.note = "没有可选任务，请先新建任务"
            return False
        i = next((j for j, entry in enumerate(items) if entry[1] == self.selected), 0)
        while True:
            visible = self.draw(items, i, "选择任务 · Esc 返回")
            k = self.w.get_wch()
            if k in ("q", "\x1b"):
                return False
            if not visible:
                continue
            if k in ("\r", "\n", curses.KEY_ENTER):
                self.selected = items[i][1]
                self.note = items[i][0]
                return True
            i = navigate(k, i, len(items))

    def invoke(self, entry):
        title, template, risk = entry
        if template in ("@deck-new", "@deck-attach"):
            from router_wizard import deck_wizard
            return deck_wizard(self, template == "@deck-new")
        if template in ("@project", "@adopt", "@restore"):
            from router_wizard import local_wizard
            return local_wizard(self, template[1:])
        if template in ("@status", "@integrate", "@resume", "@rework", "@enroll", "@sync", "@dispatch", "@receive", "@rehearse"):
            from router_wizard import invoke
            return invoke(self, template[1:])
        if template.startswith("@") and template not in ("@select", "@codex"):
            return admin(self, template)
        if template == "@select":
            self.select()
            return
        if "ID" in template.split() and not self.select(template.startswith("worktree")):
            return
        label = accept = None
        if template in ("tasks add", "tasks update ID"):
            label = self.ask("简短任务描述，不要填写凭据")
            if not label:
                return
            accept = self.ask("验收条件（可留空）")
            if accept is None:
                return
        if risk:
            suffix = " #" + self.selected if "ID" in template.split() else ""
            if self.ask(f"(y/N) {title}{suffix} · {risk}") not in ("y", "Y"):
                self.note = "已取消"
                return
        cmd = argv(template, self.account, self.selected, label, accept)
        self.launch(title, cmd, template)

    def launch(self, title, cmd, template=""):
        curses.def_prog_mode()
        curses.endwin()
        try:
            print("\n" + title, flush=True)
            try:
                code = subprocess.run(cmd).returncode
            except KeyboardInterrupt:
                code = 130
            self.note = f"{title} · " + ("已完成" if code == 0 else f"退出码 {code}")
            if not code and template == "tasks add":
                self.selected = next(reversed(state(project()[1])["tasks"]))
            input("\n" + self.note + "  ·  按回车返回面板 ")
            return code
        finally:
            curses.reset_prog_mode()
            self.w.clear()

    def run(self):
        while True:
            items = list(PAGES.values())[self.page]
            visible = self.draw(items, self.row)
            k = self.w.get_wch()
            if k in ("q", "Q", "\x1b"):
                return 0
            if not visible:
                continue
            try:
                if k in ("1", "2", "3", "4", "5", "6", "7"):
                    self.page, self.row = int(k) - 1, 0
                elif k in (curses.KEY_LEFT, "h", curses.KEY_RIGHT, "l", "\t"):
                    self.page = (self.page + (-1 if k in (curses.KEY_LEFT, "h") else 1)) % len(PAGES)
                    self.row = 0
                elif k in ("\r", "\n", curses.KEY_ENTER):
                    self.invoke(items[self.row])
                elif k in ("p", "P"):
                    path = self.ask("切换项目目录，支持 ~ 和相对路径")
                    if path:
                        os.chdir(Path(path).expanduser())
                        self.note, self.selected = "已切换目录", None
                elif k in ("a", "A"):
                    admin(self, "@pick")
                elif k in ("t", "T"):
                    self.select()
                elif k == "?":
                    self.note = "1–7 分组 · P 切换项目 · A 临时账号 · T 任务 · J/K 上下移动"
                else:
                    self.row = navigate(k, self.row, len(items))
            except Problem as exc:
                self.note = str(exc)
            except (OSError, KeyError, ValueError, EOFError):
                self.note = "请检查目录、任务状态或终端输入"


def navigate(k, index, count):
    if k in (curses.KEY_UP, "k"):
        return (index - 1) % count
    if k in (curses.KEY_DOWN, "j"):
        return (index + 1) % count
    return index


def main(account=None, cluster=False):
    if not sys.stdin.isatty() or not sys.stdout.isatty() or os.environ.get("TERM") in ("", "dumb", None):
        raise Problem("TUI 需要交互式终端，可使用 codex.sh --help 查看命令")
    try:
        def start(screen):
            panel = Panel(screen, account)
            initial = os.getenv("CODEX_ROUTER_PAGE","")
            if initial in ("1","2","3","4","5","6","7"):
                panel.page = int(initial)-1
            if initial == "8":
                from router_wizard import invoke
                panel.page = 4
                invoke(panel, "status")
                return 0
            if cluster:
                panel.page = 4
            return panel.run()
        return curses.wrapper(start)
    except curses.error:
        raise Problem("当前终端不支持 curses，请使用普通 CLI") from None
