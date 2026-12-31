<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Host credential storage

For the external contracts and observed platform behavior behind the adapters, see [Keychain, Secret Service and sbx evidence](../specs/credentials.md).

`internal/secrets` implements the architecture §9 retention boundary. Registry
records contain references, never values. Callers namespace `Service` by stable
installation/gateway identity and `Account` by stable key identity.

```go
type Ref struct { Service string; Account string }
type Store interface {
    Get(context.Context, Ref) ([]byte, error)
    Put(context.Context, Ref, []byte) error
    Delete(context.Context, Ref) error
}
func Open() (Store, error)
```

`Open` selects the native implementation without accessing credentials. An
operation establishes availability; opening successfully is not a write-readiness
check. `Put` replaces a value, including an empty/binary value. Missing `Get` and
`Delete` return `ErrNotFound`. Use `errors.Is` for `ErrNotFound`, `ErrLocked`
(foreground interaction/authorization required), and `ErrUnavailable`.
`ErrInvalidRef` rejects empty/whitespace-only names, control characters, invalid
UTF-8, and names over 1024 bytes. Errors do not include input values or OS/service
error descriptions. Names are metadata and must not contain secrets.

`NewMemory()` provides an explicitly selected, concurrency-safe test store with
copy-in/copy-out semantics; `SetFailure` supports deterministic failure injection.
Native stores never fall back to memory or files. Concurrent reads are supported;
cross-process writes are not transactions. Serialize lifecycle updates at the
registry boundary and reconcile ambiguous failures before minting another key.

## Native implementations and release requirements

Client setup retains generated or explicitly adopted keys in the native host
store; SQLite contains references and lifecycle metadata only. Local/SSH Claude
delivery also writes the token to protected native client settings. A first
unknown existing token requires `--adopt-key` or `--create-key`. Repeat setup
reuses a retained key; `--create-key` rotates, retiring the previous managed key
only after target verification. Adopted/shared keys are not automatically revoked.
Pending cleanup is visible through `client inspect` and retried by setup after
verified delivery. `--resume` reconciles interrupted attempts under the root
`.setup.lock` flock and cannot take ownership from an active process. Durable
generation aliases support cleanup both before and after minting.

See [usage](../usage.md) for commands and [application E2E](../specs/application-e2e.md) for
native Linux local/SSH evidence, including callback/key reuse and crash recovery.
External adoption has unit coverage, not live application qualification.

### macOS

Build selection is `darwin && cgo`. Security/CoreFoundation framework calls use
generic-password service/account attributes and `SecItemCopyMatching`,
`SecItemUpdate`, `SecItemAdd`, and `SecItemDelete`. Normal Get/Put/Delete queries supply
`kSecUseAuthenticationUIFail` and run inside a save/disable/restore guard using
`SecKeychainSetUserInteractionAllowed`. A desktop experiment showed that the
query-level option alone did not suppress the legacy file-keychain unlock dialog.
The guard executes entirely within one native call, restores the previous
interaction setting on both success and failure, and reports restoration errors
without returning credential bytes. Operations are serialized within this backend
so one cannot restore interaction while another query still relies on suppression.
Foreground `client setup` can retry a denied retained-key read with Keychain UI.
This requires a local macOS desktop terminal on the controller (even for `--ssh`
targets); `--dry-run`, `--quiet` and `--json` never request UI. Allow Once
permits setup to use that read directly; Always Allow permits future reads.
An open native dialog must be answered or dismissed in macOS.
Both the retry and explicit `Authorize` save, enable
and restore interaction under the same serialization guard; background callbacks
and ordinary Get/Put/Delete remain UI-disabled.
Interaction/authentication failures map to `ErrLocked`; other failures retain
only the numeric Security status. No subprocess receives credential bytes.

The current SDK warns that this UI-fail constant is deprecated in favor of
`LAContext.interactionNotAllowed`. It still compiles; release qualification must
verify the supported macOS baseline. CGO, Xcode Command Line Tools/SDK, and native
framework linking are required. `CGO_ENABLED=0` on macOS explicitly returns
`ErrUnavailable`, rather than silently producing a working-looking store.
Signing, binary replacement, and per-item application authorization must be
tested with the distributed executable. Keychain-unlock state alone does not
prove an item is readable by that executable.

Contexts are checked before synchronous Security calls. These APIs offer no
context cancellation once entered; the caller deadline is not a hard execution
deadline on macOS. No retry/authentication loop is implemented. A callback
supervisor may enforce a process deadline. Do not promise bounded native call
latency based solely on a Go context.

