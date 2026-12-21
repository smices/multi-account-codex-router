"""Local diagnostics and project commands. No account selection for local checks."""
import argparse
import hashlib
import json
import os
import shutil
import subprocess
import sys
import time
import tomllib
import urllib.parse
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import _codex as router


class Problem(Exception):
    pass


def require(condition, message):
    if not condition:
        raise Problem(message)


def digest(value):
    return hashlib.sha256(value.encode()).hexdigest()


def protected():
    return (os.path.lexists(router.ROOT / "private" / ".setup") or
            os.path.lexists(router.ROOT / "private" / "tasks.sqlite3") or
            os.path.lexists(router.ROOT / "private" / ".vault-required"))


def batch_record(file):
    return file.name == "state.json" and file.parent.parent == router.ROOT / "cluster" / "batches"


def read_json(file):
    text = file.read_text(encoding="utf-8")
    if batch_record(file) and text.startswith("Router encrypted"):
        import router_vault
        return router_vault.read(file)
    data = json.loads(text)
    require(isinstance(data, dict), "JSON 结构错误")
    return data


def save(file, data):
    if protected():
        if file.parent == router.ROOT / "projects":
            import router_vault
            return router_vault.save_project(file, data)
        if batch_record(file):
            import router_vault
            if not file.exists() or file.read_text() == router_vault.MARKER:
                router_vault.write(file, data)
                router._atomic_write(file, router_vault.MARKER, 0o600)
                return
    router._atomic_write(file, json.dumps(data, ensure_ascii=False, indent=2) + "\n", 0o600)


def validate_hooks(file):
    require(file.is_file() and not file.is_symlink(), "缺少共享 Hooks 常规文件")
    stat = file.stat()
    require(stat.st_uid == os.getuid() and not stat.st_mode & 0o022, "共享 Hooks 权限不安全")
    hooks = read_json(file).get("hooks")
    require(isinstance(hooks, dict) and hooks, "共享 Hooks 无效")
    for groups in hooks.values():
        require(isinstance(groups, list) and groups, "Hook 事件格式错误")
        for group in groups:
            items = group.get("hooks") if isinstance(group, dict) else None
            require(isinstance(items, list) and items and all(
                isinstance(i, dict) and i.get("type") and
                (i["type"] != "command" or isinstance(i.get("command"), str) and i["command"].strip())
                for i in items), "Hook 配置无效")


def sync_hooks(homes, source):
    require(not router.shared_disabled(), "共享已禁用")
    validate_hooks(source)
    missing = []
    for home in homes:
        require(home.is_dir() and not home.is_symlink(), "账号目录缺失或为符号链接")
        target = home / "hooks.json"
        if target.exists() or target.is_symlink():
            require(target.is_file() and target.samefile(source), "存在独立或失效的 Hooks，未覆盖")
        else:
            missing.append(target)
    for target in missing:
        target.symlink_to(source)
    print(f"新增 Hooks 链接 {len(missing)}，未更改信任状态")


def doctor(args):
    require(router.CONFIG.is_file(), "未初始化 Router")
    cfg = router.validate_config(read_json(router.CONFIG))
    accounts = cfg["accounts"]
    require(accounts, "未配置账号")
    default = router.routing_default(cfg)
    require(not (args.all and args.account), "--all 与 -a 不能同时使用")
    if not args.all:
        selected = args.account or default
        if selected is None:
            usable = router.routing_accounts(cfg)
            require(usable, "无可用账号")
            selected = usable[cfg["last_used"] % len(usable)]["id"]
        accounts = [a for a in accounts if a["id"] == selected]
        require(accounts, "指定账号不存在")
    homes = [Path(a["home"]) for a in accounts]
    source = router.SHARED_HOME / "hooks.json"
    if args.sync_hooks:
        require(args.all, "同步需要 --all --sync-hooks")
        with router.config_lock():
            sync_hooks(homes, source)
    ok = bool(shutil.which("codex"))
    print("Codex", "OK" if ok else "缺失", "· RTK", "OK" if shutil.which("rtk") else "缺失",
          "· 默认账号", "已设置" if default else "未设置")
    if source.exists() or source.is_symlink():
        validate_hooks(source)
    for account, home in zip(accounts, homes):
        errors = []
        if account.get("paused"):
            print(f"账号 #{account['id']} 已暂停路由")
        if not home.is_dir():
            errors.append("目录缺失")
        if not (home / "auth.json").is_file():
            errors.append("无本地授权文件")
        try:
            config = tomllib.loads((home / "config.toml").read_text(encoding="utf-8"))
            if config.get("sandbox_mode") == "danger-full-access" and config.get("approval_policy") == "never":
                print("提示：本地配置为完全访问且不请求审批")
        except (ValueError, OSError):
            errors.append("配置缺失或格式错误")
        if not router.shared_disabled():
            if (home / "hooks.json").is_symlink() and not (home / "hooks.json").exists():
                errors.append("Hooks 链接失效")
            for name in (*router.shared_items(), "hooks.json"):
                shared = router.SHARED_HOME / name
                local = home / name
                if name == "AGENTS.md" and local.is_file() and not local.is_symlink():
                    continue
                if shared.exists() and not (local.exists() and local.samefile(shared)):
                    errors.append("Hooks 不一致" if name == "hooks.json" else "共享项不一致")
        print(f"账号 #{account['id']}", "、".join(dict.fromkeys(errors)) or "OK")
        ok &= not errors
    return 0 if ok else 1


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def hub_api():
    settings = read_json(Path.home() / ".hapi/settings.json")
    url = urllib.parse.urlsplit(settings["apiUrl"])
    require(url.hostname and not url.username and not url.password and not url.query and not url.fragment
            and (url.scheme == "https" or url.scheme == "http" and url.hostname in ("localhost", "127.0.0.1", "::1")),
            "Hub 必须使用 HTTPS 或本机回环地址")
    base = url.geturl().rstrip("/") + "/api/"
    headers = {"Content-Type": "application/json"}

    def call(path, body=None):
        req = urllib.request.Request(base + path, None if body is None else json.dumps(body).encode(), headers)
        with urllib.request.build_opener(NoRedirect).open(req, timeout=15) as resp:
            return json.load(resp)

    token = call("auth", {"accessToken": settings["cliApiToken"]})["token"]
    headers["Authorization"] = "Bearer " + token
    return call


