# SPDX-License-Identifier: GPL-3.0-or-later

"""Hermetic tests: no native bus or credential operations."""
import json
import os
from pathlib import Path
import tempfile
import subprocess
import unittest
from unittest.mock import patch

import credential_session as session


class SessionTests(unittest.TestCase):
    def test_environment_does_not_inherit_login(self):
        with patch.dict(os.environ, {"DBUS_SESSION_BUS_ADDRESS": "user-bus",
                                     "SSH_AUTH_SOCK": "user-agent", "HOME": "user-home"}):
            env = session.child_environment(session.environment(Path("/fixture")))
        self.assertNotIn("DBUS_SESSION_BUS_ADDRESS", env)
        self.assertNotIn("SSH_AUTH_SOCK", env)
        self.assertEqual(env["HOME"], "/fixture/home")

    def test_metadata_rejects_reused_pid_and_public_permissions(self):
        with tempfile.TemporaryDirectory() as root:
            scope = Path(root)
            process = {"pid": 123, "start": "456", "boot": "boot"}
            data = {"processes": [process], "env": session.environment(scope)}
            data["env"]["DBUS_SESSION_BUS_ADDRESS"] = "unix:path=" + str(scope / "bus")
            path = scope / "session.json"
            path.write_text(json.dumps(data))
            path.chmod(0o600)
            with patch.object(session, "identity", return_value=process):
                self.assertEqual(session.load(scope), data)
                path.chmod(0o644)
                with self.assertRaises(RuntimeError):
                    session.load(scope)
            path.chmod(0o600)
            with patch.object(session, "identity", return_value={**process, "start": "789"}):
                with self.assertRaises(RuntimeError):
                    session.load(scope)

    def test_start_never_adopts_existing_scope(self):
        with tempfile.TemporaryDirectory() as root:
            with patch.object(session.subprocess, "Popen") as launch:
                with self.assertRaises(FileExistsError):
                    session.start(Path(root))
                launch.assert_not_called()

    def test_subprocess_failure_output_is_not_reported(self):
        result = subprocess.CompletedProcess(["fixture"], 1, b"sensitive-output", b"sensitive-error")
        with patch.object(session.subprocess, "run", return_value=result):
            with self.assertRaisesRegex(RuntimeError, "^fixture subprocess failed \\(output suppressed\\)$"):
                session.checked(["fixture"], {}, b"sensitive-input")


if __name__ == "__main__":
    unittest.main()
