"""Keyboard-operated frontend. All actions go through the same CLI as shell users."""
import curses
import os
from pathlib import Path
import subprocess
import sys
import unicodedata

from router_ops import Problem, project, state

LAUNCHER = Path(__file__).resolve().with_name("codex.sh")
MODEL = "会向当前模型提供方发送上下文"
WRITE = "将写入本地状态"
SCRIPT = "会以本机用户权限执行仓库脚本"
# Templates contain only static words. Dynamic user input is passed as one argv element.
PAGES = {
    "工作台": [
        ("打开 Codex", "@codex", MODEL),
        ("新建任务", "tasks add", WRITE),
        ("选择任务", "@select", ""),
        ("查看任务进度", "tasks show ID", ""),
        ("预览执行计划", "run ID", ""),
        ("开始隔离执行", "run ID --execute", MODEL + "，" + SCRIPT),
        ("继续上次任务", "retry ID --execute", MODEL + "，" + SCRIPT),
        ("工程统计", "metrics", ""),
    ],
    "任务": [
        ("所有未完成任务", "tasks", ""),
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
        ("当前账号诊断", "doctor", ""),
        ("全部账号诊断", "doctor --all", ""),
        ("检查 Runner 和目录", "runners", "连接已配置的 HAPI Hub"),
        ("保存 Runner 基线", "runners --save-baseline", "确认全部预期设备已上线，保存本机摘要"),
        ("权限诊断", "security doctor", ""),
        ("项目指令预算", "context doctor", ""),
        ("Hooks 列表", "hooks list", ""),
        ("Hooks 静态检测", "hooks test", ""),
        ("Hooks 诊断", "hooks doctor", ""),
        ("补齐 Hooks", "hooks sync", "请先审核共享脚本。将为缺少配置的账号建立链接"),
        ("账号与用量", "status", "查询账号和在线额度，输出可能含个人信息"),
        ("配置状态", "config status", ""),
    ],
    "集群": [
        ("多机健康检查", "cluster status", "连接已登记的 SSH 节点"),
        ("新增执行节点", "@enroll", "安装 SSH 受限入口并同步工具"),
        ("同步依赖向导", "@sync", "检查版本与目标，确认后才更新"),
        ("双机离线演练", "@rehearse", "使用临时仓库，不调用模型"),
        ("新建多机任务", "@dispatch", "选择模式、执行节点和验收任务"),
        ("查看批次进度", "cluster history", ""),
        ("导入已审核候选", "@receive", "仅创建本地候选分支"),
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
                label = f" {i+1} {page} " if w >= 56 else f"{i+1}{page}"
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
        if template in ("@enroll", "@sync", "@dispatch", "@receive", "@rehearse"):
            from router_wizard import invoke
            return invoke(self, template[1:])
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
                if k in ("1", "2", "3", "4", "5"):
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
                    value = self.ask("仅本面板选择账号编号，留空恢复自动路由")
                    if value is not None:
                        if value and not (value.isascii() and value.isdecimal() and int(value) > 0):
                            self.note = "账号编号无效"
                        else:
                            self.account = int(value) if value else None
                elif k in ("t", "T"):
                    self.select()
                elif k == "?":
                    self.note = "1–5 分组 · P 切换项目 · A 临时账号 · T 任务 · J/K 上下移动"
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
            if cluster:
                panel.page = 4
            return panel.run()
        return curses.wrapper(start)
    except curses.error:
        raise Problem("当前终端不支持 curses，请使用普通 CLI") from None
