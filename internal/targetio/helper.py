# SPDX-License-Identifier: GPL-3.0-or-later

"""Version 1 single-file target protocol. Python 3.10+, standard library only."""
import base64
import decimal
import errno
import fcntl
import hashlib
import json
import os
import secrets
import stat
import sys
import pwd
import platform
import re
import urllib.parse
import urllib.request
import urllib.error
import unicodedata
import http.client
import shutil
import signal
import ssl
import subprocess
import tempfile
import time
import plistlib
import uuid
from pathlib import Path
from xml.parsers.expat import ExpatError


VERSION = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+(?:[-+][a-zA-Z0-9.+-]+)?")


def read_metadata(path):
    """Best-effort preview input: never follow a metadata symlink or block on a FIFO."""
    try:
        if not stat.S_ISREG(os.lstat(path).st_mode):
            return {}
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, "rb") as stream:
            if not stat.S_ISREG(os.fstat(fd).st_mode):
                return {}
            data = stream.read(131073)
            value = json.loads(data) if len(data) <= 131072 else None
            return value if isinstance(value, dict) else {}
    except (OSError, ValueError, RecursionError):
        return {}


def executable_stamp(path):
    info = os.stat(path)
    return [info.st_dev, info.st_ino, info.st_size, info.st_mtime_ns, info.st_ctime_ns]


def opencode_version_hint(executable, destination):
    binary = Path(os.path.realpath(executable))
    package = binary.parent.parent
    source = version = None
    if binary == Path(destination):
        meta = read_metadata(binary.parent / ".lilac-opencode-version.json")
        if meta.get("stamp") == executable_stamp(binary):
            version, source = meta.get("version"), "installer_receipt"
    elif binary.parent.name == "bin" and package.parent.parent.name == "Cellar":
        formula = package.parent.name
        if formula in ("opencode", "opencode-v2") and binary.name == "opencode":
            meta = read_metadata(package / "INSTALL_RECEIPT.json").get("source")
            versions = meta.get("versions") if isinstance(meta, dict) else None
            if isinstance(versions, dict) and versions.get("stable") == package.name.split("_")[0]:
                version, source = versions["stable"], "homebrew"
    elif binary.parent.name == "bin" and "node_modules" in package.parts:
        meta = read_metadata(package / "package.json")
        bins = meta.get("bin")
        entry = bins.get("opencode") if isinstance(bins, dict) else None
        name = meta.get("name")
        if (name in ("opencode-ai", "@opencode/cli") and package.match("node_modules/" + name)
                and isinstance(entry, str)
                and entry.removeprefix("./") == "bin/" + binary.name):
            version, source = meta.get("version"), "npm"
    if isinstance(version, str) and len(version) <= 80 and VERSION.fullmatch(version):
        return {"version": version, "version_source": source}
    return {}


def remember_opencode_version(destination, version, stamp):
    # Advisory only: a cache failure must not undo a verified installation.
    temporary = None
    try:
        with tempfile.NamedTemporaryFile(mode="w", dir=os.path.dirname(destination), delete=False) as output:
            temporary = output.name
            json.dump({"version": version, "stamp": stamp}, output)
        os.replace(temporary, os.path.join(os.path.dirname(destination), ".lilac-opencode-version.json"))
    except OSError:
        pass
    finally:
        if temporary and os.path.exists(temporary):
            os.unlink(temporary)


