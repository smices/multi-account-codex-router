"""Password-protected task records. SQLite receives only authenticated ciphertext."""

import argparse
import base64
import getpass
import hashlib
import json
import os
import secrets
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
import warnings
from contextlib import closing, contextmanager
from pathlib import Path

import _codex as router
from router_ops import Problem, require

CORE = Path(__file__).resolve().with_name(".router-core")
LOCKED = "新任务已锁定，请在本机终端运行 codex.sh vault unlock"
MARKER = "Router encrypted task v1\n"


def path(name):
    return router.ROOT / "private" / name


def enabled():
    return any(os.path.lexists(path(n)) for n in ("tasks.sqlite3", ".vault-required"))


def private_root():
    router.ensure_root()
    root = path("")
    root.mkdir(mode=0o700, exist_ok=True)
    s = root.lstat()
    require(
        not root.is_symlink() and s.st_uid == os.getuid() and not s.st_mode & 0o077,
        "Router 数据目录必须由本人独占，请检查目录权限",
    )


def encode(data):
    return base64.b64encode(data).decode("ascii")


def request(op, name="", data=b""):
    private_root()
    try:
        with socket.socket(socket.AF_UNIX) as conn:
            conn.settimeout(12)
            conn.connect(str(path(".vault.sock")))
            conn.sendall(
                json.dumps({"Op": op, "ID": name, "Data": encode(data)}).encode()
                + b"\n"
            )
            with conn.makefile("rb") as stream:
                response = stream.readline(64 << 20)
            require(response, "加密记录认证失败，已停止读写")
            result = json.loads(response)
            return result if op == "lock" else base64.b64decode(result, validate=True)
    except (ValueError, OSError) as exc:
        raise Problem(LOCKED) from exc


@contextmanager
def database():
    private_root()
    db = path("tasks.sqlite3")
    require(
        db.is_file()
        and not db.is_symlink()
        and db.stat().st_uid == os.getuid()
        and not db.stat().st_mode & 0o077,
        "加密库缺失或权限异常，请检查 vault status",
    )
    try:
        with closing(sqlite3.connect(db.as_uri() + "?mode=rw", uri=True)) as conn, conn:
            conn.execute("PRAGMA trusted_schema=OFF")
            yield conn
    except sqlite3.Error as exc:
        raise Problem("加密库异常，已停止读写") from exc


def header(conn):
    row = conn.execute("SELECT salt, proof FROM header WHERE version=1").fetchone()
    require(row and len(row[0]) == 32 and len(row[1]) == 28, "加密库头异常")
    return row


def check(conn):
    salt, proof = header(conn)
    require(
        request("open", "header", conn.execute("SELECT test FROM header").fetchone()[0])
        == salt + proof,
        "加密库与当前密码会话不匹配",
    )


def unlocked():
    if not enabled():
        return False
    try:
        with database() as conn:
            check(conn)
        return True
    except Problem:
        return False


def lock():
    if path(".vault.sock").exists():
        require(request("lock"), "锁定失败")
        for _ in range(50):
            if not path(".vault.sock").exists():
                return
            time.sleep(0.02)
        raise Problem("尚未完成锁定")


def start(password, create=False):
    private_root()
    require(
        len(password) >= 6 and len(password.encode()) <= 4096,
        "请使用至少 6 个字符的独立密码",
    )
    require(not create or not enabled(), "已启用加密，不能重新初始化")
    if create:
        salt, proof = secrets.token_bytes(32), b""
    else:
        with database() as conn:
            salt, proof = header(conn)
    sock = path(".vault.sock")
    if sock.exists():
        require(sock.is_socket() and not sock.is_symlink(), "解锁服务路径异常")
        try:
            with socket.socket(socket.AF_UNIX) as c:
                c.settimeout(1)
                c.connect(str(sock))
        except ConnectionRefusedError:
            sock.unlink()
        else:
            raise Problem("解锁服务正在运行，请先检查 vault status")
    proc = subprocess.Popen(
        [CORE, "vault-agent"],
        cwd=path(""),
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL,
        start_new_session=True,
        env={"HOME": str(Path.home()), "PATH": "/usr/bin:/bin"},
    )
    try:
        with proc.stdin, proc.stdout:
            proc.stdin.write(
                json.dumps(
                    {
                        "Password": password,
                        "Salt": encode(salt),
                        "Check": encode(proof),
                        "Create": create,
                    }
                ).encode()
                + b"\n"
            )
            proc.stdin.close()
            response = proc.stdout.readline(512)
        require(response, "密码不正确或解锁服务不可用")
        if create:
            proof = base64.b64decode(json.loads(response), validate=True)
            test = request("seal", "header", salt + proof)
            with tempfile.TemporaryDirectory(dir=path("")) as folder:
                source = Path(folder) / "tasks.sqlite3"
                source.touch(mode=0o600)
                with closing(sqlite3.connect(source)) as conn, conn:
                    conn.execute(
                        "CREATE TABLE header(version INTEGER PRIMARY KEY,salt BLOB,proof BLOB,test BLOB)"
                    )
                    conn.execute(
                        "INSERT INTO header VALUES(1,?,?,?)", (salt, proof, test)
                    )
                    conn.execute(
                        "CREATE TABLE records(name TEXT PRIMARY KEY, value BLOB NOT NULL)"
                    )
                    check(conn)
                os.link(source, path("tasks.sqlite3"))
        with database() as conn:
            check(conn)
        path(".vault-required").touch(mode=0o600, exist_ok=True)
        path(".setup").unlink(missing_ok=True)
        return proc
    except BaseException:
        proc.terminate()
        proc.wait(timeout=3)
        raise


