# SPDX-License-Identifier: GPL-3.0-or-later

python := env_var_or_default("PYTHON", "python3")
set positional-arguments

default:
    @just --list

# Format repository Go sources.
fmt:
    "{{python}}" scripts/check.py fmt

# Reject unformatted Go sources without modifying them.
check-format:
    "{{python}}" scripts/check.py check-format

lint:
    "{{python}}" scripts/check.py lint

test-unit:
    "{{python}}" scripts/check.py test-unit

test-integration:
    "{{python}}" scripts/check.py test-integration

test-race:
    "{{python}}" scripts/check.py test-race

# Run all portable checks and build the CLI.
check:
    "{{python}}" scripts/check.py check

build:
    "{{python}}" scripts/check.py build

# Full harness interface, including --root before its command.
e2e *args:
    "{{python}}" -B scripts/e2e.py "$@"

# Manual live-provider or native inference checks (never part of check).
vendor-compat *args:
    "{{python}}" -B tests/e2e/vendor_compat.py "$@"

e2e-doctor lane="ssh-ubuntu":
    "{{python}}" -B scripts/e2e.py doctor "$1"

e2e-up lane *args:
    "{{python}}" -B scripts/e2e.py up "$@"

e2e-run lane inventory:
    "{{python}}" -B scripts/e2e.py run "$1" --inventory "$2"

e2e-down inventory:
    "{{python}}" -B scripts/e2e.py down --inventory "$1"

e2e-cleanup *args:
    "{{python}}" -B scripts/e2e.py cleanup "$@"

e2e-prepare-sbx *args:
    "{{python}}" -B scripts/e2e.py prepare sbx "$@"

# Opt-in local desktop experiment; prompts before each native operation.
keychain-desktop *args:
    "{{python}}" -B scripts/keychain_desktop.py "$@"
