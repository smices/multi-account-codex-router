"""Single-request SSH worker. Standard output is reserved for the framed response."""
import contextlib
import fcntl
import hashlib
import io
import json
import os
import platform
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
from pathlib import Path

HOME = Path.home()
BASE = HOME / ".local/share/router-cluster"
BINS = BASE / "bin"
CURRENT = BASE / "current"
TOOLS = ("git", "python3", "node", "npm", "uv", "rtk", "codex", "opencode", "hapi")
LIMIT = 512 * 1024 * 1024
LEGACY_FILES = ("_codex.py", "codex.sh", "router_ops.py", "router_flow.py", "router_tui.py",
         "router_diagnostics.py", "router_cluster.py", "router_node.py", "router_wizard.py")
FILES = (*LEGACY_FILES, "router_fleet.py")


class Failure(Exception):
    pass


def ensure(ok, message):
    if not ok:
        raise Failure(message)


def command(args, *, cwd=None, timeout=60, stdin=None, env=None):
    result = subprocess.run(args, cwd=cwd, input=stdin, env=env, capture_output=True, timeout=timeout)
    ensure(result.returncode == 0, f"{Path(args[0]).name} 退出 {result.returncode}")
    return result.stdout


def versions():
    result = {}
    for tool in TOOLS:
        try:
            text = command([tool, "--version"], timeout=10).decode()
            match = re.search(r"\d+\.\d+\.\d+", text)
            result[tool] = match.group() if match else None
        except (OSError, Failure, subprocess.TimeoutExpired):
            result[tool] = None
    return result


def account_health(live=False):
    import _codex as router
    if not router.CONFIG.exists():
        return "unmanaged"
    try:
        cfg = router.validate_config(json.loads(router.CONFIG.read_text()))
        current = router.default_account_id(cfg)
        account = next((a for a in cfg["accounts"] if a["id"] == current), None)
        if not account:
            return "unknown"
        if account.get("paused"):
            return "paused"
        if live:
            from router_tui import availability
            _, details, error = router.account_status(account)
            if error:
                return "auth-error"
            if availability(details, None)[0].startswith("已耗尽"):
                return "exhausted"
        return "ready"
    except (ValueError, OSError, router.RouterError):
        return "invalid"


def doctor(live=False):
    auth = HOME / ".local/share/opencode/auth.json"
    try:
        ds = "deepseek" in json.loads(auth.read_text())
    except (OSError, ValueError):
        ds = False
    try:
        logged = subprocess.run(["codex", "login", "status"], timeout=10,
                                capture_output=True).returncode == 0
    except (OSError, subprocess.TimeoutExpired):
        logged = False
    revision = CURRENT.resolve().name if CURRENT.is_dir() else ""
    if re.fullmatch("[0-9a-f]{64}", revision):
        from router_cluster import checksum, release
        if not (CURRENT / "router_fleet.py").is_file() or checksum(release()) != revision:
            revision = "modified"
    return {"fleet_protocol": 1, "versions": versions(), "arch": platform.machine(), "os": platform.system(),
            "release": revision, "account": account_health(live),
            "codex_auth": logged, "deepseek_auth": ds, "default": (HOME / ".codex/auth.json").is_symlink(),
            "workspace": workspace().is_dir()}


def workspace():
    return HOME / "HAPI-Work"


def unpack(body, target, allowed):
    with tarfile.open(fileobj=io.BytesIO(body), mode="r:") as archive:
        for member in archive:
            ensure(member.name in allowed and member.isfile() and not member.issparse(), "无效的安装包文件")
            path = target / member.name
            with path.open("xb") as dst, archive.extractfile(member) as src:
                shutil.copyfileobj(src, dst)
            path.chmod(0o700 if member.name.endswith(".sh") or member.name in TOOLS else 0o600)


