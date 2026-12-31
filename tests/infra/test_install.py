# SPDX-License-Identifier: GPL-3.0-or-later

"""Exercise the piped installer with a local Git remote and a stub Go compiler."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


INSTALLER = Path(__file__).resolve().parents[2] / "install.sh"


class InstallTests(unittest.TestCase):
    def test_piped_install_refs_and_failed_build_preserves_binary(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            remote = root / "remote"
            remote.mkdir()

            def git(*args):
                return subprocess.check_output(
                    ["git", "-C", str(remote), *args], text=True,
                    stderr=subprocess.PIPE).strip()

            git("init", "-q")
            git("config", "user.name", "Installer Test")
            git("config", "user.email", "installer@example.invalid")
            (remote / "payload").write_text("tagged\n")
            git("add", ".")
            git("commit", "-qm", "tagged")
            commit = git("rev-parse", "HEAD")
            git("tag", "test-version")
            git("tag", "-a", "v0.1.0-rc.1", "-m", "candidate")
            git("tag", "-a", "v0.1.0", "-m", "promote")
            (remote / "payload").write_text("latest\n")
            git("commit", "-qam", "latest")
            stubs = root / "stubs"
            stubs.mkdir()
            compiler = stubs / "go"
            compiler.write_text(
                '#!/bin/bash\nset -eu\n'
                '[[ "${FAIL_BUILD:-0}" != 1 ]] || exit 42\n'
                '[[ "$GOWORK" == off ]]\n'
                '[[ -z "${GOOS:-}" && -z "${GOARCH:-}" ]]\n'
                'while (($#)); do\n'
                '  if [[ "$1" == -ldflags ]]; then printf "%s" "$2" > "$STAMP"; fi\n'
                '  if [[ "$1" == -o ]]; then cp payload "$2"; exit; fi\n'
                '  shift\n'
                'done\nexit 1\n')
            compiler.chmod(0o755)
            env = dict(os.environ, HOME=str(root), TMPDIR=str(root),
                       PATH=str(stubs) + os.pathsep + os.environ["PATH"],
                       GOOS="invalid", GOARCH="invalid", GOWORK="/invalid", STAMP=str(root / "stamp"))
            # macOS prerequisite detection is orthogonal to fetch/build/install.
            xcrun = stubs / "xcrun"
            xcrun.write_text("#!/bin/sh\nexit 0\n")
            xcrun.chmod(0o755)

            def run(*args, **overrides):
                return subprocess.run(
                    ["bash", "-s", "--", "--no-code-signing", "--remote", str(remote), *args],
                    input=INSTALLER.read_text(), text=True, capture_output=True,
                    env=dict(env, **overrides), cwd=root)

            binary = root / ".local/bin/lilac"
            result = run()
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(binary.read_text(), "latest\n")
            self.assertEqual((root / "stamp").read_text(), "-X main.version=dev-" + git("rev-parse", "--short=12", "HEAD"))
            self.assertTrue(os.access(binary, os.X_OK))
            for ref in ("test-version", commit, "v0.1.0", "v0.1.0-rc.1"):
                result = run("--version", ref)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(binary.read_text(), "tagged\n")
                expected = ref if ref.startswith("v") else "v0.1.0"
                self.assertEqual((root / "stamp").read_text(), "-X main.version=" + expected)
            custom = root / "custom bin"
            result = run("--bin-dir", str(custom))
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual((custom / "lilac").read_text(), "latest\n")
            for args, overrides in [
                ([], {"FAIL_BUILD": "1"}),
                (["--version", "missing-ref"], {}),
                (["--version"], {}),
                (["--unknown"], {}),
            ]:
                result = run(*args, **overrides)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(binary.read_text(), "tagged\n")
            self.assertEqual(list(root.glob("lilac-install.*")), [])
            self.assertEqual(list(binary.parent.glob(".lilac-install.*")), [])

            # Neither a piped install nor a local build may publish the
            # staged executable if default macOS signing cannot proceed.
            uname = stubs / "uname"
            uname.write_text("#!/bin/sh\necho Darwin\n")
            uname.chmod(0o755)
            lock = root / "Library/Caches/com.samjetski.lilac/signing.lock"
            lock.mkdir(parents=True)
            (remote / "go.mod").touch()
            (remote / "cmd/lilac").mkdir(parents=True)
            (remote / "cmd/lilac/main.go").touch()
            (remote / "install.sh").write_bytes(INSTALLER.read_bytes())
            local = ["bash", str(INSTALLER.with_name("install-local.sh"))]
            for cmd, script in [(["bash", "-s", "--", "--remote", str(remote)],
                                 INSTALLER.read_text()), (local, None)]:
                result = subprocess.run(cmd, input=script, env=env, cwd=remote,
                                        text=True, capture_output=True)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("another installer", result.stderr)
                self.assertEqual(binary.read_text(), "tagged\n")
                self.assertEqual(list(binary.parent.glob(".lilac-install.*")), [])
            result = subprocess.run(local + ["--no-code-signing"], env=env, cwd=remote,
                                    text=True, capture_output=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(binary.read_text(), "latest\n")
            self.assertTrue((root / "stamp").read_text().endswith("-dirty"))