def install_client(req, name):
    """Explicit native installation; previews only examine executables/dependencies."""
    if req.get("version") != 1:
        fail("unsupported_version")
    dry = req.get("dry_run")
    timeout = req.get("timeout_seconds")
    if not isinstance(dry, bool) or type(timeout) is not int or not 1 <= timeout <= 600:
        fail("invalid_install_request")
    home = os.path.realpath(os.path.expanduser("~"))
    opencode = name == "opencode"
    destination = os.path.join(home, ".opencode" if opencode else ".local", "bin", name)
    executable = shutil.which(name)
    if not executable and os.path.isfile(destination) and os.access(destination, os.X_OK):
        executable = destination
    if executable:
        executable = os.path.abspath(executable)
    if not executable:
        # Do not replace a broken launcher, directory or non-executable user file.
        if os.path.lexists(destination):
            fail(name + "_launcher_conflict")
        if opencode and any(os.path.lexists(os.path.join(os.path.dirname(destination), shim))
                            for shim in ("opencode2", "opencode2.cmd", "opencode2.exe")):
            fail("opencode_launcher_conflict")
        if platform.system() not in ("Linux", "Darwin") or platform.machine() not in (
                "x86_64", "amd64", "arm64", "aarch64"):
            fail("unsupported_install_platform")
        if opencode and not all(shutil.which(tool) for tool in ("bash", "curl", "tar")):
            fail("installer_requires_bash_curl_tar")
        if not shutil.which("bash") or not (shutil.which("curl") or shutil.which("wget")):
            fail("installer_requires_bash_and_curl_or_wget")
    result = {"version": 1, "status": "ok", "installation": {
        "path": executable or destination,
        "status": "present" if executable else "planned"}}
    if dry:
        if opencode and executable:
            try:
                result["installation"].update(opencode_version_hint(executable, destination))
            except OSError:
                pass  # Executable disappeared during observation.
        return result

    deadline = time.monotonic() + timeout
    child = None

    def stop_child():
        if child is not None:
            try:
                os.killpg(child.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            except PermissionError:
                # Darwin can deny killpg on an already retired group. Never
                # suppress a failure to stop a still-running installer.
                if child.poll() is None:
                    raise
            child.wait()

    def interrupted(signum, frame):
        stop_child()
        fail("installation_interrupted")

    previous = {sig: signal.signal(sig, interrupted)
                for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP)}

    def run(argv, limit=None, check_v2=False, env=None):
        nonlocal child
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            fail("installation_timed_out")
        # No credentials or arbitrary installer logs enter the protocol response.
        child = subprocess.Popen(argv, stdin=subprocess.DEVNULL,
                                 stdout=subprocess.PIPE if check_v2 else subprocess.DEVNULL,
                                 stderr=subprocess.DEVNULL, env=env, cwd=home, start_new_session=True)
        try:
            code = child.wait(timeout=min(remaining, limit) if limit else remaining)
        except subprocess.TimeoutExpired:
            fail("installation_timed_out")
        finally:
            # Also clean up children left behind by a failed installer.
            stop_child()
            version = b""
            if child.stdout is not None:
                with child.stdout as output:
                    os.set_blocking(output.fileno(), False)
                    version = output.read(256) or b""
            child = None
        if code:
            fail(name + "_install_or_version_check_failed")
        if check_v2:
            match = re.fullmatch(rb"(?:opencode )?v?(\d+)\.\d+\.\d+(?:[-+][\w.+-]+)?", version.strip())
            if match and match[1] == b"1":
                fail("opencode_v1_detected")
            if not match or match[1] != b"2":
                fail("opencode_v2_required")
            return version.strip().decode("ascii").split()[-1].removeprefix("v")

    try:
        if not executable:
            # Fetch a complete script before executing it; TLS validates the official endpoint.
            with tempfile.TemporaryDirectory(prefix="lilac-" + name + "-install-") as temporary:
                script = os.path.join(temporary, "install.sh")
                try:
                    # Official redirect destination of https://claude.ai/install.sh.
                    # Fetch directly: the website can reject non-browser Python clients.
                    if opencode:
                        run([shutil.which("curl"), "-qfsSL", "--proto", "=https",
                             "--proto-redir", "=https", "--max-filesize", "1048576",
                             "-o", script, "https://opencode.ai/v2/install"], limit=30)
                        if not 0 < os.path.getsize(script) <= 1024 * 1024:
                            fail("installer_download_failed")
                    else:
                        with urllib.request.urlopen("https://downloads.claude.ai/claude-code-releases/bootstrap.sh",
                                                    timeout=min(30, timeout)) as response:
                            if urllib.parse.urlsplit(response.geturl()).scheme != "https":
                                fail("installer_download_failed")
                            content = response.read(1024 * 1024 + 1)
                        if not content or len(content) > 1024 * 1024:
                            fail("installer_download_failed")
                        with open(script, "xb") as output:
                            output.write(content)
                except (OSError, urllib.error.URLError, http.client.HTTPException):
                    fail("installer_download_failed")
                if opencode:
                    env = os.environ.copy()
                    env.pop("VERSION", None)
                    env.pop("GITHUB_PATH", None)
                    env.pop("GITHUB_ACTIONS", None)
                    run([shutil.which("bash"), script, "--no-modify-path"], env=env)
                else:
                    run([shutil.which("bash"), script, "stable"])
            if not os.path.isfile(destination) or not os.access(destination, os.X_OK):
                fail(name + "_install_verification_failed")
            executable = destination
            result["installation"] = {"path": destination, "status": "installed"}
        if opencode:
            stamp = executable_stamp(executable)
            version = run([executable, "--version"], limit=15, check_v2=True)
            if executable_stamp(executable) != stamp:
                fail("opencode_install_verification_failed")
            result["installation"].update(version=version, version_source="executable")
            if result["installation"]["status"] == "installed":
                remember_opencode_version(destination, version, stamp)
        else:
            run([executable, "--version"], limit=15)
        return result
    finally:
        stop_child()
        for sig, handler in previous.items():
            signal.signal(sig, handler)


