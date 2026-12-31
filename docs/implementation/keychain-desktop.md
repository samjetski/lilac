<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Desktop Keychain probe

For outcomes and release limits, see the [Keychain evidence](../specs/credentials.md#macos-production-callback-and-ad-hoc-replacement).

Run from a **local macOS desktop Terminal**, logged in as the console user:

```sh
python3 scripts/keychain_desktop.py
```

Requires Python 3.10+, macOS (the fixture targets macOS 14+), Go with cgo and
the macOS SDK, and `codesign`. No signing certificate is required. Interactive
mode checks real stdin/stdout TTYs, absence of `SSH_CONNECTION`, and console UID.
Do not run GUI approval over SSH. Press **Enter before each numbered operation**;
type **q** at a gate or observation prompt to abort and attempt native cleanup.
After each operation, record what appeared on the desktop, or Enter for no note.
On an operation failure (including a worker timeout), the driver displays the
safe result and collects observations **before cleanup**, saving failed-step
metadata and notes. Ctrl-C, q, or EOF abort immediately without another observation
prompt. Ctrl-C and SIGTERM also attempt cleanup. Emergency cleanup is not gated.

If Apple's `python3` is older than 3.10, use the installed Homebrew interpreter:

```sh
PATH="/opt/homebrew/bin:$PATH" python3.13 scripts/keychain_desktop.py
```

The report directory is printed before work and again at the end. By default it
is a generic private temporary directory. To choose an existing parent:

```sh
python3 scripts/keychain_desktop.py --output-parent /tmp
```

Paths are canonicalized (including macOS `/var` symlinks). The output directory,
scratch directory, fixture root, and binary directory are private (0700).
The initially empty `lilac-e2e-keychain-*` fixture root and binaries are siblings.
Reports are atomically replaced with mode 0600. `report.json` contains whitelisted
results, exit codes, timing, digest matches, known native codes/statuses, metadata
checks, and your notes. Build/sign diagnostics and callback output are suppressed.
No callback token or controller password is written to the report. The generated
fixture password is printed automatically **before the Enter gate for steps 13
and 14**. Copy that exact value for the fixture dialog; it is not your macOS login
password and changes on each run. There is no separate `reveal` prompt. Step 12
requires only Cancel/Deny and displays no password. Headless mode never displays
it. Console display is not logged by the driver (avoid terminal recording), and
the password is redacted if typed into notes. Enter notes about prompts/actions,
not passwords. The report records that the Allow-step password was displayed.

Before reaching those gates, step 2 verifies the displayed password against the
native keychain and confirms that a deliberately wrong password is rejected.
Each check first locks only the disposable keychain, then restores it to unlocked
state with the retained correct password. A failed verification stops the run
before any GUI read; the report contains only verification booleans.

## Sixteen stable steps

Every operation below has its own Enter/q gate. Step 4's gate covers five reads;
steps 6, 7, 13, and 15 explicitly group their related operations.

| Step | Operation and expected behavior |
| --- | --- |
| 1 | Build actual `./cmd/lilac` twice using `-ldflags '-X main.version=keychain-probe-v1'` and `v2`. Sign both ad-hoc with identifier `dev.lilac.keychain-probe.reader` and `--timestamp=none`. Build `-tags=e2e ./tests/e2e/keychain-fixture`; sign it ad-hoc with a different identifier. Verify signatures and distinct reader hashes, then atomically copy v1 to the current path. |
| 2 | Start the controller, provision the disposable keychain/registry and ACL-trust **only the current reader**. Verify a wrong-password negative control, then the exact password that will be displayed. Default keychain must remain unchanged. |
| 3 | Fresh production credential callback: succeeds, exact SHA-256 matches, no UI. |
| 4 | Five callbacks in separate processes: all succeed and match. |
| 5 | Callback with a new session and closed stdin: succeeds. This is **not a real OS login**. |
| 6 | Lock only the fixture, then callback: exit 1, empty stdout, recognized authorization-required stderr. |
| 7 | Controller unlocks only the fixture with its retained password; callback succeeds. |
| 8 | Atomically replace current reader with v2 at the **same path**, changed hash, same signing identifier. Observe matched success or recognized authorization denial; neither is assumed. Unexpected failures stop. |
| 9 | Restore v1 at the current path; callback succeeds. |
| 10 | Copy identical v1 bytes to another path and verify the copy's hash; observe callback outcome without assuming denial. |
| 11 | Independent helper worker, no UI: expected denied. |
| 12 | New worker with `--allow-ui`: choose **Deny**, expected denied. |
| 13 | New worker with `--allow-ui`: choose **Allow** (once), expected success. Under the same gate, immediately run a fresh **no-UI worker** and record its result separately. If it succeeds, approval already persists before step 14; Allow Once isolation is **not established**. Either recognized denial or matched success permits continuing. |
| 14 | New worker with `--allow-ui`: choose **Always Allow** if prompted, expected success. Record the actual dialog **or absence of a dialog**, considering the step 13 persistence observation. Approval may change the item's worker ACL. |
| 15 | Fresh no-UI helper worker: desktop mode records whether approval persists. Original production reader must still succeed. Headless mode **requires denial**; worker success stops the run as a failed baseline. |
| 16 | Request native cleanup; verify default unchanged and search list restored. Remove scratch only with explicit successful cleanup evidence; keep report. |

The GUI dialogs belong to the **test helper's interactive worker**, not the
production CLI. The production callback always uses `--non-interactive` and
retains production Security UI-deny behavior. Its exact stdout bytes are hashed
in memory, with no newline stripping. Worker success is also digest-verified.
Record missing dialogs and password requirements as observations; do not infer
that a production callback can display these dialogs.
Helper approval persistence does not qualify production-reader upgrade behavior.

For every production callback, including replacement/relocation observations,
only exit 0 with the exact expected digest or exit 1 with empty stdout and the
recognized `Error: credential store requires foreground unlock or authorization`
stderr is a valid outcome. Denial records `known_code: auth_required`, never raw
stderr. Wrong successful bytes, signals/crashes, other exit codes, and unknown
errors stop the run rather than being classified as authorization denial.
The known callback deadline error is recorded as `callback_timeout` while still
failing the step; it is not accepted as an authorisation denial. A prompt during
step 6 is unexpected: choose Cancel/Deny, record the dialog and named application,
and let cleanup finish if the run stops. The backend now suppresses legacy
file-keychain unlock UI in addition to the query-level UI option; the subsequent
desktop run confirmed the expected timely failure at step 6.

Workers with UI have a 180-second timeout, callbacks and no-UI workers 15 seconds,
controller startup/responses 30 seconds. Build/sign commands have 180 seconds each.
A failed required baseline stops the experiment and attempts cleanup. Replacement
and relocation are observations, not required denials. A timeout or partial
controller response invalidates protocol synchronization; the driver closes stdin
to trigger native cleanup rather than mistaking a late response for cleanup proof.
After 30 seconds it sends SIGTERM and waits another 30 seconds, never SIGKILL.

Credential tests do not read, create, or delete login-keychain items. Optional
certificate signing uses the explicitly selected existing signing key and may
ask for its authorisation in step 1. The controller reads only
default/search metadata outside its fixture and temporarily adds its own search
entry, preserving other entries. Avoid concurrent search-list changes: native
updates are not atomic compare-and-swap. If cleanup fails or cannot be verified,
the driver retains scratch (including any remaining encrypted keychain) and
**does not claim restoration**, even if EOF cleanup later succeeds. Keep the
reported directory for investigation. Do not delete a still-attached keychain
or kill a still-cleaning controller. See the
[helper protocol and cleanup details](../../tests/e2e/keychain-fixture/README.md).

## Explicit headless run

```sh
python3 scripts/keychain_desktop.py --headless
```

This permits unattended/SSH baseline testing on actual macOS, never calls
`input`, and **skips all UI-enabled workers (12–14)** while preserving numbering.
Step 15 enforces no-UI denial plus original reader recovery. Headless runs use
ad-hoc signing only: `--headless --sign-identity` is rejected before any work,
because accessing a certificate's signing key can itself trigger UI.

## Existing certificate comparison and limits

```sh
python3 scripts/keychain_desktop.py --sign-identity 'EXISTING CERTIFICATE IDENTITY'
```

This comparison is **local-desktop-only**: signing-key access may prompt even
during step 1. It cannot be combined with `--headless` or run over SSH.
It uses an already available signing certificate for both reader versions;
the helper remains ad-hoc. It does not create, import, or trust signing identities.
An unavailable identity fails step 1. Without this option, the stable-certificate
case is explicitly `not_run`. With it, the report records completion or failure
of the requested case, not a claim about all software upgrades.

Ad-hoc signing with a shared identifier does **not** qualify stable certificate
upgrade behavior. This experiment does not qualify OS logout/login, reboot,
OS upgrade, production release signing, or arbitrary ACL migration. A detached
Unix session is only a process/session test. GUI outcomes vary by macOS release
and existing native approval state; record observations rather than generalizing.

Portable unit checks (no actual Keychain calls):

```sh
python3 -m unittest discover -s tests/infra -p 'test_*.py'
```
