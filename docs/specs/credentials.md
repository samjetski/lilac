<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Credential backends and sandbox callbacks: evidence

See [host credential storage](../implementation/credentials.md) for the Lilac registry and callback implementation.

## sbx command registration: public documentation evidence

Docker's [Manage credentials](https://docs.docker.com/ai/sandboxes/configuration/credentials/)
documentation, consulted 2026-10-14, specifies:

- `sbx secret set <service> --command '<host command>' --sandbox <name>`.
- The daemon executes the command through the host shell, trims stdout, and runs
  verification/refresh in a fresh temporary directory. Use absolute executable
  and configuration-root paths outside sandbox-writable mounts, with correct
  shell quoting. Do not include a value in command text.
- Registration verifies by default; `--no-verify` bypasses that check.
  `--show-error` can reveal provider stderr and is inappropriate for routine
  secret-bearing diagnostics.
- Service credentials cache for **55 minutes** by default; `--refresh 30m` sets a
  duration and `--refresh on-demand` resolves on each use.
- Sandbox-scoped secrets override global ones. Removing a scoped secret restores
  a global fallback if present. Avoid unintended same-service global credentials.
- Adding/updating/removing sources takes effect for existing local sandboxes
  without restart, according to the documentation. Verify invalidation and
  actual rotation behavior with the installed version before revocation.

Illustrative registration after a binding has been provisioned:

```sh
sbx secret set lilac-gateway --sandbox disposable-test \
  --command '/absolute/path/lilac --dir /absolute/config/root credential get --binding BINDING_ID --non-interactive' \
  --refresh on-demand
sbx secret rm lilac-gateway --sandbox disposable-test
```

