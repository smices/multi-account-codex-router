import argparse
import json
import os
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stdout
from io import StringIO
from pathlib import Path
from unittest.mock import patch

import router_ops as ops

PROJECT = Path(__file__).resolve().parents[1]


class RouterOpsTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.home = Path(tmp.name)
        self.repo = self.home / "work"
        self.repo.mkdir()
        self.root = self.home / ".codex-router"
        self.env = {**os.environ, "HOME": str(self.home), "CODEX_ROUTER_PYTHON": sys.executable,
                    "PATH": f"{self.home}:{os.environ['PATH']}"}
        for key in ("CODEX_ROUTER_SCRIPT", "CODEX_ROUTER_SHARED_PATHS", "CODEX_ROUTER_DISABLE_SHARED"):
            self.env.pop(key, None)
        self.executable(self.home / "codex", 'printf "%s\\n" "$@"')
        self.git("init", "-q")
        self.git("commit", "--allow-empty", "-qm", "initial")

    def git(self, *args):
        subprocess.run(["git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
                        "-c", "commit.gpgSign=false", *args], env=self.env, cwd=self.repo, check=True)

    def executable(self, path, source):
        path.write_text("#!/bin/sh\n" + source + "\n")
        path.chmod(0o700)

    def cli(self, *args, status=0):
        p = subprocess.run(["bash", str(PROJECT / "codex.sh"), *args], cwd=self.repo,
                           env=self.env, text=True, capture_output=True, timeout=10)
        self.assertEqual(p.returncode, status, p.stderr + p.stdout)
        return p.stdout

    def accounts(self):
        homes = [self.root / f"account-{n}" for n in (1, 2)]
        shared = self.root / "shared"
        shared.mkdir(parents=True)
        (shared / "config.toml").write_text("")
        (shared / "hooks.json").write_text(json.dumps(
            {"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "true"}]}]}}))
        for h in homes:
            h.mkdir()
            (h / "auth.json").touch()
            (h / "config.toml").symlink_to(shared / "config.toml")
        (self.root / "config.json").write_text(json.dumps(
            {"accounts": [{"id": n, "home": str(h)} for n, h in enumerate(homes, 1)]}))
        return homes

    def test_doctor_and_hooks(self):
        a, b = self.accounts()
        before = (self.root / "config.json").read_bytes()
        self.assertIn("Hooks", self.cli("doctor", "--all", status=1))
        self.assertFalse((a / "hooks.json").exists())
        (b / "hooks.json").write_text("independent")
        self.cli("doctor", "--all", "--sync-hooks", status=1)
        self.assertFalse((a / "hooks.json").exists())
        self.assertEqual((b / "hooks.json").read_text(), "independent")
        (b / "hooks.json").unlink()
        self.cli("doctor", "--all", "--sync-hooks")
        self.assertTrue((a / "hooks.json").samefile(b / "hooks.json"))
        self.assertIn("新增 Hooks 链接 0", self.cli("doctor", "--all", "--sync-hooks"))
        self.assertNotIn(str(self.home), self.cli("-a", "2", "doctor"))
        self.assertEqual(before, (self.root / "config.json").read_bytes())

    def test_help_and_missing_config(self):
        for command in ("doctor", "tasks", "metrics", "verify", "runners", "resume-task"):
            self.assertIn("usage:", self.cli(command, "--help"))
        self.cli("doctor", status=1)
        self.assertFalse(self.root.exists())

    def test_verify_failure_and_metrics(self):
        self.cli("verify", status=1)
        script = self.repo / "scripts/verify"
        script.parent.mkdir()
        script.symlink_to(self.home / "codex")
        self.cli("verify", status=1)
        script.unlink()
        self.executable(script, 'echo "$1"; test "$1" = quick || exit 17')
        self.assertIn("quick", self.cli("verify"))
        self.cli("verify", "full", status=17)
        stats = self.cli("metrics")
        self.assertIn("verify-full 退出成功 0/1", stats)
        self.assertIn("verify-quick 退出成功 1/1", stats)

    def test_review_uses_new_read_only_process(self):
        self.accounts()
        out = self.cli("review").splitlines()
        self.assertIn("read-only", out)
        self.assertEqual(out[-2:], ["review", "--uncommitted"])
        self.assertEqual(self.cli("review", "--base", "main").splitlines()[-2:], ["--base", "main"])

    def test_checkpoints_are_local_and_require_explicit_run(self):
        self.accounts()
        self.cli("tasks", "add", "inspect docs")
        self.assertIn("inspect docs", self.cli("tasks"))
        self.assertNotIn("cli_auth", self.cli("resume-task", "1"))
        self.assertIn("cli_auth", self.cli("resume-task", "1", "--run"))
        (self.repo / "dirty").touch()
        self.cli("resume-task", "1", "--run", status=1)
        self.git("commit", "--allow-empty", "-qm", "later")
        self.cli("resume-task", "1", status=1)
        self.cli("tasks", "update", "1", "inspect tests")
        self.assertIn("inspect tests", self.cli("resume-task", "1"))
        self.cli("tasks", "done", "1")
        self.assertFalse(self.cli("tasks").strip())
        self.cli("resume-task", "1", status=1)
        data, = (self.root / "projects").glob("*.json")
        self.assertEqual(data.stat().st_mode & 0o777, 0o600)
        self.assertNotIn("inspect", data.read_text())

    def test_runner_baseline_catches_missing_root_offline_and_rpc_failure(self):
        roots = ["/alpha", "/beta"]
        machines = [{"id": "secret-machine", "metadata": {"workspaceRoots": roots}},
                    {"id": "other", "metadata": {"workspaceRoots": ["/gamma"]}}]
        def call(path, body=None):
            if path == "machines":
                return {"machines": machines}
            if body["path"] == "/broken":
                raise TimeoutError
            return {"success": True}

        out = StringIO()
        args = argparse.Namespace(save_baseline=True)
        with patch.object(ops.router, "ROOT", self.root), patch.object(ops, "hub_api", return_value=call), redirect_stdout(out):
            self.assertEqual(ops.runners(args), 0)
            roots.pop()
            with self.assertRaises(ops.Problem):
                ops.runners(args)
            args.save_baseline = False
            self.assertEqual(ops.runners(args), 1)
            roots.append("/beta")
            roots.append("/broken")
            self.assertEqual(ops.runners(args), 1)
            roots.pop()
            machines.pop()
            self.assertEqual(ops.runners(args), 1)
        for text in [out.getvalue(), (self.root / "runner-baseline.json").read_text()]:
            self.assertNotIn("secret-machine", text)
            self.assertNotIn("/alpha", text)

    def test_invalid_hooks_never_create_links(self):
        a, _ = self.accounts()
        (self.root / "shared/hooks.json").write_text('{"hooks":{"Stop":[]}}')
        self.cli("doctor", "--all", "--sync-hooks", status=1)
        self.assertFalse((a / "hooks.json").is_symlink())

    def test_branch_change_at_same_commit_blocks_resume(self):
        self.cli("tasks", "add", "local checkpoint")
        self.git("checkout", "-qb", "different")
        self.cli("resume-task", "1", status=1)

    def test_hub_rejects_remote_plaintext(self):
        with patch.object(ops, "read_json", return_value={"apiUrl": "http://example.invalid"}):
            with self.assertRaises(ops.Problem):
                ops.hub_api()
