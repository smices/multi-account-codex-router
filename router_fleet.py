"""Durable two-node queue. Only the MacBook enrolls peers or imports results."""

import argparse
import contextlib
import fcntl
import json
import os
from pathlib import Path
import plistlib
import re
import secrets
import subprocess
import sys
import tempfile
import time

import _codex as router
import router_cluster as cluster
import router_node as node
from router_ops import Problem, read_json, require, save

ROOT = node.BASE / "fleet"
QUEUE = ROOT / "queue"
CONFIG = ROOT / "pair.json"
LABEL = "local.codex-router.scheduler"
PLIST = node.HOME / "Library/LaunchAgents" / (LABEL + ".plist")
DOMAIN = "gui/" + str(os.getuid())
CONTROLLER = cluster.ROOT / "scheduler.json"
FINAL = {"passed", "rejected", "blocked"}
ID = re.compile("[a-f0-9]{16}")
KEY = re.compile(r"ssh-ed25519 [A-Za-z0-9+/]{68}")


@contextlib.contextmanager
def awake():
    if sys.platform != "darwin":
        yield
        return
    proc = subprocess.Popen(
        ["/usr/bin/caffeinate", "-is", "-w", str(os.getpid())],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )
    try:
        yield
    finally:
        proc.terminate()
        proc.wait(timeout=5)


def write_blob(path, data):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as f:
        f.write(data)
        f.flush()
        os.fsync(f.fileno())
    os.replace(f.name, path)


def recorded(req, blob):
    """A lost SSH reply can be replayed without starting another model process."""
    token = req["job"]
    node.ensure(ID.fullmatch(token), "任务编号错误")
    folder = ROOT / "receipts" / (token + "-" + req["op"])
    folder.mkdir(parents=True, exist_ok=True, mode=0o700)
    receipt = folder / "result.json"
    signature = cluster.checksum(json.dumps(req, sort_keys=True).encode())
    if receipt.exists():
        result = read_json(receipt)
        node.ensure(result["request"] == signature, "任务编号冲突")
        data = (folder / "body").read_bytes()
        node.ensure(result["digest"] == cluster.checksum(data), "已存结果损坏")
        return result["info"], data
    # A partial sandbox after power loss is retained for diagnosis. Never reuse its files.
    info, data = node.job(dict(req, job=secrets.token_hex(8)), blob)
    write_blob(folder / "body", data)
    save(receipt, dict(request=signature, info=info, digest=cluster.checksum(data)))
    return info, data


def remaining(details):
    limits = (details or {}).get("limits") or {}
    bucket = (
        (limits.get("rateLimitsByLimitId") or {}).get("codex")
        or limits.get("rateLimits")
        or {}
    )
    values = [
        (bucket.get(k) or {}).get("usedPercent") for k in ("primary", "secondary")
    ]
    return min(
        (max(0, min(100, 100 - v)) for v in values if type(v) in (int, float)),
        default=-1,
    )


def busy():
    with (node.BASE / "node.lock").open("a") as handle:
        try:
            fcntl.flock(handle, fcntl.LOCK_SH | fcntl.LOCK_NB)
        except BlockingIOError:
            return True
    return False


def probe(live=False):
    state = node.account_health()
    quota = -1
    if live and state in ("ready", "unmanaged"):
        details, error = router.app_server_request(router.default_codex_home())
        if error and "API key" not in error:
            state = "auth-error"
        if not error:
            quota = remaining(details)
    return dict(
        online=True,
        busy=busy(),
        load=round(os.getloadavg()[0] / max(1, os.cpu_count() or 1), 3),
        quota=quota,
        account=state,
        release=node.CURRENT.resolve().name,
        workspace=node.workspace().is_dir() and not node.workspace().is_symlink(),
    )


def unavailable(n, offline):
    if not n["online"]:
        return "离线"
    if n["busy"]:
        return "忙碌"
    if not n["workspace"]:
        return "工作区不可用"
    if not offline:
        if n["quota"] == 0:
            return "额度耗尽"
        if n["account"] not in ("ready", "unmanaged"):
            return "授权或账号不可用"
    return ""


