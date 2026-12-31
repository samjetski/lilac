# SPDX-License-Identifier: GPL-3.0-or-later

"""Retained-fixture dry-run, idempotent apply, stop/start and restart persistence checks."""
import argparse
import json
import os
from pathlib import Path
import urllib.request

from application_gateway import run
from application_fixture import compose_argv, docker_environment, validate_root


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", required=True, type=Path)
    parser.add_argument("--lilac", required=True, type=Path)
    parser.add_argument("--docker-context", required=True)
    args = parser.parse_args()
    root, _, values = validate_root(args.root)
    env = docker_environment(args.docker_context)
    base = "http://127.0.0.1:" + values["LITELLM_PORT"]
    master = values["LITELLM_MASTER_KEY"]
    cli = [str(args.lilac.resolve()), "--dir", str(root), "--json", "gateway"]

    def api(path, token=master, body=None):
        request = urllib.request.Request(base + path, data=None if body is None else json.dumps(body).encode(),
                                         headers={"Authorization": "Bearer " + token, "Content-Type": "application/json"})
        with urllib.request.urlopen(request, timeout=30) as response:
            return json.load(response)

    def ids():
        return run(compose_argv(root, "ps", "-q"), env).splitlines()

    def files():
        return {str(p.relative_to(root)): (p.read_bytes(), p.stat().st_mtime_ns, p.stat().st_ino)
                for p in (root / ".env", root / "docker-compose.yml", root / "litellm-config.yaml",
                          root / "runtime/config/litellm-config.yaml")}

    before_ids, before_files = ids(), files()
    for action in ("start", "apply", "reload", "stop", "restart"):
        result = json.loads(run([*cli, action, "--dry-run"], env))
        assert result["dry_run"]
        assert ids() == before_ids and files() == before_files
    print(json.dumps({"stage": "gateway_all_dry_runs", "status": "passed"}), flush=True)
    run([*cli, "apply", "--timeout", "20m"], env)
    assert ids() == before_ids and files() == before_files
    print(json.dumps({"stage": "gateway_noop_apply", "status": "passed"}), flush=True)
    token = api("/key/generate", body={"key_alias": "application-lifecycle-fixture"})["key"]
    try:
        run([*cli, "stop"], env)
        assert not ids()
        assert not json.loads(run([*cli, "status"], env))["ready"]
        volume = values["COMPOSE_PROJECT_NAME"] + "_postgres_data"
        run(["docker", "volume", "inspect", "--format", "{{.Name}}", volume], env)
        run([*cli, "start", "--timeout", "20m"], env)
        assert api("/v1/models", token)["data"]
        assert ids() != before_ids
        print(json.dumps({"stage": "gateway_stop_start_retains_database_key", "status": "passed"}), flush=True)
        before_ids = ids()
        run([*cli, "restart", "--timeout", "20m"], env)
        assert ids() != before_ids and api("/v1/models", token)["data"]
        assert json.loads(run([*cli, "status"], env))["ready"]
        assert files() == before_files
        print(json.dumps({"stage": "gateway_restart_retains_database_key", "status": "passed"}), flush=True)
    finally:
        api("/key/delete", body={"keys": [token]})
        print(json.dumps({"stage": "lifecycle_key_cleanup", "status": "passed"}), flush=True)


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        print(json.dumps({"status": "failed", "error": str(error) if isinstance(error, RuntimeError)
                          else type(error).__name__}))
        raise SystemExit(1)
