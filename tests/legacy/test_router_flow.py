import subprocess
import time
import sys
import unittest
from unittest.mock import patch

import router_flow as flow
import router_tui as ui
import router_diagnostics as diag
import test_router_ops as base


class FlowTests(unittest.TestCase):
    setUp = base.RouterOpsTests.setUp
    git = base.RouterOpsTests.git
    executable = base.RouterOpsTests.executable
    accounts = base.RouterOpsTests.accounts
    cli = base.RouterOpsTests.cli

    def prepare(self):
        self.accounts()
        (self.repo / "scripts").mkdir()
        self.executable(self.repo / "scripts/verify", """set -eu
test "$1" = quick || test "$1" = full
test ! -e fail-check
""")
        (self.repo / "main.txt").write_text("old")
        self.git("add", ".")
        self.git("commit", "-qm", "fixture")
        self.cli("tasks", "add", "update docs", "--accept", "test docs")
        self.executable(self.home / "codex", """
set -eu
cat >/dev/null
echo "$*" >> "$HOME/calls"
case " $* " in
 *" read-only "*)
    while [ "$1" != -o ]; do shift; done
    if [ -e "$HOME/reject" ]; then
      echo '{"pass":true,"findings":[{"severity":"high","detail":"incomplete"}]}' > "$2"
    else
      echo '{"pass":true,"findings":[]}' > "$2"
    fi ;;
 *" workspace-write "*)
    if [ -e "$HOME/no-change" ]; then exit 0; fi
    echo new >> main.txt
    if [ -e "$HOME/verify-fail" ]; then touch fail-check; fi ;;
 *) exit 22 ;;
esac
echo '{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":3}}'
""")

    def task_tree(self):
        tree, = (self.root / "worktrees").glob("*/1")
        return tree

    def test_isolation_review_and_release(self):
        self.prepare()
        self.cli("run", "1")
        self.assertFalse((self.home / "calls").exists())
        self.assertFalse((self.root / "worktrees").exists())
        self.cli("-a", "2", "run", "1", "--execute")
        self.assertEqual((self.repo / "main.txt").read_text(), "old")
        self.assertTrue((self.task_tree() / "main.txt").read_text().endswith("new\n"))
        calls = (self.home / "calls").read_text().splitlines()
        self.assertEqual(len(calls), 2)
        self.assertIn("workspace-write", calls[0])
        self.assertIn("read-only", calls[1])
        self.assertIn("ready", self.cli("tasks", "show", "1"))
        self.assertIn("26", self.cli("metrics"))
        self.cli("gate", "--task", "1", "--release")
        (self.task_tree() / "extra").write_text("unreviewed")
        self.cli("gate", "--task", "1", "--release", status=1)
        self.cli("run", "1", "--execute", status=1)
        self.cli("tasks", "done", "1")
        self.cli("worktree", "cleanup", "1", "--confirm", status=1)
        self.assertTrue((self.task_tree() / "extra").exists())

    def test_structured_review_blocks_high_even_if_pass(self):
        self.prepare()
        (self.home / "reject").touch()
        self.cli("review", "--structured", status=1)
        self.cli("gate", "--release", status=1)
        (self.home / "reject").unlink()
        self.cli("review", "--structured")
        self.cli("gate", "--release")
        (self.repo / "extra").write_text("new")
        self.cli("gate", "--release", status=1)

    def test_failure_retry_and_token_cutoff(self):
        self.prepare()
        (self.home / "reject").touch()
        self.cli("run", "1", "--rounds", "1", "--execute", status=1)
        self.assertIn("blocked", self.cli("tasks", "show", "1"))
        (self.home / "reject").unlink()
        self.cli("retry", "1")
        self.assertEqual(len((self.home / "calls").read_text().splitlines()), 2)
        self.cli("retry", "1", "--execute", "--tokens", "5", status=1)
        self.assertEqual(len((self.home / "calls").read_text().splitlines()), 3)
        self.cli("retry", "1", "--execute")
        self.assertIn("ready", self.cli("tasks", "show", "1"))

    def test_review_process_failure_invalidates_prior_pass(self):
        self.prepare()
        self.cli("review", "--structured")
        self.executable(self.home / "codex", "exit 9")
        self.cli("review", "--structured", status=1)
        self.cli("gate", "--release", status=1)

    def test_stale_evidence_prevents_script_execution(self):
        self.prepare()
        self.cli("review", "--structured")
        self.executable(self.repo / "scripts/verify", "touch ran")
        self.cli("gate", "--release", status=1)
        self.assertFalse((self.repo / "ran").exists())

    def test_script_failure_round_limit_and_no_progress(self):
        self.prepare()
        (self.home / "verify-fail").touch()
        self.cli("run", "1", "--execute", "--rounds", "2", status=1)
        self.assertEqual(len((self.home / "calls").read_text().splitlines()), 2)
        (self.home / "no-change").touch()
        self.cli("retry", "1", "--execute", status=1)
        self.assertIn("未变化", self.cli("tasks", "show", "1"))

    def test_lifecycle_cleanup_and_lock(self):
        self.prepare()
        self.cli("worktree", "create", "1")
        path = self.task_tree()
        self.cli("worktree", "inspect", "1")
        self.cli("worktree", "cleanup", "1", "--confirm", status=1)
        file, = (self.root / "projects").glob("*.json")
        with flow.exclusive(file, "1"):
            self.cli("tasks", "done", "1", status=1)
        self.cli("tasks", "pause", "1")
        self.cli("tasks", "cancel", "1")
        self.cli("retry", "1", status=1)
        self.cli("worktree", "cleanup", "1", status=1)
        self.cli("worktree", "cleanup", "1", "--confirm")
        self.assertFalse(path.exists())

    def test_checkpoint_after_unexpected_external_change(self):
        self.prepare()
        self.cli("worktree", "create", "1")
        (self.task_tree() / "extra").write_text("manual")
        self.cli("run", "1", "--execute", status=1)
        self.cli("tasks", "checkpoint", "1")
        self.cli("retry", "1", "--execute")
        self.assertEqual((self.task_tree() / "extra").read_text(), "manual")

    def test_native_escape_and_old_checkpoint(self):
        self.prepare()
        self.executable(self.home / "codex", 'printf "%s\\n" "$@"')
        self.assertEqual(self.cli("--", "doctor").splitlines()[-1], "doctor")
        file, = (self.root / "projects").glob("*.json")
        import json
        state = json.loads(file.read_text())
        state["tasks"]["1"].pop("phase")
        file.write_text(json.dumps(state))
        self.assertIn("created", self.cli("tasks", "show", "1"))

    def test_pause_terminates_model_process(self):
        self.prepare()
        self.executable(self.home / "codex", 'touch "$HOME/running"; exec sleep 15')
        cmd = ["bash", str(base.PROJECT / "codex.sh"), "run", "1", "--execute"]
        with subprocess.Popen(cmd, cwd=self.repo, env=self.env, stderr=subprocess.PIPE,
                              stdout=subprocess.DEVNULL, text=True) as process:
            for delay in (0.5, 0.8, 1.5):
                time.sleep(delay)
                if (self.home / "running").exists():
                    break
            self.assertTrue((self.home / "running").exists())
            self.cli("tasks", "pause", "1")
            self.assertNotEqual(process.wait(4), 0)
        self.assertIn("paused", self.cli("tasks", "show", "1"))

    def test_inline_task_requires_explicit_execution(self):
        self.prepare()
        self.cli("run", "add another change")
        self.assertNotIn("another", self.cli("tasks"))
        self.cli("run", "add another change", "--execute")
        self.assertIn("ready", self.cli("tasks", "show", "2"))

    def test_timeout_and_invalid_limits(self):
        self.prepare()
        self.cli("run", "1", "--rounds", "0", status=2)
        self.executable(self.home / "codex", "exec sleep 20")
        self.cli("run", "1", "--execute", "--timeout", "1", status=1)
        self.assertIn("时限", self.cli("tasks", "show", "1"))

    def test_static_checks(self):
        self.accounts()
        self.cli("hooks", "test")
        self.cli("hooks", "sync")
        self.cli("hooks", "doctor")
        self.cli("security", "doctor", status=1)
        (self.repo / "AGENTS.md").write_text("x" * 32769)
        self.cli("context", "doctor", status=1)
        self.assertIsNone(diag.executable(": example"))
        self.assertFalse(diag.executable("missing-invalid-executable-test"))

    def test_input_validation(self):
        for result in ({"pass": 1, "findings": []}, {"pass": True, "findings": [{}]}, {}):
            with self.assertRaises(flow.Problem):
                flow.validate_review(result)
        with self.assertRaises(flow.Problem):
            flow.tree_info(self.root / "project.json", "../escape")


