# SPDX-License-Identifier: GPL-3.0-or-later

"""Isolated real-runtime fixtures. Python 3.10+, standard library only."""
import argparse
import contextlib
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shlex
import shutil
import socket
import stat
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
import uuid

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[1]
PREFIX = "lilac-e2e-"
ID = re.compile(r"[0-9a-f]{32}\Z")
LANES = ("ssh-ubuntu", "ssh-macos", "sbx")
IMAGES = {
    "gateway": "ghcr.io/berriai/litellm:v1.105.1@sha256:b7b9e2c306343721802253d0dd9436b9634a2eb4e14da7c7cf06c5c7b7530802",
    "db": "postgres:16.4-bookworm@sha256:e62fbf9d3e2b49816a32c400ed2dba83e3b361e6833e624024309c35d334b412",
}
SBX_BLOCKERS = (
    "automatic sbx up/run lifecycle is not implemented. Use prepare sbx and the "
    "opt-in tests/e2e/sbx_live.py procedure in docs/implementation/e2e.md. The documented v0.48.0 "
    "live checks do not make this command a sandbox provisioner; no sandbox, "
    "grant, or secret will be created by this command."
)


class Error(Exception):
    pass


def dumps(value):
    return json.dumps(value, indent=2, sort_keys=True) + "\n"


def write(path, content):
    """Atomic private file, refusing symlinks (including a pre-existing temp file)."""
    if path.is_symlink():
        raise Error("refusing symlink output")
    fd, name = tempfile.mkstemp(prefix=".write-", dir=path.parent)
    try:
        with os.fdopen(fd, "w") as stream:
            stream.write(content)
        os.replace(name, path)
    finally:
        if os.path.exists(name):
            os.unlink(name)


def private(path, directory=False):
    info = path.lstat()
    kind = stat.S_ISDIR if directory else stat.S_ISREG
    if (not kind(info.st_mode) or info.st_uid != os.getuid()
            or stat.S_IMODE(info.st_mode) & 0o077):
        raise Error("expected owned private " + ("directory" if directory else "file"))


def no_links(path):
    # Ancestors may include macOS's system /var -> /private/var; callers normalize
    # the root once. Nothing below the selected root may be a symlink.
    for directory, dirs, files in os.walk(path, followlinks=False):
        for name in dirs + files:
            p = Path(directory) / name
            if p.is_symlink() or not (p.is_file() or p.is_dir()):
                raise Error("run tree contains a symlink or special file")


def root_path(value):
    path = Path(value).expanduser()
    if ".." in path.parts or path.is_symlink():
        raise Error("root must not be a symlink or contain traversal")
    return path.resolve()


