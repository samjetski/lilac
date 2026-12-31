# SPDX-License-Identifier: GPL-3.0-or-later

"""Mandatory portable tests. No Docker daemon, SSH server, or provider accounts."""
import contextlib
import copy
import io
import json
import os
from pathlib import Path
import platform
import shlex
import subprocess
import sys
import tempfile
import threading
import unittest
from unittest.mock import patch
import urllib.error
import urllib.request

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
import harness as h
from mock_openai import Handler, TOKEN, CONTENT
from http.server import ThreadingHTTPServer


class HarnessTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve() / "runs"

    def invoke(self, args):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            status = h.main(["--root", str(self.root), *args])
        return status, out.getvalue(), err.getvalue()

    def fixture(self):
        # Deterministic tool double only for provisioning assets; no skip if tools
        # are absent. Real OpenSSH is exercised exclusively by the E2E lane.
        def keygen(argv, **kwargs):
            dest = Path(argv[-1])
            h.write(dest, "fixture-private-key")
            h.write(Path(str(dest) + ".pub"), "ssh-ed25519 Zml4dHVyZQ== fixture\n")
            return ""
        args = h.parser().parse_args(["up", "ssh-ubuntu"])
        with h.root_lock(self.root, create=True) as owner:
            with patch.object(h, "execute", side_effect=keygen), patch.object(h, "tool", return_value="ssh-keygen"):
                run, m = h.create(self.root, owner, args)
        return run, m, owner

    def test_missing_tools_doctor_and_up_fail_before_writes(self):
        with patch.object(h.shutil, "which", return_value=None), patch.object(h, "execute") as execute:
            status, out, _ = self.invoke(["doctor", "ssh-ubuntu"])
            self.assertEqual(status, 2)
            self.assertIn('"blocked"', out)
            status, _, _ = self.invoke(["up", "ssh-ubuntu"])
            self.assertEqual(status, 2)
            self.assertFalse(self.root.exists())
            execute.assert_not_called()

    def test_actual_entrypoint_missing_path_is_not_success(self):
        env = dict(os.environ, PATH="", PYTHONDONTWRITEBYTECODE="1")
        result = subprocess.run([sys.executable, str(h.REPO / "scripts/e2e.py"),
                                 "doctor", "ssh-ubuntu"], env=env, text=True, capture_output=True)
        self.assertEqual(result.returncode, 2)
        self.assertEqual(json.loads(result.stdout)["status"], "blocked")

    def test_sbx_never_creates_resources_even_with_tool_present(self):
        with patch.object(h.shutil, "which", side_effect=lambda name: name), patch.object(h, "execute", return_value="sbx version v0.48.0") as execute:
            for command in ("doctor", "up", "run"):
                execute.reset_mock()
                status, out, err = self.invoke([command, "sbx"])
                self.assertEqual(status, 2)
                self.assertIn("sbx-contract", out)
                self.assertEqual([call.args[0] for call in execute.call_args_list
                                  if call.args[0][0] == "sbx"], [["sbx", "version"]])
                execute.assert_any_call(["sbx", "version"], timeout=20)
            self.assertFalse(self.root.exists())

    def test_generated_inventory_is_private_and_valid(self):
        run, m, owner = self.fixture()
        checked_run, checked = h.load(self.root, run / "inventory.json", owner)
        self.assertEqual(checked_run, run)
        self.assertEqual(checked, m)
        for p in run.rglob("*"):
            self.assertEqual(p.stat().st_mode & 0o077, 0, str(p))
        self.assertIn("StrictHostKeyChecking yes", (run / "ssh_config").read_text())
        self.assertNotIn("StrictHostKeyChecking no", (run / "ssh_config").read_text())
        self.assertIn("[127.0.0.1]:", (run / "known_hosts").read_text())

    def test_inventory_rejects_foreign_project_schema_root_and_asset_paths(self):
        run, m, owner = self.fixture()
        for key, value in (("project", "developer-stack"), ("project", h.PREFIX + "other"),
                           ("root_id", "0" * 32), ("uid", -1), ("run_id", "../escape"),
                           ("schema", 99), ("gateway_port", True),
                           ("assets", {"../outside": "abc"})):
            with self.subTest(key=key, value=value):
                invalid = dict(m, **{key: value})
                h.write(run / "inventory.json", h.dumps(invalid))
                with patch.object(h, "compose_cmd") as cmd:
                    status, _, _ = self.invoke(["down", "--inventory", str(run / "inventory.json")])
                    self.assertEqual(status, 2)
                    cmd.assert_not_called()
        h.write(run / "inventory.json", h.dumps(m))
        with self.assertRaises(h.Error):
            h.load(self.root, run / ".." / run.name / "inventory.json", owner)
        with self.assertRaises(h.Error):
            h.load(self.root.parent, run / "inventory.json", owner)

    def test_reject_symlink_tree_and_changed_compose(self):
        run, m, owner = self.fixture()
        (run / "home/escape").symlink_to(self.root.parent)
        with self.assertRaises(h.Error):
            h.load(self.root, run / "inventory.json", owner)
        (run / "home/escape").unlink()
        manifest = h.compose(m)
        manifest["volumes"]["foreign"] = {"external": True}
        h.write(run / "compose.json", h.dumps(manifest))
        # Updating the digest cannot authorize arbitrary Compose resources.
        m["assets"]["compose.json"] = h.hashlib.sha256((run / "compose.json").read_bytes()).hexdigest()
        h.write(run / "inventory.json", h.dumps(m))
        with self.assertRaises(h.Error):
            h.load(self.root, run / "inventory.json", owner)

    def test_down_missing_docker_preserves_inventory(self):
        run, _, _ = self.fixture()
        with patch.object(h.shutil, "which", return_value=None):
            status, _, err = self.invoke(["down", "--inventory", str(run / "inventory.json")])
        self.assertEqual(status, 2)
        self.assertIn("missing tool: docker", err)
        self.assertTrue(run.exists())

    def test_down_is_project_scoped_and_repeatable(self):
        run, m, _ = self.fixture()
        with patch.object(h, "tool", return_value="docker"), patch.object(h, "execute", return_value="") as execute:
            for _ in range(2):
                self.assertEqual(self.invoke(["down", "--inventory", str(run / "inventory.json")])[0], 0)
            argv = execute.call_args.args[0]
            self.assertEqual(argv[argv.index("--project-name") + 1], m["project"])
            self.assertIn("--volumes", argv)
            self.assertNotIn("--remove-orphans", argv)
            self.assertNotIn("prune", argv)
            self.assertEqual(execute.call_args.kwargs["cwd"], run)

    def test_cleanup_is_dry_by_default_bounded_and_fail_closed(self):
        run, m, owner = self.fixture()
        other, _, _ = self.fixture()
        foreign = self.root / "unrelated"
        foreign.mkdir()
        with patch.object(h, "down") as down:
            status, out, _ = self.invoke(["cleanup", "--older-than-hours", "0", "--limit", "1"])
            self.assertEqual(status, 0)
            self.assertEqual(len(json.loads(out)["runs"]), 1)
            down.assert_not_called()
            status, _, _ = self.invoke(["cleanup", "--older-than-hours", "0", "--limit", "1", "--apply"])
            self.assertEqual(status, 0)
            self.assertEqual(down.call_count, 1)
            self.assertTrue(foreign.exists())
            self.assertEqual(sum(p.exists() for p in (run, other)), 1)
        remaining = run if run.exists() else other
        h.write(remaining / "inventory.json", '{}')
        with patch.object(h, "down") as down:
            self.assertEqual(self.invoke(["cleanup", "--older-than-hours", "0", "--apply"])[0], 2)
            down.assert_not_called()

    def test_up_failure_retains_by_default_explicit_down_revalidates(self):
        run, _, _ = self.fixture()
        report = {"status": "ready"}
        for flag, expected in (([], 0), (["--down-on-failure"], 1)):
            with patch.object(h, "doctor", return_value=report), patch.object(h, "compose_cmd", side_effect=h.Error("failed")), patch.object(h, "down") as down:
                status, _, _ = self.invoke(["up", "ssh-ubuntu", "--inventory", str(run / "inventory.json"), *flag])
                self.assertEqual(status, 2)
                self.assertEqual(down.call_count, expected)
                self.assertTrue(run.exists())

    def test_run_requires_inventory_and_rejects_lane_mismatch(self):
        self.assertEqual(self.invoke(["run", "ssh-ubuntu"])[0], 2)
        run, _, _ = self.fixture()
        with patch.object(h, "doctor", return_value={"status": "ready"}), patch.object(h, "run_probe") as probe:
            self.assertEqual(self.invoke(["run", "ssh-macos", "--inventory", str(run / "inventory.json")])[0], 2)
            probe.assert_not_called()

    def test_generation_failure_leaves_no_unmanaged_run_directory(self):
        args = h.parser().parse_args(["up", "ssh-ubuntu"])
        with h.root_lock(self.root, create=True) as owner:
            with patch.object(h, "tool", side_effect=h.Error("missing ssh-keygen")):
                with self.assertRaises(h.Error):
                    h.create(self.root, owner, args)
        self.assertFalse(any(h.ID.fullmatch(p.name) for p in self.root.iterdir()))

    def test_run_key_lifecycle_and_stdin_delivery(self):
        run, m, _ = self.fixture()
        m["ssh"]["python"] = "/opt/python tools/python3"
        calls = []
        def api(run, manifest, path, body=None):
            calls.append((path, body))
            return {"key": "sk-test-virtual"} if path == "/key/generate" else {}
        response = {"status": "passed", "scope": "ssh-protocol-inference", "catalogue": True,
                    "inference": True, "invalid_key_rejected": True, "extra": "sk-should-not-be-recorded"}
        denied = urllib.error.HTTPError("http://fixture", 401, "denied", {}, None)
        with patch.object(h, "ready"), patch.object(h, "http", side_effect=api), patch.object(h, "ssh", return_value=json.dumps(response)) as ssh, patch.object(h.urllib.request.OpenerDirector, "open", side_effect=denied):
            h.run_probe(run, m)
        self.assertEqual([path for path, _ in calls], ["/key/generate", "/key/delete"])
        self.assertNotIn("sk-test-virtual", ssh.call_args.args[2])
        self.assertEqual(shlex.split(ssh.call_args.args[2])[:2], [m["ssh"]["python"], "-c"])
        self.assertEqual(json.loads(ssh.call_args.args[3])["key"], "sk-test-virtual")
        self.assertFalse((run / "virtual.key").exists())
        artifact = (run / "artifacts/run.json").read_text()
        self.assertNotIn("sk-", artifact)
        self.assertEqual(json.loads(artifact)["application_e2e"], "not-run")

    def test_failed_probe_retains_key_for_reconciliation(self):
        run, m, _ = self.fixture()
        with patch.object(h, "ready"), patch.object(h, "http", return_value={"key": "sk-test-virtual"}), patch.object(h, "ssh", side_effect=h.Error("SSH failed")):
            with self.assertRaises(h.Error):
                h.run_probe(run, m)
        self.assertEqual((run / "virtual.key").read_text(), "sk-test-virtual")
        self.assertFalse((run / "artifacts/run.json").exists())

    def test_compose_network_and_image_contract(self):
        _, m, _ = self.fixture()
        cfg = h.compose(m)
        self.assertEqual(set(cfg["services"]), {"db", "upstream", "gateway", "target"})
        for name in ("db", "upstream"):
            self.assertNotIn("ports", cfg["services"][name])
        for service in cfg["services"].values():
            self.assertNotIn("container_name", service)
            self.assertIn("healthcheck", service)
            for bind in service.get("ports", []):
                self.assertTrue(bind.startswith("127.0.0.1:"))
            if "image" in service:
                self.assertIn("@sha256:", service["image"])
        self.assertIn("./config:/fixture:ro", cfg["services"]["gateway"]["volumes"])
        self.assertNotIn("name", cfg["volumes"]["database"])

    def test_macos_attach_validation_and_reverse_forward(self):
        run, m, _ = self.fixture()
        m = copy.deepcopy(m)
        m["lane"] = "ssh-macos"
        m["ssh"] = {"host": "mac.example.test", "user": "lilac_fixture", "port": 22, "remote_port": 44001}
        h.validate_target(m["ssh"], m["lane"])
        self.assertNotIn("target", h.compose(m)["services"])
        with patch.object(h, "tool", return_value="ssh"), patch.object(h, "execute", return_value="") as execute:
            h.ssh(run, m, "true", forward=True)
            self.assertIn(f"127.0.0.1:44001:127.0.0.1:{m['gateway_port']}", execute.call_args.args[0])
        for host in ("-oProxyCommand=evil", "host\nHost *", "../../elsewhere"):
            with self.assertRaises(h.Error):
                h.validate_target(dict(m["ssh"], host=host), m["lane"])

    def test_command_environment_and_output_redaction(self):
        with patch.dict(os.environ, {"COMPOSE_FILE": "foreign.yml", "SSH_AUTH_SOCK": "foreign.sock"}):
            with patch.object(h.subprocess, "run", return_value=subprocess.CompletedProcess([], 1, "sk-secret", "sk-secret")) as run:
                with self.assertRaises(h.Error) as error:
                    h.execute(["docker", "compose"])
                self.assertNotIn("sk-secret", str(error.exception))
                self.assertNotIn("COMPOSE_FILE", run.call_args.kwargs["env"])
                self.assertNotIn("SSH_AUTH_SOCK", run.call_args.kwargs["env"])

    def test_target_python_validation_quoting_and_legacy_inventory(self):
        run, m, owner = self.fixture()
        self.assertEqual(h.target_python(h.load(self.root, run / "inventory.json", owner)[1]["ssh"]), "python3")
        source = "print('literal; $(false)')"
        for value in ("python3", "/opt/python tools/python3", "/tmp/a'$(false);python"):
            args = h.parser().parse_args(["up", "ssh-macos", "--target-python", value])
            self.assertEqual(args.target_python, value)
            m["ssh"]["python"] = value
            h.write(run / "inventory.json", h.dumps(m))
            checked = h.load(self.root, run / "inventory.json", owner)[1]
            self.assertEqual(shlex.split(h.python_command(checked, source)), [value, "-c", source])
            # A real shell must preserve the executable as one literal argument.
            result = subprocess.run(["/bin/sh", "-c", "set -- " + h.python_command(checked, source)
                                     + '; test "$#" = 3 && test "$1" = "$EXPECTED"'],
                                    env=dict(os.environ, EXPECTED=value), capture_output=True)
            self.assertEqual(result.returncode, 0)
        for value in (None, 3, "", "python3 -I", "bin/python3", "/a/../python3", "/python\n3", "/python\x7f3", "/python\x003", "/opt/"):
            m["ssh"]["python"] = value
            h.write(run / "inventory.json", h.dumps(m))
            with self.subTest(value=value), self.assertRaises(h.Error):
                h.load(self.root, run / "inventory.json", owner)
        m["ssh"].pop("python")
        m["ssh"]["unknown"] = "python3"
        h.write(run / "inventory.json", h.dumps(m))
        with self.assertRaises(h.Error):
            h.load(self.root, run / "inventory.json", owner)

    def test_readiness_uses_selected_interpreter(self):
        run, m, _ = self.fixture()
        m["ssh"]["python"] = "/opt/python tools/python3"
        with patch.object(h, "http", return_value={"data": [{"id": "fixture"}]}), patch.object(h, "ssh") as ssh:
            h.ready(run, m)
        self.assertEqual(shlex.split(ssh.call_args.args[2])[:2], [m["ssh"]["python"], "-c"])


class MockTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()
        cls.url = "http://127.0.0.1:" + str(cls.server.server_port)

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.thread.join()
        cls.server.server_close()

    def call(self, path, body=None, key=TOKEN):
        req = urllib.request.Request(self.url + path,
            data=None if body is None else json.dumps(body).encode(),
            headers={"Authorization": "Bearer " + key})
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        with opener.open(req, timeout=3) as response:
            return json.load(response)

    def test_health_models_and_deterministic_inference(self):
        self.assertEqual(self.call("/health", key="")["status"], "ok")
        self.assertEqual(self.call("/v1/models")["data"][0]["id"], "fixture")
        body = {"model": "fixture", "messages": [{"role": "user", "content": "hello"}]}
        first = self.call("/v1/chat/completions", body)
        self.assertEqual(first, self.call("/v1/chat/completions", body))
        self.assertEqual(first["choices"][0]["message"]["content"], CONTENT)
        self.assertEqual(first["usage"]["total_tokens"], 4)

    def test_reject_bad_auth_models_streaming_and_routes(self):
        cases = [("/v1/models", None, "wrong", 401),
                 ("/v1/chat/completions", {"model": "other", "messages": [{}]}, TOKEN, 400),
                 ("/v1/chat/completions", {"model": "fixture", "messages": [{}], "stream": True}, TOKEN, 400),
                 ("/v1/chat/completions", [], TOKEN, 400),
                 ("/unknown", None, TOKEN, 404)]
        for path, body, key, code in cases:
            with self.subTest(path=path, body=body):
                with self.assertRaises(urllib.error.HTTPError) as error:
                    self.call(path, body, key)
                self.assertEqual(error.exception.code, code)

    def test_protocol_probe_against_live_loopback_fixture(self):
        payload = {"url": self.url, "key": TOKEN,
                   "lane": "ssh-macos" if platform.system() == "Darwin" else "ssh-ubuntu"}
        result = subprocess.run([sys.executable, "-B", str(h.REPO / "tests/e2e/probe.py")],
                                input=json.dumps(payload), text=True, capture_output=True, timeout=10)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout)["status"], "passed")
        self.assertNotIn(TOKEN, result.stdout + result.stderr)
        payload["key"] = "wrong-secret"
        result = subprocess.run([sys.executable, "-B", str(h.REPO / "tests/e2e/probe.py")],
                                input=json.dumps(payload), text=True, capture_output=True, timeout=10)
        self.assertEqual(result.returncode, 1)
        self.assertEqual(json.loads(result.stdout)["status"], "failed")
        self.assertNotIn("wrong-secret", result.stdout + result.stderr)


if __name__ == "__main__":
    unittest.main()