def assign(nodes, offline=False):
    eligible = [n for n in nodes if not unavailable(n, offline)]

    # Reserve the more available machine for development. Unknown is below half capacity.
    def score(n):
        capacity = 50 if offline else n["quota"] if n["quota"] >= 0 else 25
        return capacity / (1 + n["load"])

    if len(eligible) < 2:
        return None
    return [n["name"] for n in sorted(eligible, key=score, reverse=True)[:2]]


def setup_key():
    key = ROOT / "peer"
    if not key.exists():
        node.command(
            ["ssh-keygen", "-q", "-t", "ed25519", "-C", LABEL, "-N", "", "-f", str(key)]
        )
    public = " ".join(
        node.command(["ssh-keygen", "-y", "-f", str(key)]).decode().split()[:2]
    )
    node.ensure(KEY.fullmatch(public), "公钥格式不符")
    return public


def trust_peer(public):
    node.ensure(KEY.fullmatch(public), "无效专用公钥")
    auth = node.HOME / ".ssh/authorized_keys"
    node.ensure(
        auth.is_file() and not auth.is_symlink() and not auth.parent.is_symlink(),
        "授权目录异常",
    )
    entry = (
        'restrict,command="/opt/homebrew/bin/python3 -E -s .local/share/router-cluster/current/'
        'router_node.py --peer" ' + public + " " + LABEL
    )
    with auth.open("a+") as f:
        fcntl.flock(f, fcntl.LOCK_EX)
        f.seek(0)
        rows = f.read().splitlines()
        matches = [line for line in rows if public in line]
        node.ensure(not matches or matches == [entry], "公钥已有其他授权")
        if not matches:
            f.write("\n" + entry + "\n")
            f.flush()
            os.fsync(f.fileno())


def launch(*args):
    return node.command(["/bin/launchctl", *args], timeout=30)


def service_install(pair):
    target = pair["target"]
    node.ensure(
        re.fullmatch(r"[A-Za-z0-9_][\w.-]*@[A-Za-z0-9][A-Za-z0-9.-]*", target),
        "无效节点",
    )
    host = target.split("@")[1]
    node.ensure(KEY.fullmatch(pair["hostkey"]), "主机密钥异常")
    if CONFIG.exists():
        node.ensure(read_json(CONFIG) == pair, "节点登记已改变，未覆盖")
    node.ensure(not PLIST.is_symlink(), "服务路径异常")
    plist = dict(
        Label=LABEL,
        ProgramArguments=[
            "/opt/homebrew/bin/python3",
            "-E",
            "-s",
            str(node.CURRENT / "router_fleet.py"),
            "serve",
        ],
        KeepAlive=True,
        RunAtLoad=True,
        ThrottleInterval=5,
        Umask=0o077,
        EnvironmentVariables={"PATH": os.environ["PATH"]},
    )
    if PLIST.exists():
        node.ensure(
            plistlib.loads(PLIST.read_bytes()).get("ProgramArguments")
            == plist["ProgramArguments"],
            "启动项冲突",
        )
    PLIST.parent.mkdir(mode=0o700, exist_ok=True, parents=True)
    save(CONFIG, pair)
    write_blob(ROOT / "hosts", (host + " " + pair["hostkey"] + "\n").encode())
    write_blob(PLIST, plistlib.dumps(plist))
    try:
        launch("print", DOMAIN + "/" + LABEL)
    except node.Failure:
        launch("bootstrap", DOMAIN, str(PLIST))
    else:
        launch("kickstart", "-k", DOMAIN + "/" + LABEL)


def call(pair, name, op, blob=b"", **fields):
    if name == pair["primary"]:
        cmd = [
            sys.executable,
            "-E",
            "-s",
            str(node.CURRENT / "router_node.py"),
            "--peer",
        ]
    else:
        node.ensure(name == pair["secondary"], "未登记节点")
        cmd = [
            "ssh",
            "-F",
            "/dev/null",
            "-T",
            "-oBatchMode=yes",
            "-oIdentitiesOnly=yes",
            "-oStrictHostKeyChecking=yes",
            "-oConnectTimeout=6",
            "-oServerAliveInterval=20",
            "-oServerAliveCountMax=3",
            "-oUserKnownHostsFile=" + str(ROOT / "hosts"),
            "-i",
            str(ROOT / "peer"),
            pair["target"],
            "router",
        ]
    return cluster.transport(cmd, name, op, blob, **fields)


