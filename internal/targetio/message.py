# SPDX-License-Identifier: GPL-3.0-or-later

"""One native diagnostic turn. Loaded into the target helper, or run inside sbx."""
import json
import os
from pathlib import Path
import secrets
import selectors
import shutil
import signal
import subprocess
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib import request

TURN_TIMEOUT = 40

def native_message(req):
    """The harness gets a one-use loopback token, never the gateway credential.

    This enforces the spend boundary even if a client retries or generates
    background titles. Only the selected model's single POST can leave here.
    """
    agent, model, origin = req["client"], req["model"], req["url"].rstrip("/")
    binary = shutil.which(agent)
    if not binary and agent in ("claude", "opencode"):
        candidate = Path.home() / (".local" if agent == "claude" else ".opencode") / "bin" / agent
        if candidate.is_file() and os.access(candidate, os.X_OK):
            binary = str(candidate)
    if agent not in ("claude", "opencode") or not binary or not model:
        raise ValueError("invalid harness")
    binary = str(Path(binary).resolve())
    key = req["key"]
    nonce = "lilac-" + secrets.token_hex(12)
    prompt = "Reply with exactly this text: " + nonce
    token = secrets.token_hex(32)
    anthropic = req.get("anthropic", False)
    path = "/v1/messages" if agent == "claude" or anthropic else "/v1/chat/completions"
    upstream = origin.removesuffix("/v1") + path if agent == "opencode" else origin + path
    sent = threading.Event()
    delivered = threading.Event()
    lock = threading.Lock()

    class NoRedirect(request.HTTPRedirectHandler):
        def redirect_request(self, *args):
            return None

    class Relay(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_POST(self):
            try:
                size = int(self.headers.get("Content-Length", 0))
                if (self.path.partition("?")[0] != path or not 0 < size <= 2**21
                        or self.headers.get("Authorization") != "Bearer " + token
                        and self.headers.get("x-api-key") != token):
                    self.send_error(403)
                    return
                raw = self.rfile.read(size)
                body = json.loads(raw)
                def original_message(message):
                    if message.get("role") != "user":
                        return False
                    content = message.get("content")
                    return content == prompt or (isinstance(content, list) and any(
                        item.get("type") == "text" and item.get("text") == prompt for item in content))
                if body.get("model") != model or not any(original_message(m) for m in body.get("messages", [])):
                    self.send_error(403)
                    return
                # Bound the paid generation as well as the local response buffer.
                limit = "max_completion_tokens" if "max_completion_tokens" in body else "max_tokens"
                body[limit] = min(body.get(limit, 128), 128)
                raw = json.dumps(body).encode()
                headers = {"Content-Type": "application/json", "Authorization": "Bearer " + key}
                for header in ("anthropic-version", "anthropic-beta"):
                    if header in self.headers:
                        headers[header] = self.headers[header]
                outgoing = request.Request(upstream, data=raw, headers=headers)
                handlers = [NoRedirect()]
                if not req.get("kit"):
                    handlers.append(request.ProxyHandler({}))
                with lock:
                    if sent.is_set():
                        self.send_error(403)
                        return
                    sent.set()
                with request.build_opener(*handlers).open(outgoing, timeout=30) as result:
                    self.send_response(result.status)
                    self.send_header("Content-Type", result.headers.get("Content-Type", "application/json"))
                    self.end_headers()
                    total = 0
                    while chunk := result.read1(16384):
                        total += len(chunk)
                        if total > 2**20:
                            return
                        self.wfile.write(chunk)
                    delivered.set()
            except (OSError, ValueError):
                self.send_error(502)

    class Server(ThreadingHTTPServer):
        def handle_error(self, *_):
            pass  # Never relay arbitrary response bodies or native diagnostics.

    with Server(("127.0.0.1", 0), Relay) as relay, tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp).resolve()
        work = root / "work"
        work.mkdir()
        # Do not load auth databases, user plugins, project files or vendor keys.
        env = {"HOME": str(root), "PATH": os.environ["PATH"], "LANG": "C",
               "NO_PROXY": "127.0.0.1,localhost", "TMPDIR": str(root)}
        for kind in ("DATA", "CONFIG", "STATE", "CACHE"):
            env[f"XDG_{kind}_HOME"] = str(root / kind.lower())
        base = f"http://127.0.0.1:{relay.server_port}"
        if agent == "opencode":
            # OpenCode also discovers project config in ancestors of the cwd.
            for parent in (work, *work.parents):
                if any((parent / p).exists() for p in ("opencode.json", "opencode.jsonc", ".opencode", "AGENTS.md")):
                    raise ValueError("project configuration in temporary path")
            config = root / "config/opencode/opencode.json"
            config.parent.mkdir(parents=True)
            settings = {
                "providers": {"lilac": {"package": "@opencode/ai/providers/openai-compatible",
                    "settings": {"baseURL": base + "/v1", "apiKey": token}, "models": {model: {"package": "@opencode/ai/providers/anthropic-compatible"} if anthropic else {}}}},
                "permissions": [{"action": "*", "resource": "*", "effect": "deny"}],
            }
            # On Messages the one-step instruction becomes an assistant prefill.
            # The relay independently enforces one outgoing request.
            if not anthropic:
                settings["agents"] = {"build": {"steps": 1}}
            config.write_text(json.dumps(settings))
            args = ["--standalone", "run", "--title", "Lilac test message", "--model", "lilac/" + model, prompt]
        else:
            env.update(ANTHROPIC_BASE_URL=base, ANTHROPIC_AUTH_TOKEN=token,
                       CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC="1", DISABLE_AUTOUPDATER="1")
            args = ["--print", "--model", model, "--output-format", "json", "--tools", "",
                    "--max-turns", "1", "--permission-mode", "dontAsk", "--restricted",
                    "--strict-mcp-config", "--mcp-config", '{"mcpServers":{}}', "--setting-sources", "",
                    "--disable-slash-commands", "--no-session-persistence", "--no-chrome", prompt]
            if req.get("behaves_as"):
                picker = {"options": [{"model": model, "behavesAs": req["behaves_as"]}]}
                args[:0] = ["--settings", json.dumps({"modelPicker": picker})]
        threading.Thread(target=relay.serve_forever, daemon=True).start()
        proc = subprocess.Popen([binary, *args], env=env, cwd=work, stdin=subprocess.DEVNULL,
                                stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, start_new_session=True)
        output = bytearray()
        deadline = time.monotonic() + TURN_TIMEOUT
        try:
            with selectors.DefaultSelector() as selector:
                selector.register(proc.stdout, selectors.EVENT_READ)
                while len(output) <= 65536:
                    if not selector.select(max(0, deadline - time.monotonic())):
                        raise TimeoutError()
                    chunk = os.read(proc.stdout.fileno(), 8192)
                    if not chunk:
                        break
                    output.extend(chunk)
            if len(output) > 65536 or proc.wait(timeout=max(0, deadline-time.monotonic())) or not delivered.is_set():
                raise ValueError("native message failed")
            if agent == "claude":
                reply = json.loads(output)
                return reply.get("is_error") is False and reply.get("result", "").strip() == nonce
            return output.strip() == nonce.encode()
        finally:
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            except PermissionError:
                if proc.poll() is None:
                    raise
            proc.stdout.close()
            proc.wait()
            relay.shutdown()
