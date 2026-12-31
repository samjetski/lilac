# SPDX-License-Identifier: GPL-3.0-or-later

"""Opt-in persistent Linux Secret Service fixture. Metadata contains no secrets."""
import argparse
import json
import os
from pathlib import Path
import secrets
import shutil
import signal
import stat
import subprocess
import sys
import time


def identity(pid):
    # starttime follows the final ')' (comm can itself contain parentheses).
    fields = Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()
    if fields[0] == "Z":
        raise RuntimeError("fixture process exited")
    return {"pid": pid, "start": fields[19],
            "boot": Path("/proc/sys/kernel/random/boot_id").read_text().strip()}


def check_directory(path):
    info = path.lstat()
    if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077:
        raise RuntimeError("scope must be an owned mode-0700 directory")


def load(scope):
    check_directory(scope)
    path = scope / "session.json"
    info = path.lstat()
    if not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077:
        raise RuntimeError("invalid session metadata permissions")
    data = json.loads(path.read_text())
    for process in data["processes"]:
        if identity(process["pid"]) != process:
            raise RuntimeError("fixture process identity changed")
    expected = environment(scope)
    if any(data["env"].get(k) != v for k, v in expected.items()):
        raise RuntimeError("invalid fixture environment")
    if not data["env"]["DBUS_SESSION_BUS_ADDRESS"].startswith("unix:path=" + str(scope / "bus")):
        raise RuntimeError("invalid fixture bus")
    return data


def environment(scope):
    return {"HOME": str(scope / "home"), "XDG_RUNTIME_DIR": str(scope / "runtime"),
            "XDG_CONFIG_HOME": str(scope / "config"), "XDG_DATA_HOME": str(scope / "data"),
            "XDG_CACHE_HOME": str(scope / "cache"),
            "GNOME_KEYRING_CONTROL": str(scope / "control")}


def child_environment(values):
    # Deliberate allowlist: no inherited user bus, login keyring or daemon settings.
    return {"PATH": "/usr/bin:/bin", "LANG": "C.UTF-8", **values}


def checked(command, env, value=None):
    result = subprocess.run(command, env=env, input=value, capture_output=True, timeout=30)
    if result.returncode:
        raise RuntimeError("fixture subprocess failed (output suppressed)")
    return result.stdout


