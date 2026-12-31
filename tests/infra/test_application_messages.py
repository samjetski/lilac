# SPDX-License-Identifier: GPL-3.0-or-later

"""Probe contract tests; these do not count as live gateway coverage."""
import importlib.util
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import tempfile
import threading
import unittest

spec = importlib.util.spec_from_file_location(
    "application_messages", Path(__file__).parents[1] / "e2e/application_messages.py")
messages = importlib.util.module_from_spec(spec)
spec.loader.exec_module(messages)


class ProbeTests(unittest.TestCase):
    def exercise(self, redirect=False):
        received = []

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_POST(self):
                received.append((self.path, self.headers.get("Authorization"),
                                 json.loads(self.rfile.read(int(self.headers["Content-Length"])))))
                if redirect:
                    self.send_response(307)
                    self.send_header("Location", "/redirected")
                    self.end_headers()
                    return
                data = json.dumps({"type": "message", "role": "assistant", "content": [
                    {"type": "text", "text": "lilac fixture response"}]}).encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            with tempfile.TemporaryDirectory() as directory:
                settings = Path(directory) / "settings.json"
                settings.write_text(json.dumps({"model": "selected-from-settings", "env": {
                    "ANTHROPIC_BASE_URL": "http://127.0.0.1:" + str(server.server_port),
                    "ANTHROPIC_AUTH_TOKEN": "fixture-token",
                    "CLAUDE_CODE_MAX_CONTEXT_TOKENS": "8192"},
                    "modelPicker": {"options": [{"model": "selected-from-settings"}]}}))
                if redirect:
                    with self.assertRaisesRegex(RuntimeError, "HTTP 307"):
                        messages.probe(settings)
                else:
                    messages.probe(settings)
        finally:
            server.shutdown()
            thread.join()
            server.server_close()
        self.assertEqual(len(received), 1)
        self.assertEqual(received[0][0], "/v1/messages")
        self.assertEqual(received[0][1], "Bearer fixture-token")
        self.assertEqual(received[0][2]["model"], "selected-from-settings")

    def test_generated_settings_drive_request(self):
        self.exercise()

    def test_redirect_is_not_followed(self):
        self.exercise(redirect=True)


if __name__ == "__main__":
    unittest.main()
