"""Single-machine scheduler. Never contacts a peer or uses a remote fallback."""

import argparse
import fcntl
import json
import os
import plistlib
import shutil
import subprocess
import sys
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import _codex as router
import router_cluster as cluster
import router_fleet as fleet
import router_flow as flow
import router_ops as ops
import router_vault as vault
from router_ops import Problem, require

LABEL = "local.codex-router.local-queue"
ROOT = Path(__file__).resolve().parent
IN_PROGRESS = {"starting", *flow.ACTIVE}
PENDING = {"queued", *IN_PROGRESS}


def accounts(live):
    cfg = router.load_config()
    candidates = router.routing_accounts(cfg)
    default = router.routing_default(cfg)

    def check(account):
        ident = account["id"]
        if not live:
            return ident, -1
        _, details, error = router.account_status(account)
        if error and "API key" not in error:
            return ident, 0
        return ident, fleet.remaining(details)

    with ThreadPoolExecutor(max_workers=4) as pool:
        quotas = dict(pool.map(check, candidates))
    order = sorted(quotas, key=lambda i: (quotas[i], i == default), reverse=True)
    return {i: quotas[i] for i in order}


def assign(quotas, dev=None, review=None):
    usable = [i for i, q in quotas.items() if q != 0]
    if not usable or (dev and dev not in usable) or (review and review not in usable):
        return None
    dev = dev or next((i for i in usable if i != review), usable[0])
    review = review or next((i for i in usable if i != dev), dev)
    return dev, review


def resource_wait():
    if os.getloadavg()[0] > max(1, os.cpu_count() or 1) * 1.5:
        return "等待 CPU 负载下降"
    if sys.platform == "darwin":
        p = subprocess.run(
            ["/usr/sbin/sysctl", "-n", "kern.memorystatus_vm_pressure_level"],
            capture_output=True,
            check=False,
            timeout=5,
        )
        if p.returncode == 0 and int(p.stdout) > 1:
            return "等待内存压力下降"
    return ""


def choose(title, options):
    require(options, "没有已登记的选项")
    print(title)
    for n, (name, _) in enumerate(options, 1):
        print(f"  {n}. {name}")
    while True:
        answer = input("输入编号，回车选第一项，q 返回 > ").strip() or "1"
        if answer.lower() == "q":
            raise Problem("已取消")
        if answer.isdecimal() and 1 <= int(answer) <= len(options):
            return options[int(answer) - 1][1]


def machines():
    names = list(cluster.registry())
    selected = choose(
        "查看已登记设备", [(n, [n]) for n in names] + [("全部设备", names)]
    )
    cluster.preflight(selected)


def enqueue(key, dev=None, review=None):
    root, file = ops.project()
    require(vault.unlocked(), vault.LOCKED)
    require(assign(accounts(False), dev, review), "请检查可用账号")
    with flow.exclusive(file, key), router.config_lock():
        data = ops.state(file)
        item = data["tasks"].get(key, {})
        require(
            item.get("project") == str(root)
            and item.get("phase") in {"created", "paused", "blocked"},
            "仅支持本项目中新建的加密任务或已暂停、阻塞的加密任务",
        )
        require(item["base"] == ops.checkpoint()["base"], "任务基准已改变")
        item.update(
            background=True,
            phase="queued",
            queued_at=time.time(),
            reason="",
            account=item.get("account") or dev,
            review_account=review or item.get("review_account"),
            recoveries=0,
        )
        ops.save(file, data)
    print("本机已排队", key)
    if not active():
        print("常驻调度器未运行，请启动 local serve 或执行 local once")


def wizard():
    if not vault.unlocked():
        vault.main(["unlock" if vault.enabled() else "enable"])
    try:
        root, _ = ops.project()
    except Problem:
        recent = list(
            dict.fromkeys(root for root, _, _, _ in records() if root.is_dir())
        )
        options = [(str(root), root) for root in recent] + [("输入项目目录", None)]
        root = choose("选择本机项目", options) if recent else None
        if root is None:
            value = input("本机 Git 项目目录 > ").strip()
            require(value, "已取消")
            root = Path(value).expanduser()
        os.chdir(root)
        root, _ = ops.project()
    print("本机项目", root.name)
    mode = choose(
        "执行方式", [("只创建任务", "save"), ("现在执行", "run"), ("后台队列", "queue")]
    )
    choices = [("自动", None)] + [(f"账号 #{i}", i) for i in accounts(False)]
    dev = review = None
    if mode != "save":
        dev = choose("开发账号", choices)
        review = choose("审核账号 · 自动优先使用另一账号，单账号独立只读复审", choices)
    labels = []
    while True:
        label = input("任务描述（不要填写凭据） > ").strip()
        require(label and label.isprintable() and len(label) <= 500, "任务描述无效")
        accept = input("验收条件（回车使用项目验证） > ").strip()
        require(len(accept) <= 500 and accept.isprintable(), "验收条件无效")
        labels.append((label, accept or None))
        if (
            mode == "run"
            or len(labels) >= 12
            or input("再加一个任务？[y/N] ").lower() != "y"
        ):
            break
    if mode != "save":
        print("将在独立工作区运行项目脚本，调用本机已配置的模型服务并发送任务上下文。")
    require(input(f"确认创建 {len(labels)} 项？[y/N] ").lower() == "y", "已取消")
    for label, accept in labels:
        key = ops.tasks(
            argparse.Namespace(action="add", label=label, accept=accept), return_id=True
        )
        if mode == "queue":
            enqueue(key, dev, review)
        elif mode == "run":
            pair = assign(accounts(True), dev, review)
            require(pair, "账号暂不可用，任务已保留")
            return execute(root, key, pair, False, False)
    return 0