The kit must declare the matching service/header injection and network policy.
These documentation findings alone establish syntax and semantics, not runtime
verification. Subsequent version-pinned [sbx checks](target-runtimes.md) record live proxy,
refresh and rotation evidence. Those spike helpers remain separate from the
implemented local/SSH client setup. For current v3 kits and sandbox-scoped
activation see [Docker Sandboxes setup](../usage.md#docker-sandboxes-sbx).

## Recorded evidence

### Persistent callback fixture (opt-in Linux E2E)

`tests/infra/credential_session.py` provides `start`, `status`, `run`, `probe`,
and `stop` operations for a fixture-lifetime native Secret Service. It requires
an unprivileged Linux user, Python with pidfd support, `dbus-daemon`,
`gnome-keyring-daemon`, and `secret-tool` (Ubuntu packages `dbus`, `gnome-keyring`,
`libsecret-tools`). Missing prerequisites fail closed.

The scope must be a new, short, absolute canonical path below an existing private
fixture directory outside sandbox mounts. Startup creates mode-0700 HOME/XDG and
keyring-control directories, a private Unix session bus, and a foreground keyring
process. A fresh random 256-bit password travels to the keyring only through stdin;
it is never recorded. Native secrets reside in the OS store; its on-disk keyring is
encrypted with that ephemeral password. The fixture has no plaintext fallback or
token file. It cannot recover this keyring after its processes exit.

`session.json` is mode 0600 and contains only environment paths, bus address, and
PID identities (PID, Linux start time, boot ID). A detached Python owner retains
and reaps its two children across SSH disconnection. Commands validate all three
identities before use. `stop` checks identity and signals the owner through a
pidfd; the owner terminates only its unreaped children and removes its private
keyring/runtime directories and metadata. It leaves the empty scope and separate
registry directory for inspection. Existing scopes are never adopted. Do not
SIGKILL the owner: normal teardown requires its `finally` cleanup. Unexpected
process death makes subsequent commands fail closed; no process-name-wide kill
or user-session operation is performed.

Build the production CLI and explicitly tagged seeder:

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o bin/lilac-callback-linux-amd64 ./cmd/lilac
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -tags=e2e -o bin/credential-fixture-linux-amd64 ./tests/e2e/credential-fixture
go test -race -tags=e2e ./tests/e2e/credential-fixture
python3 -m unittest discover -s tests/infra -p test_credential_session.py
```

Copy the wrapper and executables to the verified private host fixture directory.
Example host-side commands (replace paths and identities explicitly):

```sh
F=/absolute/private/callback-fixture
python3 "$F/credential_session.py" start --scope "$F/session"
python3 "$F/credential_session.py" status --scope "$F/session"
python3 "$F/credential_session.py" probe --scope "$F/session" \
  --state "$F/state" --seeder "$F/bin/credential-fixture-linux-amd64" \
  --lilac "$F/bin/lilac-callback-linux-amd64"
```

`probe` generates a dummy token in memory, seeds it through stdin, captures the
real CLI callback in memory, compares exact bytes, deletes the exact reference,
and verifies the revoked callback fails without stdout. It prints only status and
session metadata. The registry retains the revoked probe's reference history.

Seeder operations are `put`, `delete`, and `revoke`. All require explicit
`--dir`, `--binding`, `--key-id`, `--service`, and `--account`; all four identities
must start with `lilac-e2e-`. `--dir` must be absolute. `put` reads at most 64 KiB
from stdin, rejecting empty, invalid UTF-8, whitespace, and control characters
(including a trailing newline). It explicitly initialises the registry, refuses
an existing native reference, stores the value, then publishes `ChangeActive`.
Publication failure deletes the newly stored secret using an independent cleanup
deadline; rollback failure is reported for exact-reference cleanup. Run lifecycle
writes serially: the store existence check and publication are not a cross-process
transaction. Each rotation needs a fresh key ID and reference.

Pipe the credential producer directly into this command; never use shell tracing,
token arguments, command substitution, or an intermediate token file:

```sh
python3 "$F/credential_session.py" run --scope "$F/session" -- \
  "$F/bin/credential-fixture-linux-amd64" put --dir "$F/state" \
  --binding lilac-e2e-BINDING --key-id lilac-e2e-KEY \
  --service lilac-e2e-SERVICE --account lilac-e2e-ACCOUNT
```

The stable callback command is the following with **absolute literal paths** in
the registered command text. Only the binding is stable across rotations:

```sh
/usr/bin/python3 /absolute/private/callback-fixture/credential_session.py run \
  --scope /absolute/private/callback-fixture/session -- \
  /absolute/private/callback-fixture/bin/lilac-callback-linux-amd64 \
  --dir /absolute/private/callback-fixture/state credential get \
  --binding lilac-e2e-BINDING --non-interactive
```

`run` uses `execve` with an environment allowlist: fixed PATH/LANG plus the private
HOME, XDG paths, keyring control path, and session bus address from metadata. It
does not inherit the invoking daemon's bus or login environment. Successful
callback stdout **is the credential**, intended only for the callback consumer.

For cleanup, run the same seeder flags with `delete` through `run`. Deleting an old
reference preserves a different current active binding; deleting the matching
active reference first revokes that binding. A mismatched active key ID fails
closed. `revoke` disables the binding without deleting its secret. After the
consumer has been unregistered and all generated references cleaned up:

```sh
python3 "$F/credential_session.py" stop --scope "$F/session"
```

Verified on Linux on 2026-10-15: persistent private session startup,
native `secret-tool` roundtrip, real cross-built CLI callback exact-byte success,
probe deletion/revocation and empty-output failure, and teardown of a second
independent scope while the primary scope remained live. No real gateway keys or
sbx registrations were used in this fixture verification. Hermetic seeder race
tests and Python environment/identity/permission checks passed. This establishes
native callback integration, not proxy refresh or rotation behavior.

### macOS standalone evidence

On macOS with Go 1.27.2:

- Race-enabled owned-package tests passed; CGO-disabled hermetic tests passed.
- Linux CGO-disabled cross-build passed.
- A single read-only native `doctor` lookup returned missing in **4.444 ms**.
- The opt-in dedicated-keychain probe subsequently passed native creation, missing
  lookup, put/get, explicit reopen, replacement, deletion, missing deletion,
  concurrent reads, locked-get `ErrLocked` with no value, and unlock recovery.
  The generated keychain was deleted and default/search-list metadata matched
  before and after; no developer login items were accessed or locked/unlocked.
  The process UI setting was restored. Actual measurements:

  | Operation | Observed duration |
  | --- | --- |
  | Missing lookup in dedicated keychain | 95.208 µs |
  | First read after explicit reopen, OS caches retained | 691.209 µs |
  | 100 warm reads | 36.245792 ms total; 362.459 µs mean |
  | 8 concurrent readers | 3.307750 ms total |
  | Locked read, no value, `ErrLocked` | 5.246417 ms |

  An initial preflight stopped on `errSecNoDefaultKeychain` (-25307) before any
  creation. After checking Apple's source and representing an absent default in
  snapshots, the full probe succeeded while preserving that absent-default state.
- Memory probe verified the full lifecycle: first read 584 ns, 100 warm reads
  11.667 µs total, 8 concurrent reads 35.708 µs total. These are test-harness
  measurements, not native-store performance evidence.
- These native results apply to a locally built standalone fixture process.
  Separate-process and binary-replacement evidence is recorded below. Certificate-
  signed release behaviour, real logout/login and deployment-specific service
  provisioning remain separate qualifications. The [live sbx checks](target-runtimes.md)
  establish the tested Linux refresh/rotation behaviour.

### macOS production callback and ad-hoc replacement

The [gated desktop experiment](../implementation/keychain-desktop.md) has also completed its explicit
headless mode on macOS. It builds the
actual production CLI twice, signs both ad-hoc with the same identifier, and
pre-authorises only the initial reader against a disposable keychain item.
The production callback's UI-deny policy is unchanged.

- Fresh production processes returned the exact credential, compared in memory.
  Five successive processes completed in 82 ms total in the recorded run.
- A detached process with closed stdin succeeded in 17 ms. This is not a separate
  OS login session or a launchd service qualification.
- Locking the fixture caused exit 1, empty stdout and the recognised authorisation
  error. Unlocking restored access.
- Replacing the binary at the **same path** with changed bytes and the same ad-hoc
  identifier caused authorisation denial. Restoring the original binary restored
  access. An identical copy at another path also succeeded.
- The independent fixture worker was denied without UI (`auth_failed`, -25293).
- Cleanup removed the fixture keychain, restored default/search-list metadata,
  and removed scratch. The report contains no token or fixture password.

This establishes that a shared ad-hoc identifier alone did not preserve access
across the tested rebuild. It does not establish stable certificate-signing or
release-upgrade behaviour. The operator-driven desktop run described below now
also verifies Deny / Allow Once / Always Allow and subsequent process access.
Each operation is gated, and failures collect operator observations before cleanup.
No signing identities are created or imported by this experiment.

A subsequent desktop run exposed a gap that SSH testing did not: step 6 displayed
an unlock prompt and failed at roughly the callback's five-second deadline.
No credential was returned and fixture cleanup succeeded. The backend now adds
the scoped process-level guard described above. The subsequent desktop run passed
step 6 with the recognised authorisation error and empty stdout in 24 ms, then
passed unlock recovery. Step 12 correctly reported user cancellation. Step 13 was
also cancelled in that run. The driver now
verifies and displays the generated password before each Allow gate to remove an
ambiguous extra reveal prompt. The test report distinguishes a recognised callback
timeout from a legitimate authorisation denial and never counts a timeout as
successful fail-closed prompt suppression.

The subsequent full desktop run completed all sixteen steps:

| Case | Observed result |
| --- | --- |
| Password controls | Deliberately wrong password rejected; displayed password verified against the fixture keychain |
| Fresh/repeated/detached production reads | Exact credential matches; five repeated processes completed in 89 ms total |
| Locked production read | Recognised authorisation denial with empty stdout; lock/read step completed in 26 ms |
| Unlock recovery | Production callback succeeded |
| Changed ad-hoc build at the same path | Denied; restoring the original build and relocating identical bytes both succeeded |
| Deny (step 12) | `user_canceled`, OSStatus -128; no credential returned |
| Allow Once (step 13) | Interactive worker succeeded; a subsequent fresh no-UI worker was denied (-25293) |
| Always Allow (steps 14–15) | Interactive worker succeeded, then a fresh no-UI worker also succeeded; the original production reader retained access |
| Cleanup | Owned keychain removed; default unchanged and search list restored |

This verifies approval persistence across fresh processes for the tested helper
identity in the current desktop session. It does not establish persistence across
logout, reboot, certificate-signed upgrades, or arbitrary executable changes.
The production callback remained non-interactive throughout; approval dialogs
were enabled only in the explicitly gated test worker. The report contains no
credential or generated password. No further ad-hoc GUI approval rerun is needed
for these cases.

### macOS signed upgrade (v0.1.0-rc.1)

On one Mac, an older signed Lilac build read a fixture-created Keychain item
noninteractively before and after a real logout/login. Installing the RC at
the same path changed the binary; its signature satisfied the old binary's
pinned signing requirement. The RC's first noninteractive read was denied
(`-25293`). After `lilac credential authorize --binding ID`, a fresh process
read the same item without interaction. That read also succeeded after a
second logout/login. No key rotation or binding recreation was needed.
Whether an item created by ordinary `client setup` behaves the same way is
still unverified.

### Linux native verification (2026-10-15)

Verified on Linux with a private D-Bus session and GNOME Keyring.

`tests/infra/secret_service.py --credential-probe /absolute/path/credential-probe`
passed with the actual native Go backend (no `--memory`). The wrapper created
a private session bus, mode-0700 temporary HOME/XDG directories, and a fresh
unlocked keyring. Both the `secret-tool` smoke lifecycle and native `doctor` /
`probe --allow-real-store-writes --reads 16 --concurrency 4` passed. The native
probe verified missing lookup, put/get, reopen/read, repeated and concurrent
reads, replacement/readback, delete, missing read, and missing delete.

The wrapper reports pass/fail only and suppresses native timing output. A second
fresh isolated session ran the same fixture with a temporary diagnostic adapter
that extracted only known timing lines from successful probe output:

| Native operation | Observed duration |
| --- | --- |
| Doctor missing lookup | 2.544723 ms |
| Lifecycle probe missing lookup | 3.090225 ms |
| First read after reopen, OS caches retained | 2.276179 ms |
| 16 warm reads | 41.317642 ms total; 2.582355 ms mean |
| 4 concurrent readers | 3.779229 ms total |

In that second session, the adapter resolved the private default collection,
called `Service.Lock`, and verified `Collection.Locked=true`. A new native
lifecycle probe completed its missing lookup, then failed its attempted creation
with the exact redacted `ErrLocked` message and exit status 1. Whole-process time
was **9.783 ms**, including startup, missing lookup, failed write, and deferred
cleanup; this is not a locked-read latency. A D-Bus method-call monitor spanning
the native runs observed **zero `Secret.Prompt` interface calls and zero
`Secret.Service.Unlock` calls**. Commands were bounded by process timeouts;
raw native errors and credential values were not published.

After bus shutdown, no fixture processes remained and no explicit daemon
termination was needed. Temporary keyring directories were removed; a final
check found zero fixture processes and zero fixture temporary roots across both
runs. No existing user keyring was accessed or locked.

These are standalone native-store measurements, including a new authenticated
bus connection and Secret Service session per operation, not callback or proxy
latencies. Actual existing-item locked reads, unlock recovery, absent-service and
mid-operation session termination were not tested in this real-service run;
protocol-double tests cover locked-item handling separately. No backend or
wrapper fix was required. This verifies the provisioned headless GNOME Keyring
fixture, not other Secret Service implementations, desktop login/logout,
release callback execution, or sbx registration/refresh/rotation.