`OpenIsolated(parent)` supplies a disposable native fixture for standalone probes.
It returns `Isolated`, which embeds `Store` and adds `Reopen`, `Lock`, `Unlock`,
and idempotent `Close`. It creates a mode-0700 random directory beneath an existing
absolute parent and uses `SecKeychainCreate` with a random 256-bit password encoded
as canonical UTF-8 hex. The password stays in memory, is never passed in argv,
and is cleared on cleanup. No ACL or partition-list relaxation is performed.

Fixture reads/updates/deletes use a one-handle `kSecMatchSearchList`; adds use
`kSecUseKeychain`. `Reopen` uses `SecKeychainOpen` on the same generated path.
Lock/unlock/delete always receive that explicit non-null handle. Closed or invalid
fixture handles fail closed rather than falling through to the default store.
Lifecycle methods must not overlap store operations.

The fixture disables Security interaction **for the standalone process** for its
lifetime and restores the previous setting on cleanup; individual item queries
also carry UI-fail. It does not alter another process's interaction setting or
any existing keychain's lock state. Only one fixture per process is permitted.
The legacy `SecKeychain*` APIs also produce SDK deprecation warnings.

Metadata snapshots use `SecKeychainCopyDefault`, `SecKeychainCopySearchList`, and
`SecKeychainGetPath`, including an explicit representation of no default keychain.
They are compared after creation, reopen, and cleanup without printing paths.
Apple's public [StorageManager implementation](https://github.com/apple-oss-distributions/Security/blob/main/OSX/libsecurity_keychain/lib/StorageManager.cpp)
(`shouldAddToSearchList` and `created`) excludes custom keychains from automatic
default/search-list registration. The fixture uses `probe.keychain-db`, rejects
parent paths matching the implementation's login-keychain naming heuristic, and
never calls `SecKeychainSetDefault`.

If the OS nevertheless adds the created entry, cleanup filters only its exact
path from the **current** list. It rechecks that list immediately before setting
the filtered list; it never restores a stale snapshot. Unrelated changes cause
metadata verification to fail rather than overwriting them. The OS API offers no
atomic compare-and-set, so do not run the fixture alongside another process
editing keychain preferences. `Close` calls `SecKeychainDelete`, releases handles,
removes fixture files, and checks the original default/search metadata.

### Linux

Build selection is `linux`, with or without CGO. Uses the preselected
`github.com/godbus/dbus/v5` v5.2.4, no additional dependency. Each operation opens
and closes an authenticated D-Bus connection and Secret Service session.
`DBUS_SESSION_BUS_ADDRESS` must explicitly name Unix transport(s). TCP,
autolaunch, and missing session addresses fail closed. Authentication permits
EXTERNAL (OS peer credentials) only.

Secret Service `OpenSession("plain", variant(""))` is deliberately supported
only on this local authenticated bus. It protects neither against a compromised
same-user session nor a bus/service administrator; it is not end-to-end encrypted
transport. Provision a trusted user-owned bus and service. This choice avoids
adding a cryptographic dependency or claiming that D-Bus encrypts plaintext
session traffic.

Items have attributes `application=lilac`, `service`, and `account`.
`SearchItems` checks both unlocked and locked results; any matching locked item
returns `ErrLocked`. Ambiguous multiple unlocked items fail closed. Reads use
`GetSecret`; replacement uses `SetSecret`. New items use `ReadAlias("default")`,
check `Collection.Locked`, and call `CreateItem(..., replace=true)`. A missing
default collection is unavailable. The backend never creates collections,
calls `Unlock`, or invokes `Prompt`. A returned prompt path is `ErrLocked`.
Missing objects and locked/access-denied errors are distinguished; arbitrary
D-Bus error bodies are discarded. Operations have a ten-second internal context
cap, including authentication after connection establishment. Transport dialing
is performed by godbus and is not itself context-aware.

Unsupported hosts explicitly return `ErrUnavailable` from `Open`.

### Foreground authorization

From a local macOS desktop terminal, for an existing binding:

```sh
lilac credential authorize --binding ID
```

Choose **Always Allow** in the native dialog to authorize subsequent background
reads. **Allow Once** covers only that process. Passwords are entered only in the
system dialog. This command reads the active reference; it creates, rotates and
revokes nothing and returns no token. If setup has not created a binding, unlock
Keychain first and retry setup. The foreground deadline defaults to `2m` (maximum
`10m`); expiration cannot dismiss an already pending native dialog.

