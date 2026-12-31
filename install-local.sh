#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later

main() (
    set -euo pipefail
    code_signing=true
    bin_dir="${HOME:?HOME must be set}/.local/bin"
    usage() {
        cat <<'EOF'
Usage: ./install-local.sh [--bin-dir DIR] [--no-code-signing]

Run from the lilac repository root. Builds the current working copy,
including uncommitted changes, and installs to ~/.local/bin by default.
Requires Go; macOS also requires Xcode Command Line Tools.

  --bin-dir DIR  Override the installation directory
  --no-code-signing  Skip macOS local signing identity setup and signing
  -h, --help     Show this help
EOF
    }
    fail() { printf 'lilac local install: %s\n' "$*" >&2; exit 1; }
    while (($#)); do
        case "$1" in
            --bin-dir)
                [[ $# -ge 2 && -n "$2" && "$2" != -* ]] || fail "--bin-dir requires a value"
                bin_dir=$2
                shift 2
                ;;
            --no-code-signing) code_signing=false; shift ;;
            -h|--help) usage; exit 0 ;;
            *) usage >&2; fail "unknown argument: $1" ;;
        esac
    done
    [[ -f go.mod && -f cmd/lilac/main.go ]] || fail "run from the lilac repository root"
    command -v go >/dev/null 2>&1 || fail "install Go first (see go.mod for the required version)"
    case "$(uname -s)" in
        Darwin)
            xcrun --find clang >/dev/null 2>&1 ||
                fail "install Xcode Command Line Tools with: xcode-select --install"
            export CGO_ENABLED=1
            ;;
        Linux) code_signing=false ;;
        *) fail "supported hosts are macOS and Linux" ;;
    esac
    source ./install.sh
    stamp=$(lilac_source_version "")
    mkdir -p -- "$bin_dir"
    bin_dir=$(cd "$bin_dir" && pwd -P)
    [[ ! -d "$bin_dir/lilac" ]] || fail "$bin_dir/lilac is a directory"
    staged=$(mktemp "$bin_dir/.lilac-install.XXXXXXXX")
    trap 'rm -f -- "$staged"' EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    # Always build for this host, independently of an enclosing Go workspace.
    unset GOOS GOARCH
    export GOWORK=off
    printf 'Building lilac from %s...\n' "$PWD"
    go build -trimpath -ldflags "-X main.version=$stamp" -o "$staged" ./cmd/lilac </dev/null
    chmod 755 "$staged"
    if "$code_signing"; then
        sign_local_build "$staged"
    fi
    mv -f -- "$staged" "$bin_dir/lilac"
    printf 'Installed %s\n' "$bin_dir/lilac"
    case ":${PATH:-}:" in
        *":$bin_dir:"*) ;;
        *) printf 'Add this directory to PATH in your shell profile:\n  export PATH=%q:"$PATH"\n' "$bin_dir" ;;
    esac
)

main "$@"
