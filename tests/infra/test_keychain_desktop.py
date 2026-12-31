# SPDX-License-Identifier: GPL-3.0-or-later

"""Portable driver tests: no Security calls or real subprocesses."""

import argparse
import hashlib
import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import Mock, patch


SPEC = importlib.util.spec_from_file_location(
    "keychain_desktop", Path(__file__).resolve().parents[2] / "scripts/keychain_desktop.py")
probe = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(probe)


class DriverTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.print_patch = patch("builtins.print")
        self.print_patch.start()
        self.addCleanup(self.print_patch.stop)
        self.driver = probe.Driver(argparse.Namespace(
            output_parent=self.temp.name, headless=True, sign_identity=None))
        self.token = b"test-secret-token\n"
        self.driver.info = {"dir": "state", "binding": "binding", "keychain": "fixture",
                            "service": "service", "account": "generated",
                            "sha256": hashlib.sha256(self.token).hexdigest()}
        self.driver.password = "disposable-password"

    def completed(self, stdout=None, code=0, stderr=probe.AUTH_REQUIRED_STDERR + b"\n"):
        return subprocess.CompletedProcess([], code, self.token if stdout is None else stdout,
                                           stderr)

    def test_exact_hash_no_newline_stripping_no_token_in_report(self):
        with patch.object(probe, "run_process", return_value=self.completed()):
            result = self.driver.callback()
        self.assertTrue(result["matched"])
        self.assertNotIn("test-secret", json.dumps(result))
        with patch.object(probe, "run_process", return_value=self.completed(self.token.rstrip())):
            with self.assertRaises(probe.ProbeError):
                self.driver.callback()

    def test_locked_requires_empty_output(self):
        with patch.object(probe, "run_process", return_value=self.completed(code=1)):
            with self.assertRaises(probe.ProbeError):
                self.driver.callback(expect="denied")
        with patch.object(probe, "run_process", return_value=self.completed(b"", 1)):
            self.assertEqual(self.driver.callback(expect="denied")["status"], "denied")

    def test_failed_baseline_keeps_only_safe_evidence(self):
        with patch.object(probe, "run_process", return_value=self.completed(code=1)):
            with self.assertRaises(probe.ProbeError) as error:
                self.driver.callback()
        self.assertEqual(error.exception.result["exit"], 1)
        self.assertTrue(error.exception.result["matched"])
        self.assertNotIn("test-secret", json.dumps(error.exception.result))

    def test_detached_callback(self):
        with patch.object(probe, "run_process", return_value=self.completed()) as run:
            self.driver.callback(detached=True)
        self.assertTrue(run.call_args.kwargs["detached"])
        self.assertIn("--non-interactive", run.call_args.args[0])

    def test_timeout_is_reported_but_never_accepted_as_denial(self):
        timed_out = self.completed(b"", 1, probe.CALLBACK_TIMEOUT_STDERR + b"\n")
        with patch.object(probe, "run_process", return_value=timed_out):
            with self.assertRaises(probe.ProbeError) as error:
                self.driver.callback(expect="denied")
        result = error.exception.result
        self.assertEqual(result["known_code"], "callback_timeout")
        self.assertEqual(result["status"], "unexpected")
        self.assertTrue(result["stdout_empty"])
        self.assertNotIn("stderr", result)

    def test_whitelist(self):
        result = probe.safe_result({"ok": False, "password": "secret", "token": "secret",
                                    "code": "secret", "stderr": "secret", "os_status": -25293})
        self.assertEqual(result, {"status": "denied", "os_status": -25293})

    def test_password_typed_in_note_is_redacted_before_persisting(self):
        self.driver.report["notes"] = self.driver.redact("typed disposable-password twice disposable-password")
        self.driver.save()
        path = self.driver.output / "report.json"
        self.assertNotIn("disposable-password", path.read_text())
        self.assertIn("[REDACTED]", path.read_text())
        self.assertEqual(path.stat().st_mode & 0o777, 0o600)
        self.assertEqual(self.driver.output.stat().st_mode & 0o777, 0o700)
        self.assertEqual(self.driver.root.stat().st_mode & 0o777, 0o700)
        self.assertEqual(list(self.driver.root.iterdir()), [])
        self.assertNotEqual(self.driver.root, self.driver.bin)

    def test_every_interactive_gate_and_abort(self):
        for number in range(1, 17):
            with self.subTest(number=number), patch("builtins.input", return_value="") as ask:
                probe.gate(number, False)
                ask.assert_called_once()
            with patch("builtins.input", return_value="q"):
                with self.assertRaises(probe.Abort):
                    probe.gate(number, False)
        with patch("builtins.input", side_effect=EOFError):
            with self.assertRaises(probe.Abort):
                probe.gate(1, False)

    def test_headless_no_input_no_ui(self):
        calls = []
        def operation(number):
            calls.append(number)
            if number == 16:
                self.driver.cleanup_verified = True
            return {"status": "success"}
        with patch.object(self.driver, "operation", side_effect=operation), patch(
                "builtins.input", side_effect=AssertionError("headless input")):
            self.assertEqual(self.driver.execute(), 0)
        self.assertEqual(calls, list(range(1, 12)) + [15, 16])
        self.assertEqual([self.driver.report["steps"][n - 1]["status"] for n in (12, 13, 14)],
                         ["not_run"] * 3)
        with patch.object(probe, "run_process") as run:
            with self.assertRaises(probe.ProbeError):
                self.driver.worker(ui=True)
            run.assert_not_called()

    def test_abort_cleans_controller_before_close(self):
        self.driver.args.headless = False
        controller = Mock()
        self.driver.controller = controller
        controller.request.return_value = {"ok": True, "default_unchanged": True, "search_restored": True}
        controller.close.return_value = True
        with patch("builtins.input", return_value="q"):
            self.assertEqual(self.driver.execute(), 1)
        self.assertEqual(controller.mock_calls, [unittest.mock.call.request("cleanup"), unittest.mock.call.close()])
        self.assertFalse(self.driver.scratch.exists())

    def test_cleanup_failure_retains_scratch(self):
        controller = Mock()
        self.driver.controller = controller
        controller.request.side_effect = probe.ProbeError("Controller response timed out.")
        controller.close.return_value = True
        with patch.object(self.driver, "operation", side_effect=probe.ProbeError("Process timed out.")):
            self.assertEqual(self.driver.execute(), 1)
        self.assertTrue(self.driver.scratch.exists())
        self.assertFalse(self.driver.cleanup_verified)
        controller.close.assert_called_once()
        self.assertTrue(self.driver.report["retained_scratch"])

    def test_worker_timeout_still_cleans(self):
        controller = Mock()
        self.driver.controller = controller
        controller.request.return_value = {"ok": True, "default_unchanged": True, "search_restored": True}
        controller.close.return_value = True
        with patch.object(self.driver, "operation", side_effect=lambda _: self.driver.worker()), patch.object(
                probe, "run_process", side_effect=probe.ProbeError("Process timed out.")):
            self.assertEqual(self.driver.execute(), 1)
        controller.request.assert_called_once_with("cleanup")
        self.assertFalse(self.driver.scratch.exists())

    def test_scratch_removal_failure_keeps_verified_native_cleanup(self):
        controller = Mock()
        self.driver.controller = controller
        controller.request.return_value = {"ok": True, "default_unchanged": True, "search_restored": True}
        controller.close.return_value = True
        with patch.object(self.driver, "operation", side_effect=probe.Abort("Aborted.")), patch.object(
                probe.shutil, "rmtree", side_effect=OSError("private details")):
            self.assertEqual(self.driver.execute(), 1)
        self.assertTrue(self.driver.cleanup_verified)
        self.assertTrue(self.driver.report["retained_scratch"])
        self.assertNotIn("private details", (self.driver.output / "report.json").read_text())

    def test_ui_worker_timeout_and_explicit_flag(self):
        self.driver.args.headless = False
        data = json.dumps({"ok": True, "sha256": self.driver.info["sha256"]}).encode()
        with patch.object(probe, "require_environment") as env, patch.object(
                probe, "run_process", return_value=self.completed(data)) as run:
            self.driver.worker(ui=True, expect="success")
        env.assert_called_once_with(False)
        self.assertEqual(run.call_args.args[1], 180)
        self.assertIn("--allow-ui", run.call_args.args[0])

    def test_observation_does_not_assume_failure(self):
        with patch.object(probe, "run_process", return_value=self.completed()):
            self.assertEqual(self.driver.callback(expect=None)["status"], "success")
        with patch.object(probe, "run_process", return_value=self.completed(b"", 1)):
            result = self.driver.callback(expect=None)
        self.assertEqual(result["status"], "denied")
        self.assertEqual(result["known_code"], "auth_required")
        self.assertNotIn("stderr", result)

    def test_observation_rejects_bad_bytes_crashes_and_unknown_errors(self):
        cases = [self.completed(b"wrong", 0), self.completed(b"", 0),
                 self.completed(b"", -9), self.completed(b"", 2),
                 self.completed(b"", 1, b"private error"),
                 self.completed(b"", 1, probe.AUTH_REQUIRED_STDERR + b"\nprivate error"),
                 self.completed(b"leaked-token", 1)]
        for result in cases:
            with self.subTest(code=result.returncode), patch.object(probe, "run_process", return_value=result):
                with self.assertRaises(probe.ProbeError) as error:
                    self.driver.callback(expect=None)
                self.assertEqual(error.exception.result["status"], "unexpected")
                self.assertNotIn("known_code", error.exception.result)
                self.assertNotIn("private error", json.dumps(error.exception.result))
                self.assertNotIn("leaked-token", json.dumps(error.exception.result))

    def test_step15_enforces_headless_denial(self):
        success = json.dumps({"ok": True, "sha256": self.driver.info["sha256"]}).encode()
        with patch.object(probe, "run_process", return_value=self.completed(success)), patch.object(
                self.driver, "callback") as callback:
            with self.assertRaises(probe.ProbeError):
                self.driver.operation(15)
            callback.assert_not_called()
            self.driver.args.headless = False
            result = self.driver.operation(15)
            self.assertEqual(result["worker"]["status"], "success")
            callback.assert_called_once()

    def test_allow_once_followed_immediately_by_separate_no_ui_observation(self):
        self.driver.args.headless = False
        for status in ("success", "denied"):
            with self.subTest(status=status), patch.object(self.driver, "worker", side_effect=[
                    {"status": "success", "matched": True}, {"status": status}]) as worker:
                result = self.driver.operation(13)
            self.assertEqual(worker.call_args_list, [unittest.mock.call(ui=True, expect="success"),
                                                     unittest.mock.call()])
            self.assertEqual(result["ui_worker"]["status"], "success")
            self.assertEqual(result["no_ui_worker"]["status"], status)
            if status == "success":
                self.assertIn("isolation is not established", result["notes"])

    def test_password_gate_q_aborts_and_password_is_not_reported(self):
        with patch("builtins.input", return_value="q"):
            with self.assertRaises(probe.Abort):
                probe.gate(13, False, self.driver.password)
        self.driver.save()
        self.assertNotIn(self.driver.password, (self.driver.output / "report.json").read_text())

    def test_password_is_displayed_before_the_single_allow_gate(self):
        for number in (13, 14):
            with self.subTest(number=number), patch("builtins.print") as output:
                def answer(_):
                    self.assertTrue(any(call.args == (self.driver.password,) for call in output.call_args_list))
                    return ""
                with patch("builtins.input", side_effect=answer) as ask:
                    probe.gate(number, False, self.driver.password)
                ask.assert_called_once()

    def test_password_is_never_displayed_headlessly_or_for_deny(self):
        for headless, number in ((True, 13), (True, 14), (False, 12)):
            with patch("builtins.print") as output, patch("builtins.input", return_value="") as ask:
                probe.gate(number, headless, self.driver.password)
            self.assertFalse(any(self.driver.password in str(call) for call in output.call_args_list))
            if headless:
                ask.assert_not_called()

    def fixture_controller(self, replies):
        controller = Mock()
        controller.response.return_value = {
            "ok": True, "default_unchanged": True, "password": self.driver.password,
            **self.driver.info,
        }
        controller.request.side_effect = replies
        return controller

    def test_disclosed_password_is_verified_before_ui_and_never_reported(self):
        controller = self.fixture_controller([
            {"ok": False, "code": "auth_failed", "default_unchanged": True},
            {"ok": True, "default_unchanged": True},
        ])
        with patch.object(probe, "Controller", return_value=controller):
            result = self.driver.create()
        self.assertEqual(controller.request.call_args_list, [
            unittest.mock.call("check-password", password="deliberately-wrong-fixture-password"),
            unittest.mock.call("check-password", password=self.driver.password),
        ])
        self.assertTrue(result["password_verified"])
        self.assertTrue(result["wrong_password_rejected"])
        self.assertNotIn(self.driver.password, json.dumps(result))

    def test_password_verification_rejects_false_success_and_restore_failure(self):
        for wrong in ({"ok": True, "default_unchanged": True},
                      {"ok": False, "code": "restore_failed", "default_unchanged": True},
                      {"ok": False, "code": "auth_failed", "default_unchanged": False}):
            controller = self.fixture_controller([wrong])
            with patch.object(probe, "Controller", return_value=controller), self.assertRaises(probe.ProbeError):
                self.driver.create()
            controller.request.assert_called_once()
        controller = self.fixture_controller([
            {"ok": False, "code": "auth_failed", "default_unchanged": True},
            {"ok": False, "code": "auth_failed", "default_unchanged": True},
        ])
        with patch.object(probe, "Controller", return_value=controller), self.assertRaises(probe.ProbeError):
            self.driver.create()

    def test_failure_observations_saved_before_cleanup(self):
        self.driver.args.headless = False
        controller = self.driver.controller = Mock()
        controller.close.return_value = True
        def cleanup(op):
            self.assertEqual(op, "cleanup")
            saved = json.loads((self.driver.output / "report.json").read_text())["steps"][0]
            self.assertEqual(saved["status"], "failed")
            self.assertEqual(saved["exit"], 1)
            self.assertIn("dialog disappeared [REDACTED]", saved["notes"])
            self.assertIn("Process timed out.", saved["notes"])
            return {"ok": True, "default_unchanged": True, "search_restored": True}
        controller.request.side_effect = cleanup
        def answer(prompt):
            controller.request.assert_not_called()
            if prompt.startswith("Enter"):
                return ""
            return "dialog disappeared disposable-password"
        with patch.object(self.driver, "operation", side_effect=probe.ProbeError(
                "Process timed out.", {"exit": 1})), patch("builtins.input", side_effect=answer) as ask, patch(
                "builtins.print") as output:
            self.assertEqual(self.driver.execute(), 1)
        self.assertEqual(ask.call_count, 2)
        self.assertTrue(any("Result:" in str(call) and 'failed' in str(call) for call in output.call_args_list))

    def test_abort_never_adds_observation_prompt(self):
        self.driver.args.headless = False
        for abort in (probe.Abort("Aborted."), KeyboardInterrupt(), EOFError()):
            with self.subTest(abort=type(abort)), patch.object(self.driver, "operation", side_effect=abort), patch(
                    "builtins.input", return_value="") as ask:
                self.assertEqual(self.driver.execute(), 1)
            self.assertEqual(ask.call_count, 1)  # Only the initial operation gate.

    def test_failure_observation_abort_does_not_reprompt(self):
        self.driver.args.headless = False
        for response in ("q", EOFError(), KeyboardInterrupt()):
            with self.subTest(response=type(response)), patch.object(self.driver, "operation", side_effect=probe.ProbeError(
                    "Process timed out.", {"exit": 1})), patch("builtins.input", side_effect=["", response]) as ask:
                self.assertEqual(self.driver.execute(), 1)
            self.assertEqual(ask.call_count, 2)
            self.assertEqual(self.driver.report["steps"][0]["exit"], 1)

    def test_unexpected_exception_text_is_suppressed(self):
        with patch.object(self.driver, "operation", side_effect=ValueError("private exception")):
            self.assertEqual(self.driver.execute(), 1)
        self.assertNotIn("private exception", (self.driver.output / "report.json").read_text())

    def test_builds_and_signs_only_in_step_one(self):
        with patch.object(self.driver, "build", return_value={}) as build, patch.object(
                self.driver, "create", return_value={}):
            self.driver.operation(2)
            build.assert_not_called()
            self.driver.operation(1)
            build.assert_called_once()


