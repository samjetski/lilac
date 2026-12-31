# SPDX-License-Identifier: GPL-3.0-or-later

"""Portable kit preparation/guest fixture and isolated native-probe wiring tests."""
import contextlib
import copy
import io
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys
import tempfile
import threading
import unittest
from unittest.mock import patch
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
import harness as h
import sbx_guest as guest
import sbx_prepare as sbx
import secret_service as service


class PreparationTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.parent = Path(self.temp.name).resolve()
        self.root = self.parent / "runs with 'quotes'"

    def invoke(self, args):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            status = h.main(["--root", str(self.root), *args])
        return status, out.getvalue(), err.getvalue()

    def prepare(self, extra=None):
        args = ["prepare", "sbx", "--gateway-url", "http://host.docker.internal:44000/v1",
                "--policy-resource", "localhost:44000", "--sbx-executable", "/opt/test tools/sbx"]
        with patch.object(h, "execute", side_effect=AssertionError("no subprocess allowed")), patch.object(h, "doctor", side_effect=AssertionError("no doctor during pure prepare")), patch.object(h.shutil, "which", return_value=None):
            status, out, err = self.invoke(args + (extra or []))
        self.assertEqual(status, 0, err)
        report = json.loads(out)
        run = Path(report["inventory"]).parent
        return run, report, json.loads((run / "operations.json").read_text())

    def test_tool_free_preparation_is_private_scoped_and_never_verified(self):
        with patch.object(h.subprocess, "run", side_effect=AssertionError("no process allowed")), patch.object(h.urllib.request, "urlopen", side_effect=AssertionError("no network allowed")):
            run, report, plan = self.prepare()
        self.assertEqual(report["status"], "prepared")
        self.assertFalse(report["runtime_verified"])
        self.assertEqual(plan["evidence"]["runtime_kit_validation"], "not-run")
        self.assertEqual(plan["evidence"]["proxy_inference"], "not-run")
        self.assertEqual(plan["policy_resource"], "localhost:44000")
        self.assertEqual(plan["gateway_url"], "http://host.docker.internal:44000/v1")
        self.assertEqual(plan["service"], h.PREFIX + run.name)
        for path in run.rglob("*"):
            self.assertEqual(path.stat().st_mode & 0o077, 0)
        with h.root_lock(self.root) as owner:
            self.assertEqual(h.load(self.root, run / "inventory.json", owner)[1]["lane"], "sbx")
        other, _, other_plan = self.prepare()
        self.assertNotEqual(run, other)
        self.assertNotEqual(plan["service"], other_plan["service"])
        self.assertEqual(sorted(p.name for p in self.parent.iterdir()), [self.root.name])

    def test_real_cli_prepares_with_empty_path(self):
        command = [sys.executable, "-B", str(h.REPO / "scripts/e2e.py"), "--root", str(self.root),
                   "prepare", "sbx", "--gateway-url", "http://gateway.test:4000",
                   "--policy-resource", "gateway.test:4000"]
        result = subprocess.run(command, env=dict(os.environ, PATH=""), text=True,
                                capture_output=True, timeout=10)
        self.assertEqual(result.returncode, 0, result.stderr)
        report = json.loads(result.stdout)
        self.assertEqual(report["status"], "prepared")
        self.assertFalse(report["runtime_verified"])
        self.assertTrue(Path(report["kit"]).is_dir())

    def test_closed_v2_structure_and_negative_contract_cases(self):
        run, _, plan = self.prepare(["--agent", "opencode"])
        spec = json.loads((run / "kit/spec.yaml").read_text())
        sbx.validate_spec(spec)
        self.assertEqual(spec["requires"], {"agent": "opencode"})
        self.assertEqual(spec["schemaVersion"], "2")
        self.assertEqual(spec["kind"], "mixin")
        self.assertNotIn("extends", spec)
        self.assertNotIn("sandbox", spec)
        self.assertNotIn("mixins", spec)
        self.assertTrue(spec["credentials"][0]["apiKey"]["proxyManaged"])
        self.assertEqual(spec["credentials"][0]["apiKey"]["inject"], [{
            "domain": "localhost:44000", "header": "Authorization", "format": "Bearer %s"}])
        self.assertEqual(spec["setup"]["install"][0]["user"], "1000")
        self.assertIsInstance(spec["setup"]["install"][0]["command"], str)
        self.assertNotIn("startup", spec["setup"])
        for bad in (dict(spec, extends="shell"), dict(spec, requires={"agent": ["shell"]}),
                    dict(spec, schemaVersion=2), dict(spec, name="../foreign")):
            with self.assertRaises(ValueError):
                sbx.validate_spec(bad)
        bad = copy.deepcopy(spec)
        bad["credentials"][0]["apiKey"]["proxyManaged"] = False
        with self.assertRaises(ValueError):
            sbx.validate_spec(bad)

    def test_plan_has_exact_scoped_commands_and_shell_roundtrips(self):
        run, _, plan = self.prepare()
        ops = {op["id"]: op for op in plan["required_operations"]}
        name = plan["sandbox"]
        self.assertEqual(ops["runtime-preflight"]["argv"], ["/opt/test tools/sbx", "version"])
        for op in ops.values():
            self.assertEqual(op["status"], "pending")
            if "argv" in op:
                self.assertEqual(shlex.split(op["shell"]), op["argv"])
                self.assertTrue(Path(op["argv"][0]).is_absolute())
                self.assertNotIn("prune", op["argv"])
                self.assertNotIn("reset", op["argv"])
        self.assertEqual(ops["scoped-secret-register"]["argv"], ["/opt/test tools/sbx", "secret", "set", name, "--sandbox", name])
        create = ops["sandbox-create"]["argv"]
        self.assertIn(str(run / "workspace"), create)
        self.assertIn(str(run / "kit"), create)
        self.assertNotIn(str(h.REPO), create)
        self.assertEqual(ops["sandbox-remove"]["argv"], ["/opt/test tools/sbx", "rm", "--force", name])
        self.assertEqual(ops["scoped-secret-remove"]["argv"], ["/opt/test tools/sbx", "secret", "rm", name, "--sandbox", name])
        self.assertEqual(json.loads((run / "credential-binding.json").read_text()), {
            "bindings": {name: {"apiKey": {"domains": ["localhost:44000"]}}}})

    def test_callback_paths_quoted_and_absent_from_kit(self):
        binary = "/opt/test tools/it's-lilac"
        config = "/opt/private fixtures/lilac home"
        run, _, plan = self.prepare(["--lilac-executable", binary, "--binding-id", "fixture-binding",
                                     "--lilac-dir", config])
        register = next(op for op in plan["required_operations"] if op["id"] == "scoped-secret-register")
        argv = register["argv"]
        callback = shlex.split(argv[argv.index("--command") + 1])
        self.assertEqual(callback, [binary, "--dir", config, "credential", "get", "--binding", "fixture-binding", "--non-interactive"])
        self.assertEqual(argv[-2:], ["--refresh", "on-demand"])
        for path in (run / "kit").rglob("*"):
            if path.is_file():
                text = path.read_text()
                for forbidden in (binary, config, "fixture-binding", "--command", "sk-"):
                    self.assertNotIn(forbidden, text)

    def test_invalid_inputs_fail_without_writes_or_secret_echo(self):
        base = ["prepare", "sbx", "--gateway-url", "http://gateway.test:4000", "--policy-resource", "gateway.test:4000"]
        cases = [["--gateway-url", "http://user:do-not-print@gateway.test"],
                 ["--gateway-url", "http://gateway.test/v1?token=do-not-print"],
                 ["--gateway-url", "http://gateway.test/#do-not-print"],
                 ["--policy-resource", "*.example.test"], ["--policy-resource", "localhost:99999"],
                 ["--sbx-executable", "../sbx"], ["--lilac-executable", "/opt/lilac"],
                 ["--lilac-executable", "/opt/lilac", "--lilac-dir", "/tmp/../foreign", "--binding-id", "fixture"]]
        for extra in cases:
            status, out, err = self.invoke(base + extra)
            self.assertEqual(status, 2)
            self.assertNotIn("do-not-print", out + err)
            self.assertFalse(self.root.exists())

    def test_prepared_inventory_cannot_trigger_compose_or_auto_cleanup(self):
        run, _, _ = self.prepare()
        with patch.object(h, "execute", side_effect=AssertionError("must not execute")):
            self.assertEqual(self.invoke(["down", "--inventory", str(run / "inventory.json")])[0], 2)
            self.assertEqual(self.invoke(["cleanup", "--older-than-hours", "0"])[0], 0)
            self.assertEqual(self.invoke(["cleanup", "--older-than-hours", "0", "--apply"])[0], 2)
        self.assertTrue(run.exists())
        m = json.loads((run / "inventory.json").read_text())
        m["project"] = "foreign-sandbox"
        h.write(run / "inventory.json", h.dumps(m))
        with h.root_lock(self.root) as owner:
            with self.assertRaises(h.Error):
                h.load(self.root, run / "inventory.json", owner)

    def test_changed_asset_and_symlink_inventory_rejected(self):
        run, _, _ = self.prepare()
        (run / "workspace/foreign").symlink_to(self.parent)
        with h.root_lock(self.root) as owner:
            with self.assertRaises(h.Error):
                h.load(self.root, run / "inventory.json", owner)
            (run / "workspace/foreign").unlink()
            h.write(run / "operations.json", "{}")
            with self.assertRaises(h.Error):
                h.load(self.root, run / "inventory.json", owner)

    def test_guest_probe_uses_proxy_and_sentinel_without_forwarding_real_key(self):
        received = []
        class Proxy(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_POST(self):
                received.append((self.path, self.headers.get("Authorization"),
                                 json.loads(self.rfile.read(int(self.headers["Content-Length"])))))
                body = json.dumps({"choices": [{"message": {"content": "lilac fixture response"}}]}).encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)
        server = ThreadingHTTPServer(("127.0.0.1", 0), Proxy)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        directory = self.parent / "proxy-guest"
        directory.mkdir(mode=0o700)
        request = {"run_id": "0" * 32, "patch": {"gateway": {
            "base_url": "http://unresolvable.invalid:4000/v1", "model": "fixture", "api_key": "proxy-managed"}}}
        guest.apply(directory, request)
        env = {"http_proxy": "http://127.0.0.1:" + str(server.server_port), "no_proxy": ""}
        with patch.dict(os.environ, env, clear=True), patch.object(guest.urllib.request, "_opener", None):
            result = guest.probe(directory, request)
        self.assertEqual(result["status"], "verified")
        self.assertEqual(received[0][0], "http://unresolvable.invalid:4000/v1/chat/completions")
        self.assertEqual(received[0][1], "Bearer proxy-managed")
        self.assertEqual(received[0][2]["model"], "fixture")
        with patch.dict(os.environ, {"LILAC_E2E_API_KEY": "do-not-send-this"}), patch.object(guest.urllib.request, "urlopen") as open_url:
            with self.assertRaises(ValueError):
                guest.probe(directory, request)
            open_url.assert_not_called()
        self.assertEqual(json.loads((directory / "probe-result.json").read_text())["status"], "failed")

    def test_bundled_guest_setup_preserves_json_and_is_idempotent(self):
        run, _, plan = self.prepare()
        directory = run / "kit/files/home/.lilac-e2e" / run.name
        target = directory / "client.json"
        h.write(target, '{"unrelated":{"theme":"dark"},"gateway":{"old":true}}\n')
        # Real Python subprocess, but no SSH, sbx, native store, or inference.
        command = [sys.executable, "-B", str(directory / "payload/guest.py"), "setup"]
        result = subprocess.run(command, text=True, capture_output=True, timeout=10)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertTrue(json.loads(result.stdout)["changed"])
        after = json.loads(target.read_text())
        self.assertEqual(after["unrelated"], {"theme": "dark"})
        self.assertTrue(after["gateway"]["old"])
        self.assertEqual(after["gateway"]["api_key"], "proxy-managed")
        inode = target.stat().st_ino
        result = subprocess.run(command, text=True, capture_output=True, timeout=10)
        self.assertEqual(result.returncode, 0)
        self.assertFalse(json.loads(result.stdout)["changed"])
        self.assertEqual(target.stat().st_ino, inode)
        self.assertEqual(target.stat().st_mode & 0o777, 0o600)
        # Preparation evidence is not promoted by an unrelated local fixture run.
        self.assertEqual(json.loads((run / "operations.json").read_text())["status"], "prepared")

    def test_guest_rejects_jsonc_duplicates_and_symlink_without_overwrite(self):
        directory = self.parent / "guest"
        directory.mkdir(mode=0o700)
        request = {"run_id": "0" * 32, "patch": {"gateway": {"api_key": "proxy-managed"}}}
        target = directory / "client.json"
        for content in ('{//comment\n"a":1}', '{"a":1,"a":2}', '[]', '{"a":NaN}'):
            h.write(target, content)
            with self.assertRaises(ValueError):
                guest.apply(directory, request)
            self.assertEqual(target.read_text(), content)
        target.unlink()
        foreign = self.parent / "foreign.json"
        h.write(foreign, "{}")
        target.symlink_to(foreign)
        with self.assertRaises(ValueError):
            guest.apply(directory, request)
        self.assertEqual(foreign.read_text(), "{}")