def snapshots(pair, live=False):
    states = []
    for name in (pair["primary"], pair["secondary"]):
        try:
            info = call(pair, name, "fleet-probe", live=live)[0]
        except (Problem, OSError, ValueError, subprocess.SubprocessError):
            info = dict(online=False, quota=-1, load=0, busy=False, workspace=False)
        states.append(dict(info, name=name))
    return states


def enqueue(req, blob):
    ident = req["id"]
    node.ensure(
        ID.fullmatch(ident) and re.fullmatch("[a-f0-9]{40}", req["base"]), "编号异常"
    )
    node.ensure(
        req["release"] == node.CURRENT.resolve().name and CONFIG.is_file(),
        "请先对齐调度版本",
    )
    goal = req["goal"]
    node.ensure(
        goal.isprintable() and 0 < len(goal.strip()) <= 500 and blob, "任务内容无效"
    )
    node.ensure(type(req["offline"]) is bool, "模式无效")
    QUEUE.mkdir(parents=True, exist_ok=True, mode=0o700)
    folder = QUEUE / ident
    state = dict(
        id=ident,
        goal=goal,
        phase="queued",
        created=time.time(),
        base=req["base"],
        digest=cluster.checksum(blob),
        offline=req["offline"],
        release=req["release"],
        failures=0,
    )
    with (ROOT / "enqueue.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if folder.exists():
            old = read_json(folder / "state.json")
            node.ensure(
                all(
                    old[k] == state[k]
                    for k in ("digest", "offline", "base", "goal", "release")
                ),
                "队列编号冲突",
            )
            return
        with tempfile.TemporaryDirectory(dir=ROOT) as tmp:
            stage = Path(tmp)
            write_blob(stage / "source.bundle", blob)
            save(stage / "state.json", state)
            stage.rename(folder)


def jobs():
    return sorted(
        (read_json(p) for p in QUEUE.glob("*/state.json")), key=lambda j: j["created"]
    )


def candidate(j):
    body = (QUEUE / j["id"] / "candidate.bundle").read_bytes()
    node.ensure(cluster.checksum(body) == j["checksum"], "候选包校验失败")
    return body


def step(j, pair, nodes):
    folder = QUEUE / j["id"]

    def mark(phase, **fields):
        j.update(phase=phase, updated=time.time(), **fields)
        save(folder / "state.json", j)

    if j["phase"] in FINAL:
        return
    if j["release"] != node.CURRENT.resolve().name or any(
        n.get("release") != j["release"] for n in nodes if n["online"]
    ):
        mark("blocked", issue="版本变化，需核实后重新派单")
        return
    required = [n for n in nodes if "sha" not in j or n["name"] == j["auditor"]]
    reasons = [
        n["name"] + " " + reason
        for n in required
        if (reason := unavailable(n, j["offline"]))
    ]
    if reasons or not required:
        mark(
            "waiting",
            issue="等待 " + "、".join(reasons or ["审核节点"]),
            after=time.time() + 30,
        )
        return
    if not j.get("developer"):
        choice = assign(nodes, j["offline"])
        if choice is None:
            mark("waiting", issue="缺少独立审核节点", after=time.time() + 30)
            return
        j.update(developer=choice[0], auditor=choice[1])
    args = dict(
        base=j["base"],
        release=j["release"],
        goal=j["goal"],
        offline=j["offline"],
        reviewer="codex",
        job=j["id"],
        receipt=True,
    )
    try:
        if "sha" not in j:
            body = (folder / "source.bundle").read_bytes()
            node.ensure(cluster.checksum(body) == j["digest"], "输入包异常")
            mark("developing", issue="")
            info, bundle = call(
                pair, j["developer"], "develop", body, sha=j["base"], **args
            )
            node.ensure(
                info["quick"] is True
                and bundle
                and re.fullmatch("[a-f0-9]{40}", info["sha"])
                and info["sha"] != j["base"],
                "开发结果错误",
            )
            write_blob(folder / "candidate.bundle", bundle)
            mark(
                "candidate",
                sha=info["sha"],
                checksum=cluster.checksum(bundle),
                deps=info["deps"],
                failures=0,
                after=time.time() + (12 if j["offline"] else 0),
            )
            return
        mark("reviewing", issue="")
        report, _ = call(
            pair, j["auditor"], "review", candidate(j), sha=j["sha"], **args
        )
        node.ensure(
            report["sha"] == j["sha"]
            and report["full"] is True
            and report["deps"] == j["deps"]
            and type(report["passed"]) is bool,
            "审查版本或环境不一致",
        )
        mark(
            "passed" if report["passed"] else "rejected",
            findings=report["findings"],
            details=node.sanitized(report["details"]),
        )
    except (
        node.Failure,
        Problem,
        OSError,
        KeyError,
        ValueError,
        subprocess.SubprocessError,
    ) as exc:
        count = j["failures"] + 1
        transient = isinstance(exc, (OSError, subprocess.SubprocessError)) or (
            isinstance(exc, Problem) and ("SSH" in str(exc) or "节点忙" in str(exc))
        )
        mark(
            "retry" if transient and count < 3 else "blocked",
            failures=count,
            after=time.time() + 10 * count,
            issue=str(exc)[:150]
            if isinstance(exc, (node.Failure, Problem))
            else type(exc).__name__,
        )


def serve():
    os.umask(0o077)
    pair = read_json(CONFIG)
    version = node.CURRENT.resolve().name
    with (ROOT / "service.lock").open("a") as fd:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        save(
            ROOT / "instance.json",
            {"run": secrets.token_hex(6), "started": time.time()},
        )
        idle_stamp = None
        while version == node.CURRENT.resolve().name:
            if not QUEUE.is_dir():
                time.sleep(2)
                continue
            stamp = QUEUE.stat().st_mtime_ns
            if idle_stamp == stamp:
                time.sleep(2)
                continue
            pending = [j for j in jobs() if j["phase"] not in FINAL]
            if not pending:
                idle_stamp = stamp
                continue
            todo = [j for j in pending if j.get("after", 0) <= time.time()]
            if not todo:
                time.sleep(2)
                continue
            with awake():
                j = todo[0]
                states = snapshots(pair, not j["offline"])
                save(ROOT / "last.json", states_to_record(states))
                step(j, pair, states)


def states_to_record(states):
    return {"time": time.time(), "nodes": states}


def status():
    active = False
    with (ROOT / "service.lock").open("a") as fd:
        try:
            fcntl.flock(fd, fcntl.LOCK_SH | fcntl.LOCK_NB)
        except BlockingIOError:
            active = True
    rows = []
    records = jobs()
    pending = [j for j in records if j["phase"] not in FINAL]
    history = [j for j in records if j["phase"] in FINAL]
    for j in [*reversed(pending), *reversed(history[-100:])]:
        rows.append(
            {
                **{
                    k: j[k]
                    for k in (
                        "id",
                        "phase",
                        "developer",
                        "auditor",
                        "findings",
                        "sha",
                        "offline",
                        "details",
                    )
                    if k in j
                },
                "queued": True,
                "title": "离线演练"
                if j["offline"]
                else node.sanitized([{"severity": "low", "detail": j["goal"]}])[0][
                    "detail"
                ][:60],
                "error": j.get("issue", ""),
            }
        )
    return dict(
        service="运行中" if active else "服务未运行",
        jobs=rows,
        instance=read_json(ROOT / "instance.json")["run"]
        if (ROOT / "instance.json").exists()
        else "",
        last=read_json(ROOT / "last.json") if (ROOT / "last.json").exists() else {},
    )


def control(req, blob):
    action = req["op"][6:]
    ROOT.mkdir(mode=0o700, parents=True, exist_ok=True)
    if action == "probe":
        return probe(req.get("live", False)), b""
    if action == "key":
        return {"public": setup_key()}, b""
    if action == "trust":
        trust_peer(req["public"])
    elif action == "install":
        service_install(req["pair"])
    elif action == "enqueue":
        enqueue(req, blob)
    elif action == "status":
        return status(), b""
    elif action == "result":
        node.ensure(ID.fullmatch(req["id"]), "编号错误")
        j = read_json(QUEUE / req["id"] / "state.json")
        node.ensure(j["phase"] == "passed", "尚未通过审核")
        return j, candidate(j)
    elif action == "restart-test":
        node.ensure(
            CONFIG.is_file()
            and any(j["offline"] and j["phase"] == "candidate" for j in jobs())
            and all(j["offline"] or j["phase"] in FINAL for j in jobs()),
            "只能在离线演练待审时测试恢复，且不得有正式任务",
        )
        launch("kill", "SIGKILL", DOMAIN + "/" + LABEL)
    else:
        raise node.Failure("未知服务操作")
    return {}, b""


def install_pair(primary):
    registry = cluster.registry()
    require(len(registry) == 2 and primary in registry, "需要指定主节点并登记两台机器")
    secondary = next(n for n in registry if n != primary)
    target = registry[secondary]
    host = target.split("@")[1]
    rows = (cluster.ROOT / "hosts").read_text().splitlines()
    keys = [
        " ".join(row.split()[1:3])
        for row in rows
        if row.startswith(host + " ssh-ed25519 ")
    ]
    require(len(keys) == 1 and KEY.fullmatch(keys[0]), "缺少已核对的节点主机公钥")
    pair = dict(primary=primary, secondary=secondary, hostkey=keys[0], target=target)
    cluster.preflight(list(registry))
    public = cluster.rpc(primary, "fleet-key")[0]["public"]
    cluster.rpc(secondary, "fleet-trust", public=public)
    cluster.rpc(primary, "fleet-install", pair=pair)
    save(CONTROLLER, {"primary": primary})


def remote(action, blob=b"", **fields):
    require(CONTROLLER.is_file(), "尚未登记常驻调度器")
    return cluster.rpc(
        read_json(CONTROLLER)["primary"], "fleet-" + action, blob, **fields
    )


def submit(goal, offline=False, expected=None, ident=None):
    base, body = cluster.fixture() if offline else cluster.source()
    require(not expected or expected == base, "预览后项目提交已变化")
    ident = ident or secrets.token_hex(8)
    print("任务编号", ident, flush=True)
    remote(
        "enqueue",
        body,
        id=ident,
        goal=goal,
        base=base,
        offline=offline,
        release=cluster.checksum(cluster.release()),
    )
    print("已持久化，调度 mini 将独立执行")
    return ident


def receive(ident):
    require(ID.fullmatch(ident), "无效任务编号")
    j, data = remote("result", id=ident)
    require(
        j["id"] == ident
        and j["phase"] == "passed"
        and not j["offline"]
        and cluster.checksum(data) == j["checksum"],
        "不能导入演练或未经验证的结果",
    )
    repo, _ = cluster.ops.project()
    require(
        node.git(repo, "rev-parse", "HEAD").decode() == j["base"], "当前项目与基准不符"
    )
    folder = cluster.batch_dir(ident)
    folder.mkdir(mode=0o700, parents=True, exist_ok=False)
    j["job"] = ident
    write_blob(cluster.artifact_path(folder, j), data)
    save(
        folder / "state.json",
        dict(base=j["base"], id=ident, offline=False, jobs=[j], mode="queue"),
    )
    return cluster.receive(ident, ident)


def overview(live=False):
    from concurrent.futures import ThreadPoolExecutor

    report = dict(service="未登记常驻调度器", jobs=[], nodes=[])

    def inspect(name):
        try:
            return dict(cluster.rpc(name, "fleet-probe", live=live)[0], name=name)
        except (Problem, OSError, ValueError, subprocess.SubprocessError):
            return dict(name=name, online=False, load=0, quota=-1, busy=False)

    if cluster.REGISTRY.exists():
        with ThreadPoolExecutor(max_workers=4) as pool:
            probes = [pool.submit(inspect, name) for name in cluster.registry()]
            if CONTROLLER.exists():
                try:
                    report.update(remote("status")[0])
                except (Problem, OSError, ValueError, subprocess.SubprocessError):
                    report["service"] = "调度节点离线"
            report["nodes"] = [future.result() for future in probes]
    if time.time() - report.get("last", {}).get("time", 0) < 300:
        for current in report["nodes"]:
            for recent in report["last"]["nodes"]:
                if current["online"] and recent["name"] == current["name"] and not live:
                    current["quota"] = recent["quota"]
    report["nodes"].insert(
        0,
        dict(
            name="MacBook",
            online=True,
            load=round(os.getloadavg()[0] / (os.cpu_count() or 1), 3),
            quota=-1,
            busy=False,
            account="controller",
        ),
    )
    known = {j["id"] for j in report["jobs"]}
    for path in sorted(
        (cluster.ROOT / "batches").glob("*/state.json"),
        key=lambda p: p.stat().st_mtime,
        reverse=True,
    )[:20]:
        batch = read_json(path)
        for item in batch["jobs"]:
            if item["job"] not in known:
                report["jobs"].append(
                    dict(
                        id=item["job"],
                        title="前台演练" if batch["offline"] else "前台批次",
                        phase=item["phase"],
                        developer=item["developer"],
                        auditor=item["auditor"],
                        sha=item.get("sha", ""),
                        error=item.get("error", ""),
                        findings=item.get("findings", 0),
                        details=item.get("details", []),
                    )
                )
    try:
        _, file = cluster.ops.project()
        for key, item in cluster.ops.state(file)["tasks"].items():
            report["jobs"].append(
                dict(
                    id="local-" + key,
                    title="本项目任务",
                    phase=item.get("phase", "created"),
                    developer="MacBook",
                    auditor="",
                    error=item.get("error", ""),
                )
            )
    except Problem:
        pass
    return report


def main(argv):
    parser = argparse.ArgumentParser(prog="codex.sh fleet")
    commands = parser.add_subparsers(dest="action", required=True)
    for verb in ("wizard", "serve", "rehearse"):
        commands.add_parser(verb)
    status_cmd = commands.add_parser("status")
    status_cmd.add_argument("--json", action="store_true")
    status_cmd.add_argument("--live", action="store_true")
    commands.add_parser("receive").add_argument("id")
    enroll = commands.add_parser("install")
    enroll.add_argument("primary")
    enroll.add_argument("--apply", action="store_true")
    add = commands.add_parser("submit")
    add.add_argument("goal")
    add.add_argument("--execute", action="store_true")
    add.add_argument("--id")
    args = parser.parse_args(argv)
    if args.action == "serve":
        require(
            Path(__file__).resolve().parent == node.CURRENT.resolve(),
            "仅服务节点可以运行",
        )
        serve()
    elif args.action == "install":
        require(args.apply, "会登记专用公钥并安装用户启动项，需要 --apply")
        install_pair(args.primary)
    elif args.action == "status":
        report = overview(args.live)
        if args.json:
            print(json.dumps(report, ensure_ascii=False))
        else:
            print(report["service"])
            for row in report["nodes"]:
                print(
                    row["name"],
                    "在线" if row["online"] else "离线",
                    "负载",
                    row["load"],
                    "额度",
                    row["quota"] if row["quota"] >= 0 else "未知",
                )
            for row in report["jobs"]:
                print(
                    row["id"],
                    row["title"],
                    row["phase"],
                    row["developer"] if row.get("developer") else "-",
                    row.get("error", ""),
                )
    elif args.action == "receive":
        receive(args.id)
    elif args.action == "rehearse":
        submit("离线演练", True)
    else:
        expected = cluster.ops.git("rev-parse", "HEAD")
        goal = (
            input("任务及验收条件（不要填写凭据，留空取消） ").strip()
            if args.action == "wizard"
            else args.goal
        )
        require(goal and goal.isprintable() and len(goal) <= 500, "任务无效，未提交")
        print(
            "常驻双机队列 ·",
            expected[:12],
            "· 根据负载和额度选择开发机，另一台独立审核",
        )
        print(
            "传送 Git 历史并保存候选，安装依赖，运行项目脚本，查询额度并调用 Codex，代码可能外发。"
        )
        if args.action == "wizard":
            if input("确认提交？[y/N] ").lower() != "y":
                return
        elif not args.execute:
            print("仅预览，执行需 --execute")
            return
        submit(goal, expected=expected, ident=getattr(args, "id", None))


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except (Problem, node.Failure) as exc:
        sys.exit(str(exc))
    except (OSError, ValueError, KeyError, subprocess.SubprocessError, EOFError) as exc:
        sys.exit("队列操作失败 " + type(exc).__name__)
