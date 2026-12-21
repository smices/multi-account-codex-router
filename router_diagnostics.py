"""Read-only checks. Never evaluate a user's hook command."""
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
