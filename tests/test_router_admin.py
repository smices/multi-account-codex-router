import json
import unittest
from unittest.mock import Mock, patch

import _codex as router
import router_tui as ui
import test_router_ops as base


class AdminTests(unittest.TestCase):
    setUp = base.RouterOpsTests.setUp
    git = base.RouterOpsTests.git
    executable = base.RouterOpsTests.executable
    accounts = base.RouterOpsTests.accounts
    cli = base.RouterOpsTests.cli

    def test_paused_default_falls_back_and_preserves_auth(self):
        a, b = self.accounts()
        self.executable(self.home / "codex", 'basename "$CODEX_HOME"')
        self.cli("account", "default", "1")
        self.cli("account", "pause", "1")
        self.assertIn("paused", self.cli("account", "list"))
        self.assertEqual(self.cli("-q", "exec", "example").strip(), b.name)
        self.cli("-a", "1", "exec", "example", status=2)
        self.cli("account", "default", "1", status=2)
        self.assertTrue((self.home / ".codex/auth.json").samefile(a / "auth.json"))
        self.cli("account", "rename", "1", "暂停的账号")
        self.assertIn("paused", self.cli("account", "list"))
        self.cli("account", "pause", "2")
        self.cli("-q", "exec", "example", status=1)
        self.cli("account", "enable", "1")
        self.assertEqual(self.cli("-q", "exec", "example").strip(), a.name)

    def test_resume_never_redirects_a_paused_session(self):
        self.accounts()
        file = self.root / "config.json"
        cfg = json.loads(file.read_text())
        cfg["sessions"] = {"12345678": 1}
        file.write_text(json.dumps(cfg))
        self.cli("account", "pause", "1")
        self.cli("resume", "12345678", status=2)
        self.assertEqual(json.loads(file.read_text())["sessions"], cfg["sessions"])

    def test_toggle_shared_entries_and_protect_special_dirs(self):
        self.accounts()
        active = self.root / "shared/skills"
        skill = active / "demo"
        skill.mkdir(parents=True)
        (skill / "SKILL.md").write_text("fixture")
        self.cli("skills", "disable", "demo")
        self.assertFalse(skill.exists())
        self.assertIn("已停用", self.cli("skills", "list", "DEMO"))
        self.cli("skills", "enable", "demo")
        self.assertEqual((skill / "SKILL.md").read_text(), "fixture")
        for bad in (".system", "../demo", "demo/other", "/bad"):
            self.cli("skills", "disable", bad, status=1)
        self.assertTrue(skill.exists())

    def test_link_only_missing_and_preserve_independent_directory(self):
        a, b = self.accounts()
        (self.root / "shared/skills").mkdir()
        (a / "skills").mkdir()
        self.cli("skills", "link", status=1)
        self.assertFalse((a / "skills").is_symlink())
        self.assertTrue((b / "skills").samefile(self.root / "shared/skills"))

    def test_broken_links_repair_and_preview_drift(self):
        self.accounts()
        skills = self.root / "shared/skills"
        skills.mkdir()
        src = self.home / "sources"
        for name in ("first", "second"):
            (skills / name).symlink_to(self.home / "missing" / name)
            (src / name).mkdir(parents=True)
            (src / name / "SKILL.md").touch()
        self.assertIn("可修复 2", self.cli("skills", "repair-all", str(src)))
        self.cli("skills", "repair-all", str(src), "--apply", "--expected", "first", status=1)
        self.assertFalse((skills / "first").exists())
        self.cli("skills", "repair", "first", str(src / "second"), status=1)
        self.cli("skills", "repair", "first", str(src / "first"))
        self.cli("skills", "repair-all", str(src), "--apply", "--expected", "second")
        self.assertEqual(len(list((self.root / "shared/skill-link-backups").iterdir())), 2)
        self.assertTrue((skills / "first").samefile(src / "first"))
        self.cli("skills", "repair", "first", str(src / "first"), status=1)

    def test_repair_binds_preview_to_source_content(self):
        self.accounts()
        skills = self.root / "shared/skills"
        skills.mkdir()
        src = self.home / "sources"
        link = skills / "first"
        link.symlink_to(self.home / "missing" / "first")
        entry = src / "first" / "SKILL.md"
        entry.parent.mkdir(parents=True)
        entry.write_text("one")
        preview = self.cli("skills", "repair-all", str(src))
        digest = preview.split("--digest ")[1].split()[0]
        entry.write_text("two")
        self.cli("skills", "repair-all", str(src), "--apply", "--digest", digest, status=1)
        self.assertFalse(link.exists())

    def test_bundled_skill_link_no_overwrite(self):
        self.accounts()
        self.cli("skills", "install", "webauto")
        link = self.root / "shared/skills/webauto"
        self.assertTrue(link.is_symlink())
        self.cli("skills", "install", "webauto", status=1)
        self.cli("skills", "disable", "webauto")
        self.cli("skills", "install", "webauto", status=1)
        self.cli("skills", "enable", "webauto")
        self.assertTrue((link / "SKILL.md").is_file())

    def test_quota_and_redaction(self):
        live = {"account": {"email": "private"}, "limits": {"rateLimitsByLimitId": {
            "codex": {"primary": {"usedPercent": 30}, "secondary": {"usedPercent": 100}}}}}
        status, hint = ui.availability(live, None)
        self.assertIn("70%", status)
        self.assertIn("已耗尽", status)
        self.assertNotIn("private", status + hint)
        self.assertIn("重新登录", ui.availability(None, "认证已失效，请重新登录")[0])
        self.assertNotIn("secret", str(ui.availability(None, "secret")))
        self.assertIn("未知", ui.availability({}, None)[0])

    def test_account_selection_and_confirmation(self):
        self.accounts()
        fake_cfg = json.loads((self.root / "config.json").read_text())
        for account in fake_cfg["accounts"]:
            account["name"] = "fixture"
        panel = Mock(account=None)
        with patch.object(router, "load_config", return_value=fake_cfg), \
                patch.object(router, "default_account_id", return_value=None), \
                patch("router_wizard.choose", return_value=1):
            ui.admin(panel, "@pick")
            self.assertEqual(panel.account, 1)
            panel.ask.return_value = "n"
            ui.admin(panel, "@remove")
            panel.launch.assert_not_called()
            panel.ask.return_value = "y"
            panel.launch.return_value = 0
            ui.admin(panel, "@toggle")
            self.assertEqual(panel.launch.call_args.args[1][-3:], ["account", "pause", "1"])
            self.assertIsNone(panel.account)