def install(body, tools=None):
    digest = hashlib.sha256(body).hexdigest()
    with tempfile.TemporaryDirectory(dir=BASE) as tmp:
        stage = Path(tmp)
        if tools:
            ensure(set(tools) <= {"rtk", "opencode", "hapi", "codex", "uv"}, "工具不受管")
            unpack(body, stage, tools)
            for tool, version in tools.items():
                exe = stage / tool
                command(["/usr/bin/codesign", "--verify", str(exe)])
                ensure(version in command([str(exe), "--version"]).decode(), "工具版本不匹配")
            BINS.mkdir(mode=0o700, exist_ok=True)
            for tool in tools:
                os.replace(stage / tool, BINS / tool)
        else:
            unpack(body, stage, FILES)
            ensure(all((stage / name).is_file() for name in FILES), "缺少 Router 文件")
            command(["bash", "-n", "codex.sh"], cwd=stage)
            command([sys.executable, "-B", "-c",
                     "import curses,tomllib,router_cluster,router_wizard,router_flow,router_diagnostics"], cwd=stage)
            dest = BASE / digest
            if not dest.exists():
                stage.rename(dest)
            else:
                ensure(all((dest / f).read_bytes() == (stage / f).read_bytes() for f in FILES),
                       "已安装的版本内容有偏差")
            link = BASE / ("next-" + str(os.getpid()))
            link.symlink_to(dest.name)
            os.replace(link, CURRENT)
    return {"installed": digest}


def git(repo, *args):
    return command(["git", "-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "commit.gpgsign=false",
                    "-c", "user.name=Router Worker", "-c", "user.email=worker@localhost", *args],
                   cwd=repo, timeout=180).strip()


def checkout(repo, blob, sha):
    ensure(re.fullmatch("[0-9a-f]{40}|[0-9a-f]{64}", sha), "无效提交")
    archive = repo.parent / (repo.name + ".bundle")
    archive.write_bytes(blob)
    try:
        repo.mkdir(mode=0o700)
        git(repo, "init", "-q")
        git(repo, "bundle", "verify", str(archive))
        git(repo, "fetch", "--no-tags", str(archive), "HEAD")
        ensure(git(repo, "rev-parse", "FETCH_HEAD").decode() == sha, "检出版本不符")
        git(repo, "checkout", "--detach", sha)
    finally:
        archive.unlink(missing_ok=True)


def project_command(repo, args, timeout, *, network=False):
    # Restrict inherited secrets even for dependency installers. On macOS also
    # confine writes and block network access during tests.
    with tempfile.TemporaryDirectory() as tmp:
        env = {k: os.environ[k] for k in ("PATH", "LANG", "LC_ALL") if k in os.environ}
        env.update(HOME=tmp, TMPDIR=tmp, CI="1", GIT_CONFIG_NOSYSTEM="1",
                   GIT_CONFIG_GLOBAL="/dev/null", GIT_TERMINAL_PROMPT="0")
        if sys.platform == "darwin":
            profile = """(version 1)
(allow default)
(deny file-write* (require-not (subpath (param "WORK"))) (with no-log))
(allow file-write* (subpath (param "TEMP")) (literal "/dev/null"))
(deny file-read* (subpath (param "USER")))
(allow file-read* (subpath (param "WORK")) (subpath (param "TEMP")))
(deny process-exec (subpath "/usr/bin/osascript"))
(deny mach-lookup (global-name "com.apple.securityd"))"""
            if not network:
                profile += "\n(deny network*)"
            args = ["/usr/bin/sandbox-exec", "-D", "WORK=" + str(repo.resolve()),
                    "-D", "TEMP=" + str(Path(tmp).resolve()), "-D", "USER=" + str(HOME.resolve()),
                    "-p", profile, *args]
        return command(args, cwd=repo, timeout=timeout, env=env)


SECRET = re.compile(rb"-----BEGIN (?:[A-Z0-9 ]+ )?PRIVATE KEY-----|(?:sk-|ghp_|github_pat_|AKIA)[A-Za-z0-9_-]{16,}|(?:password|api[_-]?key|access[_-]?token)\s*[:=]\s*[\"']?[A-Za-z0-9_+/.-]{12,}", re.I)


def inspect_changes(repo):
    names = git(repo, "diff", "--cached", "--name-only", "--no-renames", "-z").split(b"\0")
    ensure(any(names), "未生成改动")
    for name in names:
        ensure(not re.search(rb"(^|/)(\.env($|\.)|auth\.json$|\.ssh/|id_(rsa|ed25519)|credentials[^/]*|.*\.(pem|key|p12)$)", name, re.I),
               "候选提交含潜在敏感文件，拒绝传输")
    changes = git(repo, "diff", "--cached", "--no-ext-diff", "--no-textconv", "--no-renames", "-U0")
    ensure(not any(SECRET.search(line) for line in changes.splitlines() if line.startswith(b"+")),
           "候选内容疑似包含凭据，拒绝传输")


def sanitized(findings):
    output = []
    for item in findings[:10]:
        detail = " ".join(item["detail"].split())
        if SECRET.search(detail.encode()) or re.search(r"(/Users/|/home/|bearer |://[^ ]+@|[\w-]{40,})", detail, re.I):
            detail = "内容可能敏感，请人工检查"
        output.append({"severity": item["severity"], "detail": "".join(c for c in detail if c.isprintable())[:240]})
    return output


