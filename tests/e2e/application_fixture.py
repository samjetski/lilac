# SPDX-License-Identifier: GPL-3.0-or-later

"""Ownership and Compose selection shared by the opt-in application fixtures."""
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess

MARKER = "application-owner.json"
CREATOR = "lilac-application-e2e"


def docker_environment(context, source=None):
    env = dict(os.environ if source is None else source)
    for name in list(env):
        if name.startswith("COMPOSE_") or name in ("LILAC_HOME", "LITELLM_MASTER_KEY", "LITELLM_PORT"):
            env.pop(name)
    env["DOCKER_CONTEXT"] = context
    return env


def owned_root(root):
    root = Path(root)
    if (not root.is_absolute() or root.resolve() != root or root.parent != Path.home().resolve()
            or not re.fullmatch(r"\.application-e2e-[a-z0-9_]{8,32}", root.name)):
        raise RuntimeError("fixture root must be a direct canonical HOME fixture directory")
    info = root.lstat()
    if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077:
        raise RuntimeError("fixture root must be an owned private directory")
    return root


def private_read(path):
    info = path.lstat()
    if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid()
            or info.st_mode & 0o077 or info.st_size > 1024 * 1024):
        raise RuntimeError("fixture metadata must be an owned private regular file")
    return path.read_text()


def environment_values(root):
    values = {}
    for line in private_read(root / ".env").splitlines():
        if not line or line.startswith("#"):
            continue
        name, separator, value = line.partition("=")
        if not separator or name in values:
            raise RuntimeError("invalid fixture environment")
        values[name] = value
    return values


def create_marker(root):
    """Capture init's identity once, before any project resources are created."""
    root = owned_root(root)
    values = environment_values(root)
    identity = values.get("LILAC_ROOT_ID", "")
    project = values.get("COMPOSE_PROJECT_NAME", "")
    if not re.fullmatch(r"[a-f0-9]{64}", identity) or project != "lilac-" + identity:
        raise RuntimeError("invalid initial fixture project identity")
    info = root.stat()
    marker = {"schema": 1, "root": str(root), "root_device": info.st_dev,
              "root_inode": info.st_ino, "project": project, "root_id": identity,
              "creator": {"tool": CREATOR, "uid": os.getuid()}}
    fd = os.open(root / MARKER, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w") as output:
        json.dump(marker, output)
        output.flush()
        os.fsync(output.fileno())
    return marker


def validate_root(root):
    root = owned_root(root)
    marker = json.loads(private_read(root / MARKER))
    info = root.stat()
    if (set(marker) != {"schema", "root", "root_device", "root_inode", "project", "root_id", "creator"}
            or marker["schema"] != 1 or marker["root"] != str(root)
            or marker["root_device"] != info.st_dev or marker["root_inode"] != info.st_ino
            or marker["creator"] != {"tool": CREATOR, "uid": os.getuid()}
            or not isinstance(marker["root_id"], str) or not re.fullmatch(r"[a-f0-9]{64}", marker["root_id"])
            or marker["project"] != "lilac-" + marker["root_id"]):
        raise RuntimeError("foreign or modified fixture ownership marker")
    values = environment_values(root)
    if (values.get("COMPOSE_PROJECT_NAME") != marker["project"]
            or values.get("LILAC_ROOT_ID") != marker["root_id"]):
        raise RuntimeError("fixture environment project identity changed")
    private_read(root / "docker-compose.yml")
    return root, marker, values


def compose_argv(root, *arguments):
    root, marker, _ = validate_root(root)
    return ["docker", "compose", "--project-directory", str(root),
            "--project-name", marker["project"], "--env-file", str(root / ".env"),
            "--file", str(root / "docker-compose.yml"), *arguments]


def cleanup(root, context):
    # Validation occurs before Docker and before any deletion. Never adopt .env's
    # current identity as the owner and never remove undeclared orphan services.
    command = compose_argv(root, "down", "--volumes")
    result = subprocess.run(command, env=docker_environment(context), capture_output=True, timeout=120)
    if result.returncode:
        raise RuntimeError("fixture Compose teardown failed (output suppressed)")
    shutil.rmtree(root)
