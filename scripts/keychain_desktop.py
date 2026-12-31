#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later

"""Opt-in disposable macOS Keychain desktop experiment (Python 3.10+)."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import selectors
import shutil
import signal
import subprocess
import sys
import tempfile
import time


CODES = frozenset({
    "interaction_denied", "auth_failed", "user_canceled", "not_found",
    "security_failed", "metadata_changed", "closed", "invalid_request",
    "invalid_reference", "invalid_root", "invalid_reader", "root_not_empty",
    "random_failed", "registry_failed", "unsupported", "restore_failed",
})
AUTH_REQUIRED_STDERR = b"Error: credential store requires foreground unlock or authorization"
CALLBACK_TIMEOUT_STDERR = b"Error: credential callback timed out or canceled"
STEPS = (
    ("Build and sign", "Build two production versions; sign with the same reader identifier."),
    ("Create fixture", "Verify the generated password and a wrong-password control; only the reader is ACL-trusted."),
    ("Fresh production callback", "Success with exact token digest and no UI."),
    ("Five separate callbacks", "All five fresh processes succeed with the exact digest."),
    ("Detached callback", "A new session with closed stdin succeeds; this is not an OS login."),
    ("Lock fixture", "Only the disposable keychain locks; callback fails with empty stdout."),
    ("Unlock fixture", "Controller unlocks its keychain; production callback recovers."),
    ("Replace reader with v2", "Same path and signing identifier, changed binary hash; observe outcome."),
    ("Restore v1", "Original reader succeeds again."),
    ("Relocate identical v1", "Identical bytes at a different path; observe outcome without assuming denial."),
    ("Untrusted no-UI worker", "Independent helper worker is denied without UI."),
    ("UI worker: Deny", "Choose Deny in the native dialog; expect denial."),
    ("UI worker: Allow Once, then fresh no-UI worker", "Choose Allow (once); expect success. Under this same gate, immediately run a fresh no-UI worker to observe persistence; success there does not establish an Allow Once contract."),
    ("UI worker: Always Allow", "Choose Always Allow if prompted; expect success. Record the actual dialog or its absence and any prior persistent worker approval."),
    ("Fresh no-UI worker and original reader", "Observe worker approval; headless expects denial. Original reader still succeeds."),
    ("Cleanup and report", "Delete owned keychain, verify default/search restoration, then remove scratch."),
)


class ProbeError(Exception):
    """Only fixed, non-sensitive messages may be passed to this exception."""

    def __init__(self, message, result=None):
        super().__init__(message)
        self.result = result or {}


class Abort(ProbeError):
    pass


def require_environment(headless):
    if sys.version_info < (3, 10) or sys.platform != "darwin":
        raise ProbeError("Requires Python 3.10+ on macOS.")
    if not headless:
        if (not sys.stdin.isatty() or not sys.stdout.isatty()
                or "SSH_CONNECTION" in os.environ
                or os.stat("/dev/console").st_uid != os.getuid()):
            raise ProbeError("Interactive mode requires the local console user's real TTY, without SSH.")


def gate(number, headless, password=""):
    title, expected = STEPS[number - 1]
    print(f"\n{number}/16. {title}\nExpected: {expected}", flush=True)
    if headless:
        return
    if password and number in (13, 14):
        print("\nDisposable fixture password (NOT your macOS login password):", flush=True)
        print(password, flush=True)
        print("Copy this value now. Use it if the fixture-keychain dialog asks for a password. "
              "It is not saved in report.json.", flush=True)
    try:
        answer = input("Enter to run; q to abort: ").strip().lower()
        if answer == "q":
            raise Abort("Aborted at step gate.")
        if answer:
            raise Abort("Gate requires Enter or q.")
    except EOFError:
        raise Abort("Input closed at step gate.") from None


def run_process(argv, timeout, *, cwd=None, detached=False):
    # stdout/stderr are never printed, even on timeout or build/sign failure.
    try:
        return subprocess.run(argv, cwd=cwd, stdin=subprocess.DEVNULL,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              timeout=timeout, start_new_session=detached)
    except subprocess.TimeoutExpired:
        raise ProbeError("Process timed out.") from None
    except OSError:
        raise ProbeError("Could not start process.") from None


class Controller:
    """Bounded binary reads: never block in readline on a partial JSON line."""

    def __init__(self, argv):
        self.process = subprocess.Popen(argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                        stderr=subprocess.DEVNULL, start_new_session=True)
        self.selector = selectors.DefaultSelector()
        self.selector.register(self.process.stdout, selectors.EVENT_READ)
        self.pending = b""
        self.synchronized = True

    def response(self, timeout=30):
        deadline = time.monotonic() + timeout
        try:
            while b"\n" not in self.pending:
                remaining = deadline - time.monotonic()
                if remaining <= 0 or not self.selector.select(remaining):
                    raise ProbeError("Controller response timed out.")
                chunk = os.read(self.process.stdout.fileno(), 4096)
                if not chunk:
                    raise ProbeError("Controller closed its output.")
                self.pending += chunk
                if len(self.pending) > 65536:
                    raise ProbeError("Controller response too large.")
            line, self.pending = self.pending.split(b"\n", 1)
            result = json.loads(line)
            if not isinstance(result, dict):
                raise ValueError
            return result
        except (ValueError, OSError):
            self.synchronized = False
            raise ProbeError("Invalid controller response.") from None
        except ProbeError:
            self.synchronized = False
            raise

    def request(self, op, **fields):
        if not self.synchronized:
            raise ProbeError("Controller protocol no longer synchronized.")
        try:
            self.process.stdin.write(json.dumps({**fields, "op": op}).encode() + b"\n")
            self.process.stdin.flush()
        except (OSError, ValueError):
            self.synchronized = False
            raise ProbeError("Controller request failed.") from None
        return self.response()

    def close(self):
        # EOF first, then SIGTERM: both invoke native cleanup. Never SIGKILL the
        # controller. Lack of explicit cleanup evidence means retain scratch.
        try:
            self.process.stdin.close()
        except (OSError, ValueError):
            pass
        try:
            self.process.wait(timeout=30)
        except subprocess.TimeoutExpired:
            self.process.terminate()
            try:
                self.process.wait(timeout=30)
            except subprocess.TimeoutExpired:
                return False
        finally:
            self.selector.close()
            self.process.stdout.close()
        return self.process.returncode == 0


def atomic_copy(source, target):
    temporary = target.with_name(target.name + ".new")
    shutil.copyfile(source, temporary)
    temporary.chmod(0o700)
    os.replace(temporary, target)


def safe_result(data):
    """Whitelist helper metadata; never serialize arbitrary helper fields."""
    result = {"status": "success" if data.get("ok") is True else "denied"}
    if data.get("code") in CODES:
        result["known_code"] = data["code"]
    if type(data.get("os_status")) is int:
        result["os_status"] = data["os_status"]
    for key in ("default_unchanged", "search_restored"):
        if type(data.get(key)) is bool:
            result[key] = data[key]
    return result


class Driver:
    def __init__(self, args):
        if args.headless and args.sign_identity is not None:
            raise ProbeError("Certificate signing is desktop-only; signing-key access can prompt.")
        self.args = args
        parent = Path(args.output_parent).resolve(strict=True) if args.output_parent else None
        self.output = Path(tempfile.mkdtemp(prefix="keychain-probe-", dir=parent)).resolve()
        self.output.chmod(0o700)
        print(f"Report directory: {self.output}", flush=True)
        self.scratch = self.output / "scratch"
        self.scratch.mkdir(mode=0o700)
        self.root = Path(tempfile.mkdtemp(prefix="lilac-e2e-keychain-", dir=self.scratch))
        self.bin = self.scratch / "bin"
        self.bin.mkdir(mode=0o700)
        self.current = self.bin / "reader"
        self.helper = self.bin / "fixture"
        self.controller = None
        self.info = {}
        self.password = ""
        self.cleanup_verified = False
        self.report = {
            "status": "running", "mode": "headless" if args.headless else "desktop",
            "signing": "existing-certificate" if args.sign_identity else "ad-hoc",
            "stable_certificate_case": "requested" if args.sign_identity else "not_run",
            "steps": [{"number": n, "status": "not_run"} for n in range(1, 17)],
        }

    def save(self):
        path = self.output / "report.json"
        fd, temporary = tempfile.mkstemp(prefix=".report-", dir=self.output)
        try:
            with os.fdopen(fd, "w") as stream:
                os.fchmod(stream.fileno(), 0o600)
                json.dump(self.report, stream, indent=2)
                stream.write("\n")
                stream.flush()
                os.fsync(stream.fileno())
            os.replace(temporary, path)
        finally:
            if os.path.exists(temporary):
                os.unlink(temporary)

    def build(self):
        repo = Path(__file__).resolve().parents[1]
        if self.args.sign_identity:
            print("Step 1 may request access to your explicitly selected signing key. "
                  "That is separate from the disposable credential tested in later steps.", flush=True)
        for version in ("v1", "v2"):
            self.checked(["go", "build", "-ldflags", f"-X main.version=keychain-probe-{version}",
                          "-o", str(self.bin / version), "./cmd/lilac"], repo)
            self.sign(self.bin / version, "dev.lilac.keychain-probe.reader", self.args.sign_identity or "-")
        self.checked(["go", "build", "-tags=e2e", "-o", str(self.helper),
                      "./tests/e2e/keychain-fixture"], repo)
        self.sign(self.helper, "dev.lilac.keychain-probe.fixture", "-")
        if self.digest(self.bin / "v1") == self.digest(self.bin / "v2"):
            raise ProbeError("Reader versions unexpectedly have identical hashes.")
        atomic_copy(self.bin / "v1", self.current)
        return {"status": "success", "changed_binary_hash": True}

    @staticmethod
    def digest(path):
        return hashlib.sha256(path.read_bytes()).hexdigest()

    @staticmethod
    def checked(argv, cwd=None):
        if run_process(argv, 180, cwd=cwd).returncode != 0:
            raise ProbeError("Build or signing command failed (raw output suppressed).")

    def sign(self, path, identifier, identity):
        self.checked(["codesign", "--force", "--sign", identity, "--identifier", identifier,
                      "--timestamp=none", str(path)])
        self.checked(["codesign", "--verify", "--strict", str(path)])

    def create(self):
        self.controller = Controller([str(self.helper), "controller", "--root", str(self.root),
                                      "--reader", str(self.current)])
        data = self.controller.response()
        self.password = data.pop("password", "")
        if (data.get("ok") is not True or data.get("default_unchanged") is not True
                or not self.password or not all(isinstance(data.get(k), str) and data[k]
                    for k in ("dir", "binding", "keychain", "service", "account", "sha256"))):
            raise ProbeError("Fixture initialization failed.")
        self.info = data
        wrong = self.controller.request("check-password", password="deliberately-wrong-fixture-password")
        if (wrong.get("ok") is not False or wrong.get("code") != "auth_failed"
                or wrong.get("default_unchanged") is not True):
            raise ProbeError("Fixture wrong-password control failed.", safe_result(wrong))
        verified = self.controller.request("check-password", password=self.password)
        if verified.get("ok") is not True or verified.get("default_unchanged") is not True:
            raise ProbeError("Generated fixture password failed verification.", safe_result(verified))
        return {**safe_result(data), "password_verified": True, "wrong_password_rejected": True}

    def command(self, op):
        data = self.controller.request(op)
        if data.get("ok") is not True or data.get("default_unchanged") is not True:
            raise ProbeError("Fixture operation or metadata verification failed.", safe_result(data))
        return safe_result(data)

    def callback(self, path=None, detached=False, expect="success"):
        result = run_process([str(path or self.current), "credential", "get", "--dir",
                              self.info["dir"], "--binding", self.info["binding"],
                              "--non-interactive"], 15, detached=detached)
        matched = hashlib.sha256(result.stdout).hexdigest() == self.info["sha256"]
        success = result.returncode == 0 and matched
        denied = (result.returncode == 1 and result.stdout == b""
                  and result.stderr.rstrip(b"\r\n") == AUTH_REQUIRED_STDERR)
        record = {"status": "success" if success else "denied" if denied else "unexpected",
                  "exit": result.returncode, "matched": matched, "stdout_empty": not result.stdout}
        if denied:
            record["known_code"] = "auth_required"
        elif (result.returncode == 1 and result.stdout == b""
              and result.stderr.rstrip(b"\r\n") == CALLBACK_TIMEOUT_STDERR):
            record["known_code"] = "callback_timeout"
        if not success and not denied:
            raise ProbeError("Unexpected production callback result.", record)
        if (expect == "success" and not success) or (expect == "denied" and not denied):
            raise ProbeError("Production callback baseline failed.", record)
        return record

    def worker(self, ui=False, expect=None):
        if ui and self.args.headless:
            raise ProbeError("UI worker forbidden in headless mode.")
        if ui:
            require_environment(False)  # Recheck immediately before enabling UI.
        argv = [str(self.helper), "read", "--keychain", self.info["keychain"],
                "--service", self.info["service"], "--account", self.info["account"]]
        if ui:
            argv.append("--allow-ui")
        result = run_process(argv, 180 if ui else 15)
        try:
            data = json.loads(result.stdout)
            if not isinstance(data, dict):
                raise ValueError
        except (ValueError, UnicodeError):
            raise ProbeError("Invalid worker response.") from None
        record = safe_result(data)
        record.update(exit=result.returncode, matched=data.get("sha256") == self.info["sha256"])
        success = data.get("ok") is True and result.returncode == 0 and record["matched"]
        denied = (data.get("ok") is False and result.returncode != 0
                  and data.get("code") in {"interaction_denied", "auth_failed", "user_canceled"})
        if not success and not denied:
            raise ProbeError("Unexpected worker result.", record)
        if (expect == "denied" and not denied) or (expect == "success" and not success):
            raise ProbeError("Worker baseline failed.", record)
        return record

    def cleanup(self):
        if self.controller is None:
            return {"status": "not_run", "notes": "No controller started; scratch retained."}
        data = self.controller.request("cleanup")
        self.cleanup_verified = (data.get("ok") is True
                                 and data.get("default_unchanged") is True
                                 and data.get("search_restored") is True)
        record = safe_result(data)
        record["cleanup_verified"] = self.cleanup_verified
        return record

    def operation(self, number):
        if number == 1:
            return self.build()
        if number == 2:
            return self.create()
        if number in (3, 5):
            return self.callback(detached=number == 5)
        if number == 4:
            return {"status": "success", "reads": [self.callback() for _ in range(5)]}
        if number in (6, 7):
            metadata = self.command("lock" if number == 6 else "unlock")
            return {"status": "success", "metadata": metadata,
                    "read": self.callback(expect="denied" if number == 6 else "success")}
        if number in (8, 9, 10):
            source = self.bin / ("v2" if number == 8 else "v1")
            target = self.bin / "relocated" if number == 10 else self.current
            atomic_copy(source, target)
            if self.digest(source) != self.digest(target):
                raise ProbeError("Reader copy hash mismatch.")
            return self.callback(target, expect="success" if number == 9 else None)
        if number == 13:
            approved = self.worker(ui=True, expect="success")
            try:
                persistence = self.worker()
            except ProbeError as error:
                raise ProbeError("Post-Allow Once no-UI worker failed.",
                                 {"ui_worker": approved, "no_ui_worker": error.result}) from None
            return {"status": "success", "ui_worker": approved, "no_ui_worker": persistence,
                    "notes": "Fresh no-UI worker succeeded before Always Allow; Allow Once isolation is not established."
                    if persistence["status"] == "success" else
                    "Fresh no-UI worker denied before Always Allow; persistence not observed."}
        if number in (11, 12, 14):
            return self.worker(ui=number != 11, expect="denied" if number <= 12 else "success")
        if number == 15:
            return {"status": "success", "worker": self.worker(expect="denied" if self.args.headless else None),
                    "reader": self.callback(),
                    "notes": "Headless worker denial required and verified." if self.args.headless
                    else "Worker approval observed independently of production UI-deny callback."}
        return self.cleanup()

    def observations(self, entry):
        print(f"Result: {json.dumps(entry, sort_keys=True)}", flush=True)
        if not self.args.headless:
            try:
                note = input("Desktop observations, no passwords (Enter for none; q to abort): ")
            except EOFError:
                raise Abort("Input closed after operation.") from None
            if note.strip().lower() == "q":
                raise Abort("Aborted after operation.")
            if note:
                entry["notes"] = (entry.get("notes", "") + "\n" + self.redact(note)).strip()

    def execute(self):
        failed = False
        try:
            self.save()
            for number in range(1, 17):
                entry = self.report["steps"][number - 1]
                if self.args.headless and number in (12, 13, 14):
                    entry["notes"] = "Explicit headless mode: UI step not run."
                    continue
                gate(number, self.args.headless, self.password if number in (13, 14) else "")
                if not self.args.headless and number in (13, 14):
                    entry["fixture_password_displayed"] = True
                started = time.monotonic()
                failure = None
                try:
                    entry.update(self.operation(number))
                except (Abort, KeyboardInterrupt, EOFError):
                    entry["status"] = "aborted"
                    raise
                except ProbeError as error:
                    entry.update(error.result)
                    entry["status"] = "failed"
                    entry["notes"] = str(error)
                    failure = error
                except Exception:
                    entry["status"] = "failed"
                    entry["notes"] = "Operation failed; raw error suppressed."
                    failure = ProbeError("Operation failed; raw error suppressed.")
                finally:
                    entry["seconds"] = round(time.monotonic() - started, 3)
                self.save()  # Retain failure evidence even if the observation prompt is aborted.
                self.observations(entry)
                self.save()
                if failure:
                    raise failure
        except (ProbeError, OSError, KeyboardInterrupt, EOFError):
            failed = True
            self.report["notes"] = "Stopped or aborted; automatic native cleanup attempted. Raw errors suppressed."
        finally:
            # Cleanup is mandatory even when a gate is aborted; it has no input gate.
            if self.controller:
                if not self.cleanup_verified:
                    try:
                        self.report["cleanup"] = self.cleanup()
                    except (ProbeError, OSError):
                        self.report["cleanup"] = {"status": "unverified"}
                else:
                    self.report["cleanup"] = {"status": "success", "cleanup_verified": True,
                                              "default_unchanged": True, "search_restored": True}
                try:
                    if not self.controller.close():
                        failed = True
                except OSError:
                    failed = True
            if self.cleanup_verified:
                try:
                    shutil.rmtree(self.scratch)
                except OSError:
                    failed = True
                    self.report["retained_scratch"] = True
                    self.report["notes"] = "Native cleanup verified, but scratch removal failed."
            else:
                failed = True
                self.report["retained_scratch"] = True
            self.report["status"] = "failed" if failed else "completed"
            if self.args.sign_identity:
                self.report["stable_certificate_case"] = self.report["status"]
            try:
                self.save()
            finally:
                self.password = ""
                print(f"Report directory: {self.output}", flush=True)
                if not self.cleanup_verified:
                    print("Cleanup unverified: scratch retained; restoration is NOT claimed.", flush=True)
        return 1 if failed else 0

    def redact(self, text):
        if self.password:
            text = text.replace(self.password, "[REDACTED]")
        return text[:4000]


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--headless", action="store_true", help="No input and no UI-enabled workers")
    parser.add_argument("--output-parent", help="Existing parent for a private temporary report directory")
    parser.add_argument("--sign-identity", help="Desktop-only existing signing certificate; signing-key access can prompt")
    args = parser.parse_args(argv)
    if args.headless and args.sign_identity is not None:
        parser.error("--sign-identity is desktop-only and cannot be combined with --headless (signing-key UI)")
    try:
        require_environment(args.headless)
        # SIGTERM should unwind into the same native cleanup path as Ctrl-C.
        def interrupted(_signum, _frame):
            raise KeyboardInterrupt
        signal.signal(signal.SIGTERM, interrupted)
        return Driver(args).execute()
    except (ProbeError, OSError):
        print("Cannot run: requires macOS, a writable output parent, and a local console TTY unless --headless.",
              file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
