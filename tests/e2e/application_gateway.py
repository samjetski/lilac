# SPDX-License-Identifier: GPL-3.0-or-later

"""Opt-in real gateway lifecycle fixture on an explicitly authorized Docker host."""
import argparse
import json
import os
from pathlib import Path
import socket
import shutil
import subprocess
import sys
import tempfile
from application_fixture import cleanup, compose_argv, create_marker, docker_environment


NATIVE = """model_list:
  - model_name: fixture
    litellm_params:
      model: openai/fixture
      api_base: http://upstream:8080/v1
      api_key: fixture-upstream-key
    model_info:
      mode: chat
      max_input_tokens: 8192
      max_output_tokens: 1024
general_settings:
  master_key: os.environ/LITELLM_MASTER_KEY
x-application-fixture:
  preserve: true
"""


def run(command, env, timeout=1250):
    result = subprocess.run(command, env=env, capture_output=True, timeout=timeout)
    if result.returncode:
        # Compose output and CLI diagnostics can contain deployment values.
        raise RuntimeError("command failed: " + command[0].split("/")[-1]
                           + " (exit " + str(result.returncode) + "; output suppressed)")
    return result.stdout


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--lilac", type=Path)
    parser.add_argument("--docker-context", required=True)
    parser.add_argument("--upstream-image")
    parser.add_argument("--build-upstream", action="store_true", help="Build the pinned Ubuntu Python/SSH fixture")
    parser.add_argument("--context-tokens", type=int, default=8192, help="Native fixture context limit; use 131072 for Claude binary smoke")
    parser.add_argument("--cleanup-root", type=Path, help="Remove one retained fixture and its exact Compose resources")
    parser.add_argument("--keep", action="store_true", help="Keep the isolated fixture for client tests")
    args = parser.parse_args()
    if sys.platform not in ("darwin", "linux"):
        raise RuntimeError("this fixture requires macOS or Linux")
    os.umask(0o077)
    env = docker_environment(args.docker_context)
    if args.cleanup_root:
        cleanup(args.cleanup_root, args.docker_context)
        print(json.dumps({"fixture_cleanup": "passed"}))
        return
    if not args.lilac or not (args.upstream_image or args.build_upstream):
        parser.error("--lilac and --upstream-image or --build-upstream are required")
    if args.context_tokens <= 0:
        parser.error("--context-tokens must be positive")
    root = Path(tempfile.mkdtemp(prefix=".application-e2e-", dir=Path.home().resolve()))
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        port = listener.getsockname()[1]
    native = root / "input.yaml"
    native_text = NATIVE.replace("max_input_tokens: 8192", "max_input_tokens: " + str(args.context_tokens))
    native.write_text(native_text)
    cli = [str(args.lilac.resolve()), "--dir", str(root), "--json"]
    initialized = False
    completed = False
    try:
        run([*cli, "init", "--litellm-config", str(native), "--port", str(port)], env)
        create_marker(root)
        initialized = True
        if args.build_upstream:
            infra = Path(__file__).resolve().parents[1] / "infra"
            build = root / "build"
            build.mkdir(mode=0o700)
            for source in (infra / "ssh/Dockerfile", infra / "ssh/start.py", infra / "secret_service.py"):
                shutil.copyfile(source, build / source.name)
            args.upstream_image = "application-e2e-" + root.name.removeprefix(".application-e2e-")
            run(["docker", "build", "-t", args.upstream_image, str(build)], env, timeout=600)
        (root / "fixture.json").write_text(json.dumps({"port": port, "image": args.upstream_image,
                                                      "context_tokens": args.context_tokens}))
        mock = Path(__file__).with_name("application_upstream.py")
        (root / "mock_openai.py").write_bytes(mock.read_bytes())
        path = root / "docker-compose.yml"
        addition = ("  upstream:\n    image: " + json.dumps(args.upstream_image)
                    + '\n    command: ["python3", "/fixture/mock_openai.py"]\n'
                    + '    volumes: ["./mock_openai.py:/fixture/mock_openai.py:ro"]\n')
        path.write_text(path.read_text().replace("services:\n", "services:\n" + addition, 1))
        before = {name: (root / name).read_bytes() for name in
                  ("litellm-config.yaml", "docker-compose.yml", ".env")}
        run([*cli, "init", "--port", str(port)], env)
        assert all((root / name).read_bytes() == value for name, value in before.items())
        print(json.dumps({"stage": "init_preserves_native_customization", "status": "passed"}), flush=True)
        run([*cli, "gateway", "start", "--timeout", "20m"], env)
        print(json.dumps({"stage": "gateway_start", "status": "passed"}), flush=True)
        db = run(compose_argv(root, "ps", "-q", "db"), env).strip()
        assert db
        pending = root / "native.pending"
        pending.write_text(native_text + "# atomic replacement fixture\n")
        pending.replace(root / "litellm-config.yaml")
        run([*cli, "gateway", "reload", "--timeout", "20m"], env)
        assert run(compose_argv(root, "ps", "-q", "db"), env).strip() == db
        assert (root / "runtime/config/litellm-config.yaml").read_bytes() == (root / "litellm-config.yaml").read_bytes()
        old = run(compose_argv(root, "ps", "-q", "litellm"), env).strip()
        with (root / ".env").open("a") as output:
            output.write("APPLICATION_FIXTURE_METADATA=changed\n")
        run([*cli, "gateway", "apply", "--timeout", "20m"], env)
        assert run(compose_argv(root, "ps", "-q", "db"), env).strip() == db
        assert run(compose_argv(root, "ps", "-q", "litellm"), env).strip() != old
        run([*cli, "gateway", "status"], env)
        print(json.dumps({"stage": "gateway_reload_apply", "status": "passed"}), flush=True)
        completed = True
        if args.keep:
            # This is private invocation output, not a public results artifact.
            print(json.dumps({"fixture_root": str(root), "port": port}), flush=True)
    finally:
        if initialized and not (args.keep and completed):
            cleanup(root, args.docker_context)
            print(json.dumps({"stage": "fixture_containers_volumes_cleanup", "status": "passed"}), flush=True)
        if not initialized and not (args.keep and completed):
            shutil.rmtree(root)


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        print(json.dumps({"status": "failed", "error": str(error) if isinstance(error, RuntimeError)
                          else type(error).__name__}), file=sys.stderr)
        sys.exit(1)