class SecretServiceTests(unittest.TestCase):
    def test_parent_passes_absolute_binary_into_private_bus_then_removes_home(self):
        with tempfile.TemporaryDirectory() as temp:
            binary = Path(temp).resolve() / "credential probe"
            h.write(binary, "fixture executable")
            binary.chmod(0o700)
            observed = {}
            def execute(argv, **kwargs):
                observed.update(argv=argv, env=kwargs["env"])
                self.assertTrue(Path(kwargs["env"]["HOME"]).is_dir())
                self.assertNotIn("DBUS_SESSION_BUS_ADDRESS", kwargs["env"])
                self.assertTrue(kwargs["capture_output"])
                return subprocess.CompletedProcess(argv, 0, json.dumps({"status": "passed", "secret_tool": "passed", "native_credential_probe": "passed"}), "private-output")
            out = io.StringIO()
            with patch.object(service.sys, "platform", "linux"), patch.object(service.os, "getuid", return_value=1000), patch.object(service.shutil, "which", return_value="tool"), patch.object(service.subprocess, "run", side_effect=execute), contextlib.redirect_stdout(out):
                service.main(["--credential-probe", str(binary)])
            self.assertEqual(observed["argv"][:2], ["dbus-run-session", "--"])
            self.assertEqual(observed["argv"][-2:], ["--credential-probe", str(binary)])
            self.assertFalse(Path(observed["env"]["HOME"]).exists())
            self.assertNotIn("private-output", out.getvalue())

    def test_absolute_binary_validation(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp).resolve() / "probe with spaces"
            h.write(path, "fixture executable")
            path.chmod(0o700)
            self.assertEqual(service.probe_binary(str(path)), str(path))
            for bad in ("relative/probe", str(path.parent / ".." / path.name), "/not-present/probe"):
                with self.assertRaises(RuntimeError):
                    service.probe_binary(bad)

    def test_native_probe_runs_in_isolated_session_with_no_memory_flag(self):
        with tempfile.TemporaryDirectory() as temp:
            with patch.dict(os.environ, {"DBUS_SESSION_BUS_ADDRESS": "foreign-bus", "SSH_AUTH_SOCK": "foreign-agent"}):
                env = service.isolated_environment(str(Path(temp).resolve()))
            self.assertNotIn("DBUS_SESSION_BUS_ADDRESS", env)
            self.assertNotIn("SSH_AUTH_SOCK", env)
            env["DBUS_SESSION_BUS_ADDRESS"] = "unix:path=fixture-private-bus"
            calls = []
            def execute(argv, **kwargs):
                calls.append((argv, dict(os.environ), kwargs))
                output = "fixture-secret\n" if argv[:2] == ["secret-tool", "lookup"] else ""
                return subprocess.CompletedProcess(argv, 0, output, "")
            stdout = io.StringIO()
            with patch.dict(os.environ, env, clear=True), patch.object(service.subprocess, "run", side_effect=execute), contextlib.redirect_stdout(stdout):
                service.session("/opt/test binaries/credential-probe")
            native = [c for c in calls if c[0][0] == "/opt/test binaries/credential-probe"]
            self.assertEqual(native[0][0][1:], ["doctor"])
            self.assertEqual(native[1][0][1:], ["probe", "--allow-real-store-writes", "--reads", "16", "--concurrency", "4"])
            for argv, environment, kwargs in native:
                self.assertEqual(environment["DBUS_SESSION_BUS_ADDRESS"], env["DBUS_SESSION_BUS_ADDRESS"])
                self.assertEqual(environment["HOME"], env["HOME"])
                self.assertTrue(kwargs["capture_output"])
                self.assertNotIn("--memory", argv)
            self.assertNotIn("fixture-secret", stdout.getvalue())
            self.assertEqual(json.loads(stdout.getvalue())["native_credential_probe"], "passed")

    def test_internal_session_cannot_accidentally_use_host_store(self):
        with patch.dict(os.environ, {}, clear=True), patch.object(service.subprocess, "run") as execute:
            with self.assertRaises(RuntimeError):
                service.session("/opt/credential-probe")
            execute.assert_not_called()

    def test_native_failure_cannot_emit_passed_or_process_output(self):
        def execute(argv, **kwargs):
            if argv[0] == "/opt/probe":
                raise subprocess.CalledProcessError(1, argv, "secret-output", "secret-error")
            return subprocess.CompletedProcess(argv, 0, "fixture-secret\n" if argv[:2] == ["secret-tool", "lookup"] else "", "")
        out = io.StringIO()
        with patch.object(service, "check_session"), patch.object(service.subprocess, "run", side_effect=execute), contextlib.redirect_stdout(out):
            with self.assertRaises(subprocess.CalledProcessError):
                service.session("/opt/probe")
        self.assertEqual(out.getvalue(), "")


if __name__ == "__main__":
    unittest.main()
