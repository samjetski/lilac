# SPDX-License-Identifier: GPL-3.0-or-later

"""Portable no-Docker checks for application fixture ownership and selection."""
import importlib.util
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch, Mock

spec = importlib.util.spec_from_file_location(
    "application_fixture", Path(__file__).parents[1] / "e2e/application_fixture.py")
fixture = importlib.util.module_from_spec(spec)
spec.loader.exec_module(fixture)


class FixtureTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        home = Path(self.temporary.name).resolve()
        self.home = patch.object(Path, "home", return_value=home)
        self.home.start()
        self.addCleanup(self.temporary.cleanup)
        self.addCleanup(self.home.stop)
        self.root = home / ".application-e2e-12345678"
        self.root.mkdir(mode=0o700)
        self.identity = "a" * 64
        self.project = "lilac-" + self.identity
        self.write(".env", "LILAC_ROOT_ID=" + self.identity + "\nCOMPOSE_PROJECT_NAME=" + self.project + "\n")
        self.write("docker-compose.yml", "services: {}\n")
        fixture.create_marker(self.root)

    def write(self, name, value):
        path = self.root / name
        path.write_text(value)
        path.chmod(0o600)

    def test_hostile_environment_cannot_select_another_project(self):
        hostile = {"COMPOSE_FILE": "/foreign/compose.yaml", "COMPOSE_PROJECT_NAME": "foreign",
                   "COMPOSE_ENV_FILES": "/foreign/.env", "COMPOSE_PROFILES": "foreign",
                   "COMPOSE_PATH_SEPARATOR": "!", "COMPOSE_REMOVE_ORPHANS": "1",
                   "LITELLM_MASTER_KEY": "foreign", "LITELLM_PORT": "9"}
        with patch.dict(os.environ, hostile), patch.object(fixture.subprocess, "run", return_value=Mock(returncode=0)) as run:
            fixture.cleanup(self.root, "fixture-context")
        command = run.call_args.args[0]
        self.assertEqual(command, ["docker", "compose", "--project-directory", str(self.root),
                         "--project-name", self.project, "--env-file", str(self.root / ".env"),
                         "--file", str(self.root / "docker-compose.yml"), "down", "--volumes"])
        self.assertFalse(any(k.startswith("COMPOSE_") for k in run.call_args.kwargs["env"]))
        self.assertEqual(run.call_args.kwargs["env"]["DOCKER_CONTEXT"], "fixture-context")
        self.assertNotIn("LITELLM_MASTER_KEY", run.call_args.kwargs["env"])
        self.assertFalse(self.root.exists())

    def rejected(self):
        with patch.object(fixture.subprocess, "run") as run:
            with self.assertRaises((RuntimeError, FileNotFoundError)):
                fixture.cleanup(self.root, "fixture-context")
            run.assert_not_called()
        self.assertTrue(self.root.exists())

    def test_changed_project_is_rejected_before_docker(self):
        self.write(".env", "LILAC_ROOT_ID=" + "b" * 64 + "\nCOMPOSE_PROJECT_NAME=lilac-" + "b" * 64 + "\n")
        self.rejected()

    def test_foreign_creator_is_rejected_before_docker(self):
        marker = json.loads((self.root / fixture.MARKER).read_text())
        marker["creator"]["uid"] += 1
        self.write(fixture.MARKER, json.dumps(marker))
        self.rejected()

    def test_copied_marker_is_rejected_before_docker(self):
        marker = json.loads((self.root / fixture.MARKER).read_text())
        marker["root"] += "-foreign"
        self.write(fixture.MARKER, json.dumps(marker))
        self.rejected()

    def test_missing_marker_is_not_adopted(self):
        (self.root / fixture.MARKER).unlink()
        self.rejected()

    def test_symlink_environment_is_rejected(self):
        (self.root / ".env").rename(self.root / "actual.env")
        (self.root / ".env").symlink_to(self.root / "actual.env")
        self.rejected()

    def test_symlink_root_is_rejected(self):
        alias = self.root.parent / ".application-e2e-alias123"
        alias.symlink_to(self.root, target_is_directory=True)
        with patch.object(fixture.subprocess, "run") as run:
            with self.assertRaises(RuntimeError):
                fixture.cleanup(alias, "fixture-context")
            run.assert_not_called()


if __name__ == "__main__":
    unittest.main()
