#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later

"""Portable repository checks using Python 3.10+ and the standard library."""

import argparse
from pathlib import Path
import shlex
import subprocess
import sys


ROOT = Path(__file__).resolve().parents[1]
EXCLUDED = {".git", "vendor", "bin"}
CHECKS = ("check-format", "lint", "test-unit", "test-integration", "test-race", "build")


def run(*args: str, capture: bool = False) -> subprocess.CompletedProcess:
    print("+ " + shlex.join(args), flush=True)
    return subprocess.run(
        args, cwd=ROOT, check=True, text=True,
        stdout=subprocess.PIPE if capture else None,
    )


def go_files(directory: Path = ROOT) -> list[Path]:
    """Discover sources without entering generated/dependency or symlink trees."""
    files = []
    for entry in sorted(directory.iterdir()):
        if entry.name in EXCLUDED or entry.is_symlink():
            continue
        if entry.is_dir():
            files.extend(go_files(entry))
        elif entry.suffix == ".go" and entry.is_file():
            files.append(entry.relative_to(ROOT))
    return files


def execute(operation: str) -> None:
    if operation == "check":
        for check in CHECKS:
            execute(check)
    elif operation in {"fmt", "check-format"}:
        files = go_files()
        unformatted = []
        # Bound argv size for larger repositories; paths are never shell-expanded.
        for start in range(0, len(files), 100):
            result = run(
                "gofmt", "-w" if operation == "fmt" else "-l",
                *(str(path) for path in files[start:start + 100]),
                capture=operation == "check-format",
            )
            if result.stdout:
                unformatted.append(result.stdout)
        if unformatted:
            print("Unformatted Go files:\n" + "".join(unformatted), file=sys.stderr)
            print("Run just fmt (or python3 scripts/check.py fmt).", file=sys.stderr)
            raise SystemExit(1)
    elif operation == "lint":
        run("go", "vet", "./...")
        run("go", "vet", "-tags=integration", "./tests/integration")
        run("go", "vet", "-tags=e2e", "./tests/e2e/credential-fixture", "./tests/e2e/keychain-fixture")
    elif operation == "test-unit":
        run("go", "test", "./...")
        run("go", "test", "-tags=e2e", "./tests/e2e/credential-fixture", "./tests/e2e/keychain-fixture")
    elif operation == "test-integration":
        run("go", "test", "-tags=integration", "./tests/integration")
        run(sys.executable, "-B", "-m", "unittest", "discover", "-s", "tests/infra", "-p", "test_*.py")
    elif operation == "test-race":
        run("go", "test", "-race", "./...")
        run("go", "test", "-race", "-tags=integration", "./tests/integration")
        run("go", "test", "-race", "-tags=e2e", "./tests/e2e/credential-fixture", "./tests/e2e/keychain-fixture")
    elif operation == "build":
        (ROOT / "bin").mkdir(exist_ok=True)
        run("go", "build", "-o", "bin/lilac", "./cmd/lilac")
        run("go", "build", "-o", "bin/credential-probe", "./cmd/credential-probe")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("operation", choices=("fmt", *CHECKS, "check"))
    args = parser.parse_args()
    if sys.version_info < (3, 10):
        parser.error("Python 3.10 or newer is required")
    try:
        execute(args.operation)
    except FileNotFoundError as error:
        print(f"Required tool or path not found: {error.filename}", file=sys.stderr)
        return 1
    except subprocess.CalledProcessError as error:
        return error.returncode if error.returncode > 0 else 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