def runners(args):
    call = hub_api()
    machines = call("machines")["machines"]
    require(isinstance(machines, list) and machines, "Hub 没有在线 Runner")
    file = router.ROOT / "runner-baseline.json"
    expected = read_json(file) if file.exists() else {}
    snapshot = {}
    checks = []

    def browse(pair):
        mid, root = pair
        try:
            path = "machines/" + urllib.parse.quote(mid, safe="") + "/list-directory"
            return call(path, {"path": root, "includeHidden": False}).get("success") is True
        except (OSError, ValueError, TimeoutError):
            return False

    for m in machines:
        roots = m["metadata"].get("workspaceRoots") or []
        mid = m["id"]
        require(isinstance(mid, str) and mid not in ("", ".", "..") and
                isinstance(roots, list) and all(isinstance(root, str) and root for root in roots),
                "Runner 元数据格式错误")
        snapshot[digest(mid)] = sorted(map(digest, roots))
        checks.extend((mid, root) for root in roots)
    with ThreadPoolExecutor(max_workers=4) as pool:
        results = dict(zip(checks, pool.map(browse, checks)))
    ok = True
    for m in machines:
        key = digest(m["id"])
        count = len(snapshot[key])
        readable = sum(v for (mid, _), v in results.items() if mid == m["id"])
        lost = len(set(expected.get(key, [])) - set(snapshot[key]))
        print(f"Runner {key[:8]} 在线，可浏览 {readable}/{count}，缺少 {lost} 个预期目录")
        ok &= bool(count and count == readable and not lost)
    for key in expected.keys() - snapshot.keys():
        print(f"Runner {key[:8]} 离线")
        ok = False
    if args.save_baseline:
        require(ok, "检测未通过，保留原基线")
        save(file, snapshot)
        print("已保存匿名机器和目录基线")
    elif not expected:
        print("尚未设置基线，无法判断离线机器和缺失目录")
    return 0 if ok else 1

def git(*args):
    result = subprocess.run(["git", *args], capture_output=True, text=True)
    require(result.returncode == 0, "需要可用的 Git 工作区或提交")
    return result.stdout.strip()


def project():
    root = Path(git("rev-parse", "--show-toplevel")).resolve()
    return root, router.ROOT / "projects" / (digest(str(root)) + ".json")


def state(file):
    legacy = read_json(file) if file.exists() else {"tasks": {}, "metrics": {}}
    if protected():
        import router_vault
        return router_vault.project(file, legacy)
    return legacy


def measured(file, name, command, cwd):
    start = time.monotonic()
    code = subprocess.run(command, cwd=cwd).returncode
    elapsed = time.monotonic() - start
    try:
        with router.config_lock():
            data = state(file)
            item = data["metrics"].setdefault(name, {"runs": 0, "passed": 0, "seconds": 0})
            item["runs"] += 1
            item["passed"] += int(code == 0)
            item["seconds"] += round(elapsed, 3)
            save(file, data)
    except (Problem, ValueError, KeyError, OSError, router.RouterError):
        print("无法保存本地统计", file=sys.stderr)
    return code if code >= 0 else 128 - code


def verify(args):
    root, file = project()
    script = root / "scripts/verify"
    require(script.is_file() and script.resolve().is_relative_to(root) and os.access(script, os.X_OK),
            "项目缺少可执行的 scripts/verify，未执行检查")
    return measured(file, "verify-" + args.level, [str(script), args.level], root)


