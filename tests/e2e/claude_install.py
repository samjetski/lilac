# SPDX-License-Identifier: GPL-3.0-or-later

"""Opt-in official client installation in a disposable local/SSH HOME."""
import argparse
import json
from pathlib import Path
import shlex
import subprocess


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--client", choices=("claude", "opencode"), default="claude")
    parser.add_argument("--ssh", help="Existing verified SSH alias; omit for local")
    parser.add_argument("--ssh-config")
    parser.add_argument("--python", default="python3", help="Target Python 3.10+ executable")
    args = parser.parse_args()
    launcher = "/.opencode/bin/opencode" if args.client == "opencode" else "/.local/bin/claude"
    if args.ssh_config and not args.ssh:
        parser.error("--ssh-config requires --ssh")
    helper = (Path(__file__).resolve().parents[2] / "internal/targetio/helper.py").read_text()

    def execute(code, request=None, home=None):
        argv = [args.python, "-I", "-c", code]
        if home:
            argv = ["env", "HOME=" + home, "PATH=/usr/bin:/bin",
                    "CLAUDE_CONFIG_DIR=" + home + "/.claude",
                    "XDG_CONFIG_HOME=" + home + "/.config",
                    "XDG_CACHE_HOME=" + home + "/.cache",
                    "XDG_DATA_HOME=" + home + "/.local/share", *argv]
        if args.ssh:
            ssh = ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10",
                   "-o", "StrictHostKeyChecking=yes"]
            if args.ssh_config:
                ssh += ["-F", str(Path(args.ssh_config).resolve())]
            argv = [*ssh, "--", args.ssh, shlex.join(argv)]
        result = subprocess.run(argv, input=json.dumps(request) if request else "",
                                text=True, capture_output=True, timeout=620)
        if result.returncode:
            # Helper reports contain bounded codes; raw transport stderr is withheld.
            try:
                code = json.loads(result.stdout).get("code", "unknown")
            except ValueError:
                code = "transport_failure"
            raise RuntimeError("isolated installation check failed: " + code)
        return result.stdout.strip()

    root = execute("import os,tempfile; print(tempfile.mkdtemp("
                   "prefix='.lilac-install-e2e-',dir=os.path.realpath(os.path.expanduser('~'))))")
    try:
        records = []
        for dry, expected in [(True, "planned"), (False, "installed"), (False, "present")]:
            report = json.loads(execute(helper, {
                "version": 1, "op": "install_" + args.client, "dry_run": dry,
                "timeout_seconds": 600}, root))
            installation = report["installation"]
            if installation["path"] != root + launcher or installation["status"] != expected:
                raise RuntimeError("unexpected installation; use a target without a system-wide client")
            if dry:
                execute("import os; assert not os.listdir(os.environ['HOME'])", home=root)
            records.append(expected)
        if args.client == "opencode":
            preview = json.loads(execute(helper, {"version": 1, "op": "install_opencode",
                                       "dry_run": True, "timeout_seconds": 20}, root))["installation"]
            assert preview["version_source"] == "installer_receipt"
            assert preview["version"] == installation["version"]
        version = execute("import os,subprocess; print(subprocess.check_output("
                          "[os.environ['HOME']+" + repr(launcher) + ",'--version'],text=True).strip())",
                          home=root)
        print(json.dumps({"installation": records, "version": version,
                          "target": "ssh" if args.ssh else "local"}))
    finally:
        execute("import os,shutil; p=" + repr(root) + "; "
                "assert os.path.dirname(p)==os.path.realpath(os.path.expanduser('~')); "
                "assert os.path.basename(p).startswith('.lilac-install-e2e-'); "
                "assert os.path.realpath(p)==p; shutil.rmtree(p)")


if __name__ == "__main__":
    main()
