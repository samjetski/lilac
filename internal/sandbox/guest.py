# SPDX-License-Identifier: GPL-3.0-or-later

"""Apply a captured client bundle as the guest user, then mark it ready."""
import base64
import importlib.util
import os
from pathlib import Path
import sys

here = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("helper", here / "helper.py")
h = importlib.util.module_from_spec(spec)
spec.loader.exec_module(h)


def read(path):
    result = h.observe_or_read({"version": 1, "op": "read", "path": str(path)})
    return base64.b64decode(result["content_base64"]) if result["exists"] else None


def main():
    if sys.version_info < (3, 10):
        h.fail("python_3_10_required")
    home = Path.home()
    entries = h.load((here / "overlay.json").read_text())
    pending = []
    for entry in entries:
        rel = entry["path"]
        h.components(rel)
        path = home / rel
        if rel.startswith(".config/opencode/"):
            xdg = Path(os.environ.get("XDG_CONFIG_HOME", ""))
            if xdg.is_absolute():
                path = xdg / rel.removeprefix(".config/")
        kind = entry["kind"]
        if kind == "opencode-settings" and read(path.with_suffix(".jsonc")) is not None:
            if read(path) is not None:
                h.fail("ambiguous_opencode_config")
            path = path.with_suffix(".jsonc")
        before = read(path)
        after = entry["content"].encode()
        if kind != "text":
            current = h.load(before.decode()) if before is not None else {}
            patch = h.load(after.decode())
            if not isinstance(current, dict):
                h.fail("object_required")
            if kind == "opencode-settings":
                if entry.get("defaulted_model") and current.get("model") is not None:
                    model = current["model"]
                    if not isinstance(model, str) or (model.startswith("lilac/") and
                            model[6:] not in patch["providers"]["lilac"]["models"]):
                        h.fail("existing_model_not_supported")
                    patch.pop("model", None)
                for field in ("provider", "providers"):
                    existing = current.get(field, {})
                    if not isinstance(existing, dict) or ("lilac" in existing and
                            existing["lilac"] != patch["providers"]["lilac"]):
                        h.fail("opencode_provider_conflict")
            if kind == "claude-settings":
                if entry.get("defaulted_model") and current.get("model") is not None:
                    if current["model"] not in [m["model"] for m in patch["modelPicker"]["options"]]:
                        h.fail("existing_model_not_supported")
                    patch.pop("model", None)
                env = current.get("env", {})
                if (current.get("apiKeyHelper") or not isinstance(env, dict)
                        or env.get("ANTHROPIC_API_KEY") or env.get("ANTHROPIC_AUTH_TOKEN") not in
                        (None, "", "proxy-managed") or env.get("ANTHROPIC_CUSTOM_HEADERS")):
                    h.fail("claude_auth_conflict")
            merged = h.merge(current, patch)
            after = before if before is not None and h.equal(merged, current) else (h.dump(merged) + "\n").encode()
        pending.append((path, before, after))
    marker = home / ".local/state/lilac/sbx" / here.name / "ready"
    pending.append((marker, read(marker), here.name.encode()))
    for path, before, after in pending:
        h.apply({"version": 1, "op": "write_prepared", "root": "/", "path": str(path)[1:],
                 "expected_sha256": h.sha(before), "format": "text", "mode": 0o600,
                 "create_parents": True, "content_base64": base64.b64encode(after).decode()})


if __name__ == "__main__":
    try:
        main()
    except h.Failure as exc:
        sys.exit("Lilac guest setup: " + exc.code)
    except (ValueError, OSError, TypeError, KeyError):
        sys.exit("Lilac guest setup failed: inspect configuration paths and permissions")
