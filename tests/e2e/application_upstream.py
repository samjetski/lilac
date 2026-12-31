# SPDX-License-Identifier: GPL-3.0-or-later

"""Deterministic OpenAI Chat/Responses upstream for the actual Anthropic gateway bridge."""
import argparse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import subprocess
from collections import Counter
from threading import Lock

CONTENT = "lilac fixture response"
COUNTS = Counter()
LOCK = Lock()


def response_body():
    return {"id": "resp_fixture", "object": "response", "created_at": 0,
            "status": "completed", "error": None, "incomplete_details": None,
            "model": "fixture", "output": [{"id": "msg_fixture", "type": "message",
            "status": "completed", "role": "assistant", "content": [
                {"type": "output_text", "text": CONTENT, "annotations": []}]}],
            "usage": {"input_tokens": 1, "output_tokens": 3, "total_tokens": 4}}


def response_events():
    response = response_body()
    item = response["output"][0]
    part = item["content"][0]
    pending = {**response, "status": "in_progress", "output": [], "usage": None}
    events = [
        ("response.created", {"response": pending}),
        ("response.in_progress", {"response": pending}),
        ("response.output_item.added", {"output_index": 0, "item": {**item, "status": "in_progress", "content": []}}),
        ("response.content_part.added", {"item_id": item["id"], "output_index": 0, "content_index": 0,
                                         "part": {**part, "text": ""}}),
        ("response.output_text.delta", {"item_id": item["id"], "output_index": 0, "content_index": 0, "delta": CONTENT}),
        ("response.output_text.done", {"item_id": item["id"], "output_index": 0, "content_index": 0, "text": CONTENT}),
        ("response.content_part.done", {"item_id": item["id"], "output_index": 0, "content_index": 0, "part": part}),
        ("response.output_item.done", {"output_index": 0, "item": item}),
        ("response.completed", {"response": response}),
    ]
    return [{"type": name, "sequence_number": index, **payload} for index, (name, payload) in enumerate(events)]


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def reply(self, status, body):
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def authenticated(self):
        if self.headers.get("Authorization") != "Bearer fixture-upstream-key":
            self.reply(401, {"error": {"message": "invalid fixture credential"}})
            return False
        return True

    def do_GET(self):
        if self.path == "/health":
            self.reply(200, {"status": "ok"})
        elif self.path == "/fixture/stats":
            with LOCK:
                counts = dict(COUNTS)
            self.reply(200, counts)
        elif self.path == "/v1/models" and self.authenticated():
            self.reply(200, {"object": "list", "data": [{"id": "fixture", "object": "model"}]})
        elif self.path != "/v1/models":
            self.reply(404, {"error": {"message": "not found"}})

    def do_POST(self):
        if not self.authenticated():
            return
        if self.path not in ("/v1/chat/completions", "/v1/responses"):
            self.reply(404, {"error": {"message": "not found"}})
            return
        try:
            size = int(self.headers.get("Content-Length", "0"))
            if not 0 < size <= 65536:
                raise ValueError()
            body = json.loads(self.rfile.read(size))
            if body.get("model") != "fixture" or not isinstance(body.get("stream", False), bool):
                raise ValueError()
            if body.get("stream") and self.path != "/v1/responses":
                raise ValueError()
            field = "input" if self.path == "/v1/responses" else "messages"
            if not body.get(field):
                raise ValueError()
        except (ValueError, TypeError, AttributeError):
            self.reply(400, {"error": {"message": "invalid deterministic fixture request"}})
            return
        with LOCK:
            COUNTS[self.path + (":stream" if body.get("stream") else ":json")] += 1
        if body.get("stream"):
            data = "".join("event: " + event["type"] + "\ndata: " + json.dumps(event) + "\n\n"
                           for event in response_events()).encode()
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            self.wfile.flush()
        elif self.path == "/v1/responses":
            self.reply(200, response_body())
        else:
            self.reply(200, {"id": "chatcmpl-fixture", "object": "chat.completion", "created": 0,
                             "model": "fixture", "choices": [{"index": 0, "finish_reason": "stop",
                             "message": {"role": "assistant", "content": CONTENT}}],
                             "usage": {"prompt_tokens": 1, "completion_tokens": 3, "total_tokens": 4}})


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--install-root", type=Path)
    parser.add_argument("--docker-context")
    args = parser.parse_args()
    if args.install_root:
        from application_fixture import compose_argv, docker_environment, validate_root
        root, _, _ = validate_root(args.install_root)
        if not args.docker_context:
            raise SystemExit("invalid fixture root/context")
        (root / "mock_openai.py").write_bytes(Path(__file__).read_bytes())
        result = subprocess.run(compose_argv(root, "restart", "upstream"),
                                env=docker_environment(args.docker_context), capture_output=True, timeout=60)
        if result.returncode:
            raise SystemExit("fixture upstream restart failed")
        print(json.dumps({"upstream_installed": True}))
    else:
        ThreadingHTTPServer(("0.0.0.0", 8080), Handler).serve_forever()
