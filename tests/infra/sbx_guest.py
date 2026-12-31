# SPDX-License-Identifier: GPL-3.0-or-later

"""Synthetic ordinary-JSON setup and proxy protocol probe; no app setup claims.

Copied into a v2 kit's run-specific payload directory. It never accepts a real
credential: only the proxy-managed sentinel is allowed in fixture config.
"""
import json
import os
from pathlib import Path
import re
import stat
import sys
import tempfile
import urllib.request


def pairs(items):
    result = {}
    for key, value in items:
        if key in result:
            raise ValueError("duplicate JSON key")
        result[key] = value
    return result


def invalid_constant(value):
    raise ValueError("non-JSON constant")


def read_json(path):
    return json.loads(path.read_text(), object_pairs_hook=pairs, parse_constant=invalid_constant)


def merge(base, overlay):
    if isinstance(base, dict) and isinstance(overlay, dict):
        result = dict(base)
        for key, value in overlay.items():
            result[key] = merge(result.get(key), value)
        return result
    return overlay


def checked_directory(path):
    # Refuse a symlink anywhere in the destination ancestry, including dangling
    # final paths. There is no arbitrary target path supplied in the request.
    for component in (path, *path.parents):
        if component.is_symlink():
            raise ValueError("symlink in fixture path")
    if not path.is_dir() or path.stat().st_uid != os.getuid():
        raise ValueError("fixture directory not owned by invoking user")


def safe_file(path):
    if path.is_symlink():
        raise ValueError("symlink target")
    if path.exists():
        mode = path.stat()
        if not stat.S_ISREG(mode.st_mode) or mode.st_uid != os.getuid() or mode.st_nlink != 1:
            raise ValueError("invalid target file")


def private_write(path, document):
    safe_file(path)
    fd, temp = tempfile.mkstemp(prefix=".patch-", dir=path.parent)
    try:
        with os.fdopen(fd, "w") as stream:
            json.dump(document, stream, sort_keys=True, indent=2, allow_nan=False)
            stream.write("\n")
        os.replace(temp, path)
    finally:
        if os.path.exists(temp):
            os.unlink(temp)


def apply(directory, request):
    checked_directory(directory)
    os.chmod(directory, 0o700)
    target = directory / "client.json"
    safe_file(target)
    before = read_json(target) if target.exists() else {}
    if not isinstance(before, dict):
        raise ValueError("expected JSON object; JSONC is unsupported")
    after = merge(before, request["patch"])
    if after != before or not target.exists():
        private_write(target, after)
        changed = True
    else:
        changed = False
    os.chmod(target, 0o600)
    result = {"status": "applied", "scope": "synthetic-json-patch", "changed": changed,
              "run_id": request["run_id"], "runtime_inference": "not-run"}
    private_write(directory / "setup-result.json", result)
    return result


def probe(directory, request):
    checked_directory(directory)
    result_path = directory / "probe-result.json"
    # Invalidate any earlier success before attempting a fresh observation.
    private_write(result_path, {"status": "pending", "scope": "synthetic-proxy-protocol"})
    try:
        return probe_request(directory, request)
    except Exception:
        private_write(result_path, {"status": "failed", "scope": "synthetic-proxy-protocol"})
        raise


def probe_request(directory, request):
    target = directory / "client.json"
    safe_file(target)
    config = read_json(target)
    gateway = config["gateway"]
    if (any(gateway.get(k) != v for k, v in request["patch"]["gateway"].items())
            or gateway["api_key"] != "proxy-managed"
            or os.environ.get("LILAC_E2E_API_KEY", "proxy-managed") != "proxy-managed"
            or target.stat().st_mode & 0o077):
        raise ValueError("fixture credential/config/mode mismatch")
    # Unlike the ordinary SSH probe, preserve the sandbox's proxy and CA
    # environment. Disabling proxy use would defeat the injection assertion.
    body = {"model": gateway["model"], "messages": [{"role": "user", "content": "ping"}],
            "stream": False, "max_tokens": 8}
    req = urllib.request.Request(gateway["base_url"] + "/chat/completions",
        data=json.dumps(body).encode(), headers={"Authorization": "Bearer proxy-managed",
                                                "Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=30) as response:
        answer = json.load(response)
    if answer["choices"][0]["message"]["content"] != "lilac fixture response":
        raise ValueError("unexpected inference")
    result = {"status": "verified", "scope": "synthetic-proxy-protocol", "run_id": request["run_id"],
              "sentinel_only_fixture_slot": True, "inference": True, "application_e2e": "not-run"}
    private_write(directory / "probe-result.json", result)
    return result


def main():
    if sys.version_info < (3, 10):
        raise ValueError("Python 3.10+ required")
    if len(sys.argv) != 2 or sys.argv[1] not in ("setup", "probe"):
        raise ValueError("expected setup or probe")
    payload = Path(__file__).absolute().parent
    checked_directory(payload)
    safe_file(payload / "request.json")
    request = read_json(payload / "request.json")
    if (set(request) != {"schema", "run_id", "patch"} or request["schema"] != 1
            or not re.fullmatch(r"[0-9a-f]{32}", request["run_id"])
            or payload.parent.name != request["run_id"]
            or set(request["patch"]) != {"gateway"}
            or request["patch"]["gateway"]["api_key"] != "proxy-managed"):
        raise ValueError("invalid synthetic fixture request")
    result = apply(payload.parent, request) if sys.argv[1] == "setup" else probe(payload.parent, request)
    print(json.dumps(result))


if __name__ == "__main__":
    try:
        main()
    except Exception:
        # HTTP errors and malformed documents can contain secrets; no traceback.
        print('{"status":"failed","scope":"synthetic-sbx-fixture","details":"withheld"}')
        sys.exit(2)
