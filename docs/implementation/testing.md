<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Testing Lilac

Run the [portable checks](../contributing.md#commands) first.

## Manual vendor compatibility suite

Use `just build`, then `just vendor-compat` with **one named case** on a
trusted, provisioned machine. The suite is never scheduled or included in
`just check`. It exits nonzero for a failed check or missing prerequisite.
For a different candidate, put `--lilac /path/to/lilac` before the case.

**Metadata (no inference).** Select an upstream ID as advertised by the
provider; use a deployment name for Foundry. Supply credentials through the
environment or existing Azure CLI login, not on the command line.

```sh
# Requires ANTHROPIC_API_KEY with Models API access.
just vendor-compat metadata anthropic --model MODEL_ID
# Requires az login with permission to list deployments. --subscription is optional.
just vendor-compat metadata foundry --resource-group GROUP --account ACCOUNT --model DEPLOYMENT
# Set OMLX_LOCAL_API_BASE and, if needed, OMLX_LOCAL_API_KEY.
just vendor-compat metadata omlx --model SERVED_ID
```

Each case calls the built CLI for discovery, compares the advertised metadata
with the native import, verifies a write-free preview, applies it in a temporary
root, then verifies that a second apply preserves file contents and inode. The
cases need an Anthropic model with reported limits, a provisioned Foundry
deployment with model/version, or an oMLX model with a reported context window.
They do not deploy a gateway or qualify propagation into installed clients.

**Inference (potentially billable).** Prepare a dedicated running test gateway
and a local or SSH test binding using the normal setup flow. Confirm which
upstream the public alias routes to and set the provider budget there. Supply
the binding ID from `client list` for that test root. The controller must be
able to reach the gateway and the selected target must have the native client.

```sh
just vendor-compat inference --dir /path/to/test-root --binding ID \
  --client opencode --local --model PUBLIC_ALIAS --allow-inference
```

Choose `claude` or `opencode` and `--local` or `--ssh HOST`. The suite invokes
`doctor --send-message` once and requires a verified native reply on that
binding. It never retries a failed or ambiguous turn. One diagnostic is not a
dollar cap; charges depend on the configured gateway and provider. A turn
can create native session state. The suite does not alter or tear down the
prepared binding. Each invocation prints a short result without provider
payloads, endpoint details, or transcripts. Record the candidate revision and
the case result when qualifying a release. Use the dedicated sbx, installer
and fixture suites below for those third-party tool contracts.

## Writing tests and real E2E coverage

The recorded [application run](../specs/application-e2e.md) passed native Linux local and
real-SSH setup, no-op key reuse, rotation, native retention/callbacks, dry-run
invariants, reload with unchanged database container, persistent keys across
stop/start/restart, and crash recovery before and after minting. A local official
Claude Code **2.1.296** one-turn smoke used generated settings and a deterministic
streaming upstream, with no paid providers. Exact versions and revision-specific
scope are in that report; portable tests alone do not establish these results.

For native Claude and OpenCode doctor checks over local and loopback SSH, use `tests/e2e/doctor_clients.py`. Full macOS application/UI setup is a separate qualification. External-token adoption has unit coverage, not live application evidence.
The [signed macOS upgrade test](../specs/credentials.md#macos-signed-upgrade-v010-rc1)
verified `credential authorize --binding` recovery and persistence across
logout/login for a fixture-created item.
Statusline integration remains separate. For the production sbx path, run on a
disposable signed-in Linux sbx host:

```sh
python3 tests/e2e/sbx_client.py /absolute/path/to/lilac \
  --hostname NAME --tls-cert CERT --tls-key KEY
```
The hostname must resolve to host loopback, the certificate must cover it and
already be trusted by the daemon, and the guest must send it through its proxy.
The test expects an unused sbx credential-binding file, a working v3 builder,
and the Linux Secret Service fixture dependencies. It exercises CLI preparation,
creation, callback registration, real OpenCode streaming, rotation and revocation.
The older synthetic runtime spike is documented separately.

The opt-in installer check uses a disposable HOME and the real official download:

Pass `--client opencode` to the same fixture for OpenCode V2. It checks
`planned → installed → present` and reports the verified native version.

```sh
python3 tests/e2e/claude_install.py --python /absolute/path/to/python3
python3 tests/e2e/claude_install.py --ssh test-host --python /usr/bin/python3
```

It checks a no-write preview, native installation, `--version`, reuse and cleanup.
Native macOS local and Ubuntu SSH runs passed with Claude Code 2.1.331. These
qualify the installation helper; combined setup ordering/failure/replanning is
covered by portable application tests. It does not execute model requests or
qualify full macOS application setup.

Keep unit tests deterministic and close to their Go packages. Integration tests
exercise real components and the built CLI using temporary homes and controlled
environment variables. They must never read or modify a developer's actual
configuration, credentials, database, or runtime resources. Use local fixtures
and protocol doubles for external services; do not hide required coverage behind
environment-dependent skips.

The real embedded helper runs against temporary homes in `internal/targetio` tests.
Those tests share JSON semantics with the Go editor and check malformed files,
hash preconditions, atomic writes, permissions, symlinks, Unicode and concurrency.
They select `LILAC_TEST_PYTHON`, then `PYTHON`, then `python3`; explicit unsupported
interpreters fail rather than silently skipping.

Infrastructure tests use real local fixture HTTP and controlled runtime doubles.
They run in mandatory CI but do not claim real Docker, SSH, Keychain, or sbx
coverage. The platform stores' mandatory tests also use doubles. Native probes
are explicit and never run against the developer's keychain as part of `check`.

The credential seeder and Keychain controller live behind the `e2e` build tag
because they are explicit provisioning tools. Their unit tests use fake native
boundaries and run in normal checks via explicit selection of
`./tests/e2e/credential-fixture` and `./tests/e2e/keychain-fixture`, including the
race suite. This does not run live E2E, open Keychain, or enable UI.

The [desktop Keychain experiment](keychain-desktop.md) is separately opt-in:
`PYTHON=python3.13 just keychain-desktop`. It runs only in a local desktop Terminal,
with numbered gates before operations. Its `--headless` mode is suitable for SSH
and forbids all UI-enabled reads and certificate signing. Neither mode runs as
part of normal checks; only the driver and native protocol's hermetic tests do.

For provisioned real-runtime checks:

```sh
PYTHON=python3.13 just e2e-doctor ssh-ubuntu
PYTHON=python3.13 just e2e-up ssh-ubuntu
# Supply the inventory printed by up:
PYTHON=python3.13 just e2e-run ssh-ubuntu /absolute/run/inventory.json
PYTHON=python3.13 just e2e-down /absolute/run/inventory.json
```

`just e2e` exposes the full harness, including `--root`; `just e2e-prepare-sbx`
generates artifacts without asserting runtime verification. See [E2E](e2e.md)
for preparation inputs, isolated Secret Service, macOS attachment and cleanup.
Missing real-runtime prerequisites fail explicitly. Real E2E belongs on
appropriately provisioned trusted infrastructure; untrusted pull requests must
not run on persistent credential-bearing runners. Hosted portable CI does not
automatically run live lanes.

To check OpenCode V2, build `bin/lilac`, put OpenCode on `PATH`, and run
`python3 tests/e2e/opencode_preview.py`. It exercises discovery and an authenticated
streamed chat request against a loopback HTTP fixture in a disposable HOME.
On an unprivileged Linux host with `dbus-daemon`, `gnome-keyring-daemon` and
`secret-tool`, add `--apply` to exercise real credential storage, file delivery,
repeat setup and rotation. Add `--loopback-ssh-config PATH` for real SSH transport
and remote OpenCode execution: configure alias `fixture` for batch access to the
same user on the same machine (the fixture uses a shared temporary path and
loopback listener). Both apply lanes passed on Ubuntu with OpenCode v2.4.3.
