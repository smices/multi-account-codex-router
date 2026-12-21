import io
import json
import tempfile
import unittest
from contextlib import redirect_stdout
from pathlib import Path
from unittest.mock import Mock, patch

import router_cluster as fleet
import router_node as node
import router_wizard as wizard
from router_ops import Problem


class ClusterTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()

    def test_order_and_boundaries(self):
        for mode, expected in [("serial", ["dev", "dev"]), ("parallel", ["dev", "qa"])]:
            batch = fleet.plan(["one", "two"], ["dev", "qa"], mode)
            self.assertEqual([j["developer"] for j in batch["jobs"]], expected)
            self.assertTrue(all(j["developer"] != j["auditor"] for j in batch["jobs"]))
        for labels in ([], [""], ["a"] * 13):
            with self.assertRaises(Problem):
                fleet.plan(labels, ["a", "b"], "parallel")
        with self.assertRaises(Problem):
            fleet.plan(["one"], ["same", "same"], "serial")
        with self.assertRaises(Problem):
            fleet.plan(["one"], ["a", "b"], "serial", "deepseek/--a;echo")

    def test_release_reproducible_and_defensive(self):
        self.assertEqual(fleet.release(), fleet.release())
        with self.assertRaises(node.Failure):
            node.unpack(fleet.package({"../other": Path(__file__)}), self.root, node.FILES)
        self.assertEqual(list(self.root.iterdir()), [])

    def test_invalid_target(self):
        file = self.root / "nodes.json"
        with patch.object(fleet, "REGISTRY", file):
            for target in ("-oProxyCommand=malicious", "name@host;cmd", "name@host\nother"):
                file.write_text(json.dumps({"dev": target}))
                with self.assertRaises(Problem):
                    fleet.registry()

    def test_no_model_or_project_read_for_offline_batch(self):
        workspace = self.root / "HAPI-Work"
        workspace.mkdir()
        def rpc(name, action, body, **kwargs):
            return node.job(dict(op=action, **kwargs), body)
        with (patch.object(fleet, "ROOT", self.root),
              patch.object(fleet, "preflight", return_value="release"),
              patch.object(fleet, "source", side_effect=AssertionError),
              patch.object(fleet, "rpc", side_effect=rpc),
              patch.object(node, "workspace", return_value=workspace),
              patch("router_flow.model", side_effect=AssertionError),
              patch.object(node, "audit", side_effect=AssertionError),
              redirect_stdout(io.StringIO())):
            batch = fleet.plan(["a", "b"], ["dev", "qa"], "parallel", offline=True)
            self.assertEqual(fleet.run(batch), 0)
            for job in batch["jobs"]:
                self.assertEqual(job["phase"], "passed")
                review = workspace / "RouterTasks" / (job["job"] + "-review")
                self.assertEqual(node.git(review, "write-tree"),
                                 node.git(review, "rev-parse", job["sha"] + "^{tree}"))
                with self.assertRaises(Problem):
                    fleet.receive(batch["id"], job["job"])

    def test_wrong_revision_is_rejected(self):
        _, bundle = fleet.fixture()
        with self.assertRaises(node.Failure):
            node.checkout(self.root / "project", bundle, "f" * 40)

    def test_drift_stops_dispatch(self):
        info = {"versions": {"git": "wrong"}, "os": "Darwin", "arch": "arm64",
                "release": "old", "workspace": True, "deepseek_auth": False, "codex_auth": True}
        with (patch.object(fleet, "baseline", return_value={"git": "expected"}),
              patch.object(fleet, "rpc", return_value=(info, b"")) as rpc,
              redirect_stdout(io.StringIO())):
            with self.assertRaises(Problem):
                fleet.preflight(["test"])
            rpc.assert_called_once_with("test", "doctor")

    def test_project_bootstrap_and_no_offline_install(self):
        (self.root / "uv.lock").touch()
        (self.root / "package-lock.json").touch()
        with patch.object(node, "project_command", return_value=b"") as cmd, patch.object(node, "git", return_value=b""):
            self.assertEqual(node.prepare(self.root, True), "fixture")
            cmd.assert_not_called()
            self.assertEqual(node.prepare(self.root, False), "uv+npm")
            self.assertEqual(cmd.call_args_list[0].args[1], ["uv", "sync", "--locked"])
            self.assertIn("--ignore-scripts", cmd.call_args_list[1].args[1])

    def test_receive_valid_candidate_no_checkout(self):
        sha, bundle = fleet.fixture()
        original = self.root / "original"
        node.checkout(original, bundle, sha)
        folder = self.root / "batches" / ("a" * 16)
        folder.mkdir(parents=True)
        candidate = self.root / "candidate"
        node.checkout(candidate, bundle, sha)
        (candidate / "fixture.txt").write_text("ready\n")
        node.git(candidate, "commit", "-qam", "candidate")
        content = node.git_bundle(candidate)
        job = {"sha": node.git(candidate, "rev-parse", "HEAD").decode(), "job": "b" * 16,
               "phase": "passed", "checksum": fleet.checksum(content)}
        file = folder / (job["job"] + ".bundle")
        file.write_bytes(content)
        (folder / "state.json").write_text(json.dumps({"base": sha, "offline": False, "jobs": [job]}))
        with (patch.object(fleet, "ROOT", self.root),
              patch.object(fleet.ops, "project", return_value=(original, None)),
              redirect_stdout(io.StringIO())):
            self.assertEqual(fleet.receive(folder.name, job["job"]), 0)
            self.assertEqual(node.git(original, "rev-parse", "HEAD").decode(), sha)
            self.assertEqual(node.git(original, "rev-parse", "router/candidate-" + job["job"]).decode(), job["sha"])
            file.write_bytes(b"tampered")
            with self.assertRaises(Problem):
                fleet.receive(folder.name, job["job"])

    def test_wizard_cancel_and_confirm(self):
        panel = Mock()
        panel.draw.return_value = True
        panel.w.get_wch.return_value = "\x1b"
        with patch.object(fleet, "registry", return_value={"a": 1, "b": 2}):
            wizard.invoke(panel, "rehearse")
        panel.launch.assert_not_called()
        with (patch.object(fleet, "registry", return_value={"a": 1, "b": 2}),
              patch.object(wizard, "choose", side_effect=["parallel", "a", "b"]),
              patch.object(wizard, "confirm") as confirm):
            args = wizard.build(panel, "rehearse")
            self.assertEqual(args, ["rehearse", "--mode", "parallel", "--nodes", "a", "b"])
            confirm.assert_called_once()

    def test_wizard_real_plan_pins_base_and_uses_argv(self):
        panel = Mock()
        panel.ask.side_effect = ["doc; echo nothing", ""]
        with (patch.object(fleet, "registry", return_value={"a": 1, "b": 2}),
              patch.object(wizard.ops, "project", return_value=(self.root, None)),
              patch.object(wizard.ops, "git", return_value="c" * 40),
              patch.object(wizard, "choose", side_effect=["serial", "a", "b", "codex"]),
              patch.object(wizard, "confirm")):
            args = wizard.build(panel, "dispatch")
            self.assertIn("c" * 40, args)
            self.assertEqual(args[-2:], ["--", "doc; echo nothing"])
