# SPDX-License-Identifier: GPL-3.0-or-later

"""Probe Anthropic Messages using actual lilac-generated Claude settings.

Run on the configured target. This exercises the protocol, not the Claude binary.
No token, request body, response body, or deployment URL is printed.
"""
import argparse
import json
from pathlib import Path
import sys
import urllib.error
import urllib.parse
import urllib.request


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def probe(settings, expected="lilac fixture response", context_tokens=8192):
    config = json.loads(settings.read_text())
    env = config["env"]
    base = env["ANTHROPIC_BASE_URL"]
    token = env["ANTHROPIC_AUTH_TOKEN"]
    model = config["model"]
    parsed = urllib.parse.urlsplit(base)
    if parsed.scheme not in ("http", "https") or not parsed.netloc or parsed.username or parsed.query or parsed.fragment:
        raise RuntimeError("invalid generated base URL")
    if not token or not model or token == "<lilac-managed-client-key>":
        raise RuntimeError("generated configuration is not materialized")
    if model not in [row["model"] for row in config["modelPicker"]["options"]]:
        raise RuntimeError("selected model missing from generated picker")
    if int(env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]) != context_tokens:
        raise RuntimeError("fixture context limit missing or incorrect")
    payload = json.dumps({"model": model, "max_tokens": 32, "stream": False,
                          "messages": [{"role": "user", "content": "fixture probe"}]}).encode()
    request = urllib.request.Request(base.rstrip("/") + "/v1/messages", data=payload,
                                     headers={"Authorization": "Bearer " + token,
                                              "anthropic-version": "2023-06-01",
                                              "Content-Type": "application/json"})
    # Do not send fixture credentials through inherited proxy settings or redirects.
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
    try:
        with opener.open(request, timeout=60) as response:
            body = json.load(response)
    except urllib.error.HTTPError as error:
        raise RuntimeError("Anthropic Messages HTTP " + str(error.code)) from None
    except urllib.error.URLError:
        raise RuntimeError("Anthropic Messages transport failed") from None
    content = "".join(part.get("text", "") for part in body.get("content", [])
                      if part.get("type") == "text")
    if body.get("type") != "message" or body.get("role") != "assistant" or content != expected:
        raise RuntimeError("Anthropic Messages fixture response mismatch")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--settings", required=True, type=Path)
    parser.add_argument("--context-tokens", type=int, default=8192)
    args = parser.parse_args()
    probe(args.settings, context_tokens=args.context_tokens)
    print(json.dumps({"anthropic_messages": "passed", "claude_binary": "not_run"}))


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        print(json.dumps({"status": "failed", "error": str(error) if isinstance(error, RuntimeError)
                          else type(error).__name__}), file=sys.stderr)
        sys.exit(1)
