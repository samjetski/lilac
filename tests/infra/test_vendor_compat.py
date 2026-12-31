# SPDX-License-Identifier: GPL-3.0-or-later

import contextlib
import io
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "e2e"))
import vendor_compat as suite


class VendorCompatibilityTest(unittest.TestCase):
    def test_metadata_rejects_a_reported_noop_that_writes(self):
        def rewrite(binary, root, stage, *args):
            if stage == "discovery":
                return [{"id": "local", "context_window": 4096}]
            source = root / "litellm-config.yaml"
            if stage != "preview":
                with source.open("a") as stream:
                    stream.write("# write\n")
            return dict(source="omlx", upstream="local", alias="compat", apply=stage != "preview",
                        fields=[dict(field="lilac_context_window", upstream_value=4096,
                                     action="unchanged" if stage == "repeat apply" else "add")])

        errors = io.StringIO()
        with patch.dict(suite.os.environ, OMLX_LOCAL_API_BASE="http://fixture.invalid"), \
             patch.object(suite, "run_cli", side_effect=rewrite) as cli, contextlib.redirect_stderr(errors):
            self.assertEqual(suite.main(["metadata", "omlx", "--model", "local"]), 1)
            self.assertIn("repeat apply: unexpectedly rewrote", errors.getvalue())
            self.assertEqual(cli.call_count, 4)
            self.assertFalse(cli.call_args.args[1].exists())

    def test_missing_cost_opt_in_starts_nothing(self):
        with patch.object(suite, "run_cli") as cli, contextlib.redirect_stderr(io.StringIO()):
            status = suite.main(["inference", "--dir", ".", "--local", "--client", "claude",
                                 "--model", "fixture", "--binding", "fixture"])
        self.assertEqual(status, 1)
        cli.assert_not_called()

    def test_native_cli_success_requires_positive_evidence(self):
        with tempfile.TemporaryDirectory() as tmp:
            (Path(tmp) / "state.db").touch()
            for result, status in (("PASS", 0), ("NOT RUN", 1), ("FAIL", 1)):
                report = dict(binding="binding", client="opencode", model="alias",
                              checks=[dict(source="native inference", status=result)])
                with patch.object(suite, "run_cli", return_value=report) as cli, \
                     contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                    self.assertEqual(suite.main(["inference", "--dir", tmp, "--ssh", "target",
                                                 "--binding", "binding", "--client", "opencode",
                                                 "--model", "alias", "--allow-inference"]), status)
                    cli.assert_called_once()
                    self.assertEqual(cli.call_args.args[3:], ("doctor", "--binding", "binding",
                                     "--model", "alias", "--client", "opencode", "--ssh", "target",
                                     "--send-message"))

    def test_private_child_output_is_not_in_failure(self):
        child = subprocess.CompletedProcess([], 2, b"private stdout", b"private stderr")
        with patch.object(subprocess, "run", return_value=child):
            with self.assertRaisesRegex(suite.Failure, r"^discovery: CLI failed \(exit 2\)$"):
                suite.run_cli("fixture", ".", "discovery", "provider")
