<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Separate-process macOS Keychain fixture

Opt-in helper for a desktop-driven production credential callback test. Build
on macOS 14+ with cgo and the Security/CoreFoundation SDK frameworks:

```sh
go build -tags=e2e -o "$HELPER" ./tests/e2e/keychain-fixture
go build -o "$READER" ./cmd/lilac
```

`HELPER` and `READER` are different executables. Provision after signing the
reader, if testing an explicit signature. No signing certificate is required
for the ordinary local-build baseline. Tests and the helper are excluded from
ordinary builds. The legacy file-keychain APIs emit SDK deprecation warnings;
they are necessary here to exercise the production file-keychain backend.

## Controller protocol

```text
keychain-fixture controller --root ABS --reader ABS
```

The driver precreates an **empty, current-user-owned, private (0700), canonical
absolute directory** whose basename starts with `lilac-e2e-keychain-` and has a
nonempty suffix. Resolve symlinks, including macOS `/var` → `/private/var`, before
passing paths. The reader must be a canonical absolute regular executable.
Keep the root and its ancestors stable while the controller runs. The directory
marker is an accident-prevention check, not protection against a malicious
process running as the same user.

The controller creates `fixture.keychain-db` (0600) and `state/state.db` using
the production registry APIs. SQLite may transiently create its rollback journal
inside `state`; it is closed before readiness. It generates independent random
password/token values in memory, creates a service `lilac-e2e-keychain-UUID`,
uses account `generated`, and installs an explicit decrypt ACL trusting **only
the reader executable**. The binding and key identity equal the service.

The first stdout line is JSON (additional metadata fields are intentional):

```json
{"ok":true,"os_status":0,"default_unchanged":true,"search_restored":false,"keychain":"ABS/fixture.keychain-db","dir":"ABS/state","binding":"ID","service":"lilac-e2e-keychain-UUID","account":"generated","sha256":"EXPECTED","password":"GENERATED_FIXTURE_PASSWORD"}
```

The token is never emitted by the helper. The initial password field is the
only password output: the driver must remove it before reporting/logging, keep
it in memory, and reveal it only at an explicit console step gate if needed for
a desktop dialog. No password or token is accepted via argv or written to a
separate file. Native Keychain stores the fixture item encrypted as usual.

One request per stdin line, at most 4095 bytes excluding newline:

```json
{"op":"lock"}
{"op":"unlock"}
{"op":"check-password","password":"CANDIDATE"}
{"op":"status"}
{"op":"cleanup"}
```

Each produces one JSON line with `ok`, optional safe `code`, native `os_status`
when applicable, and `default_unchanged`/`search_restored` when a snapshot is
available. While active, `search_restored:false` is normal: the fixture entry is
present. `status` checks metadata; it does not read an item or unlock anything.
Successful cleanup reports both booleans true. `cleanup` is idempotent and keeps
serving requests; `status` after cleanup returns the cached cleanup result,
and subsequent lock/unlock/check-password requests fail with `closed`.

`check-password` requires a JSON string `password` (including the empty string);
missing, null, and non-string values are invalid. A password field on any other
operation and unknown fields are rejected with `invalid_request`. The controller
locks **only its owned fixture** before trying `SecKeychainUnlock` with the supplied
bytes and `usePassword=true`; testing an already-unlocked keychain is insufficient.
It then unlocks with its retained original password even if the lock or candidate
unlock failed. Restoration failure returns `ok:false,code:"restore_failed"` with
the restoration OS status, rather than an apparent negative-control success.
Security UI remains disabled throughout; no GUI worker is involved.

Typical active-fixture responses (no candidate password is echoed):

```json
{"ok":false,"code":"auth_failed","os_status":-25293,"default_unchanged":true,"search_restored":false}
{"ok":true,"os_status":0,"default_unchanged":true,"search_restored":false}
```

Before **any GUI prompt**, the Python driver must send a fixed clearly wrong
string, such as `clearly-wrong-fixture-password`, and require `ok == false` and
`code == "auth_failed"`. Next it must send the **exact password retained in memory
from readiness** and require `ok == true`. Require unchanged-default metadata for
both responses. Record only booleans such as `wrong_password_rejected` and
`disclosed_password_verified`; abort desktop steps if either check fails. Do not
log requests, password strings, or the readiness password. This validates the
disclosure/transport path independently of desktop cancellation or typing issues.
Temporary request byte buffers are cleared best effort; Go JSON/string internals
can retain copies until garbage collection, so this is not guaranteed erasure.

Run the unmodified production callback in separate processes:

```text
lilac credential get --dir ABS/state --binding ID --non-interactive
```

