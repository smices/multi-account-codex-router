import contextlib
import io
import json
import os
import secrets
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import test_router_flow as flow
import test_router_ops as base

import _codex as router
import router_local as local
import router_ops as ops
import router_vault as vault
import router_wizard


class LocalTests(unittest.TestCase):
    setUp = base.RouterOpsTests.setUp
    git = base.RouterOpsTests.git
    executable = base.RouterOpsTests.executable
    accounts = base.RouterOpsTests.accounts
    cli = base.RouterOpsTests.cli
    prepare = flow.FlowTests.prepare

    @classmethod
    def setUpClass(cls):
        if not vault.CORE.is_file() and shutil.which("go"):
            tmp = tempfile.TemporaryDirectory()
            cls.addClassCleanup(tmp.cleanup)
            binary = Path(tmp.name) / "router-core"
            subprocess.run(
                ["go", "build", "-trimpath", "-o", binary, "./cmd/router-core"],
                cwd=base.PROJECT,
                check=True,
            )
            cls.enterClassContext(patch.object(vault, "CORE", binary))

    def protect(self, password=None):
        if not vault.CORE.is_file():
            self.skipTest("Go required for password agent")
        self.enterContext(patch.object(router, "ROOT", self.root))
        self.enterContext(patch.object(router, "CONFIG", self.root / "config.json"))
        self.enterContext(patch.object(router, "LOCK", self.root / "config.lock"))
        self.password = password or secrets.token_urlsafe(24)
        self.proc = vault.start(self.password, create=True)
        self.addCleanup(self.stop_agent)

    def stop_agent(self):
        if self.proc.poll() is None:
            vault.lock()
            self.proc.wait(timeout=3)

    def test_six_character_unlock_and_missing_database(self):
        self.protect(str(100000 + secrets.randbelow(900000)))
        self.stop_agent()
        with self.assertRaises(ops.Problem):
            vault.start(secrets.token_hex(3)[:5])
        self.assertTrue(vault.enabled())
        self.proc = vault.start(self.password)
        self.assertTrue(vault.unlocked())
        vault.path("tasks.sqlite3").rename(vault.path("removed"))
        self.assertTrue(ops.protected())
        self.cli("tasks", "add", "must not leak", status=1)
        self.assertFalse(list((self.root / "projects").glob("*.json")))

    def test_selector_no_ssh_input(self):
        with (
            patch.object(
                local.cluster, "registry", return_value={"a": "ignored", "b": "ignored"}
            ),
            patch.object(local.cluster, "preflight") as preflight,
            patch("builtins.input", return_value="2"),
        ):
            local.machines()
            preflight.assert_called_once_with(["b"])
            with patch.object(router_wizard, "choose", return_value="a"):
                self.assertEqual(
                    router_wizard.build(None, "status"), ["status", "--node", "a"]
                )
        self.assertEqual(local.assign({2: 80, 1: 10, 3: 0}), (2, 1))
        self.assertEqual(local.assign({1: 50}), (1, 1))
        self.assertIsNone(local.assign({1: 0}))
        self.assertIsNone(local.assign({1: 60, 2: 0}, review=2))
        with patch("os.getloadavg", return_value=(9999, 0, 0)):
            self.assertTrue(local.resource_wait())

    def test_ciphertext_lock_restart_and_tamper(self):
        self.prepare()
        (file,) = (self.root / "projects").glob("*.json")
        old = file.read_bytes()
        self.protect()
        self.cli("tasks", "add", "private-marker", "--accept", "secret-check")
        self.assertIn("private-marker", self.cli("tasks", "list"))
        self.assertEqual(file.read_bytes(), old)
        self.assertNotIn(b"private-marker", vault.path("tasks.sqlite3").read_bytes())
        self.assertNotIn(b"secret-check", vault.path("tasks.sqlite3").read_bytes())
        self.assertIn("通过", self.cli("vault", "check"))
        self.stop_agent()
        self.cli("tasks", "add", "never-plaintext", status=1)
        self.assertIn("等待解锁", self.cli("local", "status"))
        with self.assertRaises(ops.Problem):
            vault.start(secrets.token_urlsafe(24))
        self.proc = vault.start(self.password)
        self.assertIn("private-marker", self.cli("tasks", "show", "2"))
        self.assertEqual(file.read_bytes(), old)
        with vault.database() as conn:
            conn.execute("UPDATE records SET value=randomblob(40)")
        self.cli("tasks", "list", status=1)
        self.cli("vault", "check", status=1)
        self.assertEqual(file.read_bytes(), old)

    def test_local_queue_and_recovery(self):
        self.prepare()
        self.protect()
        self.cli("tasks", "add", "private-marker")
        self.cli("local", "enqueue", "2", "--execute")
        self.assertFalse((self.home / "calls").exists())
        self.assertIn("queued", self.cli("local", "status"))
        with (
            patch.dict(os.environ, self.env),
            patch.object(local, "accounts", return_value={2: 90, 1: 10}),
            patch.object(local, "resource_wait", return_value="busy") as wait,
        ):
            self.assertEqual(local.tick(), "busy")
            wait.return_value = ""
            _, file, key, _item = next(local.records())
            local.flow.update(file, key, phase="starting")
            self.assertEqual(local.tick(), "已处理一项")
            self.assertEqual(local.tick(), "空闲")
            _, _, _, updated = next(local.records())
            self.assertEqual(
                (updated["account"], updated["review_account"], updated["phase"]),
                (2, 1, "ready"),
            )
            self.assertEqual(updated["recoveries"], 1)
            calls = (self.home / "calls").read_text().splitlines()
            self.assertEqual(len(calls), 2)
            self.assertIn("workspace-write", calls[0])
            self.assertIn("read-only", calls[1])
            self.assertEqual((self.repo / "main.txt").read_text(), "old")
            self.cli("gate", "--task", "2", "--release")
            self.cli("tasks", "add", "second")
            self.cli("local", "enqueue", "3", "--execute")
            self.cli("tasks", "pause", "3")
            self.assertEqual(local.tick(), "空闲")
            self.assertEqual(len((self.home / "calls").read_text().splitlines()), 2)

    def test_encrypted_batch_and_no_ssh_on_local_board(self):
        self.protect()
        path = self.root / "cluster" / "batches" / "fixture" / "state.json"
        ops.save(path, {"jobs": [{"goal": "protected"}]})
        self.assertEqual(ops.read_json(path)["jobs"][0]["goal"], "protected")
        self.assertEqual(path.read_text(), vault.MARKER)
        self.executable(self.home / "ssh", 'touch "$HOME/unexpected"; exit 1')
        (self.root / "cluster" / "nodes.json").write_text(
            '{"test":"demo@example.invalid"}'
        )
        board = json.loads(self.cli("local", "status", "--json"))
        self.assertEqual([n["name"] for n in board["nodes"]], ["本机"])
        self.assertFalse((self.home / "unexpected").exists())

    def test_single_account_and_duplicate_worker(self):
        self.prepare()
        self.protect()
        self.cli("tasks", "add", "one")
        self.cli("local", "enqueue", "2", "--execute")
        _, file, key, _item = next(local.records())
        with (
            patch.dict(os.environ, self.env),
            patch.object(local, "resource_wait", return_value=""),
            patch.object(local, "accounts", return_value={1: 0}) as accounts,
        ):
            self.assertIn("等待", local.tick())
            self.assertFalse((self.home / "calls").exists())
            accounts.return_value = {1: 75}
            with local.flow.exclusive(file, key):
                self.assertEqual(local.tick(), "运行中")
            self.assertEqual(local.tick(), "已处理一项")
            _, _, _, task = next(local.records())
            self.assertEqual(
                (task["account"], task["review_account"], task["phase"]),
                (1, 1, "ready"),
            )
            self.assertEqual(len((self.home / "calls").read_text().splitlines()), 2)

    def test_changed_tree_does_not_resume(self):
        self.prepare()
        self.protect()
        self.cli("tasks", "add", "one")
        self.cli("worktree", "create", "2")
        self.cli("local", "enqueue", "2", "--execute")
        _root, file, key, _ = next(local.records())
        tree, _ = local.flow.tree_info(file, key)
        local.flow.update(
            file, key, phase="editing", snapshot=local.flow.fingerprint(tree)
        )
        (tree / "extra").write_text("unconfirmed")
        with (
            patch.dict(os.environ, self.env),
            patch.object(local, "resource_wait", return_value=""),
            patch.object(local, "accounts", return_value={1: 70}),
        ):
            self.assertEqual(local.tick(), "任务阻塞")
        self.assertFalse((self.home / "calls").exists())
        self.assertEqual((tree / "extra").read_text(), "unconfirmed")
        self.assertIn("blocked", self.cli("tasks", "show", key))

    def test_one_unreachable_does_not_hide_the_other(self):
        c = local.cluster

        def rpc(name, *args):
            if name == "a":
                raise ops.Problem("offline")
            return {
                "os": c.platform.system(),
                "arch": c.platform.machine(),
                "versions": {},
                "release": c.checksum(b"packet"),
                "workspace": True,
                "codex_auth": True,
                "deepseek_auth": False,
            }, b""

        with (
            patch.object(c, "baseline", return_value={}),
            patch.object(c, "release", return_value=b"packet"),
            patch.object(c, "rpc", side_effect=rpc),
            contextlib.redirect_stdout(io.StringIO()) as out,
            self.assertRaises(ops.Problem),
        ):
            c.preflight(["a", "b"])
        self.assertIn("a 离线", out.getvalue())
        self.assertIn("b 已对齐", out.getvalue())
