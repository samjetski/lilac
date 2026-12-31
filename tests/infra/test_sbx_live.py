# SPDX-License-Identifier: GPL-3.0-or-later

"""Portable safety checks for the opt-in live sbx runner."""
import importlib.util
from pathlib import Path
import unittest
from types import SimpleNamespace
from unittest.mock import Mock, patch


spec = importlib.util.spec_from_file_location("sbx_live", Path(__file__).parents[1] / "e2e/sbx_live.py")
live = importlib.util.module_from_spec(spec)
spec.loader.exec_module(live)


class LiveTests(unittest.TestCase):
    def test_service_incarnation_is_independent_of_logical_sandbox(self):
        args = SimpleNamespace(service="lilac-e2e-incarnation", sandbox="lilac-e2e-logical",
                               session_root="/fixture", session_scope="/fixture/session2",
                               master_key="/fixture/master", evidence=None)
        with patch.object(Path, "read_text", return_value="synthetic-master"):
            runner = live.Runner(args)
        runner.remote = Mock(return_value=Mock(stdout=b"", stderr=b""))
        runner.event = Mock()
        runner.audit_source = Mock()
        self.assertEqual(runner.callback[-2:], [args.service, "--non-interactive"])
        self.assertIn(args.session_scope, runner.callback)
        runner.seed("put", 1, "synthetic-key")
        argv = runner.remote.call_args.args[0]
        self.assertEqual(argv[argv.index("--binding") + 1], args.service)
        self.assertEqual(argv[argv.index("--service") + 1], args.service)
        self.assertEqual(argv[argv.index("--account") + 1], args.service + "-key-1")
        self.assertEqual(runner.remote.call_args.args[1], b"synthetic-key")
        self.assertNotIn("synthetic-key", argv)
        runner.register("on-demand")
        self.assertEqual(runner.remote.call_args.args[0][:6],
                         ["sbx", "secret", "set", args.service, "--sandbox", args.sandbox])
        runner.refs = []
        runner.remote.return_value.stdout = b'{"secrets": []}'
        self.assertEqual(runner.cleanup(), [])
        self.assertIn((["sbx", "secret", "rm", args.service, "--sandbox", args.sandbox, "--force"],),
                      [call.args for call in runner.remote.call_args_list])

    def runner(self):
        runner = live.Runner.__new__(live.Runner)
        runner.revoked = set()
        runner.api = Mock(return_value=(200, {}))
        runner.inference = Mock(return_value=(401, None))
        return runner

    def test_cleanup_does_not_delete_revoked_key_twice(self):
        runner = self.runner()
        runner.revoke("synthetic-only")
        runner.revoke("synthetic-only")
        runner.api.assert_called_once_with("/key/delete", {"keys": ["synthetic-only"]})
        self.assertEqual(runner.inference.call_count, 2)

    def test_deleted_but_still_accepted_key_fails(self):
        runner = self.runner()
        runner.inference.return_value = (200, {})
        with self.assertRaises(live.LiveFailure):
            runner.revoke("synthetic-only")

    def test_failed_deletion_is_retried(self):
        runner = self.runner()
        runner.api.side_effect = [(500, None), (200, {})]
        with self.assertRaises(live.LiveFailure):
            runner.revoke("synthetic-only")
        self.assertFalse(runner.revoked)
        runner.revoke("synthetic-only")
        self.assertEqual(runner.api.call_count, 2)

    def test_cleanup_continues_after_gateway_failure(self):
        runner = self.runner()
        runner.api.return_value = (500, None)
        runner.keys = ["synthetic-only"]
        runner.refs = [1, 2]
        runner.registered = runner.binding_created = runner.owned = False
        runner.seed = Mock()
        runner.callback = ["/fixture/callback"]
        runner.remote = Mock(return_value=Mock(returncode=1, stdout=b""))
        runner.event = Mock()
        self.assertEqual(runner.cleanup(), ["cleanup-gateway-key"])
        self.assertEqual(runner.seed.call_count, 2)
        runner.remote.assert_called_once_with(runner.callback, check=False)


if __name__ == "__main__":
    unittest.main()
