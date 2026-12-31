# SPDX-License-Identifier: GPL-3.0-or-later

"""Pure v2 kit preparation, not an sbx lifecycle executor.

Contract: docker/sbx-kits-contrib at 358a89d1cda7f47b37a5a4b60b2ce63be4eab818,
spec/SPEC-v2.md sections 2, 4, 5.2, 5.4, 5.6, 5.8. That tree publishes a Go
validator, not a JSON Schema. Our closed emitted subset is checked locally;
the installed runtime's `sbx kit validate` remains a pending live operation.
"""
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import time
import urllib.parse
import uuid

NAME = re.compile(r"[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?\Z")
HOST_PORT = re.compile(r"[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?(?::[0-9]{1,5})?\Z")
ENV_NAME = "LILAC_E2E_API_KEY"
SPEC_URL = ("https://github.com/docker/sbx-kits-contrib/blob/"
            "358a89d1cda7f47b37a5a4b60b2ce63be4eab818/spec/SPEC-v2.md")


def absolute(value):
    path = Path(value)
    if (not path.is_absolute() or ".." in path.parts
            or any(ord(c) < 32 or ord(c) == 127 for c in value)):
        raise ValueError("requires an absolute path without traversal/control characters")
    return str(path)


def endpoint(url, resource):
    # Deliberately a small address surface: no userinfo, query secrets, URL
    # fragments, wildcard policy, IPv6, or arbitrary URL paths in this fixture.
    if any(ord(c) < 33 or ord(c) == 127 for c in url):
        raise ValueError("invalid gateway URL")
    parsed = urllib.parse.urlsplit(url)
    if (parsed.scheme not in ("http", "https") or not HOST_PORT.fullmatch(parsed.netloc)
            or parsed.username or parsed.password or parsed.query or parsed.fragment
            or parsed.path not in ("", "/", "/v1", "/v1/")
            or (parsed.port is not None and not 1 <= parsed.port <= 65535)):
        raise ValueError("gateway URL must be a credential-free HTTP(S) origin or /v1 base")
    if not HOST_PORT.fullmatch(resource):
        raise ValueError("policy resource must be one exact hostname[:port]")
    if ":" in resource and not 1 <= int(resource.rsplit(":", 1)[1]) <= 65535:
        raise ValueError("invalid policy port")
    return urllib.parse.urlunsplit((parsed.scheme, parsed.netloc, "/v1", "", ""))


def options(args):
    url = endpoint(args.gateway_url, args.policy_resource)
    callback = None
    parts = (args.lilac_executable, args.binding_id, args.lilac_dir)
    if any(parts):
        if not all(parts):
            raise ValueError("callback needs --lilac-executable --binding-id --lilac-dir")
        if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}", args.binding_id):
            raise ValueError("invalid binding id")
        callback = [absolute(args.lilac_executable), "--dir", absolute(args.lilac_dir),
                    "credential", "get", "--binding", args.binding_id, "--non-interactive"]
    return {"gateway_url": url, "policy_resource": args.policy_resource,
            "agent": args.agent, "sbx_executable": absolute(args.sbx_executable),
            "callback": callback}


def add_parser(sub):
    cmd = sub.add_parser("prepare", help="write a protected kit and pending operations; no tool execution")
    cmd.add_argument("lane", choices=["sbx"])
    cmd.add_argument("--gateway-url", required=True, help="explicit guest-visible HTTP(S) origin or /v1 base")
    cmd.add_argument("--policy-resource", required=True,
                     help="explicit exact policy, injection and binding resource (host[:port])")
    cmd.add_argument("--agent", choices=["shell", "claude", "opencode"], default="shell")
    cmd.add_argument("--sbx-executable", default="/usr/local/bin/sbx", help="absolute planned CLI path; need not exist yet")
    cmd.add_argument("--lilac-executable", help="absolute callback binary; never executed during prepare")
    cmd.add_argument("--binding-id")
    cmd.add_argument("--lilac-dir", help="absolute callback config root, outside sandbox mounts")


def descriptor(name, agent, resource, guest):
    return {"schemaVersion": "2", "kind": "mixin", "name": name,
            "requires": {"agent": agent},
            "permissions": {"network": {"allow": [resource]}},
            "credentials": [{"service": name, "required": False, "apiKey": {
                "name": ENV_NAME, "proxyManaged": True,
                "inject": [{"domain": resource, "header": "Authorization", "format": "Bearer %s"}]}}],
            "setup": {"install": [{"user": "1000", "command": shlex.join([
                "python3", guest + "/payload/guest.py", "setup"]),
                "description": "Merge the isolated synthetic JSON fixture; requires preinstalled Python 3.10+"}]}}