def execute(root, key, pair, retry, queued):
    cmd = [
        "/bin/bash",
        str(ROOT / "codex.sh"),
        "-a",
        str(pair[0]),
        "retry" if retry else "run",
        key,
        "--review-account",
        str(pair[1]),
        "--execute",
    ]
    if queued:
        return subprocess.run(
            cmd + ["--queued"],
            cwd=root,
            check=False,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        ).returncode
    return subprocess.run(cmd, cwd=root, check=False).returncode


def records():
    for name, items in vault.projects():
        for key, item in items.items():
            if not item.get("project"):
                continue
            root = Path(item["project"])
            file = router.ROOT / "projects" / (ops.digest(str(root)) + ".json")
            require(
                root.is_absolute() and vault.record_id(file) == name, "项目索引异常"
            )
            yield root, file, key, item


def running(file, key):
    try:
        with flow.exclusive(file, key):
            return False
    except Problem:
        return True


def block(file, key, reason):
    with router.config_lock():
        data = ops.state(file)
        current = data["tasks"][key]
        if current.get("background") and current["phase"] in PENDING:
            current.update(background=False, phase="blocked", reason=reason)
            ops.save(file, data)


def tick():
    pending = [
        (r, f, k, i)
        for r, f, k, i in records()
        if i.get("background") and i["phase"] in PENDING
    ]
    if not pending:
        return "空闲"
    if any(running(f, k) for _, f, k, _ in pending):
        return "运行中"
    reason = resource_wait()
    if reason:
        return reason
    quotas = accounts(True)
    for root, file, key, item in sorted(pending, key=lambda row: row[3]["queued_at"]):
        pair = assign(quotas, item.get("account"), item.get("review_account"))
        if not pair:
            continue
        if not root.is_dir() or root.resolve() != root or not (root / ".git").exists():
            block(file, key, "项目目录不可用，请核对后重新入队")
            continue
        retry = item["phase"] != "queued"
        if retry:
            if item.get("recoveries", 0) >= 1:
                block(file, key, "重复中断，需人工确认工作区")
                continue
            flow.update(file, key, recoveries=1)
        code = execute(root, key, pair, retry, True)
        if code and not running(file, key):
            block(file, key, "未执行成功，请核对基准提交、工作区和账号")
        return "已处理一项" if not code else "任务阻塞"
    return "等待可用账号或额度"


def active():
    path = vault.path("scheduler.lock")
    if not path.exists():
        return False
    with path.open("rb") as f:
        try:
            fcntl.flock(f, fcntl.LOCK_SH | fcntl.LOCK_NB)
        except BlockingIOError:
            return True
    return False


def serve(once=False):
    vault.private_root()
    with vault.path("scheduler.lock").open("a") as f:
        try:
            fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise Problem("已有本机调度器运行") from None
        previous = ""
        stamp = None
        while True:
            try:
                if not vault.unlocked():
                    status = "等待解锁"
                else:
                    current = vault.path("tasks.sqlite3").stat().st_mtime_ns
                    status = (
                        "空闲" if previous == "空闲" and current == stamp else tick()
                    )
                    stamp = current
            except (
                Problem,
                router.RouterError,
                OSError,
                ValueError,
                subprocess.SubprocessError,
            ):
                if once:
                    raise
                status = "读取队列异常"
            if once:
                print(status)
                return 0 if status in ("空闲", "已处理一项") else 1
            if status != previous:
                router._atomic_write(vault.path("scheduler.state"), status, 0o600)
                previous = status
            time.sleep(5 if status in ("空闲", "等待解锁", "已处理一项") else 30)


