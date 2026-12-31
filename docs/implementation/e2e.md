<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Isolated E2E infrastructure

For version-specific results, see the [SSH and sbx evidence](../specs/target-runtimes.md). The synthetic sbx lane below is distinct from the [production kit workflow](../usage.md#docker-sandboxes-sbx).

`scripts/e2e.py` can prepare sbx kits without external tools, provision a
dedicated Compose project, and run an account-free
inference probe through **real OpenSSH → real LiteLLM/Postgres → a deterministic
OpenAI upstream**. Python 3.10+ and its standard library are the only harness
dependencies. It supports macOS and Linux controllers.

This is infrastructure coverage, not completed lilac application E2E. The probe
does not run a coding agent or implement client setup, rendering, registry, or
platform credential storage. These remain separate integration hooks below.
See architecture sections 6, 7, 9, 11, and 13 for the generation and testing
contracts.

## Prerequisites and doctor

```sh
python3.13 -B scripts/e2e.py doctor ssh-ubuntu
python3.13 -B scripts/e2e.py doctor ssh-macos
python3.13 -B scripts/e2e.py doctor sbx
```

Use any installed Python **3.10 or newer** in place of `python3.13`. On macOS,
the Command Line Tools' `python3` can still be 3.9. Check `python3 --version`;
if needed, install a suitable interpreter explicitly (`brew install python@3.13`).
OpenSSH requires `ssh` and `ssh-keygen` on PATH; Ubuntu provides these with
`sudo apt-get install openssh-client python3`.

The SSH lanes require Docker CLI, an **already running, authorized** Linux
container engine, and Compose **2.20+** (`docker compose version`). Doctor uses
`docker --version`, `docker compose version --short`, and
`docker info --format '{{.ServerVersion}}'`. It does not pull images, start
services, modify daemon configuration, or make inference requests. Missing
tools or unavailable services produce exit **2**, never a successful skip.

If an existing macOS Docker installation supplies the CLI outside PATH:

```sh
export PATH="/Applications/Docker.app/Contents/Resources/bin:$PATH"
docker info
```

Only use that PATH if it corresponds to your installed runtime. Otherwise run
the lane on a provisioned Docker host. The harness never installs or launches
a GUI runtime. On Ubuntu, provision Engine and the Compose plugin using
[Docker's official repository instructions](https://docs.docker.com/engine/install/ubuntu/);
after configuring that repository, the package command is:

```sh
sudo apt-get install docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
```

The invoking account must already be authorized to use the selected Docker
context. The harness preserves that context; use the **same context** for
up/run/down/cleanup. It removes inherited `COMPOSE_*` selection and SSH agent
variables from child processes.

## Ubuntu SSH: main recipe

From the repository root:

```sh
PY=python3.13
"$PY" -B scripts/e2e.py doctor ssh-ubuntu
"$PY" -B scripts/e2e.py up ssh-ubuntu
# Copy the inventory path printed by up (also printed before Docker starts).
INV='<printed inventory path>'
"$PY" -B scripts/e2e.py run ssh-ubuntu --inventory "$INV"
"$PY" -B scripts/e2e.py down --inventory "$INV"
```

`up` emits the inventory/project before starting Docker, then a success result
only after Compose health checks, gateway readiness, catalogue discovery and
verified SSH/Python preflight pass. Progress/result output is a sequence of
JSON documents. The **inventory file**, rather than console output, is the
stable machine-readable handoff. Failed commands emit a nonzero status and a
JSON error on stderr. No paid credentials or local provider service are needed.

To retry the same environment without allocating another project:

```sh
"$PY" -B scripts/e2e.py up ssh-ubuntu --inventory "$INV"
"$PY" -B scripts/e2e.py run ssh-ubuntu --inventory "$INV"
```

Each fresh `up` allocates a random UUID, `lilac-e2e-<UUID>` project, project-owned
network/database volume, loopback gateway and SSH ports, temporary config/home,
Ed25519 client and server keys, and a known-hosts file derived directly from the
generated server public key. There is no TOFU scan or verification bypass.
Port allocation is a bind-to-zero reservation released before Compose takes
ownership: an intervening collision fails startup, never steals a port. Retry
with a fresh run if another process took a port.

The mock and database have no published ports. Ubuntu reaches `http://gateway:4000`
on the project network; the host uses its generated loopback port; LiteLLM
reaches `http://upstream:8080/v1`. Gateway configuration is mounted as a directory,
so future atomic-replacement/reload tests can use the same topology.

`run` mints a model-restricted virtual key using `/key/generate`, sends it on
SSH stdin (never argv), checks the served catalogue, exact deterministic
completion, and invalid-key rejection from the target. It deletes the key with
`/key/delete` and checks rejection after revocation from the controller. The
remote Python 3.10+ probe creates no target files. Ubuntu's only account/key
installation happens inside the disposable fixture container.

The mock implements `/health`, authenticated `/v1/models`, and authenticated
non-streaming `/v1/chat/completions`. It rejects other models and streaming,
uses fixed IDs/timestamps/token usage, and never logs requests. Unsupported
protocols (Responses, Anthropic Messages, streaming) are not covered.

## Ownership, inventory, failure and cleanup

The default root is `tempfile.gettempdir()/lilac-e2e-<uid>`. Override it with
`--root` **before** the command, using the same root on every invocation:

```sh
"$PY" -B scripts/e2e.py --root /tmp/lilac-isolated-runs up ssh-ubuntu
```

Its parent must exist. The harness creates the root with mode 0700 and an
ownership marker. An existing unmarked root is rejected. Run directories are
0700; generated files and artifacts are 0600. A root-wide advisory lock rejects
overlapping lifecycle commands. Separate roots/runs can coexist.

Inventory schema 1 contains `run_id`, exact prefixed `project`, root ownership
nonce/uid, lane, creation time, gateway port, SSH host/port/user/remote-forward
port, and hashes of a fixed allowlist of generated assets. It contains no key
values. Paths are inferred from its directory, not accepted as arbitrary
resource locators. Tests consume it by calling `harness.load(root, inventory,
owner)` under `root_lock`, or by passing it back to this CLI.

Every run/down validates that the inventory is a direct UUID child of its
selected root, rejects traversal, symlinks, foreign owners/projects/lanes and
unknown schema fields, checks asset hashes and permissions, and compares
Compose and SSH configuration with their bounded generated definitions.
**Do not hand-edit generated inventory, Compose, or SSH assets.** Start another
run instead. A manifest is an accidental-misuse boundary, not authentication
against an attacker who can rewrite all files as the invoking user.

**Keep-on-failure is the default**, and `--keep-on-failure` makes it explicit.
For automatic project teardown after an ordinary up/run failure:

```sh
"$PY" -B scripts/e2e.py up ssh-ubuntu --down-on-failure
"$PY" -B scripts/e2e.py run ssh-ubuntu --inventory "$INV" --down-on-failure
```

Teardown revalidates the manifest, runs only `docker compose --project-name
lilac-e2e-<UUID> ... down --volumes`, and retains local artifacts. Repeated down
is safe with the same inventory. There is no global prune, reset, removal by
loose name prefix, external volume, or `--remove-orphans`. A failed teardown
keeps its inventory. A missing Docker tool cannot cause local cleanup to erase
the only resource record. SIGINT retains resources and exits 130, even with
`--down-on-failure`; SIGKILL likewise needs explicit later cleanup.

```sh
# Preview at most 10 runs older than 24 hours; performs no Docker action.
"$PY" -B scripts/e2e.py cleanup
# Teardown and remove only validated, selected run directories.
"$PY" -B scripts/e2e.py cleanup --older-than-hours 24 --limit 10 --apply
# Explicit immediate cleanup of at most one candidate:
"$PY" -B scripts/e2e.py cleanup --older-than-hours 0 --limit 1 --apply
```

Cleanup validates candidate inventories before mutation, selects in sorted
run-ID order, and caps deletion at 100 runs per invocation. A malformed UUID
candidate stops the operation; unrelated names are not targets. Project
teardown must succeed before local removal. Cleanup does not touch attached
macOS users, home directories, authorized keys, keychains, or host sshd.

`artifacts/doctor.json`, `up.json`, `run.json`, and `down.json` contain whitelisted
status/assertion/version data. Raw subprocess output, HTTP bodies, SSH payloads,
and service logs are withheld because they can contain credentials. Failed
runs remain available for deliberate local diagnosis with the generated
Compose file/project. Do not publish the run tree: it includes protected,
fixture-only master/salt/private keys, and possibly a pending virtual key.
Publish only the whitelisted `artifacts/` files. Retry revokes a recorded pending
virtual key before creating another; if interrupted between API creation and
local recording, the run's key alias/metadata permits reconciliation, and
destroying the dedicated database on down removes all of its keys.

## macOS target: attach an existing dedicated user

Use an **already provisioned** macOS 14+ SSH host/VM and a dedicated disposable
test user, for example `lilac_fixture`. Its administrator must provision that
user, an authorized fixture public key, and Python 3.10+, selected either by
`python3` in the non-interactive SSH PATH or by `--target-python` with its absolute
executable path. The existing SSH service must permit loopback remote forwarding for
the account. The harness does not edit or enable host sshd, create host users,
or install target software.

Generate a dedicated fixture key in a private operator directory if needed:

```sh
umask 077
ssh-keygen -t ed25519 -N '' -C lilac-e2e-fixture -f ./mac-fixture-key
```

Have the administrator install the `.pub` key on that dedicated account.
When using a separate controller, generate the fixture key there; do not copy a
developer private key to it. Mark the public entry uniquely and remove only that
exact entry after testing, preserving all other authorized entries.
Obtain the host's Ed25519 public key through the machine console or another
trusted administrator channel and create a separate known-hosts file with the
exact hostname (`[hostname]:port` for nonstandard ports) and that verified key.
Do not trust unverified `ssh-keyscan` output. Example operator check:

```sh
ssh -F /dev/null -o BatchMode=yes -o IdentitiesOnly=yes \
  -o StrictHostKeyChecking=yes -o UserKnownHostsFile=./mac-known-hosts \
  -i ./mac-fixture-key lilac_fixture@mac-test.example 'python3 --version'

"$PY" -B scripts/e2e.py up ssh-macos \
  --host mac-test.example --user lilac_fixture --ssh-port 22 \
  --identity ./mac-fixture-key --known-hosts ./mac-known-hosts \
  --remote-gateway-port 44001 --target-python /opt/homebrew/opt/python@3.13/libexec/bin/python3
INV='<printed macOS inventory path>'
"$PY" -B scripts/e2e.py run ssh-macos --inventory "$INV"
"$PY" -B scripts/e2e.py down --inventory "$INV"
```

Only this dedicated private key and trust file are copied into the protected
run directory. The generated SSH config disables agent use/forwarding and
password prompts. The test uses an SSH reverse forward from target
`127.0.0.1:44001` to the controller's generated gateway loopback port; it never
publishes the gateway to a LAN. Pick a different remote port for each simultaneous
run against the same host. `ExitOnForwardFailure=yes` makes conflicts fail.
The forward exists only for the probe SSH process. Probe execution requires
Darwin on this lane. No target paths are ever passed to cleanup.

`--target-python` accepts only literal `python3` or an absolute executable path
without control characters or `..` traversal components. Paths containing spaces
or shell punctuation are quoted as one executable, never evaluated as commands.
The optional `ssh.python` inventory field records the selection; older inventories
without it continue to use `python3`. Readiness and inference use the same command
builder. This does not change the target's PATH or system Python. Docker is required
on the controller only, not on the attached Mac.

After inference, optionally exercise the repository's embedded target helper over
the same verified SSH connection:

```sh
"$PY" -B tests/e2e/helper_probe.py --root '<selected run root>' \
  --inventory "$INV" --target-parent '<existing absolute disposable-test parent>'
```

This creates a private temporary subdirectory, runs the actual helper source using
the selected interpreter, and checks recursive merge, unrelated data/file preservation,
no-op byte/inode/mtime stability, prehash rejection without mutation, and 0600/0400
modes. It removes that directory and records whitelisted assertions plus the helper
source SHA-256 in `artifacts/helper.json`. Inputs contain synthetic fixture data only.

## Image/version selection

The following manifests were resolved using anonymous registry APIs on
2026-10-14. The Ubuntu SSH stack passed on native Linux arm64 on 2026-10-15
(see validation record); other platforms remain unverified:

| Component | Tag | Manifest digest |
| --- | --- | --- |
| LiteLLM database-capable release | `ghcr.io/berriai/litellm:v1.105.1` | `sha256:b7b9e2c306343721802253d0dd9436b9634a2eb4e14da7c7cf06c5c7b7530802` |
| Postgres | `postgres:16.4-bookworm` | `sha256:e62fbf9d3e2b49816a32c400ed2dba83e3b361e6833e624024309c35d334b412` |
| Ubuntu fixture base | `ubuntu:24.04` | `sha256:534baea6a22c03a63003dbc8dbe78fe34bc0d7e595d9a9dc9834884ff530eb55` |

LiteLLM's [release](https://github.com/BerriAI/litellm/releases/tag/v1.105.1)
and [database Dockerfile](https://github.com/BerriAI/litellm/blob/v1.105.1/docker/Dockerfile.database)
document the release/database build.
The pinned LiteLLM index advertises Linux arm64 and amd64; its arm64 image
configuration confirms `docker/prod_entrypoint.sh` and bundled Prisma paths.
JSON is used as a valid YAML subset for
native LiteLLM and Compose configuration, avoiding a Python YAML dependency.
The Ubuntu build installs OpenSSH/Python and the optional headless keyring
packages from Ubuntu repositories: those package versions are **not snapshot
pinned**, so the derived fixture image is not byte-reproducible. First up needs
registry/package network access. Python target floors are checked at readiness.

## sbx: tool-free kit preparation and opt-in live callback probe

The portable test harness prepares kits only. A separate opt-in runner exercises
the live path; see the [callback, cache and rotation results](../specs/target-runtimes.md#live-sbx-callback-cache-and-rotation-2026-10-15).

`prepare sbx` needs only Python 3.10+. It generates a synthetic schema-v2 mixin,
guest JSON setup/probe payload, exact service-binding snippet, and a protected
machine-readable operations plan. It does not invoke Docker, sbx, lilac, a
credential store, or any network endpoint.

```sh
python3.13 -B scripts/e2e.py prepare sbx \
  --gateway-url http://host.docker.internal:44000/v1 \
  --policy-resource localhost:44000 \
  --sbx-executable /usr/local/bin/sbx
```

The addresses above are **operator-selected example inputs, not a verified
mapping**. `--gateway-url` is required and is the guest-visible origin or `/v1`
base. `--policy-resource` is required and is the exact resource used in all
three places: `permissions.network.allow`, the credential injection domain,
and the service binding's approved domains. The harness never derives one
from the other. It accepts exact DNS/IPv4 hostnames with optional ports, not
wildcards, IPv6, credentials in URLs, queries, fragments, or arbitrary paths.
It normalizes the URL to a `/v1` base. Use the addresses appropriate to your
runtime and prove the mapping during the live procedure.

`--sbx-executable` supplies the absolute path used in the plan (default
`/usr/local/bin/sbx`); it need not exist during preparation. `--agent` defaults
to `shell`; `shell`, `claude`, and `opencode` are accepted v2 base affinities.
The descriptor uses `requires: {agent: <single-name>}`, never `extends`,
`sandbox`, or `mixins`. Choosing an agent affinity does not run that agent or
configure its managed files. The template must already have Python 3.10+;
the guest install hook checks that floor by running the helper, and fails
if Python is missing. It performs no package installation.

Each preparation allocates a new UUID, unique sandbox and service name
`lilac-e2e-<UUID>`, a private empty workspace, and these artifacts:

```text
<run>/inventory.json                 # schema 2, owned/hash-checked sbx preparation
<run>/operations.json                # prepared; every live operation is pending
<run>/credential-binding.json        # JSON/YAML snippet containing this service only
<run>/workspace/                     # the only host workspace in the create command
<run>/kit/spec.yaml                  # JSON encoded as a YAML subset
<run>/kit/files/home/.lilac-e2e/<UUID>/payload/
  guest.py
  request.json                      # gateway URL/model and proxy-managed sentinel only
<run>/artifacts/prepare.json         # prepared, runtime_verified=false
```

Directories are 0700 and files 0600. No real key is accepted as a preparation
argument or written into the kit. Host callback paths and binding IDs appear
only in the protected operations plan, never in the kit. The callback source
must be outside the run root and all writable sandbox mounts.

### Synthetic guest setup and inference

The synchronous `setup.install` command runs as user `1000` and patches only
`/home/agent/.lilac-e2e/<UUID>/client.json`. The file is deliberately outside
the static kit payload so reapplying setup does not replace it with a bundled
snapshot. Maps merge recursively; lists/scalars replace; unrelated fields
survive. This is a fixture JSON overlay, not RFC 6902 and not lilac's application
helper protocol. Ordinary JSON only: JSONC/comments, duplicate keys, non-finite
numbers, non-object documents, symlinks and unsafe destination files fail.
Writes are atomic, private, and semantic no-ops do not rewrite the client file.

The guest `probe` reads the synthetic config, checks that the credential slot
is exactly `proxy-managed`, preserves sbx's proxy/CA environment, and sends a
non-streaming request to the explicit gateway using that sentinel. It requires
the deterministic fixture response. It invalidates earlier evidence before a
new attempt and records `probe-result.json` as verified only after success,
with scope `synthetic-proxy-protocol`. This proves neither agent
compatibility nor absence of secrets from every other guest file. Live checks
must also establish that the gateway rejects the sentinel without injection,
that the registered key is valid/model-restricted, and that real credential
values were never delivered to the guest.

Preparation reports **`prepared`**, not `passed`/`applied`/`verified` for a live
lane. The guest setup result can later report `applied`; the explicit probe can
report `verified` for its limited protocol scope. These results never silently
promote the original preparation plan or claim application E2E.

### Callback source option

To plan dynamic retrieval through a future/available lilac credential command:

```sh
python3.13 -B scripts/e2e.py prepare sbx \
  --gateway-url http://host.docker.internal:44000/v1 \
  --policy-resource localhost:44000 \
  --sbx-executable /opt/homebrew/bin/sbx \
  --lilac-executable '/opt/lilac tools/lilac' \
  --lilac-dir '/opt/lilac fixtures/config' \
  --binding-id fixture-binding
```

All three callback flags are required together to avoid accidentally choosing
the developer's default config root. This emits an argv equivalent to:

```text
<absolute-sbx> secret set <run-service> --sandbox <run-sandbox>
  --command '<absolute-lilac> --dir <absolute-config> credential get --binding <id> --non-interactive'
  --refresh on-demand
```

The actual `operations.json` contains both argument arrays and correctly
shell-quoted command strings, including the nested callback command. It does
not assume that the current lilac binary already implements this interface.
The executable, config, binding and native secret lookup must be provisioned
and checked before registration. Without the callback flags, registration is
the documented interactive, sandbox-scoped `sbx secret set` prompt. Enter only
a fixture virtual key, never a provider key or the gateway master key.

### Live procedure consuming the plan

Inspect the generated `operations.json`; each entry has an ID, phase,
`status: pending`, required preconditions and, where applicable, an exact
`argv` plus shell-safe `shell` command. Run the entries individually after
checking their preconditions; it is an inspection plan, not a script to blindly
execute as a batch.

1. `runtime-preflight`: record the installed version, authenticate the local
   runtime, confirm OS-backed credentials and a Python-capable v2 template.
2. `kit-validate`: run the exact `sbx kit validate <absolute-kit>` command.
   This is opt-in runtime validation; its result is distinct from inference.
3. `credential-binding`: review/merge only the generated service snippet into
   the operator's existing binding file. Do not replace the entire file. The
   harness never writes that global file or grants access automatically.
4. `key-source`: mint/retain a fixture virtual key on the selected gateway or
   provision the explicit callback binding. The admin URL is deliberately not
   inferred from a guest-only URL.
5. `scoped-secret-register`, `sandbox-create`, `sandbox-start`: use the exact
   unique name and absolute kit/workspace paths. Registration-before-create
   must be checked against the installed sbx release. If it requires an existing
   sandbox, run `sandbox-create` first, then registration and start. The kit's
   credential is optional during its secret-free setup (`required: false`),
   but inference is never optional. A missing secret or merely successful
   creation cannot be reported as a passing probe.
6. `guest-setup`: run `sbx exec <exact-name> python3 <absolute-guest-helper>
   setup` to verify idempotent second apply. Seed an unrelated synthetic JSON
   field before this if exercising preservation on the real guest.
7. `guest-probe`: run the corresponding `sbx exec ... probe`. Retain the
   whitelisted result separately as runtime evidence. Check the mapping,
   gateway authentication and sentinel-only credential delivery rather than
   inferring them from a kit-validation or creation exit code.
8. Cleanup: `scoped-secret-remove` removes only this service in this sandbox;
   `sandbox-remove` is `sbx rm --force <exact-name>`, never prune/reset. Confirm
   the name still identifies the intended run. Revoke this run's virtual key
   at its owning gateway and remove only its now-unused binding entry. The
   unique service must not have a global secret that can become a fallback.

The preparation harness does not automate these live operations. The separate
`tests/e2e/sbx_live.py` runner exercises an explicitly supplied disposable sandbox
and owns its cleanup; see its prerequisites below. `down` refuses sbx
inventories, and `cleanup --apply` refuses a selected set containing sbx before
removing anything: external live state is unknown after manual commands.
Cleanup preview works. Retain the preparation inventory until exact-name live
cleanup and key revocation have been confirmed; then the operator can remove
that single run directory. There is no automated deletion of global bindings,
native secret items, or sbx state.

## Optional headless Linux Secret Service fixture

`tests/infra/secret_service.py` creates a temporary HOME/XDG tree, launches a
private `dbus-run-session`, unlocks a fresh GNOME keyring with a fixture-only
password, and uses `secret-tool` to store/read/clear a fixture value. Run it as
an unprivileged disposable Linux user:

```sh
# Explicit provisioning on a disposable Linux host (included in the SSH image):
sudo apt-get install dbus gnome-keyring libsecret-tools python3
python3 tests/infra/secret_service.py
```

To exercise the **actual Go native backend** in that same isolated session,
provide an absolute, executable Linux `credential-probe` binary:

```sh
python3 tests/infra/secret_service.py \
  --credential-probe '/opt/lilac-test-tools/credential-probe'
```

The fixture checks Secret Service first, then runs the binary's `doctor` and
`probe --allow-real-store-writes --reads 16 --concurrency 4`. Both inherit the
new session bus and private HOME/XDG tree, not the operator's bus/keyring. No
`--memory` fallback is used. The Go probe generates its own entry, checks
reopen/read/concurrency/replacement/delete/missing behavior, and removes its
entry. Raw process output is captured, not logged. The result explicitly says
`native_credential_probe: not-run` when no binary is supplied, and reports it
as passed only after successful native commands. The internal `--session`
entry requires the isolated session environment and refuses an ordinary host
invocation.

Build the binary explicitly on the disposable Linux host, or cross-compile
for the fixture's Linux architecture, using `-mod=readonly`. For example, from
the repository root with an existing output directory:

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -mod=readonly \
  -o /tmp/lilac-test-tools/credential-probe ./cmd/credential-probe
```

Use `GOARCH=amd64` for an amd64 target. The harness does not build binaries or
change modules. The binary may be mounted read-only or copied into the container;
pass its **container-absolute** path to the fixture.

While the Ubuntu run is up (before `down`), exercise its built container as the
unprivileged fixture user:

```sh
PROJECT="$("$PY" -c 'import json,sys; print(json.load(open(sys.argv[1]))["project"])' "$INV")"
RUN_DIR="$(dirname "$INV")"
docker compose --project-name "$PROJECT" --project-directory "$RUN_DIR" \
  --env-file "$RUN_DIR/empty.env" --file "$RUN_DIR/compose.json" \
  exec -T --user fixture target python3 /opt/secret_service.py
```

To run the native probe in this container without changing its generated Compose
file, copy the matching-architecture binary, make that fixture copy executable
by the unprivileged user, then invoke the same isolated-session wrapper:

```sh
docker compose --project-name "$PROJECT" --project-directory "$RUN_DIR" \
  --env-file "$RUN_DIR/empty.env" --file "$RUN_DIR/compose.json" \
  cp /tmp/lilac-test-tools/credential-probe target:/tmp/lilac-credential-probe
docker compose --project-name "$PROJECT" --project-directory "$RUN_DIR" \
  --env-file "$RUN_DIR/empty.env" --file "$RUN_DIR/compose.json" \
  exec -T --user root target chmod 0555 /tmp/lilac-credential-probe
docker compose --project-name "$PROJECT" --project-directory "$RUN_DIR" \
  --env-file "$RUN_DIR/empty.env" --file "$RUN_DIR/compose.json" \
  exec -T --user fixture target python3 /opt/secret_service.py \
  --credential-probe /tmp/lilac-credential-probe
```

The fixture is copied into the image at build time and re-executes itself inside
the isolated bus session. Without `--credential-probe`, this is only a service
capability smoke test. With the option it also exercises the supplied native
backend binary; neither form proves sbx uses that service. No plaintext fallback
is implemented. The service-only smoke test passed in the Ubuntu arm64 container
on 2026-10-15; that run did not supply a native backend binary.

## Portable checks and integration hooks

```sh
python3.13 -B -m unittest discover -s tests/infra -p 'test_*.py' -v
```

The portable suite uses controlled tool doubles and real loopback HTTP. It
covers lifecycle commands, missing tools, inventory/path/project rejection,
private files, modified Compose, cleanup bounds, explicit failure policy,
virtual-key reconciliation/delivery, and mock protocol behavior. It does not
require Docker, an SSH server, OS keychains, sbx, or paid accounts.

Hooks for the application suites:

- Run `up`, consume the generated inventory, then execute assertions with
  `LILAC_HOME=<run>/home`; keep client target homes dedicated. Do not reuse the
  developer's config, database, or secret namespace.
- `tests/e2e/probe.py` is the independent protocol oracle. The harness passes
  `{lane, url, key}` on stdin and accepts only whitelisted pass assertions.
- Use `ssh -F <run>/ssh_config target ...` for future real target helper/setup
  tests, preserving host-key verification. Compare source composition,
  unrelated-file preservation, modes, idempotent second apply, inspect, and
  rotation outcomes against the architecture's shared fixture contract.
- Use the generated Compose project for reload/recreate/database-identity
  tests. Application-owned gateway runtime commands and platform secret-store
  tests are not replaced by the infrastructure harness.
- Future task-runner/CI integration can invoke these exact commands. Portable
  tests belong in mandatory checks; real lanes need explicit provisioned hosts
  and must report blocked/not-run separately from passed. Publish only the
  whitelisted artifact files.
