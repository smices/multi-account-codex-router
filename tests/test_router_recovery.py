from contextlib import redirect_stdout
import io
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

import router_cluster as fleet
import router_node as node


class Recovery(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.enterContext(patch.object(fleet, "ROOT", self.root))
        self.enterContext(patch.object(node, "workspace", return_value=self.root))
        self.preflight = fleet.preflight
        self.enterContext(patch.object(fleet, "preflight", return_value="rev"))
        self.enterContext(patch("router_flow.model", side_effect=AssertionError))
        self.enterContext(redirect_stdout(io.StringIO()))
        self.enterContext(patch.object(fleet, "rpc", side_effect=self.remote))
        self.calls = []
        self.reject = self.disconnect = False

    def remote(self, name, op, body, **kwargs):
        self.calls.append(op)
        if op == "review" and self.disconnect:
            self.disconnect = False
            raise OSError("connection interrupted")
        info, data = node.job(dict(op=op, **kwargs), body)
        if op == "review":
            repo = self.root / "RouterTasks" / (kwargs["job"] + "-review")
            self.assertEqual(node.git(repo, "rev-parse", "HEAD").decode(), kwargs["sha"])
            if self.reject:
                self.reject = False
                info.update(passed=False, findings=1, details=[{"severity":"high","detail":"missing test"}])
        return info, data

    def test_disconnected_review_reuses_candidate_and_continues_chain(self):
        b = fleet.plan(["one", "two"], ["dev", "qa"], "chain", offline=True)
        self.disconnect = True
        self.assertEqual(fleet.run(b), 1)
        self.assertEqual(b["jobs"][1]["phase"], "queued")
        self.assertEqual(fleet.resume(b["id"]), 0)
        self.assertEqual(fleet.resume(b["id"]), 0)
        self.assertEqual(self.calls, ["develop", "review", "review", "develop", "review"])
        a, c = fleet.ops.read_json(fleet.batch_dir(b["id"]) / "state.json")["jobs"]
        self.assertEqual(c["parent"], a["sha"])
        self.assertEqual(fleet.integrate(b["id"]), 0)

    def test_parallel_integration_refuses_corrupt_candidate(self):
        b = fleet.plan(["one", "two"], ["dev", "qa"], "parallel", offline=True)
        self.assertEqual(fleet.run(b), 0)
        self.assertEqual(fleet.integrate(b["id"]), 0)
        path = fleet.artifact_path(fleet.batch_dir(b["id"]), b["jobs"][-1])
        path.write_bytes(b"bad")
        with self.assertRaises(fleet.Problem):
            fleet.integrate(b["id"])

    def test_rework_once(self):
        b = fleet.plan(["one"], ["dev", "qa"], "serial", offline=True)
        b["rework"] = 1
        self.reject = True
        self.assertEqual(fleet.run(b), 0)
        first, second = b["jobs"][0]["reviews"]
        self.assertNotEqual(first["sha"], second["sha"])
        self.assertFalse(first["passed"])
        self.assertTrue(second["passed"])

    def test_sync_checks_all_nodes_before_any_install(self):
        baseline = {"git": "2.1"}
        def fake(name, op):
            self.assertEqual(op, "doctor")
            return {"versions": baseline if name == "good" else {}, "os":"Darwin", "arch":"arm64",
                    "release":"old", "workspace":True}, b""
        with patch.object(fleet, "baseline", return_value=baseline), patch.object(fleet, "rpc", side_effect=fake) as rpc:
            with self.assertRaises(fleet.Problem):
                self.preflight(["good","invalid"], sync=True)
            self.assertEqual(rpc.call_count, 2)

    def test_secrets_and_script_environment(self):
        self.assertNotIn("password", node.sanitized([{"severity":"low","detail":"password=abcdefghijklm"}])[0]["detail"])
        with patch.dict(os.environ, {"DUMMY_SECRET": "private"}):
            self.assertEqual(node.project_command(self.root, ["/bin/sh", "-c", 'test -z "$DUMMY_SECRET" && echo done'], 600), b"done\n")
        with patch.object(node, "git", side_effect=[b"readme.md", b"+api_key=abcdefghijklmnop"]):
            with self.assertRaises(node.Failure):
                node.inspect_changes(self.root)

    @unittest.skipUnless(sys.platform == "darwin", "macOS only")
    def test_sandbox_blocks_sibling_write(self):
        with tempfile.TemporaryDirectory() as other:
            with self.assertRaises(node.Failure):
                node.project_command(self.root, ["/usr/bin/touch", other + "/test"], 600)
            self.assertFalse((Path(other) / "test").exists())
