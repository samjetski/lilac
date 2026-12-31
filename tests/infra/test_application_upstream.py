# SPDX-License-Identifier: GPL-3.0-or-later

"""Wire-contract checks for the deterministic Responses SSE upstream."""
import importlib.util
import json
from http.server import ThreadingHTTPServer
from pathlib import Path
import threading
import unittest
import urllib.error
import urllib.request

spec = importlib.util.spec_from_file_location(
    "application_upstream", Path(__file__).parents[1] / "e2e/application_upstream.py")
upstream = importlib.util.module_from_spec(spec)
spec.loader.exec_module(upstream)


class UpstreamTests(unittest.TestCase):
    def setUp(self):
        upstream.COUNTS.clear()
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), upstream.Handler)
        self.thread = threading.Thread(target=self.server.serve_forever)
        self.thread.start()
        self.base = "http://127.0.0.1:" + str(self.server.server_port)

    def tearDown(self):
        self.server.shutdown()
        self.thread.join()
        self.server.server_close()

    def request(self, body, token="fixture-upstream-key"):
        return urllib.request.urlopen(urllib.request.Request(self.base + "/v1/responses",
            data=json.dumps(body).encode(), headers={"Authorization": "Bearer " + token,
                                                   "Content-Type": "application/json"}), timeout=5)

    def test_stream_delta_and_terminal_response_agree(self):
        with self.request({"model": "fixture", "stream": True, "input": "private fixture prompt"}) as response:
            self.assertEqual(response.headers["Content-Type"], "text/event-stream")
            frames = response.read().decode().strip().split("\n\n")
        events = []
        for frame in frames:
            name, data = frame.splitlines()
            self.assertTrue(name.startswith("event: "))
            self.assertTrue(data.startswith("data: "))
            event = json.loads(data[6:])
            self.assertEqual(name[7:], event["type"])
            events.append(event)
        self.assertEqual([e["sequence_number"] for e in events], list(range(len(events))))
        self.assertEqual(events[0]["type"], "response.created")
        self.assertEqual(events[-1]["type"], "response.completed")
        text = "".join(e["delta"] for e in events if e["type"] == "response.output_text.delta")
        final = events[-1]["response"]
        self.assertEqual(text, "lilac fixture response")
        self.assertEqual(final["output"][0]["content"][0]["text"], text)
        self.assertEqual(final["output"][0]["type"], "message")
        self.assertEqual(final["status"], "completed")
        with urllib.request.urlopen(self.base + "/fixture/stats", timeout=5) as response:
            self.assertEqual(json.load(response), {"/v1/responses:stream": 1})

    def test_nonstream_still_returns_completed_message(self):
        with self.request({"model": "fixture", "stream": False, "input": "fixture"}) as response:
            self.assertEqual(response.headers["Content-Type"], "application/json")
            body = json.load(response)
        self.assertEqual(body["status"], "completed")
        self.assertEqual(body["output"][0]["content"][0]["text"], "lilac fixture response")

    def test_invalid_auth_model_and_stream_fail_closed(self):
        cases = [({"model": "fixture", "input": "fixture"}, "wrong", 401),
                 ({"model": "other", "input": "fixture"}, "fixture-upstream-key", 400),
                 ({"model": "fixture", "input": "fixture", "stream": "true"}, "fixture-upstream-key", 400)]
        for body, token, status in cases:
            with self.subTest(status=status, body=body):
                with self.assertRaises(urllib.error.HTTPError) as caught:
                    self.request(body, token)
                self.assertEqual(caught.exception.code, status)
                caught.exception.close()
        self.assertFalse(upstream.COUNTS)


if __name__ == "__main__":
    unittest.main()
