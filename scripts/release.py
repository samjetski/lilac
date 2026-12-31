#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later

"""Plan or create an immutable local Lilac release tag. Never pushes or merges."""

import argparse
import re
import subprocess
import sys


TAG = re.compile(r"v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-rc\.([1-9][0-9]*))?")


def git(*args):
    return subprocess.check_output(["git", *args], text=True).strip()


def release(args):
    tags = {}
    for name in git("tag", "--list", "v*").splitlines():
        match = TAG.fullmatch(name)
        if match:
            version = tuple(map(int, match.groups()[:3]))
            tags[name] = (version, int(match[4]) if match[4] else 0)
    latest = max((version for version, rc in tags.values() if rc == 0), default=(0, 0, 0))
    if args.action == "candidate":
        index = ("major", "minor", "patch").index(args.bump)
        parts = list(latest)
        parts[index] += 1
        for lower in range(index + 1, 3):
            parts[lower] = 0
        version = tuple(parts)
        rc = 1 + max((n for v, n in tags.values() if v == version), default=0)
        name = "v" + ".".join(map(str, version)) + f"-rc.{rc}"
        target = git("rev-parse", "--verify", "HEAD^{commit}")
    else:
        if args.rc not in tags:
            raise ValueError("expected an existing candidate tag")
        version, rc = tags[args.rc]
        if not rc or version <= latest or rc != max(n for v, n in tags.values() if v == version):
            raise ValueError("promote the latest candidate for an unreleased version above the last release")
        name = args.rc.split("-rc.")[0]
        target = git("rev-parse", "--verify", f"refs/tags/{args.rc}^{{commit}}")

    if args.create:
        # Untracked private files are never included in a Git tag. Refuse to
        # tag over tracked edits that the operator may have just qualified.
        if git("status", "--porcelain", "--untracked-files=no"):
            raise ValueError("tracked changes present; qualify the committed source first")
        subprocess.run(["git", "merge-base", "--is-ancestor", target, "refs/remotes/origin/main"], check=True)
        git("tag", "-a", name, target, "-m", f"Lilac {name}")
    print(f"{'Created local tag' if args.create else 'Would tag'} {name} at {target}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    candidate = commands.add_parser("candidate", help="bump from the last stable version; increment its RC number")
    candidate.add_argument("bump", choices=("major", "minor", "patch"))
    promote = commands.add_parser("promote", help="tag the exact candidate commit as stable")
    promote.add_argument("rc")
    for command in (candidate, promote):
        command.add_argument("--create", action="store_true", help="create the local annotated tag (default: preview)")
    try:
        release(parser.parse_args())
    except (ValueError, subprocess.CalledProcessError, OSError) as error:
        print(f"release: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