class TuiTests(unittest.TestCase):
    def test_navigation_and_width(self):
        self.assertEqual(ui.clip("A中文", 4), "A中")
        self.assertEqual(ui.navigate("j", 2, 3), 0)
        self.assertEqual(ui.navigate("k", 0, 3), 2)
        self.assertEqual(ui.clip("a\nb", 3), "a b")

    def test_no_shell_interpolation_or_account_leak(self):
        value = "-a 2; $(touch /tmp/never)"
        self.assertEqual(ui.argv("tasks add", 4, label=value)[-4:], ["tasks", "add", "--", value])
        self.assertEqual(ui.argv("run ID --execute", 2, "8")[-5:], ["-a", "2", "run", "8", "--execute"])
        self.assertNotIn("-a", ui.argv("doctor --all", 2))
        with self.assertRaises(ValueError):
            ui.argv("run ID", task_id="1; echo unsafe")

    def test_declining_confirmation_never_spawns(self):
        panel = object.__new__(ui.Panel)
        panel.selected = None
        with patch.object(ui.Panel, "ask", return_value="n"), patch.object(subprocess, "run") as run:
            panel.invoke(("审查", "review", ui.MODEL))
            run.assert_not_called()
        with patch.object(sys.stdin, "isatty", return_value=False):
            with self.assertRaises(flow.Problem):
                ui.main()
