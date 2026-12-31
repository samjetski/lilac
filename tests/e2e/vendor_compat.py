# SPDX-License-Identifier: GPL-3.0-or-later

"""Manual compatibility checks. Never auto-discover credentials or run all cases."""

import argparse
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


class Failure(Exception):
    """Only include fixed, operator-safe diagnostic text."""


def require(condition, message):
    if not condition:
        raise Failure(message)


def run_cli(binary, root, stage, *args):
    try:
        result = subprocess.run(
            [binary, "--dir", root, "--json", *args],
            stdin=subprocess.DEVNULL, capture_output=True, timeout=150,
        )
    except subprocess.TimeoutExpired:
        raise Failure(f"{stage}: timed out; not retried") from None
    except OSError:
        raise Failure(f"{stage}: cannot execute Lilac; check --lilac") from None
    require(result.returncode == 0, f"{stage}: CLI failed (exit {result.returncode})")
    try:
        return json.loads(result.stdout)
    except (ValueError, UnicodeError):
        raise Failure(f"{stage}: expected CLI JSON") from None


def expected_fields(provider, row):
    if provider == "foundry":
        require(row.get("provisioning_state") == "Succeeded" and row.get("model") and row.get("version"),
                "discovery: expected a provisioned deployment with model and version")
        return {"lilac_upstream_model": row["model"], "lilac_upstream_version": row["version"]}
    if provider == "omlx":
        require(row.get("context_window", 0) > 0, "discovery: server did not advertise a context window")
        return {"lilac_context_window": row["context_window"]}
    require(row.get("max_input_tokens", 0) > 0 and row.get("max_tokens", 0) > 0,
            "discovery: expected a model with input and output limits")
    return {"max_input_tokens": row["max_input_tokens"], "max_output_tokens": row["max_tokens"]}


def metadata(args, root):
    provider = args.provider
    discover = ["provider", "models", provider]
    refresh = ["gateway", "refresh-metadata", "--model", "compat", "--source", provider]
    params = {"model": f"{provider}/{args.model}"}
    if provider == "foundry":
        require(args.account and args.resource_group, "Foundry requires --account and --resource-group")
        shared = ["--resource-group", args.resource_group]
        if args.subscription:
            shared.extend(["--subscription", args.subscription])
        discover.extend(["--account", args.account, *shared])
        refresh.extend(shared)
        params.update(model=f"azure/{args.model}", api_base=f"https://{args.account}.openai.azure.com")
    elif provider == "omlx":
        require(os.environ.get("OMLX_LOCAL_API_BASE"), "set OMLX_LOCAL_API_BASE for this test")
        params.update(model=f"hosted_vllm/{args.model}", api_base="os.environ/OMLX_LOCAL_API_BASE")
    else:
        require(os.environ.get("ANTHROPIC_API_KEY"), "set ANTHROPIC_API_KEY for this test")

    rows = run_cli(args.lilac, root, "discovery", *discover)
    selected = [r for r in rows if r["id"] == args.model]
    require(len(selected) == 1, "discovery: expected one matching upstream ID")
    expected = expected_fields(provider, selected[0])
    # JSON-quoted scalar values are also valid YAML. Do not copy credentials.
    source = root / "litellm-config.yaml"
    source.write_text("model_list:\n  - model_name: compat\n    litellm_params:\n" +
                      "".join(f"      {k}: {json.dumps(v)}\n" for k, v in params.items()))
    for stage, action in (("preview", "add"), ("apply", "add"), ("repeat apply", "unchanged")):
        before, inode = source.read_bytes(), source.stat().st_ino
        flags = [] if stage == "preview" else ["--apply"]
        report = run_cli(args.lilac, root, stage, *refresh, *flags)
        require(report["upstream"] == args.model and report["alias"] == "compat" and
                report["source"] == provider and report["apply"] == bool(flags),
                f"{stage}: route or operation mismatch")
        fields = {f["field"]: f["upstream_value"] for f in report["fields"]}
        require(all(fields.get(k) == v for k, v in expected.items()) and
                all(f["action"] == action for f in report["fields"]), f"{stage}: metadata mismatch")
        if provider == "omlx":
            require(fields == expected, f"{stage}: unexpected fields inferred from total window")
        if stage == "apply":
            require(before != source.read_bytes(), "apply: native source did not change")
        else:
            require(before == source.read_bytes() and inode == source.stat().st_ino,
                    f"{stage}: unexpectedly rewrote native source")


def inference(args):
    require(args.allow_inference, "inference requires explicit --allow-inference")
    require((args.dir / "state.db").is_file(), "inference requires a prepared test root and binding")
    cmd = ["doctor", "--binding", args.binding, "--model", args.model, "--client", args.client]
    cmd.extend(["--ssh", args.ssh] if args.ssh else ["--local"])
    report = run_cli(args.lilac, args.dir, "native inference", *cmd, "--send-message")
    require(report["binding"] == args.binding and report["model"] == args.model and
            report["client"] == args.client and
            [c["status"] for c in report["checks"] if c["source"] == "native inference"] == ["PASS"],
            "native inference: expected reply was not verified on the selected binding")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("--lilac", type=Path, default=Path("bin/lilac"), help="candidate executable")
    sub = parser.add_subparsers(dest="case", required=True)
    meta = sub.add_parser("metadata", help="live upstream discovery and native metadata import")
    meta.add_argument("provider", choices=["anthropic", "foundry", "omlx"])
    meta.add_argument("--model", required=True, help="exact upstream model or deployment ID")
    meta.add_argument("--account")
    meta.add_argument("--resource-group")
    meta.add_argument("--subscription")
    turn = sub.add_parser("inference", help="one diagnostic using a prepared test binding", allow_abbrev=False)
    turn.add_argument("--dir", type=Path, required=True, help="dedicated Lilac test root")
    turn.add_argument("--binding", required=True)
    turn.add_argument("--model", required=True, help="public gateway alias")
    turn.add_argument("--client", required=True, choices=["claude", "opencode"])
    target = turn.add_mutually_exclusive_group(required=True)
    target.add_argument("--local", action="store_true")
    target.add_argument("--ssh", metavar="HOST")
    turn.add_argument("--allow-inference", action="store_true", help="authorize one potentially billable turn")
    args = parser.parse_args(argv)
    try:
        if args.case == "metadata":
            with tempfile.TemporaryDirectory(prefix="lilac-compat-") as tmp:
                metadata(args, Path(tmp).resolve())
        else:
            inference(args)
    except Failure as error:
        print(f"FAIL {args.case}: {error}", file=sys.stderr)
        return 1
    except (TypeError, KeyError, ValueError, AttributeError, OSError):
        print(f"FAIL {args.case}: invalid CLI report or inaccessible test files", file=sys.stderr)
        return 1
    print(f"PASS {args.case}: {args.provider if args.case == 'metadata' else args.client}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
