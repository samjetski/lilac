<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Contributing to Lilac

By submitting a contribution, you agree to license it under the same terms as
Lilac: the [GNU General Public License](../LICENCE), version 3 or (at the
recipient's option) any later version (`GPL-3.0-or-later`). Use the SPDX
identifier `GPL-3.0-or-later` in new source file headers.

Start with the [architecture](implementation/architecture.md) for component ownership and the [control plane](implementation/control-plane.md) for CLI dispatch and preference resolution. When changing a subsystem, use its development guide:

- [Configuration editors and target protocol](implementation/config-editing.md)
- [Credential storage, registry and callbacks](implementation/credentials.md)
- [Doctor reports and evidence boundaries](implementation/doctor-design.md)
- [Choosing tests](implementation/testing.md), [E2E infrastructure](implementation/e2e.md), and [application fixtures](implementation/application-e2e.md)
- [Interactive macOS Keychain fixture](implementation/keychain-desktop.md)

See [integration specs](specs/README.md) for what upstream tools actually support. Update the [usage guide](usage.md) when changing user-visible behavior.

## Requirements

- Go **1.27.2+**, as declared in `go.mod`, including `gofmt`.
- Python **3.10+**; the check runner uses only the standard library. CI exercises
  Python 3.10 and 3.13 on Ubuntu 24.04 and macOS 15.
- Optional [`just`](https://just.systems/) for command shortcuts.
- A C compiler for Go's race detector (the CI runner images provide one). Native
  macOS credential support also requires CGO and the Apple SDK frameworks.

On macOS, install an explicit Python rather than relying on the system version:

```sh
brew install python@3.13 just
PYTHON=python3.13 just check
# Or run the checker directly:
python3.13 scripts/check.py check
```

`PYTHON` selects the interpreter used by `just` and defaults to `python3`. Set it
to a single executable name or path, not a command with extra arguments.

Install the required Go toolchain and fetch dependencies before running checks:

```sh
go mod download
```

Initial toolchain/module installation needs network access. After dependencies
are installed, unit and integration tests require no external network, Docker,
SSH server, live gateway, OS keychain, or live credentials. Loopback fixture
servers are allowed. CI disables module fetching during checks with
`GOPROXY=off` and uses the installed toolchain with `GOTOOLCHAIN=local`.

## Commands

Run from the repository root. Each `just` recipe has a direct equivalent:

| Shortcut | Direct command | Effect |
| --- | --- | --- |
| `just fmt` | `python3 scripts/check.py fmt` | Format Go files with `gofmt -w` |
| `just check-format` | `python3 scripts/check.py check-format` | Fail on unformatted Go files without changing them |
| `just lint` | `python3 scripts/check.py lint` | Vet ordinary packages, tagged integration tests, and the credential fixture |
| `just test-unit` | `python3 scripts/check.py test-unit` | Ordinary Go tests plus hermetic credential-fixture tests |
| `just test-integration` | `python3 scripts/check.py test-integration` | Built-CLI tests and portable Python infrastructure tests |
| `just test-race` | `python3 scripts/check.py test-race` | Both suites with `-race` |
| `just check` | `python3 scripts/check.py check` | Formatting check, lint, unit, integration, race, build |
| `just build` | `python3 scripts/check.py build` | Build `bin/lilac` and the explicit `bin/credential-probe` tool |

Formatting discovers Go sources recursively, excluding `.git`, `vendor`, `bin`,
and symlinks. `check` stops at the first failure and does not apply formatting.
Integration tests are excluded from the default unit command by their build tag;
missing integration packages fail rather than silently passing.

CI runs the same `check` operation for pull requests targeting `main`, pushes
to `main`, and explicit manual runs. Pushing a feature branch or release tag
alone does not trigger checks. CI also checks dependency cleanliness:

```sh
go mod tidy
git diff --exit-code -- go.mod go.sum
```

Commit intentional dependency updates together with their `go.mod`/`go.sum`
changes. Keep public fixtures, examples, and diagnostics free of private project
names, personal local paths, and actual credentials.

For release qualification against real providers or installed agents, use the
[manual vendor compatibility suite](implementation/testing.md#manual-vendor-compatibility-suite).
It is separate from portable CI and requires explicit opt-in for inference.

## Review and release

All changes to `main`, including the maintainer's own, go through a pull
request. Merge only when the branch is up to date and all five required CI
jobs pass. The solo maintainer can merge their own PR without a second
reviewer. For external contributions, the maintainer reviews and approves
the final diff before merging; recheck any changes pushed after approval.

Release tags use `vMAJOR.MINOR.PATCH`, with candidates `-rc.1`, `-rc.2`, etc.
Start at `v0.1.0-rc.1`. Before 1.0, use patch for compatible fixes, minor for
features or breaking changes (call out breaks), and major for the 1.0
compatibility commitment. From 1.0, breaking changes bump major. Do not
change an existing tag.

From a clean checkout of the green release revision on `origin/main`,
fetch current tags and preview a candidate:

```sh
git fetch origin main --tags
python3 scripts/release.py candidate minor
```

Repeat with `--create` to create an annotated **local** tag, then push that
specific tag after checking the printed revision. Use the same bump to cut
the next RC if fixes are needed. After qualifying the candidate, preview
`python3 scripts/release.py promote v0.1.0-rc.1`, then repeat with `--create`
and push the stable tag explicitly. Promotion uses the candidate's commit,
even if `main` has moved. The script checks ancestry against the locally
fetched `origin/main`; it does not approve PRs, verify CI, merge, or publish.