class Failure(Exception):
    def __init__(self, code):
        self.code = code


class JSONDecimal(decimal.Decimal):
    """Exact comparison plus the original legal JSON number spelling."""
    def __new__(cls, text):
        value = super().__new__(cls, text)
        value.literal = text
        return value


def fail(code):
    raise Failure(code)


def pairs(items):
    result = {}
    for key, value in items:
        if key in result:
            fail("duplicate_key")
        result[key] = value
    return result


def load(data):
    def invalid(_):
        fail("invalid_json")
    def number(text):
        exponent = text.lower().partition("e")[2]
        if exponent and abs(int(exponent)) > 1000000:
            fail("number_out_of_range")
        return JSONDecimal(text)
    try:
        value = json.loads(data, parse_float=number,
                           object_pairs_hook=pairs, parse_constant=invalid)
        # Reject unpaired Unicode surrogates instead of silently replacing them.
        dump(value).encode("utf-8")
        return value
    except (ValueError, UnicodeError, decimal.InvalidOperation):
        fail("invalid_json")


def dump(value):
    if isinstance(value, dict):
        return "{" + ",".join(json.dumps(k, ensure_ascii=False) + ":" + dump(v)
                              for k, v in value.items()) + "}"
    if isinstance(value, list):
        return "[" + ",".join(dump(v) for v in value) + "]"
    if isinstance(value, decimal.Decimal):
        return value.literal
    return json.dumps(value, ensure_ascii=False, allow_nan=False)


def equal(a, b):
    if isinstance(a, bool) or isinstance(b, bool):
        return type(a) is type(b) and a == b
    if isinstance(a, dict) and isinstance(b, dict):
        return a.keys() == b.keys() and all(equal(a[k], b[k]) for k in a)
    if isinstance(a, list) and isinstance(b, list):
        return len(a) == len(b) and all(equal(x, y) for x, y in zip(a, b))
    return a == b


def merge(dst, src):
    if isinstance(dst, dict) and isinstance(src, dict):
        return {**dst, **{k: merge(dst[k], v) if k in dst else v for k, v in src.items()}}
    return src


def remove(dst, path):
    node = dst
    for index, key in enumerate(path):
        if not isinstance(node, dict):
            fail("non_object_path")
        if key not in node:
            return
        if index == len(path) - 1:
            del node[key]
        else:
            node = node[key]


def sha(data):
    return "missing" if data is None else hashlib.sha256(data).hexdigest()


def components(path):
    if not isinstance(path, str) or not path or "\x00" in path:
        fail("unsafe_path")
    parts = path.split("/")
    if any(p in ("", ".", "..") for p in parts):
        fail("unsafe_path")
    return parts


def open_dir(parent, name):
    return os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW,
                   dir_fd=parent)