def serve(scope):
    os.umask(0o077)
    children = []
    def terminate(*_):
        raise InterruptedError()
    signal.signal(signal.SIGTERM, terminate)
    signal.signal(signal.SIGINT, terminate)
    try:
        values = environment(scope)
        for value in values.values():
            Path(value).mkdir(mode=0o700)
        env = child_environment(values)
        bus = subprocess.Popen(["dbus-daemon", "--session", "--nofork", "--print-address=1",
                                "--address=unix:path=" + str(scope / "bus")],
                               env=env, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        children.append(bus)
        values["DBUS_SESSION_BUS_ADDRESS"] = bus.stdout.readline().decode().strip()
        bus.stdout.close()
        env = child_environment(values)
        keyring = subprocess.Popen(["gnome-keyring-daemon", "--foreground", "--unlock",
                                    "--components=secrets", "--control-directory=" + str(scope / "control")],
                                   env=env, stdin=subprocess.PIPE, stdout=subprocess.DEVNULL,
                                   stderr=subprocess.DEVNULL)
        children.append(keyring)
        password = secrets.token_hex(32).encode()
        keyring.stdin.write(password)
        keyring.stdin.close()
        del password
        # Exercise the fresh default collection without publishing the value.
        attrs = ["application", "lilac-e2e-session", "probe", secrets.token_hex(16)]
        token = secrets.token_hex(32).encode()
        for attempt in range(50):
            try:
                checked(["secret-tool", "store", "--label=lilac fixture startup", *attrs], env, token)
                break
            except RuntimeError:
                if keyring.poll() is not None or attempt == 49:
                    raise
                time.sleep(.1)
        if checked(["secret-tool", "lookup", *attrs], env).rstrip(b"\n") != token:
            raise RuntimeError("native store roundtrip failed")
        checked(["secret-tool", "clear", *attrs], env)
        del token
        data = {"env": values, "processes": [identity(os.getpid()), *(identity(p.pid) for p in children)]}
        temporary = scope / "session.pending"
        with temporary.open("x") as output:
            json.dump(data, output)
        temporary.replace(scope / "session.json")
        while all(p.poll() is None for p in children):
            time.sleep(.2)
    finally:
        # Popen owns unreaped children: their PIDs cannot be recycled here.
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
        for process in reversed(children):
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()
        for name in ("session.json", "session.pending", "bus"):
            (scope / name).unlink(missing_ok=True)
        for value in environment(scope).values():
            path = Path(value)
            if path.exists():
                shutil.rmtree(path)


def start(scope):
    scope.mkdir(mode=0o700)  # Existing scopes are never adopted or overwritten.
    process = subprocess.Popen([sys.executable, str(Path(__file__).resolve()), "_serve", "--scope", str(scope)],
                               stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                               stderr=subprocess.DEVNULL, start_new_session=True)
    try:
        for _ in range(300):
            if process.poll() is not None:
                raise RuntimeError("isolated session startup failed")
            if (scope / "session.json").exists():
                return load(scope)
            time.sleep(.1)
        raise RuntimeError("isolated session startup timed out")
    except BaseException:
        if process.poll() is None:
            process.terminate()
            process.wait(timeout=20)
        raise


def stop(scope):
    data = load(scope)
    owner = data["processes"][0]
    # pidfd closes the identity-check/signal PID reuse race.
    fd = os.pidfd_open(owner["pid"])
    try:
        if identity(owner["pid"]) != owner:
            raise RuntimeError("fixture owner identity changed")
        signal.pidfd_send_signal(fd, signal.SIGTERM)
    finally:
        os.close(fd)
    for _ in range(200):
        if not (scope / "session.json").exists():
            # Metadata is removed before the private encrypted keyring directories.
            if not any(Path(p).exists() for p in environment(scope).values()):
                return
        time.sleep(.1)
    raise RuntimeError("fixture teardown timed out")


def probe(args, env):
    name = "lilac-e2e-" + secrets.token_hex(16)
    flags = ["--dir", args.state, "--binding", name, "--key-id", name,
             "--service", name, "--account", name]
    token = secrets.token_hex(32).encode()
    try:
        checked([args.seeder, "put", *flags], env, token)
        output = checked([args.lilac, "--dir", args.state, "credential", "get",
                          "--binding", name, "--non-interactive"], env)
        if output != token:
            raise RuntimeError("real callback mismatch")
    finally:
        checked([args.seeder, "delete", *flags], env)
    # Confirm revocation fails without output.
    result = subprocess.run([args.lilac, "--dir", args.state, "credential", "get",
                             "--binding", name, "--non-interactive"], env=env,
                            capture_output=True, timeout=30)
    if not result.returncode or result.stdout:
        raise RuntimeError("deleted probe callback did not fail closed")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("operation", choices=["start", "status", "stop", "run", "probe", "_serve"])
    parser.add_argument("--scope", required=True)
    parser.add_argument("--state")
    parser.add_argument("--seeder")
    parser.add_argument("--lilac")
    # Split explicitly so arbitrary callback flags never reach this parser.
    argv = list(sys.argv[1:] if argv is None else argv)
    command = []
    if "--" in argv:
        index = argv.index("--")
        command, argv = argv[index + 1:], argv[:index]
    args = parser.parse_args(argv)
    if sys.platform != "linux" or os.getuid() == 0:
        raise RuntimeError("requires unprivileged Linux")
    scope = Path(args.scope)
    if not scope.is_absolute() or scope.resolve() != scope or len(str(scope / "bus")) > 100:
        raise RuntimeError("scope requires a short absolute canonical path")
    if args.operation == "_serve":
        check_directory(scope)
        serve(scope)
        return
    if args.operation == "start":
        for binary in ("dbus-daemon", "gnome-keyring-daemon", "secret-tool"):
            if not shutil.which(binary):
                raise RuntimeError("missing fixture dependency: " + binary)
        data = start(scope)
    elif args.operation == "stop":
        stop(scope)
        print(json.dumps({"status": "stopped"}))
        return
    else:
        data = load(scope)
    if args.operation == "run":
        if not command or not Path(command[0]).is_absolute():
            raise RuntimeError("run requires an absolute executable after --")
        os.execve(command[0], command, child_environment(data["env"]))
    if args.operation == "probe":
        if not all(v and Path(v).is_absolute() for v in (args.state, args.seeder, args.lilac)):
            raise RuntimeError("probe requires absolute --state, --seeder and --lilac")
        probe(args, child_environment(data["env"]))
    print(json.dumps({"status": "passed" if args.operation == "probe" else "running", **data}))


if __name__ == "__main__":
    try:
        main()
    except BaseException as error:
        # Never include subprocess output, supplied values, or arbitrary exceptions.
        if isinstance(error, SystemExit):
            raise
        print(json.dumps({"status": "failed", "detail": str(error) if isinstance(error, RuntimeError)
                          else type(error).__name__}), file=sys.stderr)
        sys.exit(2)
