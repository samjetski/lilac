# SPDX-License-Identifier: GPL-3.0-or-later

"""Opt-in real SSH checks of the embedded target helper in a disposable directory."""
import argparse
import json
from pathlib import Path
import sys

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "infra"))
import harness as h


REMOTE = r'''
import hashlib
import json
from pathlib import Path
import platform
import stat
import subprocess
import sys
import tempfile

payload = json.load(sys.stdin)
assert platform.system() == "Darwin"
assert sys.version_info >= (3, 10)
parent = Path(payload["parent"])
assert parent.is_absolute() and parent.is_dir()
with tempfile.TemporaryDirectory(prefix="lilac-helper-probe-", dir=parent) as directory:
    root = Path(directory)
    client = root / "client.json"
    unrelated = root / "unrelated.txt"
    unrelated.write_bytes(b"preserve fixture bytes\n")
    client.write_text('{"keep":true,"nested":{"keep":7,"replace":[1,2]}}\n')
    client.chmod(0o600)
    def digest():
        return hashlib.sha256(client.read_bytes()).hexdigest()
    def invoke(patch, expected, mode=0o600):
        request = {"version": 1, "root": directory, "path": "client.json",
                   "op": "merge", "format": "json", "patch": patch,
                   "expected_sha256": expected, "mode": mode}
        result = subprocess.run([sys.executable, "-B", "-c", payload["helper"]],
                                input=json.dumps(request), text=True,
                                capture_output=True, timeout=20)
        report = json.loads(result.stdout)
        assert result.returncode == (1 if report["status"] == "error" else 0)
        return report
    patch = {"nested": {"replace": [3], "added": "fixture"}}
    report = invoke(patch, digest())
    assert report["status"] == "applied" and report["after_sha256"] == digest()
    assert json.loads(client.read_text()) == {"keep": True, "nested": {
        "keep": 7, "replace": [3], "added": "fixture"}}
    assert stat.S_IMODE(client.stat().st_mode) == 0o600
    before = client.read_bytes(), client.stat().st_ino, client.stat().st_mtime_ns
    assert invoke(patch, digest())["status"] == "noop"
    assert before == (client.read_bytes(), client.stat().st_ino, client.stat().st_mtime_ns)
    assert invoke({"wrong": True}, "0" * 64) == {
        "version": 1, "status": "error", "code": "hash_mismatch"}
    assert before == (client.read_bytes(), client.stat().st_ino, client.stat().st_mtime_ns)
    assert invoke({"mode_check": True}, digest(), 0o400)["status"] == "applied"
    assert stat.S_IMODE(client.stat().st_mode) == 0o400
    assert unrelated.read_bytes() == b"preserve fixture bytes\n"
    assert {p.name for p in root.iterdir()} == {"client.json", "unrelated.txt", ".lilac-edit.lock"}
assert not root.exists()
print(json.dumps({"status": "passed", "scope": "ssh-target-helper",
                  "merge": True, "preservation": True, "noop": True,
                  "prehash_mismatch": True, "mode": True, "cleanup": True}))
'''


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", required=True)
    parser.add_argument("--inventory", required=True)
    parser.add_argument("--target-parent", required=True,
                        help="existing absolute parent for a disposable target directory")
    args = parser.parse_args()
    try:
        root = h.root_path(args.root)
        with h.root_lock(root) as owner:
            run, m = h.load(root, args.inventory, owner)
            if m["lane"] != "ssh-macos":
                raise h.Error("helper probe requires ssh-macos inventory")
            source = (h.REPO / "internal/targetio/helper.py").read_text()
            result = json.loads(h.ssh(run, m, h.python_command(m, REMOTE),
                                     h.dumps({"parent": args.target_parent, "helper": source})))
            expected = {"status": "passed", "scope": "ssh-target-helper",
                        **dict.fromkeys(("merge", "preservation", "noop", "prehash_mismatch",
                                         "mode", "cleanup"), True)}
            if result != expected:
                raise h.Error("helper assertions failed")
            expected["helper_sha256"] = h.hashlib.sha256(source.encode()).hexdigest()
            h.record(run, "helper", expected)
            print(h.dumps(expected), end="")
        return 0
    except (h.Error, OSError, ValueError, KeyError):
        print('{"status":"failed","scope":"ssh-target-helper","details":"withheld"}', file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