def read_current(parent, name):
    try:
        fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=parent)
    except FileNotFoundError:
        return None
    with os.fdopen(fd, "rb") as stream:
        info = os.fstat(stream.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1 or info.st_uid != os.geteuid():
            fail("unsafe_file")
        if not info.st_mode & stat.S_IRUSR:
            fail("permission_denied")
        if name.endswith(".lilac-key") and info.st_mode & 0o077:
            fail("unsafe_mode")
        return stream.read()


def open_lock(parent):
    flags = os.O_RDWR | os.O_NOFOLLOW | os.O_NONBLOCK
    # Exclusive creation avoids a macOS concurrent O_CREAT/O_NOFOLLOW open
    # race that can return ENOENT while another process creates the lock.
    for _ in range(3):
        try:
            return os.open(".lilac-edit.lock", flags | os.O_CREAT | os.O_EXCL,
                           0o600, dir_fd=parent)
        except FileExistsError:
            try:
                return os.open(".lilac-edit.lock", flags, dir_fd=parent)
            except FileNotFoundError:
                continue
    fail("lock_unavailable")


def validate(req):
    if not isinstance(req, dict) or type(req.get("version")) is not int or req["version"] != 1:
        fail("unsupported_version")
    common = {"version", "root", "path", "op", "format", "expected_sha256", "mode", "create_parents"}
    op = req.get("op")
    fields = {"merge": {"patch"}, "remove": {"keys"}, "write_prepared": {"content_base64"}}
    if op not in fields or set(req) - common - fields[op]:
        fail("invalid_request")
    if not fields[op] <= req.keys():
        fail("invalid_request")
    if "create_parents" in req and (type(req["create_parents"]) is not bool or op != "write_prepared"):
        fail("invalid_request")
    fmt = req.get("format")
    if fmt not in ("json", "jsonc", "text"):
        fail("unsupported_format")
    if fmt in ("jsonc", "text") and op != "write_prepared":
        fail("deferred_jsonc_unsupported")
    expected = req.get("expected_sha256")
    if expected is not None and (not isinstance(expected, str) or
            (expected != "missing" and (len(expected) != 64 or any(c not in "0123456789abcdef" for c in expected)))):
        fail("invalid_hash")
    if op == "write_prepared" and expected is None:
        fail("prehash_required")
    if type(req.get("mode", 384)) is not int or req.get("mode", 384) not in (256, 384):
        fail("unsafe_mode")
    if op == "merge" and not isinstance(req["patch"], dict):
        fail("object_required")
    if op == "remove" and (not isinstance(req["keys"], list) or not req["keys"] or
                            not all(isinstance(k, str) for k in req["keys"])):
        fail("invalid_keys")


def apply(req):
    validate(req)
    prepared = None
    if req["op"] == "write_prepared":
        try:
            prepared = base64.b64decode(req["content_base64"], validate=True)
        except (ValueError, TypeError):
            fail("invalid_content")
        text = prepared.decode("utf-8")
        if req["format"] == "json":
            load(text)
    root = req.get("root")
    if not isinstance(root, str) or not root.startswith("/"):
        fail("unsafe_root")
    root_parts = [] if root == "/" else components(root[1:])
    parts = components(req.get("path"))
    if parts[-1].startswith(".lilac-"):
        fail("reserved_path")
    parent = os.open("/", os.O_RDONLY | os.O_DIRECTORY)
    lock = None
    temporary = None
    try:
        for part in root_parts + parts[:-1]:
            try:
                child = open_dir(parent, part)
            except FileNotFoundError:
                if req.get("create_parents") is not True:
                    raise
                try:
                    os.mkdir(part, 0o700, dir_fd=parent)
                except FileExistsError:
                    pass
                child = open_dir(parent, part)
            os.close(parent)
            parent = child
        name = parts[-1]
        if name.startswith(".lilac-"):
            fail("reserved_path")
        # Stable advisory lock serializes cooperating helper processes per directory.
        lock = open_lock(parent)
        info = os.fstat(lock)
        if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1 or info.st_uid != os.geteuid() or stat.S_IMODE(info.st_mode) != 0o600:
            fail("unsafe_lock")
        fcntl.flock(lock, fcntl.LOCK_EX)
        before = read_current(parent, name)
        before_hash = sha(before)
        expected = req.get("expected_sha256")
        if expected is not None and expected != before_hash:
            fail("hash_mismatch")
        if req["op"] == "write_prepared":
            after = prepared
            # JSONC bytes are validated/edited on the host, never interpreted here.
        else:
            current = {} if before is None else load(before.decode("utf-8"))
            if not isinstance(current, dict):
                fail("object_required")
            if req["op"] == "merge":
                updated = merge(current, req["patch"])
            else:
                updated = load(dump(current))
                remove(updated, req["keys"])
            after = before if equal(current, updated) else (dump(updated) + "\n").encode("utf-8")
            if after is None:
                # Removing an absent member or merging {} into a missing file is a no-op.
                return {"version": 1, "status": "noop", "path": req["path"],
                        "before_sha256": "missing", "after_sha256": "missing"}
        report = {"version": 1, "path": req["path"], "before_sha256": before_hash,
                  "after_sha256": sha(after), "status": "noop"}
        if before == after:
            return report
        temporary = ".lilac-" + secrets.token_hex(16)
        fd = os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                     0o600, dir_fd=parent)
        with os.fdopen(fd, "wb") as stream:
            stream.write(after)
            stream.flush()
            os.fchmod(stream.fileno(), req.get("mode", 0o600))
            os.fsync(stream.fileno())
        if sha(read_current(parent, name)) != before_hash:
            fail("hash_mismatch")
        os.replace(temporary, name, src_dir_fd=parent, dst_dir_fd=parent)
        temporary = None
        report["status"] = "applied"
        # A durability failure after replace must be reported as a completed write.
        try:
            os.fsync(parent)
        except OSError:
            report["durability"] = "unverified"
        return report
    finally:
        if temporary is not None:
            os.unlink(temporary, dir_fd=parent)
        if lock is not None:
            os.close(lock)
        os.close(parent)


