"""Diagnostics and opt-in shared Skills management. Never evaluate a user's hook command."""
import argparse
import hashlib
import sys
import secrets
import tempfile
import os
import shlex
import shutil
import subprocess
import tomllib
from pathlib import Path

import _codex as router
from router_ops import Problem, read_json, require, validate_hooks


def executable(command):
    try:
        words = shlex.split(command)
    except ValueError:
        return False
    if not words:
        return False
    first = words[0]
    if first in (":", "if", "case", "for", "set", "exec", "export") or "=" in first or "$" in first:
        return None
    path = shutil.which(os.path.expanduser(first))
    if not path:
        return False
    if Path(path).name in ("sh", "bash", "zsh", "env", "python", "python3", "node"):
        return None
    return True


def hooks(action):
    if action == "sync":
        from router_ops import main
        return main(["doctor", "--all", "--sync-hooks"])
    source = router.SHARED_HOME / "hooks.json"
    validate_hooks(source)
    errors = unknown = count = 0
    for event, groups in read_json(source)["hooks"].items():
        seen = set()
        for group in groups:
            for item in group["hooks"]:
                count += 1
                key = (str(group.get("matcher")), item.get("command"))
                status = executable(item["command"]) if item["type"] == "command" else None
                duplicate = key in seen and item["type"] == "command"
                seen.add(key)
                errors += int(status is False or duplicate)
                unknown += int(status is None)
                if action == "list" or status is False or duplicate:
                    note = "重复" if duplicate else {True: "可执行", False: "不可执行", None: "需人工核对"}[status]
                    print(event if event.isalnum() else "未识别事件", count, note)
    print(f"共享 Hooks {count} 项，异常 {errors} 项，需人工核对 {unknown} 项。未运行命令或更改信任。")
    if action == "doctor":
        from router_ops import main
        errors += main(["doctor", "--all"])
    return int(bool(errors))


def security():
    cfg = router.validate_config(read_json(router.CONFIG))
    require(cfg["accounts"], "没有登记账号")
    alerts = 0
    for account in cfg["accounts"]:
        home = Path(account["home"])
        checks = []
        try:
            c = tomllib.loads((home / "config.toml").read_text())
            if c.get("sandbox_mode") == "danger-full-access":
                checks.append("完全访问")
            if c.get("approval_policy") == "never":
                checks.append("不请求审批")
            if c.get("sandbox_workspace_write", {}).get("network_access"):
                checks.append("工作区沙箱可联网")
            auth = home / "auth.json"
            if not auth.is_file():
                checks.append("无本地凭据文件")
            elif auth.stat().st_mode & 0o077:
                checks.append("凭据文件权限过宽")
        except (OSError, ValueError):
            checks.append("配置不可读")
        print(f"账号 #{account['id']}", "、".join(checks) or "未发现上述风险")
        alerts += len(checks)
    print("只检查本机账号的静态配置，不代表最终生效的沙箱、网络策略或模型授权。")
    return int(bool(alerts))


def context():
    from router_ops import project
    root, _ = project()
    config = Path(os.getenv("CODEX_HOME", str(router.SHARED_HOME))) / "config.toml"
    cfg = tomllib.loads(config.read_text()) if config.is_file() else {}
    limit = cfg.get("project_doc_max_bytes", 32768)
    names = ["AGENTS.override.md", "AGENTS.md", *cfg.get("project_doc_fallback_filenames", [])]
    paths = subprocess.check_output(["git", "ls-files", "-z", "--cached", "--others",
                                     "--exclude-standard"], cwd=root).split(b"\0")
    docs = {}
    for raw in paths:
        path = root / os.fsdecode(raw)
        if path.name not in names or path.is_symlink() or not path.is_file():
            continue
        size = path.stat().st_size
        if size:
            docs[path.parent] = min(docs.get(path.parent, (len(names), 0)),
                                    (names.index(path.name), size))
    sizes = [sum(docs.get(parent, (0, 0))[1] for parent in (p, *p.parents)) for p in docs]
    over = sum(size > limit for size in sizes)
    print(f"指令目录 {len(docs)}，最长路径合计 {max(sizes, default=0)} 字节，预算 {limit}，超限 {over}")
    if not docs:
        print("未找到项目级指令")
    return int(bool(over))


