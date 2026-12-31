# SPDX-License-Identifier: GPL-3.0-or-later

"""Opt-in local and real-SSH application tests against a retained gateway fixture."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shlex
import socket
import subprocess
import sys
import time
import secrets
import urllib.error
import urllib.request
import traceback

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "infra"))
import credential_session
from application_agent import smoke
from application_fixture import compose_argv, docker_environment, validate_root
from application_recovery import crash_recovery


def check(condition, detail):
    if not condition:
        raise RuntimeError(detail)


def execute(command, env=None, data=None, failure=False, timeout=180):
    result = subprocess.run(command, env=env, input=data, capture_output=True, timeout=timeout)
    if not failure and result.returncode:
        # Only fixed application diagnostics are allowed into public output.
        allowed = ("target authentication preflight failed", "gateway catalogue unavailable",
                   "native credential store unavailable", "gateway key generation failed",
                   "client planning failed", "target observation failed")
        detail = next((s for s in allowed if s.encode() in result.stderr + result.stdout), "output suppressed")
        raise RuntimeError(Path(command[0]).name + " failed: " + detail)
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", required=True, type=Path)
    parser.add_argument("--lilac", required=True, type=Path)
    parser.add_argument("--docker-context", required=True)
    parser.add_argument("--claude-binary", type=Path, help="Optional pinned official CLI smoke on the local lane")
    args = parser.parse_args()
    check(sys.platform == "linux" and os.getuid() != 0, "requires unprivileged Linux")
    os.umask(0o077)
    root, _, values = validate_root(args.root)
    fixture = json.loads((root / "fixture.json").read_text())
    context_tokens = fixture.get("context_tokens", 8192)
    master = values["LITELLM_MASTER_KEY"]
    base = "http://127.0.0.1:" + str(fixture["port"])
    docker_env = docker_environment(args.docker_context)
    run_id = secrets.token_hex(4)
    scope = root / ("session-" + run_id)
    controller = root / ("controller-" + run_id)
    controller.mkdir(mode=0o700)
    (controller / ".env").write_text("LITELLM_MASTER_KEY=" + master + "\n")
    source = controller / "source"
    source.mkdir(mode=0o700)
    (source / "settings.json").write_text(json.dumps({"env": {"FIXTURE_OVERLAY": "preserved"}, "alwaysThinkingEnabled": False}))
    (source / "CLAUDE.md").write_text("Deterministic application fixture.\n")
    tokens = []
    session = None
    reports = []
    agent_result = {"claude_binary": "not_run"}

    def report(stage):
        reports.append(stage)
        print(json.dumps({"stage": stage, "status": "passed"}), flush=True)

    def api(path, token=master, body=None):
        request = urllib.request.Request(base + path, data=None if body is None else json.dumps(body).encode(),
                                         headers={"Authorization": "Bearer " + token, "Content-Type": "application/json"})
        try:
            with urllib.request.urlopen(request, timeout=30) as response:
                return response.status, json.load(response)
        except urllib.error.HTTPError as error:
            return error.code, None

    def keycount():
        value = execute(compose_argv(root, "exec", "-T", "db", "psql", "-U", "litellm", "-d", "litellm", "-tAc",
                         'SELECT count(*) FROM "LiteLLM_VerificationToken"'), docker_env).stdout
        return int(value.strip())

    def registry_snapshot():
        return {p.name: hashlib.sha256(p.read_bytes()).hexdigest()
                for p in controller.iterdir() if p.is_file()}

    try:
        session = credential_session.start(scope)
        env = credential_session.child_environment(session["env"])
        cli = [str(args.lilac.resolve()), "--dir", str(controller), "--json"]

        def call(arguments, failure=False):
            result = execute([*cli, *arguments], env, failure=failure)
            for token in [master, *tokens]:
                check(token.encode() not in result.stdout + result.stderr, "CLI leaked a credential")
            return result

        def target(code, ssh=None, data=None):
            command = ["/usr/bin/python3", "-c", code]
            if ssh:
                command = [*ssh, shlex.join(command)]
            return execute(command, env, data).stdout

        def lane(name, settings, target_base, flags, ssh=None):
            nonlocal agent_result
            parent = str(Path(settings).parent)
            target("from pathlib import Path; import json; p=Path(" + repr(settings) + "); "
                   "p.parent.mkdir(parents=True,exist_ok=True); p.write_text(json.dumps({'fixtureUnrelated': {'keep': True}}))", ssh)

            def snapshot():
                return target("from pathlib import Path; import json; "
                              "print(json.dumps({str(p):[p.read_bytes().hex(),p.stat().st_mtime_ns,p.stat().st_ino,p.stat().st_mode] "
                              "for p in Path(" + repr(parent) + ").rglob('*') if p.is_file()},sort_keys=True))", ssh)

            def settings_document():
                return json.loads(target("from pathlib import Path; print(Path(" + repr(settings) + ").read_text())", ssh))

            setup = ["client", "setup", "claude", *flags, "--settings", settings,
                     "--gateway-url", target_base, "--probe-url", base,
                     "--config-source", str(source), "--timeout", "5m"]
            files, state, count = snapshot(), registry_snapshot(), keycount()
            dry = json.loads(call([*setup, "--dry-run"]).stdout)["result"]
            check(dry["dry_run"] and dry["key_action"] == "create", "unexpected dry-run plan")
            check((snapshot(), registry_snapshot(), keycount()) == (files, state, count), "dry run changed files, registry, or keys")
            report(name + "_dry_run")
            first_output = call(setup).stdout
            first = json.loads(first_output)["result"]
            check(first["client_status"] == "succeeded" and first["key_action"] == "create", "first setup did not succeed")
            document = settings_document()
            token = document["env"]["ANTHROPIC_AUTH_TOKEN"]
            tokens.append(token)
            check(token.encode() not in first_output, "first setup exposed new token")
            check(keycount() == count + 1, "first setup key count mismatch")
            check(document["fixtureUnrelated"]["keep"] and document["env"]["FIXTURE_OVERLAY"] == "preserved", "overlay lost unrelated settings")
            check(document["model"] == "fixture" and document["env"]["CLAUDE_CODE_MAX_CONTEXT_TOKENS"] == str(context_tokens), "model/context mismatch")
            check(target("from pathlib import Path; print(Path(" + repr(str(Path(parent) / "CLAUDE.md")) + ").read_text(),end='')", ssh)
                  == (source / "CLAUDE.md").read_bytes(), "text source overlay mismatch")
            callback = execute([str(args.lilac.resolve()), "--dir", str(controller), "credential", "get",
                                "--binding", first["binding"], "--non-interactive"], env).stdout
            check(callback == token.encode(), "native callback mismatch")
            report(name + "_setup_native_callback")
            before = snapshot()
            second = json.loads(call(setup).stdout)["result"]
            check(second["key_action"] == "reuse" and not any(f["changed"] for f in second["files"]), "repeat setup not a no-op")
            check(snapshot() == before and keycount() == count + 1, "repeat setup wrote files or minted a key")
            report(name + "_repeat_noop")
            if name == "local":
                recovery = crash_recovery(cli=cli, env=env, setup=setup, controller=controller,
                    binding=first["binding"], token_a=token, snapshot=snapshot,
                    registry_snapshot=registry_snapshot, keycount=keycount, api=api, tokens=tokens, call=call)
                report("local_crash_recovery")
                print(json.dumps(recovery), flush=True)
            inspect_flags = ["--ssh-config", str(root / "ssh_config")] if ssh else []
            inspected = json.loads(call(["client", "inspect", "--id", first["binding"][:12], "--live", *inspect_flags]).stdout)
            check(inspected["recorded"]["status"] == "succeeded" and not inspected["recorded"]["last_success"].startswith("0001"), "missing successful metadata")
            check(inspected["observed"]["document"]["env"]["ANTHROPIC_AUTH_TOKEN"] == "<redacted>", "live inspection not redacted")
            selected = json.loads(call(["client", "inspect", "claude", *flags, "--settings", settings]).stdout)
            check(selected["recorded"]["id"] == first["binding"], "target inspection differs from ID")
            listing = json.loads(call(["client", "list"]).stdout)
            check(any(row["id"] == first["binding"] for row in listing), "binding absent from list")
            report(name + "_inspect_list_live_redaction")

            def messages():
                script = Path(__file__).with_name("application_messages.py").read_bytes()
                command = ["/usr/bin/python3", "-", "--settings", settings, "--context-tokens", str(context_tokens)]
                if ssh:
                    command = [*ssh, shlex.join(command)]
                result = execute(command, env, script, failure=True)
                if result.returncode:
                    try:
                        detail = json.loads(result.stderr)["error"]
                    except (ValueError, KeyError):
                        detail = "probe output suppressed"
                    if not detail.startswith("Anthropic Messages "):
                        detail = "probe output suppressed"
                    raise RuntimeError(detail)
                check(json.loads(result.stdout)["anthropic_messages"] == "passed", "Messages probe failed")

            messages()
            report(name + "_generated_settings_messages")
            if args.claude_binary and name == "local":
                def stream_count():
                    result = execute(compose_argv(root, "exec", "-T", "upstream", "python3", "-c",
                                      "import urllib.request; print(urllib.request.urlopen('http://127.0.0.1:8080/fixture/stats').read().decode())"), docker_env)
                    return json.loads(result.stdout).get("/v1/responses:stream", 0)
                before_streams = stream_count()
                agent_result = smoke(args.claude_binary.resolve(), Path(settings), controller)
                check(stream_count() > before_streams, "Claude did not exercise streaming Responses upstream")
                agent_result["upstream_protocol"] = "/v1/responses (SSE)"
                report("local_claude_binary")
                print(json.dumps(agent_result), flush=True)
            rotation_output = call([*setup, "--create-key"]).stdout
            rotated = json.loads(rotation_output)["result"]
            new = settings_document()["env"]["ANTHROPIC_AUTH_TOKEN"]
            tokens.append(new)
            check(new.encode() not in rotation_output, "rotation exposed new token")
            check(new != token and rotated["key_action"] == "rotate", "rotation did not replace key")
            check(any(e["action"] == "delete_previous_key" and e["status"] == "completed" for e in rotated["effects"]), "managed previous key not deleted")
            check(api("/v1/models", token)[0] in (401, 403) and api("/v1/models", new)[0] == 200, "rotation authentication mismatch")
            check(keycount() == count + 1, "rotation leaked a key")
            callback = execute([str(args.lilac.resolve()), "--dir", str(controller), "credential", "get",
                                "--binding", first["binding"], "--non-interactive"], env).stdout
            check(callback == new.encode(), "rotated native callback mismatch")
            messages()
            report(name + "_rotation_messages")

            failed_settings = str(Path(parent) / "failed/settings.json")
            failed = list(setup)
            failed[failed.index("--settings") + 1] = failed_settings
            failed[failed.index("--gateway-url") + 1] = "http://127.0.0.1:1"
            before = snapshot()
            result = call(failed, failure=True)
            check(result.returncode != 0 and b"target authentication preflight failed" in result.stdout + result.stderr, "expected preflight failure missing")
            check(snapshot() == before and keycount() == count + 1, "failed preflight wrote target or leaked a key")
            report(name + "_failed_preflight_cleanup")

        lane("local", str(scope / "home/.claude/settings.json"), base, ["--local"])
        keys = root / "keys"
        keys.mkdir(mode=0o700)
        for name in ("host", "user"):
            execute(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "application-fixture", "-f", str(keys / name)])
        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            port = listener.getsockname()[1]
        path = root / "docker-compose.yml"
        addition = ("  target:\n    image: " + json.dumps(fixture["image"])
                    + '\n    volumes: ["./keys:/fixture:ro"]\n    ports: ["127.0.0.1:' + str(port) + ':22"]\n')
        path.write_text(path.read_text().replace("services:\n", "services:\n" + addition, 1))
        execute(compose_argv(root, "up", "-d", "target"), docker_env)
        pub = (keys / "host.pub").read_text().split()
        (root / "known_hosts").write_text("application-target " + " ".join(pub[:2]) + "\n")
        (root / "ssh_config").write_text(
            "Host application-target\n  HostName 127.0.0.1\n  Port " + str(port)
            + "\n  User fixture\n  IdentityFile " + str(keys / "user")
            + "\n  UserKnownHostsFile " + str(root / "known_hosts")
            + "\n  HostKeyAlias application-target\n  StrictHostKeyChecking yes\n  IdentitiesOnly yes\n  BatchMode yes\n")
        ssh = ["ssh", "-F", str(root / "ssh_config"), "application-target"]
        for attempt in range(60):
            if execute([*ssh, "true"], env, failure=True).returncode == 0:
                break
            time.sleep(1)
        else:
            raise RuntimeError("SSH fixture not ready")
        lane("ssh", "/home/fixture/application/settings.json", "http://litellm:4000",
             ["--ssh", "application-target", "--ssh-config", str(root / "ssh_config"), "--target-python", "/usr/bin/python3"], ssh)
        report("all_client_assertions")
        print(json.dumps(agent_result), flush=True)
    finally:
        cleanup_ok = True
        for token in tokens:
            # Already-rotated keys need not be deleted twice.
            try:
                status = api("/v1/models", token)[0]
                if status == 200:
                    cleanup_ok = api("/key/delete", body={"keys": [token]})[0] == 200 and cleanup_ok
                elif status not in (401, 403):
                    cleanup_ok = False
            except Exception:
                cleanup_ok = False
        if session:
            credential_session.stop(scope)
        check(cleanup_ok, "gateway key cleanup failed")
        check(keycount() == 0, "gateway keys remain after cleanup")
        (root / "client-results.json").write_text(json.dumps({"passed": reports, "agent": agent_result}, indent=2))
        report("client_keys_native_session_cleanup")


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        print(json.dumps({"status": "failed", "error": str(error) if isinstance(error, RuntimeError)
                          else type(error).__name__, "frames": [
                              {"file": Path(frame.filename).name, "line": frame.lineno}
                              for frame in traceback.extract_tb(error.__traceback__)]}), file=sys.stderr)
        sys.exit(1)
