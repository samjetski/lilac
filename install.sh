#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later

# Shared by the piped and working-copy installers; also handles older revisions.
# Only stamp a release from a real tag on the checked-out commit, never from a
# branch name or an arbitrary --version value.
lilac_source_version() (
    set -eu
    local preferred=${1#refs/tags/} number='(0|[1-9][0-9]*)' pattern
    local revision tags tag best= changes
    pattern="^v${number}\\.${number}\\.${number}(-rc\\.[1-9][0-9]*)?$"
    if ! revision=$(git rev-parse --short=12 HEAD 2>/dev/null); then
        printf 'dev\n'
        return
    fi
    changes=$(git status --porcelain --untracked-files=normal)
    if [[ -n $changes ]]; then
        printf 'dev-%s-dirty\n' "$revision"
        return
    fi
    tags=$(git -c versionsort.suffix=-rc. tag --points-at HEAD --sort=-version:refname)
    while IFS= read -r tag; do
        [[ $tag =~ $pattern ]] || continue
        if [[ $tag == "$preferred" ]]; then best=$tag; break; fi
        if [[ -z $best ]]; then best=$tag; fi
    done <<< "$tags"
    printf '%s\n' "${best:-dev-$revision}"
)

# Shared with install-local.sh. Keep this in the pipeable installer so it can
# also sign builds from older revisions which have no signing helper.
sign_local_build() (
    set -euo pipefail
    set +x +a
    umask 077
    local staged=$1 keychain name='lilac Local Signing' identifier=com.samjetski.lilac
    local cache="$HOME/Library/Caches/com.samjetski.lilac" lock count hash requirement private_key
    mkdir -p -- "$cache"
    lock="$cache/signing.lock"
    mkdir -- "$lock" || fail "another installer may be signing; if none is running, remove $lock and retry"
    trap 'rm -f -- "$lock/cert.pem" "$lock/openssl.cnf"; rmdir -- "$lock"' EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    keychain=$(/usr/bin/security default-keychain -d user) || fail "cannot determine your default user keychain; run in your desktop session or use --no-code-signing"
    # security prints an indented, quoted pathname.
    keychain=${keychain#*\"}
    keychain=${keychain%\"}
    [[ -f "$keychain" ]] || fail "no default user keychain available; run in your desktop session or use --no-code-signing"

    /usr/bin/security find-certificate -a -p -c "$name" "$keychain" > "$lock/cert.pem"
    count=$(awk '/^-----BEGIN CERTIFICATE-----$/ {n++} END {print n+0}' "$lock/cert.pem")
    if [[ $count = 0 ]]; then
        printf 'Creating "%s" in your default user keychain...\n' "$name"
        cat > "$lock/openssl.cnf" <<'EOF'
[req]
distinguished_name=dn
x509_extensions=signing
[dn]
[signing]
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature
extendedKeyUsage=critical,codeSigning
EOF
        # Keep the private key in the shell and anonymous pipes, never a file.
        # The PKCS#12 password is just framing for the private import pipe.
        private_key=$(/usr/bin/openssl genrsa 3072)
        printf '%s\n' "$private_key" | /usr/bin/openssl req -new -x509 -sha256 \
            -key /dev/stdin -days 3650 -subj "/CN=$name" \
            -config "$lock/openssl.cnf" -out "$lock/cert.pem"
        printf '%s\n' "$private_key" | /usr/bin/openssl pkcs12 -export \
            -inkey /dev/stdin -in "$lock/cert.pem" -name "$name" -passout pass:pipe |
            /usr/bin/security import /dev/stdin -f pkcs12 -k "$keychain" -P pipe -x -T ''
        unset private_key
    elif [[ $count != 1 ]]; then
        fail "multiple certificates match \"$name\"; resolve the ambiguity in Keychain Access"
    fi
    # find-certificate also matches substrings. Require the exact common name,
    # allowing other subject fields in a certificate made with Keychain Access.
    /usr/bin/openssl x509 -in "$lock/cert.pem" -noout -subject -nameopt sep_multiline,sname |
        grep -Fx "    CN=$name" >/dev/null ||
        fail "matching certificate has an unexpected subject; check Keychain Access"
    /usr/bin/openssl x509 -in "$lock/cert.pem" -noout -checkend 0 >/dev/null ||
        fail "local signing certificate has expired; check Keychain Access"
    hash=$(/usr/bin/openssl x509 -in "$lock/cert.pem" -noout -sha1 -fingerprint | cut -d= -f2 | tr -d :)
    [[ $hash =~ ^[A-Fa-f0-9]{40}$ ]] || fail "cannot identify local signing certificate"
    requirement="identifier \"$identifier\" and certificate leaf = H\"$hash\""
    printf 'Signing with "%s" (macOS may prompt for key access)...\n' "$name"
    /usr/bin/codesign --force --keychain "$keychain" --sign "$hash" --identifier "$identifier" \
        "-r=designated => $requirement" "$staged" </dev/null ||
        fail "signing failed; check key availability and approval in your desktop session"
    /usr/bin/codesign --verify --strict "-R=$requirement" "$staged"
)

# Keep execution inside a function so piped input is read before commands run.
install_from_git() (
    set -euo pipefail

    remote=https://github.com/samjetski/lilac.git
    version=
    code_signing=true
    bin_dir="${HOME:?HOME must be set}/.local/bin"
    usage() {
        cat <<'EOF'
Usage: bash install.sh [--remote URL] [--version REF] [--bin-dir DIR] [--no-code-signing]

Build and install lilac from source. Requires Git and Go (see go.mod).
On macOS, native Keychain support also requires Xcode Command Line Tools.

  --remote URL   Git remote (default: https://github.com/samjetski/lilac.git)
  --version REF  Tag, branch or commit (default: remote's default branch)
  --bin-dir DIR  Installation directory (default: ~/.local/bin)
  --no-code-signing  Skip macOS local signing identity setup and signing
  -h, --help     Show this help
EOF
    }
    fail() { printf 'lilac install: %s\n' "$*" >&2; exit 1; }
    while (($#)); do
        case "$1" in
            --remote|--version|--bin-dir)
                [[ $# -ge 2 && -n "$2" && "$2" != -* ]] || fail "$1 requires a value"
                case "$1" in
                    --remote) remote=$2 ;;
                    --version) version=$2 ;;
                    --bin-dir) bin_dir=$2 ;;
                esac
                shift 2
                ;;
            --no-code-signing) code_signing=false; shift ;;
            -h|--help) usage; exit 0 ;;
            *) usage >&2; fail "unknown argument: $1" ;;
        esac
    done

    for command in git go; do
        command -v "$command" >/dev/null 2>&1 || fail "install $command first"
    done
    case "$(uname -s)" in
        Darwin)
            xcrun --find clang >/dev/null 2>&1 ||
                fail "install Xcode Command Line Tools with: xcode-select --install"
            export CGO_ENABLED=1
            ;;
        Linux) code_signing=false ;;
        *) fail "supported hosts are macOS and Linux" ;;
    esac

    work=$(mktemp -d "${TMPDIR:-/tmp}/lilac-install.XXXXXXXX")
    staged=
    cleanup() {
        [[ -z "$staged" ]] || rm -f -- "$staged"
        rm -rf -- "$work"
    }
    trap cleanup EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    # Never consume the script's pipe or prompt for Git credentials.
    export GIT_TERMINAL_PROMPT=0
    git init --quiet "$work/source" </dev/null
    git -C "$work/source" remote add origin "$remote" </dev/null
    printf 'Fetching lilac (%s)...\n' "${version:-remote HEAD}"
    git -C "$work/source" fetch --quiet --depth 1 --tags origin "${version:-HEAD}" </dev/null
    git -C "$work/source" checkout --quiet --detach FETCH_HEAD </dev/null
    (
        cd "$work/source"
        # Ignore a caller's workspace and cross-compilation settings.
        unset GOWORK GOOS GOARCH
        export GOWORK=off
        stamp=$(lilac_source_version "$version")
        go build -trimpath -ldflags "-X main.version=$stamp" -o "$work/lilac" ./cmd/lilac </dev/null
    )
    mkdir -p -- "$bin_dir"
    bin_dir=$(cd "$bin_dir" && pwd -P)
    [[ ! -d "$bin_dir/lilac" ]] || fail "$bin_dir/lilac is a directory"
    staged=$(mktemp "$bin_dir/.lilac-install.XXXXXXXX")
    cp "$work/lilac" "$staged"
    chmod 755 "$staged"
    if "$code_signing"; then sign_local_build "$staged"; fi
    mv -f -- "$staged" "$bin_dir/lilac"
    staged=
    printf 'Installed %s (commit %s)\n' "$bin_dir/lilac" \
        "$(git -C "$work/source" rev-parse --short HEAD)"
    case ":${PATH:-}:" in
        *":$bin_dir:"*) ;;
        *) printf 'Add this directory to PATH in your shell profile:\n  export PATH=%q:"$PATH"\n' "$bin_dir" ;;
    esac
)

if [[ -z ${BASH_SOURCE[0]:-} || ${BASH_SOURCE[0]} = "$0" ]]; then
    install_from_git "$@"
fi