def validate_spec(spec):
    """Closed validator for what we emit, not a general or upstream JSON Schema."""
    if (not isinstance(spec, dict) or set(spec) != {
            "schemaVersion", "kind", "name", "requires", "permissions", "credentials", "setup"}
            or spec["schemaVersion"] != "2" or spec["kind"] != "mixin"
            or not isinstance(spec["name"], str) or not NAME.fullmatch(spec["name"])):
        raise ValueError("invalid emitted v2 mixin identity/fields")
    req = spec["requires"]
    if not isinstance(req, dict) or set(req) != {"agent"} or not isinstance(req["agent"], str) or not NAME.fullmatch(req["agent"]):
        raise ValueError("requires.agent must be a single valid base-agent name")
    permissions = spec["permissions"]
    if (not isinstance(permissions, dict) or set(permissions) != {"network"}
            or not isinstance(permissions["network"], dict) or set(permissions["network"]) != {"allow"}):
        raise ValueError("invalid network block")
    allowed = permissions["network"]["allow"]
    if not isinstance(allowed, list) or len(allowed) != 1 or not isinstance(allowed[0], str) or not HOST_PORT.fullmatch(allowed[0]):
        raise ValueError("expected one exact network resource")
    expected = descriptor(spec["name"], req["agent"], allowed[0], "/unused")
    if spec["credentials"] != expected["credentials"]:
        raise ValueError("invalid service/proxy-managed/header/injection declaration")
    setup = spec["setup"]
    if (not isinstance(setup, dict) or set(setup) != {"install"}
            or not isinstance(setup["install"], list) or len(setup["install"]) != 1):
        raise ValueError("expected synchronous install hook")
    step = setup["install"][0]
    if (not isinstance(step, dict) or set(step) != {"user", "command", "description"}
            or step["user"] != "1000" or not isinstance(step["command"], str)
            or not step["command"] or not isinstance(step["description"], str)):
        raise ValueError("invalid install command/user")


def operation(identifier, phase, argv=None, **extra):
    result = {"id": identifier, "phase": phase, "status": "pending", **extra}
    if argv is not None:
        result.update(argv=argv, shell=shlex.join(argv))
    return result


def required_operations(run, name, guest, config):
    cli = config["sbx_executable"]
    register = [cli, "secret", "set", name, "--sandbox", name]
    if config["callback"]:
        register += ["--command", shlex.join(config["callback"]), "--refresh", "on-demand"]
    return [
        operation("runtime-preflight", "host", [cli, "version"],
                  requires=["authorized running local sbx runtime; recorded actual version",
                            "template with Python 3.10+; kit v2 supported",
                            "host OS secret store available; no plaintext fallback",
                            "validate explicit guest URL to policy/injection resource mapping"]),
        operation("kit-validate", "host", [cli, "kit", "validate", str(run / "kit")]),
        operation("credential-binding", "host-manual",
                  snippet=str(run / "credential-binding.json"),
                  action="Review/merge only this service approval into the operator's sbx credential bindings; never replace the whole file"),
        operation("key-source", "host-manual", action=(
            "Provision a model-restricted fixture virtual key in the explicit lilac binding and OS store"
            if config["callback"] else
            "Mint a fixture-only model-restricted virtual key on the selected gateway; supply it only at the scoped secret prompt"),
            callback_argv=config["callback"],
            gateway_admin="operator-selected; never inferred from the guest URL"),
        operation("scoped-secret-register", "host", register,
                  requires=["verify this sbx release permits registration for the planned sandbox name before creation; otherwise use the staged procedure in docs/implementation/e2e.md"],
                  interactive=config["callback"] is None),
        operation("sandbox-create", "host", [cli, "create", "--name", name, "--kit",
                  str(run / "kit"), config["agent"], str(run / "workspace")]),
        operation("sandbox-start", "host", [cli, "run", "--detach", "--name", name]),
        operation("guest-setup", "guest", [cli, "exec", name, "python3", guest + "/payload/guest.py", "setup"],
                  action="Idempotent second apply; inspect synthetic JSON preservation and protected mode"),
        operation("guest-probe", "guest", [cli, "exec", name, "python3", guest + "/payload/guest.py", "probe"],
                  action="Require deterministic inference with a sentinel-only guest configuration through the real proxy"),
        operation("scoped-secret-remove", "cleanup", [cli, "secret", "rm", name, "--sandbox", name],
                  requires=["check no global secret exists for this unique service; never create one"]),
        operation("sandbox-remove", "cleanup", [cli, "rm", "--force", name],
                  requires=["confirm this exact name still identifies this run, not a replacement sandbox"]),
        operation("gateway-revoke", "cleanup-manual", action="Revoke only this run's fixture virtual key at its owning gateway; remove the exact service binding after verifying it is unused"),
    ]


