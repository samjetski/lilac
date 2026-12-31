# SPDX-License-Identifier: GPL-3.0-or-later

from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().parents[2] / "scripts/release.py"


class ReleaseTest(unittest.TestCase):
    def test_candidates_and_immutable_promotion(self):
        with tempfile.TemporaryDirectory() as root:
            def git(*args):
                return subprocess.check_output(["git", *args], cwd=root, text=True).strip()

            def release(*args, ok=True):
                result = subprocess.run([sys.executable, SCRIPT, *args], cwd=root, capture_output=True, text=True)
                self.assertEqual(result.returncode == 0, ok, result.stderr)
                return result.stdout

            git("init", "-q")
            git("config", "user.name", "Release Test")
            git("config", "user.email", "test@example.invalid")
            git("commit", "--allow-empty", "-qm", "one")
            first = git("rev-parse", "HEAD")
            self.assertIn("v0.1.0-rc.1", release("candidate", "minor"))
            self.assertEqual(git("tag"), "")
            release("candidate", "minor", "--create", ok=False)
            git("update-ref", "refs/remotes/origin/main", first)
            release("candidate", "minor", "--create")
            self.assertEqual(git("cat-file", "-t", "v0.1.0-rc.1"), "tag")
            release("candidate", "minor", "--create")
            release("promote", "v0.1.0-rc.1", "--create", ok=False)
            git("commit", "--allow-empty", "-qm", "unreviewed")
            release("candidate", "minor", "--create", ok=False)
            release("promote", "v0.1.0-rc.2", "--create")
            self.assertEqual(git("rev-parse", "v0.1.0^{commit}"), first)
            release("promote", "v0.1.0-rc.2", "--create", ok=False)
            for bump, expected in (("major", "v1.0.0"), ("minor", "v0.2.0"), ("patch", "v0.1.1")):
                self.assertIn(expected + "-rc.1", release("candidate", bump))
