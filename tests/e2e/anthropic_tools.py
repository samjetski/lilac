# SPDX-License-Identifier: GPL-3.0-or-later

"""Opt-in: both native clients through a disposable LiteLLM Anthropic route.

Run only with the loopback fixture configuration in docs/implementation/anthropic.md.
"""
import argparse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import struct
import sys
import tempfile
import threading
import zlib

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "internal/targetio"))
from message import native_message


class Messages(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_POST(self):
        path = self.path.partition("?")[0]
        if self.headers.get("x-api-key") != "fixture-upstream":
            return self.send_error(403)
        if path == "/v1/messages/count_tokens":
            self.send_response(200)
            self.end_headers()
            self.wfile.write(b'{"input_tokens":100}')
            return
        if path != "/v1/messages":
            return self.send_error(404)
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if body["model"] != "claude-sonnet-4-6":
            return self.send_error(400)
        roles = [message["role"] for message in body["messages"]]
        if roles[-1] != "user" or "system" in roles:
            return self.send_error(400)
        fixture = self.server
        if self.headers.get("anthropic-version") != "2023-06-01":
            return self.send_error(400)
        if '"cache_control"' in json.dumps(body):
            fixture.cache_marker = True
        if body.get("output_config", {}).get("effort") == "low":
            fixture.low_effort = True
        if body.get("thinking", {}).get("type") == "adaptive":
            fixture.adaptive = True
        tool = next((t for t in body.get("tools", []) if t["name"].lower() == "read"), None)
        result = [block for m in body["messages"] if isinstance(m["content"], list)
                  for block in m["content"] if block["type"] == "tool_result" and block.get("tool_use_id") == "toolu_fixture"]
        # Read returns a tool_result with a text or base64 image content block.
        image_result = any(isinstance(part, dict) and part.get("type") == "image"
                           and part.get("source", {}).get("type") == "base64"
                           and part["source"].get("data")
                           for row in result if isinstance(row["content"], list) for part in row["content"])
        if fixture.diagnostic:
            nonce = re.search(r"Reply with exactly this text: (lilac-[0-9a-f]{24})", json.dumps(body["messages"]))
            if not nonce or body["max_tokens"] > 128:
                return self.send_error(400)
            fixture.calls += 1
            block = {"type": "text", "text": nonce[1]}
            stop = "end_turn"
        elif result and (image_result if fixture.image else fixture.nonce in json.dumps(result)):
            fixture.results += 1
            block = {"type": "text", "text": fixture.nonce}
            stop = "end_turn"
        elif not result and tool and not fixture.calls:
            fixture.calls += 1
            props = tool["input_schema"]["properties"]
            field = next(name for name in ("file_path", "path", "filePath") if name in props)
            block = {"type": "tool_use", "id": "toolu_fixture", "name": tool["name"],
                     "input": {field: str(fixture.proof)}}
            stop = "tool_use"
        else:
            return self.send_error(400)
        usage = {"input_tokens": 100, "output_tokens": 12}
        msg = {"id": "msg_fixture", "type": "message", "role": "assistant", "model": body["model"],
               "content": [], "stop_reason": None, "stop_sequence": None, "usage": usage}
        self.send_response(200)
        assert body.get("stream"), "expected a streaming native request"
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        if stop == "tool_use":
            start = dict(block, input={})
            delta = {"type": "input_json_delta", "partial_json": json.dumps(block["input"])}
        else:
            start = dict(block, text="")
            delta = {"type": "text_delta", "text": block["text"]}
        for name, fields in [
                ("message_start", {"message": msg}),
                ("content_block_start", {"index": 0, "content_block": start}),
                ("content_block_delta", {"index": 0, "delta": delta}),
                ("content_block_stop", {"index": 0}),
                ("message_delta", {"delta": {"stop_reason": stop, "stop_sequence": None}, "usage": usage}),
                ("message_stop", {})]:
            self.wfile.write((f"event: {name}\ndata: " + json.dumps(dict(type=name, **fields)) + "\n\n").encode())


def run(client, args, server, image):
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp).resolve()
        work = root / "work"
        work.mkdir()
        env = {"PATH": os.environ["PATH"], "HOME": str(root), "LANG": "C", "TMPDIR": str(root),
               "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", "DISABLE_AUTOUPDATER": "1"}
        for kind in ("CONFIG", "CACHE", "DATA", "STATE"):
            env[f"XDG_{kind}_HOME"] = str(root / kind.lower())
        key = os.environ["LITELLM_MASTER_KEY"]
        url = f"http://127.0.0.1:{args.gateway_port}"
        setup = [
            str(args.lilac.resolve()), "--json", "--dir", root/"state", "client", "setup", client, "--local",
            "--dry-run", "--target-python", sys.executable, "--gateway-url", url, "--probe-url", url,
            "--model", "lilac-fixture"]
        plan = subprocess.check_output(setup, env=dict(env, LITELLM_MASTER_KEY=key), timeout=40)
        files = json.loads(plan)["result"]["files"]
        server.calls = server.results = 0
        server.diagnostic = False
        server.low_effort = server.adaptive = server.cache_marker = False
        server.image = image
        server.proof = work/("proof.png" if image else "proof.txt")
        server.nonce = "fixture-" + secrets.token_hex(12)
        if image:
            def chunk(name, payload):
                return struct.pack(">I", len(payload)) + name + payload + struct.pack(">I", zlib.crc32(name+payload))
            header = struct.pack(">IIBBBBB", 16, 16, 8, 2, 0, 0, 0)
            pixels = (b"\0" + b"\xff\x00\x00"*16)*16
            server.proof.write_bytes(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", header) +
                                     chunk(b"IDAT", zlib.compress(pixels)) + chunk(b"IEND", b""))
        else:
            server.proof.write_text(server.nonce)
        prompt = f"Read {server.proof.name} and reply with the result."
        for f in files:
            path = Path(f["path"])
            assert path.is_relative_to(root)
            path.parent.mkdir(parents=True, exist_ok=True)
            if f["kind"] == "opencode-key":
                path.write_text(key)
                path.chmod(0o600)
            elif client == "claude":
                settings = f["after"]
                # The public preview masks env values, including the Haiku ID.
                assert settings["env"]["ANTHROPIC_DEFAULT_HAIKU_MODEL"] == "<redacted>"
                settings["env"]["ANTHROPIC_DEFAULT_HAIKU_MODEL"] = settings["model"]
                settings["env"]["ANTHROPIC_AUTH_TOKEN"] = key
                path.write_text(json.dumps(settings))
            else:
                settings = f["managed_patch"]
                assert settings["providers"]["lilac"]["models"]["lilac-fixture"]["limit"]["context"] == 18000
                settings["permissions"] = [{"action": "read", "resource": "*", "effect": "allow"}]
                path.write_text(json.dumps(settings))
        if client == "claude":
            cmd = [client, "-p", "--effort", "low", "--tools", "Read", "--allowedTools", "Read", "--max-turns", "2",
                   "--setting-sources", "user", "--strict-mcp-config", "--mcp-config", '{"mcpServers":{}}',
                   "--no-session-persistence", "--permission-mode", "dontAsk", "--output-format", "json", prompt]
        else:
            cmd = [client, "--standalone", "run", "--model", "lilac/lilac-fixture#low", "--title", "Lilac fixture", prompt]
        p = subprocess.run(cmd, cwd=work, env=env, stdin=subprocess.DEVNULL, capture_output=True, timeout=90)
        if p.returncode or server.calls != 1 or server.results != 1 or server.nonce.encode() not in p.stdout:
            raise RuntimeError(f"{client}: exit={p.returncode}, tool calls={server.calls}, verified results={server.results}")
        if not (server.low_effort and server.adaptive):
            raise RuntimeError("selected variant did not reach the Anthropic upstream")
        if not server.cache_marker:
            raise RuntimeError("no cache breakpoint reached the upstream")
        print(f"PASS {client}: {server.proof.name} tool result, adaptive low effort and native reply")
        if not image:
            server.diagnostic = True
            server.calls = 0
            hint = settings["modelPicker"]["options"][0]["behavesAs"] if client == "claude" else None
            verified = native_message(dict(client=client, model="lilac-fixture", url=url, key=key,
                                           anthropic=True, behaves_as=hint))
            if not verified or server.calls != 1:
                raise RuntimeError(f"{client}: diagnostic did not verify in one request")
            print(f"PASS {client}: one bounded diagnostic reply")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("lilac", type=Path)
    parser.add_argument("--gateway-port", type=int, required=True)
    parser.add_argument("--upstream-port", type=int, required=True)
    args = parser.parse_args()
    with ThreadingHTTPServer(("127.0.0.1", args.upstream_port), Messages) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        for agent in ("claude", "opencode"):
            for image in (False, True):
                run(agent, args, server, image)