def stable_identity():
    # Public key material only; exclude comments so renaming a host does not
    # change the identity. Never read private keys or boot identifiers.
    try:
        with open("/etc/ssh/ssh_host_ed25519_key.pub", "rb") as stream:
            fields = stream.read(16384).split()
        if len(fields) >= 2 and fields[0] == b"ssh-ed25519":
            blob = base64.b64decode(fields[1], validate=True)
            if len(blob) == 51 and blob[:19] == b"\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20":
                return "ssh-ed25519-sha256:" + hashlib.sha256(blob).hexdigest()
    except (OSError, ValueError):
        pass
    if platform.system() == "Linux":
        try:
            with open("/etc/machine-id", "r", encoding="ascii") as stream:
                machine = stream.read(128).strip().lower()
            if len(machine) == 32 and all(c in "0123456789abcdef" for c in machine) and int(machine, 16):
                return "machine-id-sha256:" + hashlib.sha256(machine.encode("ascii")).hexdigest()
        except (OSError, UnicodeError):
            pass
    if platform.system() == "Darwin":
        try:
            result = subprocess.run(
                ["/usr/sbin/ioreg", "-a", "-r", "-d", "1", "-c", "IOPlatformExpertDevice"],
                capture_output=True, timeout=3, check=False)
            if result.returncode == 0 and len(result.stdout) <= 1024 * 1024:
                records = plistlib.loads(result.stdout)
                if isinstance(records, list):
                    for record in records:
                        if not isinstance(record, dict):
                            continue
                        value = record.get("IOPlatformUUID")
                        if isinstance(value, str):
                            identity = uuid.UUID(value)
                            if identity.int:
                                return "platform-uuid-sha256:" + hashlib.sha256(
                                    str(identity).encode("ascii")).hexdigest()
        except (OSError, ValueError, TypeError, plistlib.InvalidFileException, ExpatError,
                subprocess.TimeoutExpired):
            pass
    return ""


def verify(req):
    if req.get("version") != 1:
        fail("unsupported_version")
    url, key = req.get("url"), req.get("key")
    if not isinstance(url, str) or any(c.isspace() or unicodedata.category(c).startswith("C") for c in url):
        fail("invalid_verify_url")
    try:
        parsed = urllib.parse.urlsplit(url)
        port = parsed.port
        if (parsed.scheme not in ("http", "https") or not parsed.hostname or
                parsed.username is not None or parsed.password is not None or
                "?" in url or "#" in url or "\\" in url):
            fail("invalid_verify_url")
    except ValueError:
        fail("invalid_verify_url")
    if not isinstance(key, str) or not key or any(c.isspace() or unicodedata.category(c).startswith("C") for c in key):
        fail("invalid_verify_key")

    class NoRedirect(urllib.request.HTTPRedirectHandler):
        def redirect_request(self, *args, **kwargs):
            return None

    try:
        if "identity" in req and (req["identity"] != stable_identity() or
                                  req["user"] != pwd.getpwuid(os.geteuid()).pw_name):
            fail("target_changed")
        request = urllib.request.Request(url.rstrip("/") + "/v1/models",
                                         headers={"Authorization": "Bearer " + key}, method="GET")
        # Do not implicitly forward credentials via environment-configured proxies.
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
        with opener.open(request, timeout=10) as response:
            if not 200 <= response.status < 300:
                fail("verification_failed")
            if "model" in req:
                data = response.read(4194305)
                if len(data) > 4194304:
                    fail("invalid_catalogue")
                rows = json.loads(data).get("data")
                if not isinstance(rows, list) or (req["model"] and not any(
                        isinstance(row, dict) and row.get("id") == req["model"] for row in rows)):
                    fail("model_not_listed")
        return {"version": 1, "status": "ok"}
    except urllib.error.HTTPError as exc:
        exc.close()
        if "model" in req and exc.code in (401, 403):
            fail("catalogue_rejected")
        fail("verification_failed")
    except urllib.error.URLError as exc:
        if "model" in req and isinstance(exc.reason, ssl.SSLCertVerificationError):
            fail("catalogue_tls_failed")
        fail("verification_failed")
    except (OSError, ValueError, UnicodeError, urllib.error.URLError, http.client.HTTPException):
        fail("verification_failed")