class ProcessTests(unittest.TestCase):
    def test_headless_certificate_rejected_before_any_work(self):
        with patch.object(probe, "Driver") as driver, patch.object(probe, "require_environment") as env, patch(
                "sys.stderr"):
            with self.assertRaises(SystemExit) as error:
                probe.main(["--headless", "--sign-identity", "existing-certificate"])
        self.assertEqual(error.exception.code, 2)
        driver.assert_not_called()
        env.assert_not_called()
        with patch.object(probe.tempfile, "mkdtemp") as mkdir:
            with self.assertRaises(probe.ProbeError):
                probe.Driver(argparse.Namespace(headless=True, sign_identity="existing-certificate"))
            mkdir.assert_not_called()

    def test_timeout_does_not_include_output(self):
        with patch.object(probe.subprocess, "run", side_effect=subprocess.TimeoutExpired(
                ["worker"], 15, output=b"secret-token", stderr=b"secret-password")):
            with self.assertRaises(probe.ProbeError) as error:
                probe.run_process(["worker"], 15)
        self.assertEqual(str(error.exception), "Process timed out.")

    def test_closed_stdin_detached_process(self):
        with patch.object(probe.subprocess, "run") as run:
            probe.run_process(["reader"], 15, detached=True)
        self.assertEqual(run.call_args.kwargs["stdin"], subprocess.DEVNULL)
        self.assertTrue(run.call_args.kwargs["start_new_session"])

    def controller(self):
        with patch.object(probe.subprocess, "Popen") as popen, patch.object(probe.selectors, "DefaultSelector"):
            controller = probe.Controller(["fixture", "controller"])
        self.assertTrue(popen.call_args.kwargs["start_new_session"])
        return controller

    def test_partial_controller_response_is_bounded(self):
        controller = self.controller()
        controller.selector.select.side_effect = [[(None, None)], []]
        with patch.object(probe.os, "read", return_value=b'{"password":"partial'):
            with self.assertRaises(probe.ProbeError):
                controller.response()
        self.assertFalse(controller.synchronized)
        with self.assertRaises(probe.ProbeError):
            controller.request("cleanup")
        controller.process.stdin.write.assert_not_called()

    def test_controller_eof_then_sigterm_never_kill(self):
        controller = self.controller()
        controller.process.wait.side_effect = [subprocess.TimeoutExpired("fixture", 30), 0]
        controller.process.returncode = 0
        self.assertTrue(controller.close())
        controller.process.stdin.close.assert_called_once()
        controller.process.terminate.assert_called_once()
        controller.process.kill.assert_not_called()

    def test_desktop_guard_rejects_ssh_and_wrong_console(self):
        with patch.object(probe.sys, "platform", "darwin"), patch.object(probe.sys.stdin, "isatty", return_value=True), patch.object(
                probe.sys.stdout, "isatty", return_value=True), patch.dict(probe.os.environ, {"SSH_CONNECTION": "yes"}):
            with self.assertRaises(probe.ProbeError):
                probe.require_environment(False)
            probe.require_environment(True)
        with patch.object(probe.sys, "platform", "darwin"), patch.object(probe.sys.stdin, "isatty", return_value=True), patch.object(
                probe.sys.stdout, "isatty", return_value=True), patch.dict(probe.os.environ, {}, clear=True), patch.object(
                probe.os, "stat", return_value=Mock(st_uid=123)), patch.object(probe.os, "getuid", return_value=456, create=True):
            with self.assertRaises(probe.ProbeError):
                probe.require_environment(False)


if __name__ == "__main__":
    unittest.main()
