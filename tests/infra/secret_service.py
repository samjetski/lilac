# SPDX-License-Identifier: GPL-3.0-or-later

"""Opt-in isolated headless Linux Secret Service smoke fixture (not a backend).

Run as an unprivileged disposable Linux user. The parent creates a private home
and session bus; the child unlocks a fresh keyring and checks a fixture value.
"""
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import stat
import tempfile


def probe_binary(value):
    path = Path(value)
    if (not path.is_absolute() or ".." in path.parts or path.is_symlink()
            or not path.is_file() or not os.access(path, os.X_OK)
            or any(ord(c) < 32 for c in value)):
        raise RuntimeError("--credential-probe requires an absolute regular executable file")
    return str(path)


def isolated_environment(directory):
    env = os.environ.copy()
    for key in ("DBUS_SESSION_BUS_ADDRESS", "DBUS_STARTER_ADDRESS", "DBUS_STARTER_BUS_TYPE",
                "GNOME_KEYRING_CONTROL", "SSH_AUTH_SOCK"):
        env.pop(key, None)
    env["HOME"] = directory
    env["LILAC_E2E_SECRET_ROOT"] = directory
    for key, name in (("XDG_RUNTIME_DIR", "runtime"), ("XDG_CONFIG_HOME", "config"),
                      ("XDG_DATA_HOME", "data"), ("XDG_CACHE_HOME", "cache")):
        path = Path(directory) / name
        path.mkdir(mode=0o700)
        env[key] = str(path)
    return env


def check_session():
    root = os.environ.get("LILAC_E2E_SECRET_ROOT")
    if not root or os.environ.get("HOME") != root or not os.environ.get("DBUS_SESSION_BUS_ADDRESS"):
        raise RuntimeError("internal session requires an isolated HOME and session bus")
    for key, suffix in (("HOME", ""), ("XDG_RUNTIME_DIR", "runtime"),
                        ("XDG_CONFIG_HOME", "config"), ("XDG_DATA_HOME", "data"),
                        ("XDG_CACHE_HOME", "cache")):
        path = Path(root) / suffix
        info = path.lstat()
        if (os.environ.get(key) != str(path) or not stat.S_ISDIR(info.st_mode)
                or info.st_uid != os.getuid() or info.st_mode & 0o077):
            raise RuntimeError("invalid isolated keyring directory")


def session(binary=None):
    check_session()
    daemon = subprocess.run(["gnome-keyring-daemon", "--unlock", "--components=secrets"],
                            input="fixture-unlock-password", text=True,
                            capture_output=True, timeout=20, check=True)
    for line in daemon.stdout.splitlines():
        name, sep, value = line.partition("=")
        if sep and name in ("GNOME_KEYRING_CONTROL", "SSH_AUTH_SOCK"):
            os.environ[name] = value.rstrip(";")
    attrs = ["application", "lilac-e2e", "fixture", "headless"]
    subprocess.run(["secret-tool", "store", "--label=lilac E2E fixture", *attrs],
                   input="fixture-secret", text=True, capture_output=True, timeout=20, check=True)
    result = subprocess.run(["secret-tool", "lookup", *attrs], text=True,
                            capture_output=True, timeout=20, check=True)
    if result.stdout.strip() != "fixture-secret":
        raise RuntimeError("Secret Service lookup mismatch")
    subprocess.run(["secret-tool", "clear", *attrs], capture_output=True, timeout=20, check=True)
    if binary:
        # Run the real Go native backend, not its in-memory option. Both commands
        # inherit only this fixture's session bus/HOME/XDG locations. Raw native
        # stdout/stderr are captured, including on failure, rather than published.
        subprocess.run([binary, "doctor"], capture_output=True, text=True, timeout=60, check=True)
        subprocess.run([binary, "probe", "--allow-real-store-writes", "--reads", "16",
                        "--concurrency", "4"], capture_output=True, text=True, timeout=150, check=True)
    print(json.dumps({"status": "passed", "scope": "isolated-secret-service-smoke",
                      "secret_tool": "passed", "native_credential_probe": "passed" if binary else "not-run"}))


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--credential-probe", type=probe_binary,
                        help="absolute Linux credential-probe binary to test in this private session")
    parser.add_argument("--session", action="store_true", help=argparse.SUPPRESS)
    args = parser.parse_args(argv)
    if sys.platform != "linux" or os.getuid() == 0:
        raise RuntimeError("requires an unprivileged disposable Linux user")
    for name in ("dbus-run-session", "gnome-keyring-daemon", "secret-tool"):
        if not shutil.which(name):
            raise RuntimeError("missing " + name + "; install dbus gnome-keyring libsecret-tools")
    if args.session:
        session(args.credential_probe)
        return
    with tempfile.TemporaryDirectory(prefix="lilac-keyring-") as directory:
        env = isolated_environment(directory)
        command = ["dbus-run-session", "--", sys.executable, str(Path(__file__).resolve()), "--session"]
        if args.credential_probe:
            command += ["--credential-probe", args.credential_probe]
        result = subprocess.run(command, env=env, text=True, capture_output=True, timeout=300, check=True)
        report = json.loads(result.stdout)
        if (report.get("status") != "passed" or report.get("secret_tool") != "passed"
                or report.get("native_credential_probe") != ("passed" if args.credential_probe else "not-run")):
            raise RuntimeError("isolated session did not pass")
        print(json.dumps({"status": "passed", "scope": "isolated-secret-service-smoke",
                          "secret_tool": "passed",
                          "native_credential_probe": "passed" if args.credential_probe else "not-run"}))


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        # Never publish keyring command output.
        detail = str(error) if isinstance(error, RuntimeError) else type(error).__name__
        print(json.dumps({"status": "failed", "detail": detail}), file=sys.stderr)
        sys.exit(2)
