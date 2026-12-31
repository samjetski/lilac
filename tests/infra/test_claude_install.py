# SPDX-License-Identifier: GPL-3.0-or-later

"""Native installer protocol tests: isolated HOME, fake download, real subprocesses."""
import importlib.util
import io
import json
import os
from pathlib import Path
import tempfile
from functools import partial
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location(
    "target_install_helper", Path(__file__).parents[2] / "internal/targetio/helper.py")
helper = importlib.util.module_from_spec(spec)
spec.loader.exec_module(helper)
install_claude = partial(helper.install_client, name="claude")


class Download(io.BytesIO):
    def geturl(self):
        return "https://claude.ai/install.sh"


class ClaudeInstallTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.home = Path(temporary.name).resolve()
        env = patch.dict(os.environ, HOME=str(self.home), PATH="/usr/bin:/bin")
        env.start()
        self.addCleanup(env.stop)
        self.launcher = self.home / ".local/bin/claude"
        self.request = {"version": 1, "dry_run": False, "timeout_seconds": 10}

    def executable(self, content):
        self.launcher.parent.mkdir(parents=True, exist_ok=True)
        self.launcher.write_text("#!/bin/sh\n" + content)
        self.launcher.chmod(0o700)

    def test_preview_missing_has_no_download_or_writes(self):
        with patch.object(helper.urllib.request, "urlopen") as download:
            r = install_claude(dict(self.request, dry_run=True))
        download.assert_not_called()
        self.assertEqual(r["installation"]["status"], "planned")
        self.assertEqual(list(self.home.iterdir()), [])

    def test_existing_install_skips_download_and_preview_execution(self):
        self.executable('echo checked > "$HOME/checked"\n')
        with patch.object(helper.urllib.request, "urlopen") as download:
            r = install_claude(dict(self.request, dry_run=True))
            self.assertFalse((self.home / "checked").exists())
            self.assertEqual(r["installation"]["status"], "present")
            install_claude(self.request)
            self.assertTrue((self.home / "checked").exists())
        download.assert_not_called()

    def test_install_stable_and_verify_then_reuse(self):
        script = b"""#!/bin/bash
set -eu
test "$1" = stable
mkdir -p "$HOME/.local/bin"
printf '#!/bin/sh\\ntest "$1" = --version\\n' > "$HOME/.local/bin/claude"
chmod +x "$HOME/.local/bin/claude"
echo installer-output-must-not-enter-report
"""
        with patch.object(helper.urllib.request, "urlopen", return_value=Download(script)) as download:
            r = install_claude(self.request)
            self.assertEqual(r["installation"]["status"], "installed")
            r = install_claude(self.request)
            self.assertEqual(r["installation"]["status"], "present")
            download.assert_called_once()
        self.assertNotIn("installer-output", str(r))

    def test_failed_installer_and_missing_launcher(self):
        for script, code in [(b"exit 7", "claude_install_or_version_check_failed"),
                             (b"exit 0", "claude_install_verification_failed")]:
            with self.subTest(code=code):
                with patch.object(helper.urllib.request, "urlopen", return_value=Download(script)):
                    with self.assertRaises(helper.Failure) as error:
                        install_claude(self.request)
                self.assertEqual(error.exception.code, code)

    def test_broken_launcher_is_preserved(self):
        self.launcher.parent.mkdir(parents=True)
        self.launcher.symlink_to(self.home / "missing")
        with self.assertRaises(helper.Failure) as error:
            install_claude(self.request)
        self.assertEqual(error.exception.code, "claude_launcher_conflict")
        self.assertTrue(self.launcher.is_symlink())

    def test_version_failure_and_timeout(self):
        for command, code in [("exit 8", "claude_install_or_version_check_failed"),
                              ("sleep 20", "installation_timed_out")]:
            with self.subTest(code=code):
                self.executable(command)
                with self.assertRaises(helper.Failure) as error:
                    install_claude(dict(self.request, timeout_seconds=1))
                self.assertEqual(error.exception.code, code)

    def test_opencode_existing_v1_is_preserved(self):
        self.launcher = self.home / ".opencode/bin/opencode"
        self.executable('echo "1.9.0"\n')
        before = self.launcher.read_bytes()
        preview = helper.install_client(dict(self.request, dry_run=True), "opencode")
        self.assertEqual(preview["installation"]["status"], "present")
        with self.assertRaises(helper.Failure) as error:
            helper.install_client(self.request, "opencode")
        self.assertEqual(error.exception.code, "opencode_v1_detected")
        self.assertEqual(self.launcher.read_bytes(), before)

    def test_opencode_install_and_reuse(self):
        tools = self.home / "tools"
        tools.mkdir()
        curl = tools / "curl"
        curl.write_text("""#!/bin/sh
set -eu
while [ "$1" != -o ]; do shift; done
test "$3" = https://opencode.ai/v2/install
cat > "$2" <<'INSTALL'
set -eu
test "$1" = --no-modify-path
mkdir -p "$HOME/.opencode/bin"
printf '#!/bin/sh\\necho "opencode v2.4.4"\\n' > "$HOME/.opencode/bin/opencode"
chmod +x "$HOME/.opencode/bin/opencode"
INSTALL
""")
        curl.chmod(0o700)
        with patch.dict(os.environ, PATH=f"{tools}:/usr/bin:/bin"):
            for dry, status in [(True, "planned"), (False, "installed"), (False, "present")]:
                result = helper.install_client(dict(self.request, dry_run=dry), "opencode")
                self.assertEqual(result["installation"]["status"], status)
                if dry:
                    self.assertFalse((self.home / ".opencode").exists())
            hint = helper.install_client(dict(self.request, dry_run=True), "opencode")["installation"]
            self.assertEqual((hint["version"], hint["version_source"]), ("2.4.4", "installer_receipt"))
            launcher = Path(hint["path"])
            launcher.write_text('#!/bin/sh\ntouch "$HOME/ran"\n')
            self.assertNotIn("version", helper.install_client(dict(self.request, dry_run=True), "opencode")["installation"])
            self.assertFalse((self.home / "ran").exists())

    def test_package_preview_never_executes_launcher(self):
        for source in ("homebrew", "npm"):
            if source == "homebrew":
                root = self.home / "Cellar/opencode/1.7.0_1"
                meta = root / "INSTALL_RECEIPT.json"
                data = {"source": {"versions": {"stable": "1.7.0"}}}
            else:
                root = self.home / "lib/node_modules/opencode-ai"
                meta = root / "package.json"
                data = {"name": "opencode-ai", "bin": {"opencode": "./bin/opencode"}, "version": "1.7.0"}
            self.launcher = root / "bin/opencode"
            self.executable('echo ran > "$HOME/ran"\n')
            meta.write_text(json.dumps(data))
            with patch.dict(os.environ, PATH=str(self.launcher.parent)):
                preview = partial(helper.install_client, dict(self.request, dry_run=True), "opencode")
                hint = preview()["installation"]
                self.assertEqual((hint["version"], hint["version_source"]), ("1.7.0", source))
                meta.unlink()
                os.mkfifo(meta)
                self.assertNotIn("version", preview()["installation"])
            self.assertFalse((self.home / "ran").exists())