PROTECTED = ("scripts/verify", "scripts/agent-setup", "package-lock.json", "uv.lock",
             ":(glob)**/package-lock.json", ":(glob)**/uv.lock")


def prepare(repo, offline):
    if offline:
        return "fixture"
    entry = repo / "scripts/agent-setup"
    if entry.exists():
        ensure(entry.resolve().is_relative_to(repo.resolve()) and os.access(entry, os.X_OK),
               "项目准备脚本不可用")
        project_command(repo, [str(entry)], timeout=300, network=True)
        method = "agent-setup"
    else:
        methods = []
        if (repo / "uv.lock").is_file():
            project_command(repo, ["uv", "sync", "--locked"], timeout=300, network=True)
            methods.append("uv")
        for directory in (".", "frontend", "web", "backend", "api", "server"):
            child = repo / directory
            if not child.is_symlink() and (child / "package-lock.json").is_file():
                prefix = [] if directory == "." else ["--prefix", directory]
                project_command(repo, ["npm", "ci", *prefix, "--ignore-scripts", "--no-audit", "--no-fund"],
                                timeout=300, network=True)
                methods.append("npm" if not prefix else "npm/" + directory)
        method = "+".join(methods) or "none"
    ensure(not git(repo, "status", "--porcelain"), "安装依赖改变源码或生成未忽略文件，已停止")
    return method


def verify(repo, level):
    entry = repo / "scripts/verify"
    ensure(entry.is_file() and entry.resolve().is_relative_to(repo.resolve())
           and os.access(entry, os.X_OK), "缺少可执行的 scripts/verify")
    git(repo, "diff", "--check", "HEAD")
    try:
        project_command(repo, [str(entry), level], timeout=600)
    except Failure:
        raise Failure(level + " 验证失败") from None


def audit(repo, prompt, request):
    import router_flow as flow
    if request["reviewer"] == "codex":
        return flow.model(repo, None, prompt, True, time.monotonic() + 1200,
                          None, {"tokens": 0}, native=True)
    name = request["reviewer"]
    ensure(re.fullmatch(r"deepseek/[a-zA-Z0-9._-]+", name), "不支持的审核模型")
    ensure(doctor()["deepseek_auth"], "DeepSeek 尚未配置")
    payload = prompt + "\n仅输出符合下列 schema 的 JSON：" + json.dumps(flow.SCHEMA)
    raw = command(["opencode", "run", "--agent", "plan", "--model", name, payload],
                  cwd=repo, timeout=1200)
    return json.loads(raw)