The shared native GUI fixture has verified Deny / Allow Once / Always Allow and
fresh-process approval persistence. The [signed RC upgrade test](../specs/credentials.md#macos-signed-upgrade-v010-rc1)
verified foreground recovery using the application command for a fixture-created
item. Full macOS application setup/UI E2E remains separate.
Linux users unlock through their desktop or Secret Service tools; a Linux
authorization UI is not implemented.

## Callback integration contract

The CLI implements:

```text
lilac credential get --binding <stable-id> --non-interactive
```

Resolve the binding's current active reference through a read-only registry
lookup, open the store, and get that reference. Emit only credential bytes to
stdout after the complete read succeeds. Fail nonzero with a redacted stderr
message and no credential output. Do not run migrations, discovery, Docker,
target reads, or key creation. Completed rotations change the active reference;
the callback command remains stable. Store failures propagate without a prompt
or plaintext fallback. Foreground diagnostics can direct users to their OS
credential manager; they do not unlock stores automatically.

The callback resolves `state.db` beside the path returned by the existing
configuration-root resolver: `--dir`, then `LILAC_HOME`, then `~/.lilac`.
It never opens or parses `lilac.yaml`. `--non-interactive` is required; `--json`
is rejected. Success emits the exact token bytes without a newline. Empty values,
invalid UTF-8, whitespace anywhere, and control characters (including NUL) are
rejected before any output. Registry and store errors are stable redacted messages;
underlying database, filesystem, and native error descriptions are not printed.
As with any stdout stream, an output-device failure can occur after a partial write.

`--timeout` defaults to `5s` and must be greater than zero and at most `30s`.
One worker performs path resolution, registry lookup, store opening and retrieval;
only the command's waiting goroutine can emit output after successful validation.
Timeout/cancellation returns an error with no token output even if the worker is
inside an uninterruptible native syscall. Go cannot cancel that syscall: in an
embedded invocation the worker may survive until it returns. The standalone CLI
exits on the error; the **process boundary** terminates outstanding work. An
external callback supervisor should also impose a process deadline (including
startup and stdout I/O). No OS unlock or authorization UI is requested.

### Minimal registry API

`internal/registry` uses `modernc.org/sqlite` v1.60.1 and exposes:

```go
type Active struct { KeyID string; Ref secrets.Ref }
func Initialise(ctx context.Context, path string) error
func ChangeActive(ctx context.Context, path, bindingID string, active Active) error
func Revoke(ctx context.Context, path, bindingID string) error
func ReadActive(ctx context.Context, path, bindingID string) (Active, error)
```

`Initialise` is an explicit setup/fixture operation: newly created directories are
0700 and the database is 0600; existing permissions are not changed. It creates
schema **2** or transactionally migrates schema **1 → 2**, including version
publication. Genuinely empty version-0 databases can be initialized/retried;
nonempty version-0 and unsupported versions are rejected. `ReadActive` accepts
schemas **1 and 2** without migration. Operational record APIs require version 2.

The active binding table maps IDs to key IDs, service/account references and a
revoked bit. Historical `binding_keys` references include managed ownership.
Version 2 also records client/target identities and locations, operation attempts,
attempt/success/verification timestamps, outcomes and pending cleanup, including
durable generation intent. It contains no configuration bodies or token values.

`ChangeActive` retains the key reference in `binding_keys` and publishes the
entire active reference in the same transaction, clearing revocation. Within a
binding, reusing a key ID with a different service/account pair returns
`ErrKeyIdentity` without changing either table. Re-publishing the same identity
is allowed. Historical references survive rotation and binding revocation for
later cleanup/revocation work. The application coordinates gateway/native cleanup
and retains pending records on partial failure. Setup stores the new native secret
before publishing it. Readers
observe an old or new complete reference; an in-flight read may still use the old
reference, so secret deletion/revocation needs later lifecycle coordination.
`Revoke` disables callback resolution without deleting the secret.

Readers URL-escape the SQLite filename, use `mode=ro` (not `immutable`), verify
the version within the read transaction, and close their handles. They never
create/migrate databases or directories. The registry uses rollback journaling;
WAL headers are rejected before opening SQLite to avoid shared-memory sidecars.
Writers must preserve rollback mode; concurrent external journal-mode changes or
database replacement are outside this API's contract. Busy/corrupt/inaccessible
databases fail closed. Missing bindings, revoked bindings, and unsupported schema
versions have distinct stable errors. No native store is opened on these errors.

Hermetic callback tests inject memory/fake stores through an internal constructor;
the public CLI always uses `secrets.Open` and exposes no backend selector. Native
success is covered by native probes and the recorded Linux application run;
macOS application UI qualification remains separate.

## Probe and hermetic verification

```sh
go test -race ./internal/secrets ./cmd/credential-probe
CGO_ENABLED=0 go test ./internal/secrets ./cmd/credential-probe
GOOS=linux CGO_ENABLED=0 go build ./internal/secrets ./cmd/credential-probe
go run ./cmd/credential-probe probe --memory --reads 100 --concurrency 8
go run ./cmd/credential-probe doctor
```

Mandatory tests use only memory and protocol doubles, including Secret Service
locked results and returned prompts. They never access a real keychain or bus.
`doctor` explicitly performs a random missing-item read, not a write or an
existing-credential read. Its success cannot prove write readiness or existing
item access authorization.

Only inside a disposable provisioned OS session:

```sh
go run ./cmd/credential-probe probe --allow-real-store-writes --reads 100 --concurrency 8
```

On macOS, prefer the explicit dedicated-keychain fixture instead of the real-store
write flag:

```sh
go run ./cmd/credential-probe probe --isolated-keychain \
  --isolated-parent /absolute/existing/probe-directory --reads 100 --concurrency 8
```

Supply `--isolated-parent /absolute/existing/probe-directory` for your own
disposable fixture workspace. The fixture flag authorizes
only generated-keychain writes and cannot combine with `--memory`, `doctor`, or
`--allow-real-store-writes`. It additionally verifies lock/get failure with no
returned value and unlock recovery. Deferred cleanup deletes the keychain even
when an item operation fails. Mandatory tests never create a native fixture.

The probe uses a cryptographically random service namespace and generated values.
It verifies put/get, replacement, delete, and missing behavior, and schedules
cleanup before the first write. Cleanup uses an independent context and failures
identify the generated reference for targeted removal. Abrupt termination can
leave a generated entry behind. It never reads actual user secrets or changes
global lock state. Writes are refused without the explicit flag.

Timing output covers the first read after reopening, repeated reads, and concurrent
reads. Reopening does **not** flush OS caches; this is not a cold-machine or
fresh-process callback measurement. Linux timings include session establishment
on every operation. Release E2E must additionally measure a separately launched
signed callback, lock/logout, binary upgrade, prompt frequency, and proxy cache
behavior. No broker or persistent credential cache is implemented.

### Standalone headless Linux evidence recipe

Run in a disposable Ubuntu VM/container, not a desktop session. Provision actual
session packages, not merely the Go executable:

```sh
sudo apt-get update
sudo apt-get install -y dbus dbus-user-session gnome-keyring libsecret-tools libglib2.0-bin
go build -o /tmp/lilac-credential-probe ./cmd/credential-probe
dbus-run-session -- sh -eu -c '
  root=$(mktemp -d)
  trap '\''rm -rf "$root"'\'' EXIT
  export HOME="$root/home" XDG_CONFIG_HOME="$root/config"
  export XDG_DATA_HOME="$root/data" XDG_RUNTIME_DIR="$root/runtime"
  mkdir -p "$HOME" "$XDG_CONFIG_HOME" "$XDG_DATA_HOME" "$XDG_RUNTIME_DIR"
  chmod 700 "$root" "$HOME" "$XDG_CONFIG_HOME" "$XDG_DATA_HOME" "$XDG_RUNTIME_DIR"
  printf "%s" "generated-fixture-password" | gnome-keyring-daemon --unlock --components=secrets
  gdbus call --session --dest org.freedesktop.secrets \
    --object-path /org/freedesktop/secrets \
    --method org.freedesktop.Secret.Service.ReadAlias default
  /tmp/lilac-credential-probe doctor
  /tmp/lilac-credential-probe probe --allow-real-store-writes
'
```

Check that `ReadAlias` returns a real collection path rather than `/`. Distribution
daemon startup/default-alias behavior must be verified by the E2E provisioner.
Keep the daemon lifetime within the disposable session and ensure its process
exits during teardown. Test absent-service, isolated-collection locking, and
session termination separately there. The isolated Python wrapper was exercised
on Ubuntu in the [Linux native verification](../specs/credentials.md#linux-native-verification-2026-10-15); this shell recipe was not separately qualified.
