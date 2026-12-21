import json
import unittest
from unittest.mock import Mock, patch

import router_wizard as wizard


class DeckWizardTests(unittest.TestCase):
    def test_account_and_worktree_are_explicit(self):
        panel = Mock(account=3)
        panel.ask.side_effect = ["demo", "task; echo no"]
        with (patch.object(wizard.router, "load_config", return_value={"accounts": []}),
              patch.object(wizard, "confirm") as confirm,
              patch.object(wizard, "choose", side_effect=[3, True])):
            wizard.deck_wizard(panel, True)
        confirm.assert_called_once()
        self.assertEqual(panel.launch.call_args.args[1][2:],
                         ["deck", "new", "--attach", "--account", "3", "--worktree", "demo", "--", "task; echo no"])

    def test_cancel_does_not_launch(self):
        panel = Mock(account=None)
        with (patch.object(wizard.router, "load_config", return_value={"accounts": []}),
              patch.object(wizard, "choose", side_effect=[None, False]),
              patch.object(wizard, "confirm", side_effect=wizard.Cancelled)):
            panel.ask.return_value = "test"
            wizard.deck_wizard(panel, True)
        panel.launch.assert_not_called()

    def test_attach_uses_full_id(self):
        panel = Mock()
        result = Mock(returncode=0, stdout=json.dumps([dict(status="waiting", title="same", id="abcd-1234", account="")]))
        with patch.object(wizard.subprocess, "run", return_value=result), patch.object(wizard, "choose", return_value="abcd-1234"):
            wizard.deck_wizard(panel, False)
        self.assertEqual(panel.launch.call_args.args[1][2:], ["deck", "attach", "abcd-1234"])
