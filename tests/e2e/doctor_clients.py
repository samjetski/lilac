# SPDX-License-Identifier: GPL-3.0-or-later

"""Opt-in full Lilac -> native client -> loopback fixture smoke; no paid provider."""
import argparse
from collections import Counter
import json
import os
from pathlib import Path
import re
import secrets
import shlex
import subprocess
import sys
import tempfile
import threading
from http.server import ThreadingHTTPServer

from opencode_preview import Catalogue

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "infra"))
import credential_session


class Gateway(Catalogue):
    def do_GET(self):
        if self.path == "/model/info" and self.headers.get("Authorization") == "Bearer fixture-admin":
            self.send_response(200)
            self.end_headers()
            self.wfile.write(b'{"data":[{"model_name":"fixture-chat","model_info":{"mode":"chat","max_input_tokens":16000}}]}')
        else:
            super().do_GET()

    def do_POST(self):
        if self.path not in ("/v1/messages", "/v1/chat/completions"):
            return super().do_POST()
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        token = self.headers.get("Authorization", "").removeprefix("Bearer ")
        if token not in self.server.keys or body.get("model") != "fixture-chat":
            return self.send_error(403)
        self.server.turns[self.path] += 1
        nonce = re.search(r"Reply with exactly this text: (lilac-[0-9a-f]{24})",
                          json.dumps(body["messages"])).group(1)
        if self.server.wrong_reply:
            nonce = "incorrect diagnostic reply"
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        if self.path.endswith("/messages"):
            message = {"id": "msg_fixture", "role": "assistant", "type": "message", "content": [],
                       "model": "fixture-chat", "stop_reason": None, "usage": {"input_tokens": 10, "output_tokens": 0}}
            for event, data in [
                    ("message_start", {"message": message}),
                    ("content_block_start", {"index": 0, "content_block": {"type": "text", "text": ""}}),
                    ("content_block_delta", {"index": 0, "delta": {"type": "text_delta", "text": nonce}}),
                    ("content_block_stop", {"index": 0}),
                    ("message_delta", {"delta": {"stop_reason": "end_turn"}, "usage": {"output_tokens": 5}}),
                    ("message_stop", {})]:
                self.wfile.write((f"event: {event}\ndata: " + json.dumps({"type": event, **data}) + "\n\n").encode())
        else:
            for delta, reason in [({"role": "assistant", "content": nonce}, None), ({}, "stop")]:
                data = {"id": "fixture", "object": "chat.completion.chunk", "created": 1, "model": "fixture-chat",
                        "choices": [{"index": 0, "delta": delta, "finish_reason": reason}]}
                self.wfile.write(("data: " + json.dumps(data) + "\n\n").encode())
            self.wfile.write(b"data: [DONE]\n\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("lilac", type=Path)
    parser.add_argument("--loopback-ssh-config", type=Path, help="SSH alias fixture for this same host/user")
    args = parser.parse_args()
    with tempfile.TemporaryDirectory() as tmp, ThreadingHTTPServer(("127.0.0.1", 0), Gateway) as gateway:
        root = Path(tmp).resolve()
        gateway.token = secrets.token_hex(24)
        gateway.keys = set()
        gateway.turns = Counter()
        gateway.wrong_reply = False
        threading.Thread(target=gateway.serve_forever, daemon=True).start()
        session = credential_session.start(root / "session")
        try:
            env = dict(os.environ, **{"HOME": str(root), "XDG_CONFIG_HOME": str(root/"config"),
                                      "LITELLM_MASTER_KEY": "fixture-admin",
                                      "DBUS_SESSION_BUS_ADDRESS": session["env"]["DBUS_SESSION_BUS_ADDRESS"]})
            # sshd doesn't forward HOME, PATH or XDG; keep the target fixture disposable.
            python = root / "target-python"
            python.write_text("#!/bin/sh\nexec env " + shlex.join(
                [k+"="+env[k] for k in ("HOME", "XDG_CONFIG_HOME", "PATH")] + [sys.executable]) + ' "$@"\n')
            python.chmod(0o700)
            cmd = [str(args.lilac.resolve()), "--dir", str(root/"state"), "--json"]
            target = (["--ssh", "fixture", "--ssh-config", str(args.loopback_ssh_config.resolve())]
                      if args.loopback_ssh_config else ["--local"])
            origin = f"http://127.0.0.1:{gateway.server_port}"
            for agent, endpoint in [("opencode", "/v1/chat/completions"), ("claude", "/v1/messages")]:
                setup = [*cmd, "client", "setup", agent, *target, "--target-python", str(python),
                         "--probe-url", origin, "--gateway-url", origin]
                subprocess.run(setup, env=env, stdout=subprocess.DEVNULL, check=True, timeout=90)
                doctor = [*cmd, "doctor", *target, "--client", agent, "--probe-url", origin]
                for send in (False, True):
                    before = gateway.turns.copy()
                    run = subprocess.run(doctor + (["--send-message"] if send else []),
                                         capture_output=True, env=env, timeout=110)
                    report = json.loads(run.stdout)
                    assert gateway.token.encode() not in run.stdout + run.stderr
                    assert run.returncode == 0, report
                    delta = gateway.turns-before
                    assert delta == ({endpoint: 1} if send else {}), delta
                    assert any(c["source"]=="native inference" and c["status"]==("PASS" if send else "NOT RUN")
                               for c in report["checks"])
                print(f"PASS {target[0]} {agent}: no ordinary sends, one verified native reply")
                gateway.wrong_reply = True
                before = gateway.turns.copy()
                run = subprocess.run(doctor + ["--send-message"], capture_output=True, env=env, timeout=110)
                assert run.returncode and gateway.turns-before == {endpoint: 1}
                assert any(c["source"]=="native inference" and c["status"]=="FAIL" for c in json.loads(run.stdout)["checks"])
                assert b"incorrect diagnostic reply" not in run.stdout + run.stderr
                gateway.wrong_reply = False
                before = gateway.turns.copy()
                run = subprocess.run(doctor + ["--send-message", "--model", "absent"], capture_output=True,
                                     env=env, timeout=110)
                assert run.returncode and gateway.turns == before
        finally:
            credential_session.stop(root / "session")
            gateway.shutdown()


if __name__ == "__main__":
    main()