def asset_names(run_id):
    payload = "kit/files/home/.lilac-e2e/" + run_id + "/payload/"
    return {"kit/spec.yaml", payload + "guest.py", payload + "request.json",
            "credential-binding.json", "operations.json"}


def prepare(h, root, owner, config):
    run_id = uuid.uuid4().hex
    run = root / run_id
    name = h.PREFIX + run_id
    guest = "/home/agent/.lilac-e2e/" + run_id
    # A callback must never be loaded from the writable sandbox workspace.
    if config["callback"]:
        for candidate in (config["callback"][0], config["callback"][2]):
            if Path(candidate).resolve().is_relative_to(root):
                raise h.Error("callback binary/config must live outside the run root")
    run.mkdir(mode=0o700)
    try:
        payload = run / "kit/files/home/.lilac-e2e" / run_id / "payload"
        for directory in (run / "kit", run / "kit/files", run / "kit/files/home",
                          run / "kit/files/home/.lilac-e2e", payload.parent, payload,
                          run / "workspace", run / "artifacts"):
            directory.mkdir(mode=0o700)
        spec = descriptor(name, config["agent"], config["policy_resource"], guest)
        validate_spec(spec)
        h.write(run / "kit/spec.yaml", h.dumps(spec))  # JSON is a YAML subset.
        h.write(payload / "guest.py", (h.HERE / "sbx_guest.py").read_text())
        h.write(payload / "request.json", h.dumps({"schema": 1, "run_id": run_id,
            "patch": {"gateway": {"base_url": config["gateway_url"], "model": "fixture",
                                  "api_key": "proxy-managed"}}}))
        h.write(run / "credential-binding.json", h.dumps({"bindings": {
            name: {"apiKey": {"domains": [config["policy_resource"]]}}}}))
        plan = {"schema": 1, "status": "prepared", "lane": "sbx", "run_id": run_id,
                "sandbox": name, "service": name, "guest_directory": guest,
                "gateway_url": config["gateway_url"], "policy_resource": config["policy_resource"],
                "credential_domain": config["policy_resource"], "credential_in_kit": False,
                "mapping": "operator-supplied; unverified", "spec_contract": SPEC_URL,
                "evidence": {"static_emitted_subset": "passed", "runtime_kit_validation": "not-run",
                             "guest_setup": "not-run", "proxy_inference": "not-run", "application_e2e": "not-run"},
                "required_operations": required_operations(run, name, guest, config)}
        h.write(run / "operations.json", h.dumps(plan))
        m = {"schema": 2, "root_id": owner["root_id"], "uid": os.getuid(), "run_id": run_id,
             "project": name, "lane": "sbx", "created": int(time.time()), "assets": {}}
        for relative in sorted(asset_names(run_id)):
            m["assets"][relative] = hashlib.sha256((run / relative).read_bytes()).hexdigest()
        h.write(run / "inventory.json", h.dumps(m))
        h.record(run, "prepare", {"status": "prepared", "scope": "sbx-kit-only", "runtime_verified": False})
        h.load(root, run / "inventory.json", owner)
        return run, m
    except BaseException:
        h.no_links(run)
        shutil.rmtree(run)
        raise


def validate_inventory(h, run, m, owner):
    if (set(m) != {"schema", "root_id", "uid", "run_id", "project", "lane", "created", "assets"}
            or m["schema"] != 2 or m["lane"] != "sbx" or m["root_id"] != owner["root_id"]
            or m["uid"] != os.getuid() or m["run_id"] != run.name or m["project"] != h.PREFIX + run.name
            or type(m["created"]) is not int or m["created"] < 0
            or not isinstance(m["assets"], dict) or set(m["assets"]) != asset_names(run.name)):
        raise h.Error("foreign or invalid prepared sbx inventory")
    for relative, digest in m["assets"].items():
        h.private(run / relative)
        if hashlib.sha256((run / relative).read_bytes()).hexdigest() != digest:
            raise h.Error("prepared sbx asset changed")
    spec = json.loads((run / "kit/spec.yaml").read_text())
    validate_spec(spec)
    if spec["name"] != m["project"]:
        raise h.Error("foreign kit identity")
    plan = json.loads((run / "operations.json").read_text())
    if (plan["run_id"] != run.name or plan["sandbox"] != m["project"]
            or plan["service"] != m["project"] or plan["status"] != "prepared"):
        raise h.Error("foreign preparation plan")