def record_id(file):
    return hashlib.sha256(str(file.relative_to(router.ROOT)).encode()).hexdigest()


def read(file, default=None):
    name = record_id(file)
    with database() as conn:
        check(conn)
        row = conn.execute("SELECT value FROM records WHERE name=?", (name,)).fetchone()
        if row is None:
            require(default is not None, "加密记录缺失")
            return default
        return json.loads(request("open", name, row[0]))


def write(file, data):
    name = record_id(file)
    plain = json.dumps(data, ensure_ascii=False).encode()
    require(len(plain) < 40 << 20, "任务记录过大")
    with database() as conn:
        check(conn)
        blob = request("seal", name, plain)
        conn.execute("INSERT OR REPLACE INTO records VALUES(?,?)", (name, blob))


def projects():
    with database() as conn:
        check(conn)
        for name, blob in conn.execute("SELECT name,value FROM records"):
            data = json.loads(request("open", name, blob))
            if "tasks" in data:
                yield name, data["tasks"]


def project(file, legacy):
    protected = read(file, {})
    require(
        not legacy["tasks"].keys() & protected.get("tasks", {}).keys(),
        "任务编号冲突，已停止",
    )
    return {
        **legacy,
        **protected,
        "tasks": {**legacy["tasks"], **protected.get("tasks", {})},
    }


def save_project(file, data):
    # IDs present before activation stay in the legacy file. Never append new IDs to it.
    old = json.loads(file.read_text()) if file.exists() else {"tasks": {}}
    existing = {k: data["tasks"][k] for k in old["tasks"]}
    private = {k: v for k, v in data["tasks"].items() if k not in existing}
    changed = {k: v for k, v in data.items() if k != "tasks" and v != old.get(k)}
    write(file, dict(changed, tasks=private))
    if existing != old["tasks"]:
        router._atomic_write(
            file,
            json.dumps(dict(old, tasks=existing), ensure_ascii=False) + "\n",
            0o600,
        )


def prompt(label):
    require(sys.stdin.isatty(), "请直接在交互式终端输入密码")
    with warnings.catch_warnings():
        warnings.simplefilter("error", getpass.GetPassWarning)
        return getpass.getpass(label)


def main(argv):
    p = argparse.ArgumentParser(prog="codex.sh vault")
    p.add_argument("action", choices=["enable", "unlock", "lock", "check", "status"])
    action = p.parse_args(argv).action
    if action == "status":
        print(
            "新任务加密 · "
            + (
                "已解锁"
                if unlocked()
                else "已锁定"
                if enabled()
                else "待设置密码"
                if path(".setup").exists()
                else "未启用"
            )
        )
    elif action == "check":
        with database() as conn:
            check(conn)
            require(
                conn.execute("PRAGMA integrity_check").fetchone() == ("ok",),
                "加密库损坏",
            )
            count = 0
            for key, blob in conn.execute("SELECT name,value FROM records"):
                json.loads(request("open", key, blob))
                count += 1
            print("加密记录校验通过", count)
    elif action == "lock":
        with router.config_lock():
            lock()
        print("已锁定")
    elif unlocked():
        print("本机已解锁")
    else:
        create = action == "enable" or (path(".setup").is_file() and not enabled())
        require(
            create != enabled(), "首次请使用 vault enable，已有密码请使用 vault unlock"
        )
        if create:
            print(
                "仅加密 Router 新任务，保留旧数据。忘记密码无法恢复。请使用至少 6 个字符。"
            )
        password = prompt("独立密码（输入不回显）: ")
        if create:
            require(password == prompt("再次输入独立密码: "), "两次密码不一致")
        with router.config_lock():
            start(password, create)
        print("已解锁，本机各终端共享。离开时可用 codex.sh vault lock 锁定。")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except (
        Problem,
        OSError,
        ValueError,
        sqlite3.Error,
        getpass.GetPassWarning,
        EOFError,
        KeyboardInterrupt,
    ) as exc:
        print(
            str(exc) if isinstance(exc, Problem) else "密码操作已中止或存储不可用",
            file=sys.stderr,
        )
        sys.exit(1)