# Only manage top-level entries in this Router's shared catalog. Never edit a Skill's contents.
def catalogs():
    return {"active": router.SHARED_HOME / "skills",
            "disabled": router.SHARED_HOME / "skills-disabled",
            "bundled": Path(__file__).resolve().parent / "shared-skills"}


def catalog_rows():
    rows = []
    paths = catalogs()
    for kind, folder in paths.items():
        if not folder.is_dir():
            continue
        for p in sorted(folder.iterdir(), key=lambda x: x.name.casefold()):
            if p.name.startswith(".") or not p.name.isprintable() or not (p.is_dir() or p.is_symlink()):
                continue
            if kind == "bundled" and any(os.path.lexists(paths[k] / p.name) for k in ("active", "disabled")):
                continue
            status = {"active": "已共享", "disabled": "已停用", "bundled": "可安装"}[kind]
            if not (p / "SKILL.md").is_file():
                status = "失效链接" if p.is_symlink() and not p.exists() else "缺少入口"
            rows.append((p.name, kind, status, p.is_symlink()))
    return rows


def shared_links(repair=False):
    require(not router.shared_disabled() and "skills" in router.shared_items(), "当前已关闭 Skills 共享")
    source = catalogs()["active"]
    require(source.is_dir() and not source.is_symlink(), "共享目录缺失或指向外部")
    rows = []
    for a in router.load_config()["accounts"]:
        home = Path(a["home"])
        local = home / "skills"
        if not home.is_dir() or home.is_symlink():
            status = "账号目录异常"
        elif local.is_symlink() and local.is_dir() and local.samefile(source):
            status = "已链接"
        elif os.path.lexists(local):
            status = "独立目录或其他链接，保留"
        elif repair:
            local.symlink_to(source, target_is_directory=True)
            status = "已链接"
        else:
            status = "缺失"
        rows.append((a["id"], status))
    return rows


def change_skill(action, name, target=None):
    require(name and name.isprintable() and not name.startswith(".") and Path(name).name == name,
            "无效的 Skill 名称")
    paths = catalogs()
    for folder in paths.values():
        require(not folder.is_symlink(), "目录本身为链接，拒绝修改")
    active = paths["active"] / name
    disabled = paths["disabled"] / name
    require(not router.shared_disabled() and "skills" in router.shared_items(), "当前已关闭 Skills 共享")
    if action == "repair":
        require(active.is_symlink() and not active.exists(), "只能修复失效的共享链接")
        requested = Path(target).expanduser()
        require(not requested.is_symlink() and not (requested / "SKILL.md").is_symlink(), "拒绝二次跳转")
        new = requested.resolve()
        require(new.name == name and (new / "SKILL.md").is_file(), "请指定同名且含 SKILL.md 的目录")
        backup = router.SHARED_HOME / "skill-link-backups"
        require(not backup.is_symlink(), "备份目录异常")
        backup.mkdir(mode=0o700, exist_ok=True)
        original = os.readlink(active)
        saved = backup / (name + "." + secrets.token_hex(6))
        saved.symlink_to(original)
        require(os.readlink(active) == original and not active.exists(), "链接已发生变化")
        with tempfile.TemporaryDirectory(dir=active.parent) as tmp:
            link = Path(tmp) / "link"
            link.symlink_to(new)
            os.replace(link, active)
        return saved
    source, dest = (active, disabled) if action == "disable" else (disabled, active)
    require(not os.path.lexists(dest), "目标已存在，未覆盖")
    if action == "install":
        source = paths["bundled"] / name
        require(not os.path.lexists(disabled) and not source.is_symlink(), "请恢复已停用项目或检查仓库")
    require((source / "SKILL.md").is_file(), "找不到有效的 Skill 入口")
    dest.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    if action == "install":
        dest.symlink_to(source, target_is_directory=True)
    else:
        require(action in ("disable", "enable"), "未知操作")
        source.rename(dest)


def repair_plan(directory):
    root = Path(directory).expanduser().resolve()
    require(root.is_dir(), "请输入有效目录")
    return [name for name, kind, status, _ in catalog_rows()
            if kind == "active" and status == "失效链接"
            and not (root / name).is_symlink() and not (root / name / "SKILL.md").is_symlink()
            and (root / name / "SKILL.md").is_file()]


def repair_digest(directory, names):
    root = Path(directory).expanduser().resolve()
    digest = hashlib.sha256(os.fsencode(root))
    for name in names:
        for value in (name, os.readlink(catalogs()["active"] / name)):
            digest.update(b"\0" + os.fsencode(value))
        digest.update(hashlib.sha256((root / name / "SKILL.md").read_bytes()).digest())
    return digest.hexdigest()


