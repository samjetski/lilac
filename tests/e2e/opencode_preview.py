# SPDX-License-Identifier: GPL-3.0-or-later

"""Exercise the gateway config with native OpenCode and a loopback streaming fixture."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import secrets
import shutil
import sys
import tempfile
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class Catalogue(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        token = self.headers.get("Authorization", "").removeprefix("Bearer ")
        if token != "fixture-admin" and token not in getattr(self.server, "keys", {self.server.token}):
            self.send_error(403)
            return
        if self.path == "/v1/models":
            data = [{"id": "fixture-chat"}]
        elif self.path == "/model/info":
            data = [{"model_name": "fixture-chat", "model_info": {
                "mode": "chat", "max_input_tokens": 16000,
                "supported_clients": ["opencode"]}}]
        else:
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps({"data": data}).encode())

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        token = self.headers.get("Authorization", "").removeprefix("Bearer ")
        if self.path in ("/key/generate", "/key/delete") and token == "fixture-admin":
            if self.path == "/key/generate":
                self.server.token = secrets.token_hex(24)
                if not hasattr(self.server, "keys"):
                    self.server.keys = set()
                self.server.keys.add(self.server.token)
                result = {"key": self.server.token}
            else:
                self.server.keys.difference_update(body["keys"])
                result = {}
            self.send_response(200)
            self.end_headers()
            self.wfile.write(json.dumps(result).encode())
            return
        if (self.path != "/v1/chat/completions" or token not in getattr(self.server, "keys", {self.server.token})
                or body.get("model") != "fixture-chat"):
            self.send_error(403)
            return
        self.server.authenticated = True
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        for delta, reason in [({"role": "assistant", "content": "fixture reply"}, None), ({}, "stop")]:
            packet = {"id": "fixture", "object": "chat.completion.chunk", "created": 1,
                      "model": "fixture-chat", "choices": [{"index": 0, "delta": delta,
                                                           "finish_reason": reason}]}
            self.wfile.write(("data: " + json.dumps(packet) + "\n\n").encode())
        self.wfile.write(b"data: [DONE]\n\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("lilac", default="bin/lilac", nargs="?", type=Path)
    parser.add_argument("--apply", action="store_true", help="Use a disposable Linux Secret Service")
    parser.add_argument("--loopback-ssh-config", type=Path, help="Use real SSH to this same host, alias fixture")
    args = parser.parse_args()
    lilac = args.lilac.resolve()
    opencode = shutil.which("opencode")
    assert opencode, "opencode required on PATH"
    with tempfile.TemporaryDirectory() as tmp, ThreadingHTTPServer(("127.0.0.1", 0), Catalogue) as gateway:
        home = Path(tmp).resolve()
        env = {"HOME": str(home), "PATH": os.environ["PATH"], "TMPDIR": str(home),
               "LITELLM_MASTER_KEY": "fixture-admin"}
        for kind in ("CONFIG", "CACHE", "DATA", "STATE"):
            env[f"XDG_{kind}_HOME"] = str(home / kind.lower())
        threading.Thread(target=gateway.serve_forever, daemon=True).start()
        gateway.token = secrets.token_hex(24)
        gateway.authenticated = False
        session = None
        try:
            if args.apply:
                sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "infra"))
                import credential_session
                session = credential_session.start(home / "session")
                env.update(session["env"])
            config = Path(env["XDG_CONFIG_HOME"]) / "opencode/opencode.jsonc"
            url = f"http://127.0.0.1:{gateway.server_port}"
            flags = ["--local"]
            if args.loopback_ssh_config:
                flags = ["--ssh", "fixture", "--ssh-config", args.loopback_ssh_config.resolve(),
                         "--settings", config, "--gateway-url", url]
            cmd = [lilac, "client", "setup", "opencode", *flags, "--json", "--dir", home / "lilac",
                   "--target-python", sys.executable, "--probe-url", url]
            def setup(*extra):
                out = subprocess.check_output([*cmd, *extra], env=env, cwd=home, timeout=60)
                assert gateway.token.encode() not in out
                return json.loads(out)["result"]
            key, change = setup("--dry-run")["files"]
            assert config == Path(change["path"]) and not config.exists()
            assert not (home / "lilac").exists()
            keyfile = Path(key["path"])
            if args.apply:
                created = setup()
                assert created["key_action"] == "create"
                assert setup()["key_action"] == "reuse"
                assert setup("--create-key")["key_action"] == "rotate"
                inspect_flags = ["--ssh-config", args.loopback_ssh_config.resolve()] if args.loopback_ssh_config else []
                observed = subprocess.check_output(
                    [lilac, "--dir", home / "lilac", "client", "inspect", "--id", created["binding"],
                     "--live", "--json", *inspect_flags], env=env, cwd=home, timeout=60)
                assert gateway.token.encode() not in observed and b'"lilac_provider_present": true' in observed
                assert keyfile.stat().st_mode & 0o777 == 0o600
                keyfile.chmod(0o644)
                denied = subprocess.run([*cmd, "--dry-run"], env=env, cwd=home, capture_output=True, timeout=60)
                assert denied.returncode and gateway.token.encode() not in denied.stdout + denied.stderr
                keyfile.chmod(0o600)
            else:
                config.parent.mkdir(parents=True)
                config.write_text(json.dumps(change["managed_patch"]))
                keyfile.write_text(gateway.token)
                keyfile.chmod(0o600)
            models = subprocess.check_output([opencode, "--standalone", "models"],
                                             env=env, cwd=home, text=True, timeout=90)
            assert "lilac/fixture-chat" in models, "native model list omitted preview provider"
            run = [opencode, "--standalone", "run", "--model", "lilac/fixture-chat", "Say fixture reply."]
            if args.loopback_ssh_config:
                import shlex
                run = ["ssh", "-F", args.loopback_ssh_config.resolve(), "fixture",
                       "cd " + shlex.quote(str(home)) + " && " + shlex.join(
                           ["env", "-i", *[f"{k}={v}" for k, v in env.items() if k != "LITELLM_MASTER_KEY"], *run])]
            reply = subprocess.check_output(run, env=env, cwd=home, text=True, timeout=90)
            assert gateway.authenticated and "fixture reply" in reply
            print("OpenCode authenticated with the key file and returned a streamed fixture reply.")
        finally:
            gateway.shutdown()
            if session:
                credential_session.stop(home / "session")


if __name__ == "__main__":
    main()