@contextlib.contextmanager
def root_lock(root, create=False):
    if not root.exists():
        if not create:
            raise Error("run root does not exist")
        root.mkdir(mode=0o700)  # Parent must already exist; never mkdir -p a user path.
        write(root / "owner.json", dumps({"schema": 1, "uid": os.getuid(),
                                          "root_id": uuid.uuid4().hex}))
    private(root, True)
    private(root / "owner.json")
    owner = json.loads((root / "owner.json").read_text())
    if (set(owner) != {"schema", "uid", "root_id"} or owner["schema"] != 1
            or owner["uid"] != os.getuid() or not ID.fullmatch(owner["root_id"])):
        raise Error("foreign run root")
    lock = root / ".lock"
    fd = os.open(lock, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
    try:
        private(lock)
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        yield owner
    except BlockingIOError:
        raise Error("another harness command owns this root") from None
    finally:
        os.close(fd)


def tool(name):
    value = shutil.which(name)
    if not value:
        raise Error("missing tool: " + name + "; see docs/implementation/e2e.md prerequisites")
    return value


def execute(argv, *, cwd=None, data=None, timeout=60):
    env = os.environ.copy()
    # Do not inherit Compose project/file selection, interpolation or SSH agents.
    for name in list(env):
        if name.startswith("COMPOSE_") or name in ("SSH_AUTH_SOCK", "SSH_AGENT_PID"):
            del env[name]
    try:
        result = subprocess.run(argv, cwd=cwd, input=data, text=True, capture_output=True,
                                timeout=timeout, env=env)
    except FileNotFoundError:
        raise Error("missing tool: " + Path(argv[0]).name) from None
    except subprocess.TimeoutExpired:
        raise Error(Path(argv[0]).name + " timed out; output withheld") from None
    if result.returncode:
        # Raw Docker/HTTP/SSH output can carry secret values. Keep status only.
        raise Error(Path(argv[0]).name + " failed (exit " + str(result.returncode)
                    + "); raw output withheld")
    return result.stdout.strip()


def doctor(lane):
    checks = [{"name": "python", "ok": sys.version_info >= (3, 10),
               "detail": sys.version.split()[0]}]
    for name, args in (("ssh", ["-V"]), ("ssh-keygen", None),
                       ("docker", ["--version"])):
        try:
            binary = tool(name)
            detail = execute([binary] + args) if args else "available"
            checks.append({"name": name, "ok": True, "detail": detail or "available"})
        except Error as error:
            checks.append({"name": name, "ok": False, "detail": str(error)})
    if shutil.which("docker"):
        for name, args in (("compose", ["compose", "version", "--short"]),
                           ("docker-daemon", ["info", "--format", "{{.ServerVersion}}"] )):
            try:
                detail = execute([tool("docker")] + args, timeout=20)
                if name == "compose":
                    match = re.match(r"v?(\d+)\.(\d+)", detail)
                    if not match or tuple(map(int, match.groups())) < (2, 20):
                        raise Error("Docker Compose >=2.20 required")
                checks.append({"name": name, "ok": True, "detail": detail})
            except Error as error:
                checks.append({"name": name, "ok": False, "detail": str(error)})
    if lane == "sbx":
        try:
            version = execute([tool("sbx"), "version"], timeout=20)
            checks.append({"name": "sbx", "ok": True, "detail": version})
        except Error as error:
            checks.append({"name": "sbx", "ok": False, "detail": str(error)})
        checks.append({"name": "sbx-contract", "ok": False, "detail": SBX_BLOCKERS})
    return {"lane": lane, "status": "ready" if all(c["ok"] for c in checks) else "blocked",
            "scope": "infrastructure-preflight-only", "checks": checks,
            "target_preflight": ("pending manual sbx procedure from prepare sbx operations.json"
                                 if lane == "sbx" else "performed by up/run over verified SSH")}


def compose(m):
    health = {"interval": "2s", "timeout": "5s", "retries": 90, "start_period": "20s"}
    build = {"context": "./ssh"}
    services = {
        "db": {"image": IMAGES["db"], "environment": {
            "POSTGRES_USER": "fixture", "POSTGRES_DB": "fixture",
            "POSTGRES_PASSWORD": "fixture-database-password"},
            "volumes": ["database:/var/lib/postgresql/data"],
            "healthcheck": dict(health, test=["CMD", "pg_isready", "-U", "fixture", "-d", "fixture"])},
        "upstream": {"build": build, "command": ["python3", "/fixture/mock_openai.py"],
            "volumes": ["./mock_openai.py:/fixture/mock_openai.py:ro"],
            "healthcheck": dict(health, test=["CMD", "python3", "-c",
                "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8080/health')"])},
        "gateway": {"image": IMAGES["gateway"],
            "command": ["--config", "/fixture/litellm.json", "--port", "4000"],
            "env_file": ["./gateway.env"], "environment": {
                "DATABASE_URL": "postgresql://fixture:fixture-database-password@db:5432/fixture",
                "STORE_MODEL_IN_DB": "True", "LITELLM_TELEMETRY": "False"},
            "volumes": ["./config:/fixture:ro"],
            "ports": ["127.0.0.1:" + str(m["gateway_port"]) + ":4000"],
            "depends_on": {"db": {"condition": "service_healthy"},
                           "upstream": {"condition": "service_healthy"}},
            "healthcheck": dict(health, test=["CMD", "python3", "-c",
                "import urllib.request; urllib.request.urlopen('http://127.0.0.1:4000/health/liveliness')"])},
    }
    if m["lane"] == "ssh-ubuntu":
        services["target"] = {"build": build, "volumes": ["./keys:/fixture:ro"],
                              "ports": ["127.0.0.1:" + str(m["ssh"]["port"]) + ":22"],
                              "healthcheck": dict(health, test=["CMD", "python3", "-c",
                                  "import socket; socket.create_connection(('127.0.0.1',22),2).close()"])}
    for service in services.values():
        service["labels"] = {"org.lilac.e2e.run": m["run_id"]}
    return {"services": services, "volumes": {"database": {}},
            "networks": {"default": {"labels": {"org.lilac.e2e.run": m["run_id"]}}}}


def compose_cmd(run, m, *args):
    # All resource identities derive from validated manifest fields. No external
    # volumes, global container names, user-supplied Compose, or global pruning.
    return execute([tool("docker"), "compose", "--project-name", m["project"],
                    "--project-directory", str(run), "--env-file", str(run / "empty.env"),
                    "--file", str(run / "compose.json"), *args], cwd=run, timeout=600)


def port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def ssh_config(run, m):
    target = m["ssh"]
    # Double quoting protects spaces in temporary paths. Reject config injection.
    def quoted(path):
        text = str(path)
        if any(c in text for c in '\n\r"%'):
            raise Error("unsupported SSH path characters")
        return '"' + text + '"'
    return ("Host target\n"
            f"  HostName {target['host']}\n  User {target['user']}\n  Port {target['port']}\n"
            f"  IdentityFile {quoted(run / 'keys/user')}\n"
            f"  UserKnownHostsFile {quoted(run / 'known_hosts')}\n"
            "  GlobalKnownHostsFile /dev/null\n  StrictHostKeyChecking yes\n"
            "  BatchMode yes\n  IdentitiesOnly yes\n  IdentityAgent none\n"
            "  ForwardAgent no\n  PasswordAuthentication no\n"
            "  KbdInteractiveAuthentication no\n  ConnectTimeout 5\n"
            "  ConnectionAttempts 1\n  ServerAliveInterval 5\n  ServerAliveCountMax 2\n"
            "  ControlMaster no\n  ControlPath none\n  RequestTTY no\n"
            "  ExitOnForwardFailure yes\n")


def target_python(target):
    value = target.get("python", "python3")
    if (not isinstance(value, str) or not value
            or any(ord(c) < 32 or 127 <= ord(c) <= 159 for c in value)
            or (value != "python3" and (not value.startswith("/")
                or ".." in value.split("/") or value.endswith("/")))):
        raise Error("target Python must be python3 or an absolute executable path without controls/traversal")
    return value


def python_command(m, source):
    return shlex.quote(target_python(m["ssh"])) + " -c " + shlex.quote(source)


def validate_target(target, lane):
    required = {"host", "port", "user", "remote_port"}
    if (not isinstance(target, dict) or not required <= set(target)
            or set(target) - required - {"python"}):
        raise Error("invalid SSH descriptor")
    target_python(target)
    for name, pattern in (("host", r"[A-Za-z0-9][A-Za-z0-9.-]{0,252}"),
                           ("user", r"[a-z_][a-z0-9_-]{0,31}")):
        if not isinstance(target[name], str) or not re.fullmatch(pattern, target[name]):
            raise Error("invalid SSH " + name)
    for key in ("port", "remote_port"):
        if type(target[key]) is not int or not 1024 <= target[key] <= 65535:
            if not (key == "port" and target[key] == 22):
                raise Error("invalid SSH port")
    if lane == "ssh-ubuntu" and (target["host"] != "127.0.0.1" or target["user"] != "fixture"):
        raise Error("foreign Ubuntu target")


def load(root, inventory, owner):
    path = Path(inventory).absolute()
    if ".." in path.parts or path.name != "inventory.json":
        raise Error("inventory traversal or invalid filename")
    run = path.parent
    if run.parent != root or not ID.fullmatch(run.name):
        raise Error("inventory must be a direct run child of selected root")
    private(run, True)
    no_links(run)
    private(path)
    m = json.loads(path.read_text())
    if isinstance(m, dict) and m.get("schema") == 2 and m.get("lane") == "sbx":
        import sbx_prepare
        sbx_prepare.validate_inventory(sys.modules[__name__], run, m, owner)
        return run, m
    fields = {"schema", "root_id", "uid", "run_id", "project", "lane", "created",
              "gateway_port", "ssh", "assets"}
    if not isinstance(m, dict) or set(m) != fields:
        raise Error("invalid inventory schema")
    if (m["schema"] != 1 or m["root_id"] != owner["root_id"] or m["uid"] != os.getuid()
            or m["run_id"] != run.name or m["project"] != PREFIX + run.name
            or m["lane"] not in LANES[:2]):
        raise Error("foreign inventory or project")
    if (type(m["created"]) is not int or m["created"] < 0
            or type(m["gateway_port"]) is not int or not 1024 <= m["gateway_port"] <= 65535):
        raise Error("invalid inventory time/port")
    validate_target(m["ssh"], m["lane"])
    if json.loads((run / "compose.json").read_text()) != compose(m):
        raise Error("Compose manifest differs from bounded generated definition")
    if (run / "ssh_config").read_text() != ssh_config(run, m):
        raise Error("SSH configuration differs from inventory")
    expected = {"compose.json", "ssh_config", "empty.env", "gateway.env", "config/litellm.json",
                "ssh/Dockerfile", "ssh/start.py", "ssh/secret_service.py", "mock_openai.py", "probe.py",
                "keys/user", "known_hosts", "master.key"}
    if m["lane"] == "ssh-ubuntu":
        expected |= {"keys/host", "keys/host.pub", "keys/user.pub"}
    if not isinstance(m["assets"], dict) or set(m["assets"]) != expected:
        raise Error("invalid asset inventory")
    for name, digest in m["assets"].items():
        private(run / name)
        if hashlib.sha256((run / name).read_bytes()).hexdigest() != digest:
            raise Error("generated asset changed: " + name)
    return run, m


def create(root, owner, args):
    run_id = uuid.uuid4().hex
    run = root / run_id
    run.mkdir(mode=0o700)
    try:
        return prepare(root, owner, args, run)
    except BaseException:
        # No runtime command is issued until prepare has published and validated
        # its inventory. A key-generation/copy failure has only local effects.
        no_links(run)
        shutil.rmtree(run)
        raise


def prepare(root, owner, args, run):
    run_id = run.name
    for name in ("keys", "config", "ssh", "artifacts", "home"):
        (run / name).mkdir(mode=0o700)
    m = {"schema": 1, "root_id": owner["root_id"], "uid": os.getuid(), "run_id": run_id,
         "project": PREFIX + run_id, "lane": args.lane, "created": int(time.time()),
         "gateway_port": port(), "ssh": {"host": "127.0.0.1", "port": port(),
         "user": "fixture", "remote_port": 44000}, "assets": {}}
    if args.lane == "ssh-macos":
        m["ssh"] = {"host": args.host, "port": args.ssh_port, "user": args.user,
                    "remote_port": args.remote_gateway_port}
        if args.target_python is not None:
            m["ssh"]["python"] = args.target_python
        validate_target(m["ssh"], args.lane)
        for source, target in ((args.identity, "keys/user"), (args.known_hosts, "known_hosts")):
            p = Path(source).expanduser()
            if p.is_symlink() or not p.is_file():
                raise Error("attach credentials must be regular files")
            write(run / target, p.read_text())
    else:
        for name in ("user", "host"):
            execute([tool("ssh-keygen"), "-q", "-t", "ed25519", "-N", "", "-C", "fixture",
                     "-f", str(run / "keys" / name)])
            os.chmod(run / "keys" / (name + ".pub"), 0o600)
        public = (run / "keys/host.pub").read_text().split()
        write(run / "known_hosts", f"[127.0.0.1]:{m['ssh']['port']} {' '.join(public[:2])}\n")
    master = "sk-" + secrets.token_hex(24)
    write(run / "master.key", master)
    write(run / "gateway.env", "LITELLM_MASTER_KEY=" + master + "\nLITELLM_SALT_KEY="
          + secrets.token_hex(32) + "\n")
    write(run / "empty.env", "")
    write(run / "config/litellm.json", dumps({"model_list": [{"model_name": "fixture",
        "litellm_params": {"model": "openai/fixture", "api_base": "http://upstream:8080/v1",
                           "api_key": "fixture-upstream-key"}}],
        "general_settings": {"master_key": "os.environ/LITELLM_MASTER_KEY"},
        "litellm_settings": {"telemetry": False}}))
    for source, dest in ((HERE / "ssh/Dockerfile", "ssh/Dockerfile"),
                         (HERE / "ssh/start.py", "ssh/start.py"),
                         (HERE / "secret_service.py", "ssh/secret_service.py"),
                         (HERE / "mock_openai.py", "mock_openai.py"),
                         (REPO / "tests/e2e/probe.py", "probe.py")):
        write(run / dest, source.read_text())
    write(run / "compose.json", dumps(compose(m)))
    write(run / "ssh_config", ssh_config(run, m))
    for p in run.rglob("*"):
        if p.is_file():
            m["assets"][str(p.relative_to(run))] = hashlib.sha256(p.read_bytes()).hexdigest()
    write(run / "inventory.json", dumps(m))
    return run, m


def http(run, m, path, body=None, key=None):
    key = key or (run / "master.key").read_text()
    request = urllib.request.Request(f"http://127.0.0.1:{m['gateway_port']}" + path,
        data=None if body is None else json.dumps(body).encode(),
        headers={"Authorization": "Bearer " + key, "Content-Type": "application/json"})
    try:
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        with opener.open(request, timeout=10) as response:
            return json.load(response)
    except (urllib.error.URLError, ValueError, OSError):
        raise Error("gateway request failed: " + path + "; response withheld") from None


def ssh(run, m, command, data=None, forward=False):
    argv = [tool("ssh"), "-F", str(run / "ssh_config")]
    if forward and m["lane"] == "ssh-macos":
        argv += ["-R", f"127.0.0.1:{m['ssh']['remote_port']}:127.0.0.1:{m['gateway_port']}"]
    return execute(argv + ["target", command], data=data, timeout=90)


def ready(run, m, timeout=180):
    deadline = time.monotonic() + timeout
    while True:
        try:
            http(run, m, "/health/readiness")
            catalogue = http(run, m, "/v1/models")
            if "fixture" not in [item["id"] for item in catalogue["data"]]:
                raise Error("gateway catalogue missing fixture")
            ssh(run, m, python_command(m,
                "import sys,platform; assert sys.version_info >= (3,10); "
                + "assert platform.system() == " + repr("Darwin" if m["lane"] == "ssh-macos" else "Linux")))
            return
        except Error:
            if time.monotonic() >= deadline:
                raise Error("readiness timed out: require gateway readiness/catalogue and verified SSH Python 3.10+ target") from None
            time.sleep(2)


def record(run, name, body):
    write(run / "artifacts" / (name + ".json"), dumps(body))


def down(run, m):
    if m["lane"] == "sbx":
        raise Error("sbx has a pending manual lifecycle; use exact cleanup operations in operations.json; local inventory retained")
    compose_cmd(run, m, "down", "--volumes", "--timeout", "20")
    record(run, "down", {"status": "passed", "project": m["project"],
                         "removed": "project containers, network and database volume",
                         "local_files": "retained"})


def run_probe(run, m):
    ready(run, m)
    # Revoke an interrupted previous probe key before minting another.
    key_path = run / "virtual.key"
    if key_path.exists():
        private(key_path)
        http(run, m, "/key/delete", {"keys": [key_path.read_text()]})
        key_path.unlink()
    result = http(run, m, "/key/generate", {"models": ["fixture"],
        "key_alias": m["project"], "metadata": {"e2e_run": m["run_id"]}})
    key = result.get("key")
    if not isinstance(key, str) or not key.startswith("sk-"):
        raise Error("gateway returned no virtual key")
    write(key_path, key)
    url = ("http://gateway:4000" if m["lane"] == "ssh-ubuntu" else
           f"http://127.0.0.1:{m['ssh']['remote_port']}")
    response = ssh(run, m, python_command(m, (run / "probe.py").read_text()),
                   dumps({"url": url, "key": key, "lane": m["lane"]}), forward=True)
    result = json.loads(response)
    if (result.get("status") != "passed" or result.get("scope") != "ssh-protocol-inference"
            or not all(result.get(k) is True for k in ("catalogue", "inference", "invalid_key_rejected"))):
        raise Error("SSH protocol assertions failed")
    http(run, m, "/key/delete", {"keys": [key]})
    key_path.unlink()
    # Revocation assertion is a separate HTTP check, never treating network failure
    # as proof of rejection.
    req = urllib.request.Request(f"http://127.0.0.1:{m['gateway_port']}/v1/chat/completions",
        data=json.dumps({"model": "fixture", "messages": [{"role": "user", "content": "ping"}]}).encode(),
        headers={"Authorization": "Bearer " + key, "Content-Type": "application/json"})
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        with opener.open(req, timeout=10):
            raise Error("revoked key still accepted")
    except urllib.error.HTTPError as error:
        if error.code not in (401, 403):
            raise Error("revocation returned unexpected HTTP status") from None
    # Write a whitelisted result, never arbitrary remote output.
    record(run, "run", {"status": "passed", "scope": "ssh-protocol-inference",
                        "catalogue": True, "inference": True, "invalid_key_rejected": True,
                        "virtual_key_revoked": True, "application_e2e": "not-run"})


def parser():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--root", default=str(Path(tempfile.gettempdir()) / (PREFIX + str(os.getuid()))))
    sub = p.add_subparsers(dest="command", required=True)
    import sbx_prepare
    sbx_prepare.add_parser(sub)
    for name in ("doctor", "up", "run"):
        cmd = sub.add_parser(name)
        cmd.add_argument("lane", choices=LANES)
        if name != "doctor":
            cmd.add_argument("--inventory", help="existing generated inventory; required for run")
            group = cmd.add_mutually_exclusive_group()
            group.add_argument("--keep-on-failure", dest="keep", action="store_true", default=True)
            group.add_argument("--down-on-failure", dest="keep", action="store_false")
        if name == "up":
            cmd.add_argument("--host")
            cmd.add_argument("--user")
            cmd.add_argument("--ssh-port", type=int, default=22)
            cmd.add_argument("--identity")
            cmd.add_argument("--known-hosts")
            cmd.add_argument("--remote-gateway-port", type=int, default=44000)
            cmd.add_argument("--target-python", help="target python3 or absolute Python 3.10+ executable")
    sub.add_parser("down").add_argument("--inventory", required=True)
    clean = sub.add_parser("cleanup")
    clean.add_argument("--older-than-hours", type=float, default=24)
    clean.add_argument("--limit", type=int, default=10)
    clean.add_argument("--apply", action="store_true", help="default only lists bounded candidates")
    return p


def main(argv=None):
    args = parser().parse_args(argv)
    run = m = owner = None
    try:
        if args.command == "doctor":
            report = doctor(args.lane)
            print(dumps(report), end="")
            return 0 if report["status"] == "ready" else 2
        if sys.version_info < (3, 10):
            raise Error("Python 3.10+ required")
        if args.command == "prepare":
            import sbx_prepare
            try:
                preparation = sbx_prepare.options(args)
            except ValueError:
                raise Error("invalid sbx preparation inputs; require credential-free gateway URL, exact policy resource, absolute paths and complete callback options") from None
        if getattr(args, "lane", None) == "sbx" and args.command != "prepare":
            report = doctor("sbx")
            print(dumps(report), end="")
            raise Error(SBX_BLOCKERS)
        if args.command == "run" and not args.inventory:
            raise Error("run requires --inventory from up")
        if args.command in ("up", "run"):
            if args.command == "up" and args.lane == "ssh-macos" and not args.inventory:
                if not all((args.host, args.user, args.identity, args.known_hosts)):
                    raise Error("macOS attach requires --host --user --identity --known-hosts")
                validate_target({"host": args.host, "user": args.user, "port": args.ssh_port,
                                 "remote_port": args.remote_gateway_port,
                                 "python": args.target_python if args.target_python is not None else "python3"}, args.lane)
            report = doctor(args.lane)
            if report["status"] != "ready":
                print(dumps(report), end="")
                raise Error("preflight blocked; no infrastructure created")
        root = root_path(args.root)
        with root_lock(root, create=args.command in ("up", "prepare")) as owner:
            if args.command == "prepare":
                run, m = sbx_prepare.prepare(sys.modules[__name__], root, owner, preparation)
                print(dumps({"status": "prepared", "scope": "sbx-kit-only", "runtime_verified": False,
                             "inventory": str(run / "inventory.json"), "kit": str(run / "kit"),
                             "operations": str(run / "operations.json")}), end="")
                return 0
            if args.command == "cleanup":
                if not 1 <= args.limit <= 100 or not 0 <= args.older_than_hours <= 87600:
                    raise Error("cleanup requires limit 1..100 and age 0..87600 hours")
                candidates = []
                for child in sorted(root.iterdir()):
                    if not ID.fullmatch(child.name):
                        continue
                    # Validate all candidate inventories before the first mutation.
                    candidate, manifest = load(root, child / "inventory.json", owner)
                    if manifest["created"] <= time.time() - args.older_than_hours * 3600:
                        candidates.append((candidate, manifest))
                candidates = candidates[:args.limit]
                print(dumps({"apply": args.apply, "runs": [v[1]["run_id"] for v in candidates]}), end="")
                if args.apply:
                    if any(manifest["lane"] == "sbx" for _, manifest in candidates):
                        raise Error("cleanup includes prepared sbx runs with unknown live state; follow their exact manual cleanup operations; no resources removed")
                    for candidate, manifest in candidates:
                        down(candidate, manifest)
                        no_links(candidate)
                        shutil.rmtree(candidate)
                return 0
            if getattr(args, "inventory", None):
                run, m = load(root, args.inventory, owner)
                if getattr(args, "lane", m["lane"]) != m["lane"]:
                    raise Error("inventory lane mismatch")
            else:
                run, m = create(root, owner, args)
                # Apply the same validation to generated and supplied inventories.
                run, m = load(root, run / "inventory.json", owner)
            print(dumps({"inventory": str(run / "inventory.json"), "project": m["project"]}), end="", flush=True)
            try:
                if args.command == "up":
                    record(run, "doctor", report)
                    compose_cmd(run, m, "config", "--quiet")
                    compose_cmd(run, m, "up", "--detach", "--build", "--wait", "--wait-timeout", "240")
                    ready(run, m)
                    record(run, "up", {"status": "passed", "scope": "infrastructure-ready",
                                       "images": IMAGES, "application_e2e": "not-run"})
                elif args.command == "run":
                    run_probe(run, m)
                else:
                    down(run, m)
            except (Error, OSError, ValueError, KeyError) as error:
                record(run, args.command, {"status": "failed", "error_type": type(error).__name__,
                                           "resources": "retained; use validated down"})
                if args.command in ("up", "run") and not args.keep:
                    # Validate again before any destructive action, including failure paths.
                    checked_run, checked_m = load(root, run / "inventory.json", owner)
                    down(checked_run, checked_m)
                raise
        print(dumps({"status": "passed", "command": args.command,
                     "scope": "infrastructure-only"}), end="")
        return 0
    except (Error, OSError, ValueError, KeyError, TypeError) as error:
        detail = str(error) if isinstance(error, Error) else type(error).__name__ + "; details withheld"
        print(dumps({"status": "failed", "error": detail}), file=sys.stderr, end="")
        return 2
    except KeyboardInterrupt:
        print('{"status":"interrupted","resources":"retained; use validated down"}', file=sys.stderr)
        return 130
