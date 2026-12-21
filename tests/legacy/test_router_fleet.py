from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import router_fleet as fleet
from router_ops import Problem


class FleetTests(unittest.TestCase):
    def setUp(self):
        d = tempfile.TemporaryDirectory()
        self.addCleanup(d.cleanup)
        self.root = Path(d.name)
        for name, value in {
            "ROOT": self.root,
            "CONFIG": self.root / "config",
            "QUEUE": self.root / "queue",
        }.items():
            self.enterContext(patch.object(fleet, name, value))
        self.enterContext(patch.object(fleet.node, "CURRENT", self.root / "release"))
        fleet.CONFIG.touch()
        self.req = dict(
            id="a" * 16, goal="test", release="release", base="b" * 40, offline=True
        )
        self.nodes = [
            dict(
                name=name,
                load=0.2,
                quota=70,
                online=True,
                busy=False,
                account="ready",
                release="release",
                workspace=True,
            )
            for name in ("a", "b")
        ]

    def test_load_and_limits(self):
        a, b = self.nodes
        a.update(load=1.5)
        self.assertEqual(fleet.assign(self.nodes), ["b", "a"])
        b.update(quota=15)
        self.assertEqual(fleet.assign(self.nodes), ["a", "b"])
        a.update(quota=0)
        self.assertIsNone(fleet.assign(self.nodes))
        a.update(quota=-1, load=0.2)
        b.update(quota=80)
        self.assertEqual(fleet.assign(self.nodes), ["b", "a"])
        for k, v in (
            ("account", "paused"),
            ("online", False),
            ("busy", True),
            ("workspace", False),
        ):
            self.assertIsNone(fleet.assign([a, dict(b, **{k: v})]))
        self.assertEqual(fleet.remaining({}), -1)
        self.assertEqual(
            fleet.remaining(
                {
                    "limits": {
                        "rateLimits": {
                            "primary": {"usedPercent": 20},
                            "secondary": {"usedPercent": 93},
                        }
                    }
                }
            ),
            7,
        )

    def test_atomic_and_idempotent(self):
        fleet.enqueue(self.req, b"bundle")
        fleet.enqueue(self.req, b"bundle")
        self.assertEqual(len(fleet.jobs()), 1)
        with self.assertRaises(fleet.node.Failure):
            fleet.enqueue(self.req, b"changed")
        with self.assertRaises(fleet.node.Failure):
            fleet.enqueue(dict(self.req, id="../"), b"bundle")

    def test_disconnect_after_review_recovers_without_develop(self):
        fleet.enqueue(self.req, b"bundle")
        sha = "c" * 40

        def step():
            fleet.step(fleet.jobs()[0], {}, self.nodes)

        with patch.object(
            fleet,
            "call",
            side_effect=[
                (dict(sha=sha, quick=True, deps="fixture"), b"candidate"),
                Problem("SSH failed"),
                (
                    dict(
                        sha=sha,
                        full=True,
                        passed=True,
                        findings=0,
                        details=[],
                        deps="fixture",
                    ),
                    b"",
                ),
            ],
        ) as call:
            step()
            step()
            self.assertEqual(fleet.jobs()[0]["phase"], "retry")
            step()
            self.assertEqual(
                [c.args[2] for c in call.call_args_list],
                ["develop", "review", "review"],
            )
            self.assertEqual(fleet.jobs()[0]["phase"], "passed")
            self.assertEqual(fleet.candidate(fleet.jobs()[0]), b"candidate")

    def test_replay_and_bad_replay(self):
        req = dict(op="develop", job="1" * 16, sum="abc")
        with patch.object(fleet.node, "job", return_value=({}, b"test")) as call:
            fleet.recorded(req, b"")
            self.assertEqual(fleet.recorded(req, b""), ({}, b"test"))
            with self.assertRaises(fleet.node.Failure):
                fleet.recorded(dict(req, sum="changed"), b"")
            call.assert_called_once()

    def test_wait_and_retry_bounds(self):
        fleet.enqueue(self.req, b"bundle")
        self.nodes[0]["busy"] = True
        fleet.step(fleet.jobs()[0], {}, self.nodes)
        self.assertEqual(fleet.jobs()[0]["phase"], "waiting")
        self.nodes[0]["busy"] = False
        with patch.object(fleet, "call", side_effect=Problem("SSH failed")):
            for phase in ("retry", "retry", "blocked"):
                fleet.step(fleet.jobs()[0], {}, self.nodes)
                self.assertEqual(fleet.jobs()[0]["phase"], phase)

    def test_peer_limited_to_work(self):
        with patch("sys.argv", ["worker", "--peer"]):
            for op in (
                "install",
                "fleet-trust",
                "fleet-key",
                "fleet-install",
                "fleet-enqueue",
                "fleet-restart-test",
            ):
                with self.assertRaises(fleet.node.Failure):
                    fleet.node.handle(dict(op=op), b"")

    def test_bad_evidence_fails_closed(self):
        fleet.enqueue(self.req, b"bundle")
        with patch.object(
            fleet, "call", return_value=({"sha": "d" * 40, "quick": False}, b"bad")
        ):
            fleet.step(fleet.jobs()[0], {}, self.nodes)
        self.assertEqual(fleet.jobs()[0]["phase"], "blocked")
        with self.assertRaises(fleet.node.Failure):
            fleet.control(dict(op="fleet-result", id=self.req["id"]), b"")

    def test_candidate_review_does_not_wait_for_old_developer(self):
        fleet.enqueue(self.req, b"bundle")
        sha = "d" * 40
        with patch.object(
            fleet,
            "call",
            return_value=({"sha": sha, "quick": True, "deps": "fixture"}, b"content"),
        ):
            fleet.step(fleet.jobs()[0], {}, self.nodes)
        job = fleet.jobs()[0]
        for n in self.nodes:
            n["online"] = n["name"] == job["auditor"]
        with patch.object(
            fleet,
            "call",
            return_value=(
                {
                    "sha": sha,
                    "full": True,
                    "deps": "fixture",
                    "passed": False,
                    "findings": 1,
                    "details": [{"severity": "high", "detail": "missing test"}],
                },
                b"",
            ),
        ) as call:
            fleet.step(job, {}, self.nodes)
            fleet.step(job, {}, self.nodes)
            call.assert_called_once()
        self.assertEqual(job["phase"], "rejected")
        self.assertEqual(job["details"][0]["detail"], "missing test")

    def test_live_quota_is_opt_in_and_exhaustion_blocks(self):
        with (
            patch.object(fleet.node, "account_health", return_value="ready"),
            patch.object(fleet, "busy", return_value=False),
            patch.object(
                fleet.router,
                "app_server_request",
                return_value=(
                    {"limits": {"rateLimits": {"primary": {"usedPercent": 100}}}},
                    None,
                ),
            ) as request,
        ):
            self.assertEqual(fleet.probe(False)["quota"], -1)
            request.assert_not_called()
            self.assertEqual(fleet.probe(True)["quota"], 0)
            request.assert_called_once()

    def test_awake_releases_assertion_on_error(self):
        with (
            patch.object(fleet.sys, "platform", "darwin"),
            patch.object(fleet.subprocess, "Popen") as start,
        ):
            with self.assertRaises(RuntimeError):
                with fleet.awake():
                    raise RuntimeError("interrupt")
            self.assertIn("-is", start.call_args.args[0])
            start.return_value.terminate.assert_called_once()
            start.return_value.wait.assert_called_once()