def observe_or_read(req):
    if req.get("version") != 1:
        fail("unsupported_version")
    home = os.path.realpath(os.path.expanduser("~"))
    if req["op"] == "observe":
        return {"version": 1, "status": "ok", "home": home,
                "user": pwd.getpwuid(os.geteuid()).pw_name, "python_version": platform.python_version(),
                "platform": platform.system().lower(), "identity": stable_identity(),
                "xdg_config_home": os.environ.get("XDG_CONFIG_HOME", "")}
    path = req.get("path")
    if not isinstance(path, str):
        fail("unsafe_path")
    if path.startswith("~/"):
        path = home + path[1:]
    elif not path.startswith("/"):
        path = home + "/" + path
    parts = components(path[1:])
    parent = os.open("/", os.O_RDONLY | os.O_DIRECTORY)
    try:
        try:
            for part in parts[:-1]:
                child = open_dir(parent, part)
                os.close(parent)
                parent = child
            data = read_current(parent, parts[-1])
        except FileNotFoundError:
            data = None
        return {"version": 1, "status": "ok", "exists": data is not None,
                "content_base64": base64.b64encode(data or b"").decode("ascii")}
    finally:
        os.close(parent)


def main():
    try:
        if sys.version_info < (3, 10):
            fail("python_3_10_required")
        if hasattr(sys, "set_int_max_str_digits"):
            sys.set_int_max_str_digits(0)
        request = load(sys.stdin.buffer.read().decode("utf-8"))
        if "bound_identity" in request or "bound_user" in request:
            if (request["op"] not in ("read", "write_prepared") or
                    not request.get("bound_identity") or request.pop("bound_identity") != stable_identity() or
                    request.pop("bound_user", None) != pwd.getpwuid(os.geteuid()).pw_name):
                fail("target_changed")
        if request.get("op") in ("install_claude", "install_opencode"):
            report = install_client(request, request["op"].removeprefix("install_"))
        elif request.get("op") == "verify":
            report = verify(request)
        elif request.get("op") == "test_message":
            if (request["identity"] != stable_identity() or
                    request["user"] != pwd.getpwuid(os.geteuid()).pw_name):
                fail("target_changed")
            try:
                ok = native_message(request)
            except (ValueError, OSError, subprocess.SubprocessError):
                ok = False
            if not ok:
                fail("native_reply_not_verified")
            report = {"version": 1, "status": "ok"}
        else:
            report = observe_or_read(request) if request.get("op") in ("observe", "read") else apply(request)
    except Failure as exc:
        report = {"version": 1, "status": "error", "code": exc.code}
    except PermissionError:
        report = {"version": 1, "status": "error", "code": "permission_denied"}
    except FileNotFoundError:
        report = {"version": 1, "status": "error", "code": "parent_missing"}
    except OSError as exc:
        code = "unsafe_path" if exc.errno in (errno.ELOOP, errno.ENOTDIR) else "io_error"
        report = {"version": 1, "status": "error", "code": code}
    except (ValueError, TypeError, UnicodeError, RecursionError, decimal.InvalidOperation):
        report = {"version": 1, "status": "error", "code": "invalid_request"}
    sys.stdout.write(json.dumps(report) + "\n")
    return 1 if report["status"] == "error" else 0


if __name__ == "__main__":
    sys.exit(main())
