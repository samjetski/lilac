# SPDX-License-Identifier: GPL-3.0-or-later

"""Stable macOS identity fallback never exposes raw platform identifiers."""
import base64
import hashlib
import importlib.util
from pathlib import Path
import plistlib
import subprocess
import unittest
from unittest.mock import Mock, mock_open, patch

spec = importlib.util.spec_from_file_location(
    "identity_helper", Path(__file__).parents[2] / "internal/targetio/helper.py")
helper = importlib.util.module_from_spec(spec)
spec.loader.exec_module(helper)

UUID = "AE98149A-1111-2222-3333-444455556666"


class TargetIdentityTests(unittest.TestCase):
    def observe(self, payload, returncode=0):
        with patch("builtins.open", side_effect=FileNotFoundError), \
                patch.object(helper.platform, "system", return_value="Darwin"), \
                patch.object(helper.subprocess, "run", return_value=Mock(
                    returncode=returncode, stdout=payload)) as run:
            result = helper.stable_identity()
        self.assertEqual(run.call_args.args[0][0], "/usr/sbin/ioreg")
        self.assertEqual(run.call_args.kwargs["timeout"], 3)
        return result

    def test_uuid_is_hashed_and_case_normalized(self):
        expected = "platform-uuid-sha256:" + hashlib.sha256(UUID.lower().encode("ascii")).hexdigest()
        for value in (UUID, UUID.lower()):
            result = self.observe(plistlib.dumps([{"IOPlatformUUID": value}]))
            self.assertEqual(result, expected)
            self.assertNotIn(value, result)

    def test_unavailable_or_malformed_remains_unknown(self):
        for records in ([], {}, ["text"], [{}], [{"IOPlatformUUID": "invalid"}],
                        [{"IOPlatformUUID": 12}],
                        [{"IOPlatformUUID": "00000000-0000-0000-0000-000000000000"}]):
            self.assertEqual(self.observe(plistlib.dumps(records)), "")
        self.assertEqual(self.observe(b"not a plist"), "")
        self.assertEqual(self.observe(b"<?xml version='1.0'?><plist><array>"), "")
        self.assertEqual(self.observe(plistlib.dumps([{"IOPlatformUUID": UUID}]), 1), "")
        for error in (FileNotFoundError(), subprocess.TimeoutExpired("ioreg", 3)):
            with patch("builtins.open", side_effect=FileNotFoundError), \
                    patch.object(helper.platform, "system", return_value="Darwin"), \
                    patch.object(helper.subprocess, "run", side_effect=error):
                self.assertEqual(helper.stable_identity(), "")

    def test_existing_ssh_identity_takes_precedence(self):
        blob = b"\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + bytes(range(32))
        data = b"ssh-ed25519 " + base64.b64encode(blob) + b" comment"
        with patch("builtins.open", mock_open(read_data=data)), \
                patch.object(helper.subprocess, "run") as run:
            result = helper.stable_identity()
        run.assert_not_called()
        self.assertEqual(result, "ssh-ed25519-sha256:" + hashlib.sha256(blob).hexdigest())