The callback retains its production UI-deny behavior. Capture its stdout only
in driver memory and compare its exact SHA-256 with `sha256`; the production CLI
does not append a newline. Do not include the callback output in reports.

The controller disables Security UI process-wide. Lock/unlock use only its
private keychain handle and the in-memory password. It does not change the
default keychain or access items/lock state in other keychains. Only default
and search-list path metadata is read outside the fixture.

Search-list updates re-read the current **user-domain** list, preserve other
entries, and add or remove only the exact fixture path. Creation can automatically
insert that path; the helper normalizes it without duplicates. Implicit entries
from common/system domains are not rewritten. Before each read, the controller
switches its process-local preference-domain selector away from and back to
the user domain. This forces Security's otherwise stale process cache to reload;
it does not change any domain's default keychain or search list. Verification
checks user-domain default/list metadata, including the relative order and
content of all nonfixture entries plus exactly one fixture entry. Cleanup never
restores an old list wholesale. Unrelated concurrent edits are preserved and
cause `ok:false,code:"metadata_changed"` when the final snapshot differs.
There is no atomic Security search-list compare-and-swap: a second read guards
the update, but an external writer racing the final API call remains a platform
limitation. Avoid concurrent search-list writers during a desktop run.

Cleanup deletes the owned keychain (and its item), detaches its search entry,
and clears the retained password buffer. It leaves the registry, root, and
binaries for the driver. EOF, SIGINT, SIGTERM, SIGHUP, and SIGPIPE trigger
controller cleanup. EOF/signal cleanup failures cause a nonzero exit; use an
explicit `cleanup` request for its JSON evidence before closing stdin. If
detach/delete fails, the controller retains its handle for a cleanup retry.
SIGKILL/process crashes cannot run cleanup; keep the controller alive until the
driver has received cleanup evidence. Startup failure also attempts cleanup.
If another actor makes the fixture the default keychain, deletion is refused
rather than implicitly unsetting that default.

## Independent read worker

```text
keychain-fixture read --keychain ABS/fixture.keychain-db --service lilac-e2e-keychain-UUID --account generated [--allow-ui]
```

Before any Security call, the worker validates the private canonical marked
root, exact filename, current-user-owned private regular file, canonical UUID
service namespace, and exact account. Its native query is scoped to that
keychain only. It does not change ACLs or lock/unlock any keychain.

By default both process-wide Security interaction and query interaction are
disabled. `--allow-ui` enables interaction **only in that worker**. The fixture
binary is not on the explicit trusted-reader decrypt list; being the item
creator does not grant its worker a successful noninteractive decrypt in the
verified baseline. Only a separately gated desktop run should use `--allow-ui`
to observe Deny / Allow Once / Always Allow and any password requirements.
Always Allow can change subsequent worker behavior through the user's native
approval. The driver owns timeouts and process termination; workers retain
normal signal termination, including while native UI is pending. Never run the
UI-enabled worker as an unattended/SSH probe.

Worker stdout is a single JSON object, for example:

```json
{"ok":false,"code":"auth_failed","os_status":-25293}
{"ok":true,"sha256":"DIGEST","os_status":0}
```

Only success includes `sha256`. Failures exit nonzero and never include raw
native error text, token, or password. `os_status:0` on validation/unsupported
failures means no Security call was made; inspect `ok` and `code`. Native safe
codes are `interaction_denied`, `auth_failed`, `user_canceled`, `not_found`, and
`security_failed`; metadata mismatches use `metadata_changed`.

## Verification

```sh
go test -tags=e2e ./tests/e2e/keychain-fixture
CGO_ENABLED=0 go test -tags=e2e ./tests/e2e/keychain-fixture
```

All tests use a fake native boundary: protocol, malformed input, cleanup on
EOF/cancellation/failure, reference validation, UI opt-in forwarding, redacted
responses, password dispatch/negative control/empty input/invalid fields and buffer
clearing, and real disposable registry initialization. No test invokes Security
or opens a real keychain. Non-Darwin/non-cgo builds use an unsupported stub.

Verified with real separate processes on macOS: two
production reads matched the expected digest; the independent no-UI worker
failed with `auth_failed` / `-25293`; locking produced a production failure with
empty stdout; unlocking restored a matching read; repeated cleanup succeeded;
external default/search-list metadata matched its pre-run snapshot. Only
`state/state.db` remained under the fixture root after cleanup. Real EOF and
SIGTERM-while-locked cleanup also removed the keychain and restored metadata.
With two overlapping controllers, cleanup preserved the other fixture's entry,
reported `metadata_changed` against each now-outdated baseline, and restored
the original external metadata after both fixtures were removed. GUI approval and
same-identifier reader replacement are desktop-driver scenarios, not claims of
this noninteractive baseline. macOS 14 was not separately exercised.
