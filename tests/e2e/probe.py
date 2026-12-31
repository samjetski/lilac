# SPDX-License-Identifier: GPL-3.0-or-later

"""Executed through verified SSH; request (including virtual key) arrives on stdin.

This is a protocol probe, not lilac client setup or a credential-store backend.
It creates no remote files and reports only non-secret assertions.
"""
import json
import platform
import sys
import urllib.error
import urllib.request


def main():
    if sys.version_info < (3, 10):
        raise RuntimeError("target requires Python 3.10+")
    request = json.load(sys.stdin)
    expected = "Darwin" if request["lane"] == "ssh-macos" else "Linux"
    if platform.system() != expected:
        raise RuntimeError("unexpected target OS")
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    def call(path, key, body=None):
        data = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request(request["url"] + path, data=data, headers={
            "Authorization": "Bearer " + key, "Content-Type": "application/json"})
        with opener.open(req, timeout=30) as response:
            return json.load(response)

    models = call("/v1/models", request["key"])
    if "fixture" not in [item["id"] for item in models["data"]]:
        raise RuntimeError("fixture route missing")
    body = {"model": "fixture", "messages": [{"role": "user", "content": "ping"}],
            "stream": False, "max_tokens": 8}
    answer = call("/v1/chat/completions", request["key"], body)
    if answer["choices"][0]["message"]["content"] != "lilac fixture response":
        raise RuntimeError("unexpected inference response")
    try:
        call("/v1/chat/completions", "sk-invalid-fixture", body)
    except urllib.error.HTTPError as error:
        if error.code not in (401, 403):
            raise RuntimeError("unexpected rejection status") from None
    else:
        raise RuntimeError("unauthorized inference accepted")
    print(json.dumps({"status": "passed", "scope": "ssh-protocol-inference",
                      "os": platform.system(), "python": platform.python_version(),
                      "catalogue": True, "inference": True, "invalid_key_rejected": True}))


if __name__ == "__main__":
    try:
        main()
    except Exception:
        print('{"status":"failed","scope":"ssh-protocol-inference"}')
        sys.exit(1)