def repair_group(directory, names):
    root = Path(directory).expanduser().resolve()
    done = []
    try:
        for name in names:
            done.append((name, change_skill("repair", name, root / name)))
    except BaseException:
        for name, backup in reversed(done):
            link = catalogs()["active"] / name
            if link.is_symlink() and os.readlink(link) == str(root / name):
                os.replace(backup, link)
        raise


def sources():
    groups = {}
    active = catalogs()["active"]
    for name, kind, status, linked in catalog_rows():
        if kind == "active" and linked:
            path = active / name
            parent = (path.parent / os.readlink(path)).parent.resolve()
            groups.setdefault(parent, []).append(status)
    for parent, statuses in sorted(groups.items()):
        label = hashlib.sha256(os.fsencode(parent)).hexdigest()[:8]
        revision = "不可用"
        if parent.is_dir():
            result = subprocess.run(["git", "-C", str(parent), "rev-parse", "--short=12", "HEAD"],
                                    capture_output=True, timeout=5)
            revision = result.stdout.decode().strip() if not result.returncode else "无 Git 信息"
        print("来源", label, "链接", len(statuses), "异常", len(statuses)-statuses.count("已共享"),
              "工作区版本", revision)
    return 0


def runtime_inventory():
    cfg = tomllib.loads((router.SHARED_HOME / "config.toml").read_text())
    for section in ("mcp_servers", "model_providers"):
        items = cfg.get(section, {})
        require(isinstance(items, dict), "配置格式异常")
        print(section, len(items))
        for name, item in sorted(items.items()):
            if name.isprintable() and isinstance(item, dict):
                status = "已禁用" if item.get("enabled") is False else "已配置"
                print(" ", name[:64], status)
    print("仅显示共享配置登记状态，未连接服务或读取凭据文件")
    return 0


def skills_cli(argv):
    parser = argparse.ArgumentParser(prog="codex.sh skills")
    commands = parser.add_subparsers(required=True, dest="action")
    commands.add_parser("list").add_argument("query", nargs="?", default="")
    bulk = commands.add_parser("repair-all")
    bulk.add_argument("directory")
    bulk.add_argument("--apply", action="store_true")
    bulk.add_argument("--expected", nargs="+")
    bulk.add_argument("--digest")
    commands.add_parser("sources")
    for op in ("check", "link", "disable", "enable", "install", "repair"):
        cmd = commands.add_parser(op)
        if op not in ("link", "check"):
            cmd.add_argument("name")
        if op == "repair":
            cmd.add_argument("directory")
    args = parser.parse_args(argv)
    if args.action == "sources":
        return sources()
    if args.action == "list":
        for name, kind, status, link in catalog_rows():
            if args.query.casefold() in name.casefold():
                print(status, name, "链接" if link else "目录")
        return 0
    with router.config_lock():
        if args.action == "repair-all":
            names = repair_plan(args.directory)
            if not args.apply:
                print("预览，可修复", len(names), "项 · --digest", repair_digest(args.directory, names))
                for name in names:
                    print(name)
                return 0
            require(args.expected is None or args.expected == names, "预览后匹配项已变化，请重新确认")
            require(not args.digest or args.digest == repair_digest(args.directory, names), "链接或入口已变化，请重新预览")
            repair_group(args.directory, names)
            print("已修复", len(names), "项。原链接已备份")
            return 0
        if args.action in ("check", "link"):
            links = shared_links(args.action == "link")
            for ident, status in links:
                print(f"账号 #{ident} · {status}")
            rows = catalog_rows()
            broken = sum(status in ("失效链接", "缺少入口") for _, _, status, _ in rows)
            print("共享", sum(s == "已共享" for _, _, s, _ in rows),
                  "停用", sum(s == "已停用" for _, _, s, _ in rows), "异常", broken)
            return int(any(status != "已链接" for _, status in links) or (args.action == "check" and broken))
        change_skill(args.action, args.name, getattr(args, "directory", None))
    print("共享目录已更新。请在新会话中检查加载情况。")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(skills_cli(sys.argv[1:]))
    except Problem as exc:
        sys.exit(str(exc))
    except (router.RouterError, OSError, ValueError, RuntimeError) as exc:
        sys.exit(f"无法管理共享目录（{type(exc).__name__}）")