def install():
    require(sys.platform == "darwin", "常驻安装仅限 macOS，其他系统可直接 local serve")
    vault.private_root()
    plist = Path.home() / "Library/LaunchAgents" / (LABEL + ".plist")
    domain = f"gui/{os.getuid()}"
    args = [sys.executable, "-E", "-s", str(ROOT / "router_local.py"), "serve"]
    paths = [
        str(Path.home() / ".local/bin"),
        "/opt/homebrew/bin",
        "/usr/local/bin",
        "/usr/bin",
        "/bin",
        "/usr/sbin",
        "/sbin",
    ]
    for name in ("codex", "go", "uv", "rtk"):
        exe = shutil.which(name)
        if exe and str(Path(exe).parent) not in paths:
            paths.append(str(Path(exe).parent))
    job = {
        "Label": LABEL,
        "ProgramArguments": args,
        "KeepAlive": True,
        "RunAtLoad": True,
        "ThrottleInterval": 10,
        "Umask": 0o077,
        "EnvironmentVariables": {
            "PATH": ":".join(paths),
            "CODEX_ROUTER_PYTHON": sys.executable,
        },
    }
    require(
        not plist.is_symlink()
        and (
            not plist.exists()
            or plistlib.loads(plist.read_bytes()).get("ProgramArguments") == args
        ),
        "已有其他同名启动项，未覆盖",
    )
    router._atomic_write(plist, plistlib.dumps(job).decode(), 0o600)
    if subprocess.run(
        ["/bin/launchctl", "print", domain + "/" + LABEL],
        capture_output=True,
        check=False,
    ).returncode:
        subprocess.run(["/bin/launchctl", "bootstrap", domain, str(plist)], check=True)
    print("本机调度器已登记，登录后启动")


def overview(live=False):
    quotas = accounts(live)
    unlocked = vault.unlocked()
    status = (
        "未启用加密"
        if not ops.protected()
        else "已解锁"
        if unlocked
        else "等待解锁 · 按 U"
    )
    service = "前台可用"
    if active():
        state = vault.path("scheduler.state")
        service = "常驻 · " + (state.read_text() if state.exists() else "启动中")
    if (not unlocked or service.endswith("等待解锁")) and active():
        service = "常驻"
    jobs = []
    try:
        _, current = ops.project()
    except Problem:
        current = None
    rows = list(records()) if unlocked else []
    if current and current.exists():
        for key, item in ops.read_json(current)["tasks"].items():
            rows.append((None, current, key, item))
    busy = False
    for root, file, key, item in rows:
        phase = item.get("phase", "created")
        if phase in IN_PROGRESS:
            if running(file, key):
                busy = True
            else:
                phase = "retry" if item.get("background") else "blocked"

        def role(field, item=item):
            return "#" + str(item[field]) if item.get(field) else "自动"

        jobs.append(
            {
                "id": ("本项目" if current == file else file.stem[:6]) + "-" + key,
                "title": (root.name + " · " if root and file != current else "")
                + item.get("label", ""),
                "phase": phase,
                "developer": role("account"),
                "auditor": role("review_account"),
                "error": item.get("reason", ""),
                "sha": item.get("base", ""),
                "updated": item.get("updated", item.get("queued_at", 0)),
            }
        )
    jobs.sort(key=lambda j: j["updated"], reverse=True)
    if busy and active():
        service = "常驻 · 运行中"
    node = {
        "name": "本机",
        "online": True,
        "busy": busy,
        "account": f"可路由 {len(quotas)} 个账号",
        "load": round(os.getloadavg()[0] / (os.cpu_count() or 1), 3),
        "quota": max(quotas.values(), default=-1),
    }
    return {"service": f"本机 · {service} · {status}", "jobs": jobs, "nodes": [node]}


def main(argv):
    parser = argparse.ArgumentParser(prog="codex.sh local")
    cmds = parser.add_subparsers(dest="action", required=True)
    for verb in ("wizard", "machines", "once", "serve", "install"):
        cmds.add_parser(verb)
    command = cmds.add_parser("status")
    command.add_argument("--live", action="store_true")
    command.add_argument("--json", action="store_true")
    command = cmds.add_parser("enqueue")
    command.add_argument("id")
    command.add_argument("--developer", type=int)
    command.add_argument("--review-account", type=int)
    command.add_argument("--execute", action="store_true", required=True)
    args = parser.parse_args(argv)
    if args.action == "status":
        report = overview(args.live)
        if args.json:
            print(json.dumps(report))
        else:
            print(report["service"])
            for j in report["jobs"]:
                print(j["id"], j["phase"], j["title"])
    elif args.action == "enqueue":
        enqueue(args.id, args.developer, args.review_account)
    elif args.action == "install":
        install()
    elif args.action == "wizard":
        return wizard()
    elif args.action == "machines":
        machines()
    else:
        return serve(args.action == "once")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except (
        Problem,
        router.RouterError,
        OSError,
        ValueError,
        subprocess.SubprocessError,
        EOFError,
        KeyboardInterrupt,
    ) as exc:
        print(
            str(exc)
            if isinstance(exc, Problem)
            else "本机操作未完成，请检查项目、授权及服务状态",
            file=sys.stderr,
        )
        sys.exit(1)
