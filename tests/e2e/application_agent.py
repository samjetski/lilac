# SPDX-License-Identifier: GPL-3.0-or-later

"""Optional official Claude Code binary smoke using unchanged generated settings."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import urllib.request

VERSION = "2.1.296"
SHA256 = "24972e3bc859fab2b46ed4c1e51f7d6130f06d3bd550811a114640de3370d0de"
BASE = "https://downloads.claude.ai/claude-code-releases/" + VERSION


def download(directory):
    if not directory.is_absolute() or directory.resolve() != directory or not directory.parent.is_dir():
        raise RuntimeError("download requires an existing canonical parent directory")
    directory.mkdir(mode=0o700)
    with urllib.request.urlopen(BASE + "/manifest.json", timeout=60) as response:
        manifest = json.load(response)
    platform = manifest["platforms"]["linux-x64"]
    if manifest["version"] != VERSION or platform["checksum"] != SHA256:
        raise RuntimeError("official manifest differs from pinned version/checksum")
    path = directory / "claude"
    digest = hashlib.sha256()
    with urllib.request.urlopen(BASE + "/linux-x64/claude", timeout=120) as response, path.open("xb") as output:
        while chunk := response.read(1024 * 1024):
            digest.update(chunk)
            output.write(chunk)
    if digest.hexdigest() != SHA256 or path.stat().st_size != platform["size"]:
        path.unlink()
        raise RuntimeError("official binary checksum/size mismatch")
    path.chmod(0o700)
    (directory / "manifest.json").write_text(json.dumps(manifest, indent=2))
    print(json.dumps({"download": "verified", "version": VERSION, "sha256": SHA256}))


def smoke(binary, settings, parent):
    work = Path(tempfile.mkdtemp(prefix="agent-", dir=parent))
    home, config, cwd = (work / name for name in ("home", "config", "work"))
    for path in (home, config, cwd):
        path.mkdir(mode=0o700)
    env = {"PATH": "/usr/bin:/bin", "LANG": "C.UTF-8", "HOME": str(home),
           "CLAUDE_CONFIG_DIR": str(config), "XDG_CONFIG_HOME": str(home / ".config"),
           "XDG_CACHE_HOME": str(home / ".cache"), "XDG_DATA_HOME": str(home / ".local/share"),
           "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", "DISABLE_AUTOUPDATER": "1",
           "DISABLE_TELEMETRY": "1", "DISABLE_ERROR_REPORTING": "1"}
    version = subprocess.run([str(binary), "--version"], env=env, cwd=cwd,
                             capture_output=True, timeout=30)
    if version.returncode or version.stdout.decode().strip() != VERSION + " (Claude Code)":
        raise RuntimeError("Claude binary is not the pinned tested version")
    original = (settings.read_bytes(), settings.stat().st_mtime_ns, settings.stat().st_ino)
    command = [str(binary), "--print", "--output-format", "json", "--tools", "",
               "--permission-mode", "dontAsk", "--strict-mcp-config", "--mcp-config", '{"mcpServers":{}}',
               "--setting-sources", "", "--settings", str(settings), "--no-session-persistence",
               "--disable-slash-commands", "--no-chrome", "--restricted",
               "--system-prompt", "Return the fixture response. Do not use tools.",
               "Return the fixture response."]
    result = subprocess.run(command, env=env, cwd=cwd, capture_output=True, timeout=120)
    if (settings.read_bytes(), settings.stat().st_mtime_ns, settings.stat().st_ino) != original:
        raise RuntimeError("agent modified generated settings")
    try:
        document = json.loads(result.stdout)
    except ValueError:
        document = {}
    if (result.returncode or document.get("is_error") is not False or document.get("num_turns") != 1
            or document.get("result", "").strip() != "lilac fixture response"):
        # Keep diagnostics bounded; never emit arbitrary CLI output or credentials.
        text = (result.stdout + result.stderr).decode(errors="replace").lower()
        reason = next((word for word in ("prompt is too long", "unknown option", "not logged in", "authentication", "invalid api key",
                                        "login", "api error", "stream") if word in text), "unexpected result")
        raise RuntimeError("Claude smoke failed: " + reason + " (exit " + str(result.returncode) + ")")
    return {"claude_binary": "passed", "version": VERSION, "response": "lilac fixture response",
            "num_turns": document.get("num_turns"), "settings_unchanged": True}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--download-dir", type=Path)
    parser.add_argument("--claude-binary", type=Path)
    parser.add_argument("--settings", type=Path)
    parser.add_argument("--work-parent", type=Path)
    args = parser.parse_args()
    os.umask(0o077)
    try:
        if args.download_dir:
            download(args.download_dir)
        elif args.claude_binary and args.settings and args.work_parent:
            print(json.dumps(smoke(args.claude_binary.resolve(), args.settings.resolve(), args.work_parent.resolve())))
        else:
            parser.error("provide --download-dir or --claude-binary, --settings and --work-parent")
    except Exception as error:
        print(json.dumps({"status": "failed", "error": str(error) if isinstance(error, RuntimeError)
                          else type(error).__name__}))
        raise SystemExit(1)