def job(req, blob):
    import router_flow as flow
    token = req["job"]
    ensure(re.fullmatch("[0-9a-f]{16}", token), "任务编号错误")
    ensure(workspace().is_dir() and not workspace().is_symlink(), "工作区不可用")
    root = workspace() / "RouterTasks"
    ensure(not root.is_symlink(), "拒绝符号链接工作区")
    root.mkdir(mode=0o700, exist_ok=True)
    repo = root / (token + "-" + req["op"])
    ensure(not repo.exists() and not repo.is_symlink(), "任务目录已占用")
    checkout(repo, blob, req["sha"])
    goal = req["goal"]
    base = req["base"]
    ensure(re.fullmatch(r"[0-9a-f]{40}", base), "无效基准")
    if req["op"] == "develop":
        if req.get("revision"):
            ensure(git(repo, "rev-parse", "HEAD^").decode() == base, "整改基准不一致")
        else:
            ensure(base == req["sha"], "开发基准不一致")
        deps = prepare(repo, req["offline"])
        if req.get("revision"):
            git(repo, "reset", "--soft", base)
        if req["offline"]:
            (repo / "fixture.txt").write_text("ready\n")
            if req.get("chain") or req.get("revision"):
                (repo / ("step-" + token)).write_text("ready\n")
        else:
            flow.model(repo, None, "仅修改当前任务项目文件，保留验证入口。禁止提交、部署、推送和访问凭据。\n" + goal,
                       False, time.monotonic() + 1200, None, {"tokens": 0}, native=True)
        ensure(git(repo, "rev-parse", "HEAD").decode() == base, "基准已改变")
        ensure(not git(repo, "diff", "--name-only", "HEAD", "--", *PROTECTED), "验证入口已修改")
        git(repo, "add", "-A")
        ensure(not git(repo, "diff", "--cached", "--name-only", "--", *PROTECTED), "依赖或验证入口已修改，需人工审核")
        inspect_changes(repo)
        before = flow.fingerprint(repo)
        verify(repo, "quick")
        ensure(before == flow.fingerprint(repo), "验证改变了文件")
        git(repo, "commit", "-qm", "Candidate " + token)
        sha = git(repo, "rev-parse", "HEAD").decode()
        bundle = git_bundle(repo)
        return {"sha": sha, "quick": True, "deps": deps}, bundle
    sha = req["sha"]
    ensure(git(repo, "rev-parse", "HEAD^").decode() == base, "候选提交的父版本不符")
    ensure(not git(repo, "diff", "--name-only", base, "HEAD", "--", *PROTECTED), "依赖或验证入口已变化")
    deps = prepare(repo, req["offline"])
    ensure(git(repo, "rev-parse", "HEAD").decode() == sha, "项目准备改变审核版本")
    git(repo, "diff", "--check", base, sha)
    ensure(git(repo, "write-tree") == git(repo, "rev-parse", sha + "^{tree}"), "树不一致")
    before = flow.fingerprint(repo)
    verify(repo, "full")
    if req["offline"]:
        ensure((repo / "fixture.txt").read_text() == "ready\n", "演练断言失败")
        report = {"pass": True, "findings": []}
    else:
        report = audit(repo, "仅只读审查 git diff HEAD^ HEAD 的改动，核对以下需求，不修改代码。"
                       "未满足需求或无法确认时 pass=false，禁止返回机密信息。\n" + goal, req)
    ensure(before == flow.fingerprint(repo), "审查或验证改变了被审内容")
    passed = flow.validate_review(report)
    return {"sha": sha, "full": True, "deps": deps, "passed": passed, "findings": len(report["findings"]),
            "details": sanitized(report["findings"])}, b""


def git_bundle(repo):
    with tempfile.TemporaryDirectory() as tmp:
        dest = Path(tmp) / "job.bundle"
        git(repo, "bundle", "create", str(dest), "HEAD")
        ensure(dest.stat().st_size <= LIMIT, "代码包超过 512 MiB")
        return dest.read_bytes()


def handle(req, blob):
    op = req["op"]
    if "--peer" in sys.argv[1:]:
        ensure(op in ("fleet-probe", "develop", "review"), "连接仅限任务执行")
    if op.startswith("fleet-"):
        import router_fleet as fleet
        return fleet.control(req, blob)
    if op == "doctor":
        return doctor(req.get("live", False)), b""
    if op == "install":
        return install(blob, req.get("tools")), b""
    ensure(op in ("develop", "review"), "未知操作")
    from router_cluster import checksum, release
    ensure(CURRENT.resolve().name == req["release"] == checksum(release()), "节点版本已变化")
    if not req["offline"]:
        ensure(account_health() not in ("paused", "invalid", "unknown"), "默认账号不可用")
    import router_fleet as fleet
    with fleet.awake():
        if req.get("receipt"):
            return fleet.recorded(req, blob)
        return job(req, blob)


def main():
    os.umask(0o077)
    BASE.mkdir(parents=True, exist_ok=True)
    os.environ["PATH"] = f"{BINS}:{HOME}/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
    os.environ["CODEX_ROUTER_PYTHON"] = sys.executable
    result, blob = {}, b""
    try:
        req = json.loads(sys.stdin.buffer.readline(32768))
        size = req["size"]
        ensure(type(size) is int and 0 <= size <= LIMIT, "传输大小无效")
        body = sys.stdin.buffer.read(size)
        ensure(len(body) == size and hashlib.sha256(body).hexdigest() == req["sum"], "传输校验失败")
        with (BASE / "node.lock").open("a") as lock, contextlib.redirect_stdout(sys.stderr):
            if req["op"] not in ("doctor","fleet-probe","fleet-status","fleet-result","fleet-enqueue"):
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            result, blob = handle(req, body)
    except BlockingIOError:
        result = {"error": "节点忙，请稍后重试"}
    except Failure as exc:
        result = {"error": str(exc)}
    except Exception as exc:
        result = {"error": "节点执行失败 " + type(exc).__name__}
    result["size"] = len(blob)
    result["sum"] = hashlib.sha256(blob).hexdigest()
    sys.stdout.buffer.write(json.dumps(result).encode() + b"\n" + blob)


if __name__ == "__main__":
    sys.modules["router_node"] = sys.modules[__name__]
    main()