def review(argv):
    command = ["codex", "-c", 'cli_auth_credentials_store="file"', "-s", "read-only",
               "-a", "never", "review", *(argv or ["--uncommitted"])]
    if any(x in argv for x in ("--help", "-h")):
        return subprocess.run(command).returncode
    try:
        _, file = project()
    except Problem:
        # Let native review handle paths and non-repository usage.
        return subprocess.run(command).returncode
    return measured(file, "review", command, Path.cwd())


def checkpoint():
    return {"branch": digest(git("rev-parse", "--abbrev-ref", "HEAD")),
            "base": git("rev-parse", "--verify", "HEAD")}


def tasks(args, *, return_id=False):
    _, file = project()
    if args.action in (None, "list"):
        if protected():
            import router_vault as vault
            if not vault.unlocked():
                print("新任务已锁定，当前仅显示原有任务")
                data = read_json(file) if file.exists() else {"tasks": {}}
            else:
                data = state(file)
        else:
            data = state(file)
        for key, task in data["tasks"].items():
            if not task["done"]:
                print(key, task["label"])
        return 0
    with router.config_lock():
        data = state(file)
        items = data["tasks"]
        if args.action == "add":
            key = str(max(map(int, items), default=0) + 1)
            items[key] = {"done": False}
            if protected():
                items[key]["project"] = str(project()[0])
        else:
            key = args.id
            require(key in items and not items[key]["done"], "找不到未完成任务")
        if args.action == "done":
            items[key].update(done=True, phase="done")
            items[key].pop("accept", None)
            items[key].pop("label", None)
        else:
            label = args.label.strip()
            require(0 < len(label) <= 500 and label.isprintable(), "请填写 1 到 500 个可打印字符")
            accept = getattr(args, "accept", None)
            if accept is not None:
                require(accept.strip() and len(accept) <= 500 and accept.isprintable(), "验收条件无效")
                items[key]["accept"] = accept.strip()
            items[key].pop("background", None)
            items[key].update(checkpoint(), label=label, phase="created", review=None)
        save(file, data)
    print("任务", key, args.action)
    return key if return_id else 0


def resume(args):
    root, file = project()
    item = state(file)["tasks"].get(args.id)
    require(item and not item["done"], "找不到未完成任务")
    print("检查点", args.id, flush=True)
    require(all(item[k] == v for k, v in checkpoint().items()),
            "分支或提交已变化，请核对变更后用 tasks update 更新检查点")
    if not args.run:
        print(item["label"])
        print("仅预览。加 --run 将任务描述发送给当前 Codex 提供方")
        return 0
    require(not git("status", "--porcelain"), "工作区有未提交变更，未启动新会话")
    command = ["bash", str(Path(__file__).resolve().with_name("codex.sh")), "-q"]
    if args.account:
        command += ["-a", str(args.account)]
    return subprocess.run([*command, "--", "--", item["label"]], cwd=root).returncode


def metrics(args):
    data = state(project()[1])
    items = data["tasks"].values()
    print("任务总数", len(items), "已完成", sum(x["done"] for x in items))
    if data["tasks"]:
        print("任务轮次", sum(x.get("round", 0) for x in data["tasks"].values()),
              "模型报告用量", sum(x.get("tokens", 0) for x in data["tasks"].values()),
              "待交付", sum(x.get("phase") == "ready" for x in data["tasks"].values()))
    for key, m in sorted(data["metrics"].items()):
        print(f"{key} 退出成功 {m['passed']}/{m['runs']} 平均 {m['seconds']/m['runs']:.2f}s")
    return 0


def main(argv):
    if argv[:1] == ["review"]:
        return review(argv[1:])
    parser = argparse.ArgumentParser(prog="codex.sh")
    parser.add_argument("--account", type=int)
    commands = parser.add_subparsers(required=True)
    for fn in (doctor, runners, verify, tasks, resume, metrics):
        sub = commands.add_parser("resume-task" if fn is resume else fn.__name__)
        sub.set_defaults(fn=fn)
        if fn is doctor:
            sub.add_argument("--all", action="store_true")
            sub.add_argument("--sync-hooks", action="store_true", help="仅补齐缺失的共享 Hooks 链接")
        elif fn is runners:
            sub.add_argument("--save-baseline", action="store_true")
        elif fn is verify:
            sub.add_argument("level", nargs="?", choices=["quick", "full"], default="quick")
        elif fn is tasks:
            actions = sub.add_subparsers(dest="action")
            for action in ("list", "add", "update", "done"):
                cmd = actions.add_parser(action)
                if action in ("update", "done"):
                    cmd.add_argument("id")
                if action in ("add", "update"):
                    cmd.add_argument("label")
        elif fn is resume:
            sub.add_argument("id")
            sub.add_argument("--run", action="store_true")
    args = parser.parse_args(argv)
    if args.account and args.fn not in (doctor, resume):
        parser.error("此命令不使用账号")
    return args.fn(args)


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except Problem as exc:
        sys.exit(str(exc))
    except (OSError, ValueError, KeyError, TypeError, AttributeError, router.RouterError) as exc:
        sys.exit(f"检查失败（{type(exc).__name__}），请核对本地配置和连接")
