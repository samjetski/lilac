# SPDX-License-Identifier: GPL-3.0-or-later

"""Deterministic, account-free OpenAI upstream. Deliberately no streaming."""
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TOKEN = "fixture-upstream-key"
CONTENT = "lilac fixture response"


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass  # Never log headers, credentials, prompts, or response bodies.

    def reply(self, status, body):
        data = json.dumps(body, sort_keys=True).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def authenticated(self):
        if self.headers.get("Authorization") != "Bearer " + TOKEN:
            self.reply(401, {"error": {"message": "invalid fixture credential"}})
            return False
        return True

    def do_GET(self):
        if self.path == "/health":
            self.reply(200, {"status": "ok"})
        elif self.path == "/v1/models" and self.authenticated():
            self.reply(200, {"object": "list", "data": [
                {"id": "fixture", "object": "model", "created": 0, "owned_by": "fixture"}]})
        elif self.path != "/v1/models":
            self.reply(404, {"error": {"message": "not found"}})

    def do_POST(self):
        if not self.authenticated():
            return
        if self.path != "/v1/chat/completions":
            self.reply(404, {"error": {"message": "not found"}})
            return
        try:
            size = int(self.headers.get("Content-Length", "0"))
            if not 0 < size <= 65536:
                raise ValueError()
            body = json.loads(self.rfile.read(size))
            if (not isinstance(body, dict) or body.get("model") != "fixture"
                    or not isinstance(body.get("messages"), list) or not body["messages"]
                    or body.get("stream", False)):
                raise ValueError()
        except (ValueError, TypeError):
            self.reply(400, {"error": {"message": "expected fixture model, messages, stream=false"}})
            return
        self.reply(200, {"id": "chatcmpl-fixture", "object": "chat.completion", "created": 0,
                         "model": "fixture", "choices": [{"index": 0, "finish_reason": "stop",
                         "message": {"role": "assistant", "content": CONTENT}}],
                         "usage": {"prompt_tokens": 1, "completion_tokens": 3, "total_tokens": 4}})


if __name__ == "__main__":
    ThreadingHTTPServer(("0.0.0.0", 8080), Handler).serve_forever()
