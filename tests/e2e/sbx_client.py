# SPDX-License-Identifier: GPL-3.0-or-later

"""Opt-in, unprivileged Linux OpenCode/sbx smoke against a disposable TLS fixture."""
import argparse
from contextlib import contextmanager
import json
import os
from pathlib import Path
import secrets
import selectors
import shlex
import shutil
import subprocess
import sys
import tempfile
import threading
from http.server import ThreadingHTTPServer

from opencode_preview import Catalogue

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "infra"))
import credential_session


@contextmanager
def https_listener(args, root, admin):
    env_file = root / ".env"
    env_file.touch(mode=0o600, exist_ok=False)
    env_file.write_text(f"LITELLM_PORT={admin.server_port}\n")
    cmd = [str(args.lilac.resolve()), "--dir", str(root), "--json", "gateway", "serve-https",
           "--hostname", args.hostname, "--port", "0", "--cert", str(args.tls_cert),
           "--key", str(args.tls_key)]
    env = {k: v for k, v in os.environ.items() if k not in ("LITELLM_PORT", "LITELLM_MASTER_KEY")}
    with subprocess.Popen(cmd, stdout=subprocess.PIPE, env=env) as server:
        try:
            with selectors.DefaultSelector() as selector:
                selector.register(server.stdout, selectors.EVENT_READ)
                if not selector.select(timeout=15):
                    raise RuntimeError("gateway serve-https startup timed out")
            yield json.loads(server.stdout.readline())["gateway_url"]
        finally:
            server.terminate()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("lilac", type=Path)
    parser.add_argument("--hostname", required=True, help="DNS name resolving to host loopback, outside guest NO_PROXY")
    parser.add_argument("--tls-cert", required=True, type=Path, help="Certificate already trusted by the sbx daemon")
    parser.add_argument("--tls-key", required=True, type=Path)
    args = parser.parse_args()
    lilac = args.lilac.resolve(strict=True)
    runtime = shutil.which("sbx")
    binding = Path.home() / ".config/sbx/credentials.yaml"
    if not runtime or binding.exists() or binding.is_symlink():
        sys.exit("use a signed-in disposable sbx host without an existing bindings file")
    with tempfile.TemporaryDirectory() as temp, ThreadingHTTPServer(("127.0.0.1", 0), Catalogue) as admin:
        root = Path(temp).resolve()
        with https_listener(args, root, admin) as origin:
            threading.Thread(target=admin.serve_forever, daemon=True).start()
            admin.token = secrets.token_hex(32)
            admin.authenticated = False
            env = dict(os.environ, LITELLM_MASTER_KEY="fixture-admin")
            name = "lilac-smoke-" + secrets.token_hex(6)
            cmd = [str(lilac), "--dir", str(root / "state"), "--json", "client", "setup",
                   "opencode", "--quiet", "--sbx", name]
            def setup(*flags):
                return json.loads(subprocess.check_output([*cmd, *flags], env=env, timeout=120))
            def inventory():
                return {x["name"]: x["id"] for x in json.loads(subprocess.check_output(
                    [runtime, "ls", "--format", "json"], timeout=20))}
            flags = ["--gateway-url", origin, "--probe-url", f"http://127.0.0.1:{admin.server_port}"]
            assert setup(*flags, "--dry-run")["status"] == "planned"
            assert not (root / "state").exists() and name not in inventory()
            kit = setup(*flags)["kit"]
            parent = root / "state/kits" / kit["id"]
            replacement = setup(*flags)["kit"]["id"]
            assert replacement != kit["id"]
            next_parent = parent.parent / replacement
            bindings = {}
            for directory in (parent, next_parent):
                bindings.update(json.loads((directory / "credential-binding.json").read_bytes())["bindings"])
            assert len(bindings) == 2
            approval = json.dumps({"bindings": bindings}).encode()
            # Keep sbx on its normal host bus; only lilac uses the isolated one.
            wrapper = root / "sbx"
            host_bus = os.environ.get("DBUS_SESSION_BUS_ADDRESS")
            restore = ("export DBUS_SESSION_BUS_ADDRESS=" + shlex.quote(host_bus)
                       if host_bus else "unset DBUS_SESSION_BUS_ADDRESS")
            wrapper.write_text("#!/bin/sh\n" + restore + "\nexec " + shlex.quote(runtime) + ' "$@"\n')
            wrapper.chmod(0o700)
            identity = None
            session = credential_session.start(root / "session")
            env.update(DBUS_SESSION_BUS_ADDRESS=session["env"]["DBUS_SESSION_BUS_ADDRESS"],
                       PATH=str(root) + ":" + env["PATH"])
            approved = grant_attempted = next_attempted = False
            try:
                binding.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
                with binding.open("xb") as output:
                    output.write(approval)
                approved = True
                subprocess.run([runtime, "create", "--name", name, "--kit", str(parent / "kit"),
                                "opencode"], check=True, timeout=900)
                identity = inventory()[name]
                activate = ["--activate-kit", kit["id"]]
                grant_attempted = True
                assert setup(*activate)["key_action"] == "create"
                assert setup(*activate)["key_action"] == "reuse"
                assert setup(*activate, "--create-key")["key_action"] == "rotate"
                doctor = [str(lilac), "--dir", str(root / "state"), "--json", "doctor",
                          "--client", "opencode", "--sbx", name, "--binding", kit["id"]]
                diagnosis = subprocess.run(doctor, env=env, capture_output=True, timeout=60)
                report = json.loads(diagnosis.stdout)
                def check(report, source, status):
                    return any(c["source"] == source and c["status"] == status for c in report["checks"])
                assert check(report, "host /v1/models", "PASS")
                assert check(report, "sbx identity", "PASS")
                assert check(report, "sbx registration", "PASS") and not admin.authenticated
                if diagnosis.returncode:
                    assert any(c["source"] == "guest /v1/models" and "no-start" in c["reason"]
                               for c in report["checks"])
                    blocked = subprocess.run([*doctor, "--send-message"], env=env, capture_output=True, timeout=110)
                    assert blocked.returncode and check(json.loads(blocked.stdout), "native inference", "NOT RUN")
                    assert not admin.authenticated
                else:
                    assert check(report, "guest /v1/models", "PASS")
                assert check(report, "registry.last_verified", "HISTORY")
                result = subprocess.run([runtime, "exec", name, "opencode", "--standalone", "run",
                                         "--model", "lilac/fixture-chat", "Say fixture reply."],
                                        capture_output=True, timeout=120)
                assert result.returncode == 0 and admin.authenticated and b"fixture reply" in result.stdout
                print("OpenCode authenticated stream, repeat setup and rotation passed")
                callback = [str(lilac), "--dir", str(root / "state"), "credential", "get",
                            "--binding", kit["id"], "--sbx-instance", identity, "--non-interactive"]
                subprocess.run(callback, env=env, stdout=subprocess.DEVNULL, check=True, timeout=15)
                original = identity
                assert inventory()[name] == original
                subprocess.run([runtime, "rm", "--force", name], check=True, timeout=90)
                identity = None
                subprocess.run([runtime, "create", "--name", name, "--kit", str(next_parent / "kit"),
                                "opencode"], check=True, timeout=900)
                identity = inventory()[name]
                assert identity != original
                diagnosis = subprocess.run(doctor, env=env, capture_output=True, timeout=60)
                assert diagnosis.returncode != 0
                report = json.loads(diagnosis.stdout)
                assert check(report, "sbx identity", "FAIL")
                assert check(report, "guest /v1/models", "NOT RUN")
                denied = subprocess.run(callback, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=15)
                assert denied.returncode and not denied.stdout and b"explicit replacement required" in denied.stderr
                next_attempted = True
                assert setup("--activate-kit", replacement)["key_action"] == "create"
                assert len(admin.keys) == 2
                setup("--revoke-kit", kit["id"])
                grant_attempted = False
                assert len(admin.keys) == 1
                assert setup("--activate-kit", replacement)["key_action"] == "reuse"
                print("Same-name replacement rejected the old callback and verified its independent grant")
            finally:
                try:
                    try:
                        if grant_attempted:
                            setup("--revoke-kit", kit["id"])
                    finally:
                        if next_attempted:
                            setup("--revoke-kit", replacement)
                    assert not getattr(admin, "keys", set())
                finally:
                    try:
                        if identity and inventory().get(name) == identity:
                            subprocess.run([runtime, "rm", "--force", name], check=True, timeout=90)
                    finally:
                        if approved and binding.read_bytes() == approval:
                            binding.unlink()
                        credential_session.stop(root / "session")


if __name__ == "__main__":
    main()
