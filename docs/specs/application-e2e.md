<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# LiteLLM gateway and client qualification

[Reproduction and cleanup](../implementation/application-e2e.md). The results and limitations below describe the recorded runs.

## Result: native Linux local + real-SSH application flows passed

The focused recovery pass verified both the minted-key and never-minted-key
crash cases against the live fixture gateway. Local and SSH client and protocol
checks also passed. The agent and full lifecycle results come from the earlier
full run on 2026-10-16; those checks were not repeated for the cleanup fix.

The gateway used actual CLI-generated configuration, credentials, stable Compose
identity, and pinned LiteLLM/PostgreSQL images. The deterministic upstream and SSH
target used the pinned Ubuntu fixture Dockerfile already in `tests/infra/ssh`.
No paid provider was contacted.

The latest fixture advertised a native 131072-token context, which Lilac propagated
into both generated client configurations. All gateway, client, lifecycle, and
cleanup runners were invoked with deliberately hostile inherited `COMPOSE_FILE`,
`COMPOSE_PROJECT_NAME`, and `COMPOSE_ENV_FILES` values pointing outside the fixture.
The owned project alone was deployed, probed, and removed.

The full fresh-fixture run passed the following checks:

| Check | Live result |
| --- | --- |
| Native init with supplied YAML; rerun preserves unknown native field, custom Compose, and `.env` bytes | Passed |
| Gateway readiness | Passed |
| Atomic native YAML replacement, reload, exact staged bytes, unchanged DB container ID | Passed |
| `.env` metadata update and apply recreate LiteLLM, preserve DB container ID | Passed |
| Gateway start/apply/reload/stop/restart dry runs preserve files and container IDs | Passed |
| No-change apply preserves file bytes, mtimes, inodes and container IDs | Passed |
| Stop removes containers but retains DB volume; status reports not ready | Passed |
| Start and restart preserve validity of a key created before shutdown | Passed |
| Local and SSH client dry runs preserve registry bytes, target files/mtimes/inodes, and DB key count | Passed in both lanes |
| First setup merges source settings and text, preserves unrelated target fields, sets model/context | Passed in both lanes |
| Native Secret Service storage and fresh-process `credential get` match generated token | Passed in both lanes |
| Repeat setup reuses the key, writes no target files, creates no gateway key | Passed in both lanes |
| List, inspect by ID prefix and target, live redaction, successful-operation metadata | Passed in both lanes |
| Generated ordinary Claude settings drive actual `/v1/messages` through LiteLLM to deterministic upstream | Passed in both lanes, before and after rotation |
| Explicit rotation creates a distinct working key, deletes managed prior key, rejects old key, updates native callback | Passed in both lanes |
| Failed target-auth preflight writes no target files and cleans up newly minted key | Passed in both lanes |
| Final key deletion and isolated native-store session teardown | Passed |
| Official Claude Code 2.1.296, one-turn agent response using unchanged generated settings | Passed on local Linux lane |
| Real-process crash after minting, durable intent, concurrent busy rejection, explicit resume and exact-alias orphan cleanup | Passed on local Linux lane |
| Portable ownership/Compose-selection and protocol contract tests | 12 passed on macOS and native Linux |

Every client CLI call was a separate process sharing the same private native bus.
The SSH lane used a real sshd container, fresh user and host keys, strict host-key
verification, and an invocation-specific SSH config. The controller probed the
host loopback port; the SSH target used the Compose gateway hostname. No developer
private keys or ordinary client settings were used.

**Not covered:** Claude agent-binary execution inside the SSH target container,
macOS production client setup/UI authorization, and external-token adoption.
The local Linux lane now includes real agent-binary coverage; the SSH lane has
generated-settings protocol coverage.

### Real crash/recovery evidence

`application_recovery.py` starts a bounded loopback-only forwarding proxy for the
controller's `--probe-url`. The target-visible gateway URL stays unchanged. After
ordinary setup has published key A, the test starts a separate real CLI process
with `--create-key`. The proxy forwards exactly one `/key/generate` to the live
gateway, retains key B only in memory, signals that minting completed, and holds
the response so the CLI cannot store or publish B.

The test reads the SQLite registry read-only and confirms an unresolved
`inflight_generation` intent was already durable, with the exact alias, service,
and account matching the minted request. It then proves:

1. Concurrent `--resume` fails with the root-lock busy diagnostic; registry bytes
   and target files are unchanged.
2. Killing only the owning CLI releases the flock. B is still valid upstream.
3. Ordinary retry refuses the pending operation and explicitly directs `--resume`.
4. `--resume --dry-run` plans reuse of A without changing registry bytes, target
   files, or gateway key count.
5. Real `--resume` succeeds, reuses A, and sends exactly
   `POST /key/delete` with `key_aliases: [persisted-exact-alias]` through the proxy.
6. B now returns HTTP 401/403, A returns HTTP 200, target files are not rewritten,
   and both registry and inspection report zero pending cleanup.

Observed counts: **1 key before mint, 2 while held, 1 after recovery**; one held
mint, zero resume mints, exact-alias deletion HTTP **200**, zero pending cleanup.
The proxy is shut down and the killed child is reaped even if an assertion fails;
the outer client fixture retains in-memory cleanup responsibility for B.

Additional native API observations: `key_aliases: []` returned **422** and a
unique nonexistent alias returned **404**, without affecting A or the key count.
In the full run, `Gateway.DeleteKeyAlias` treated 404 as an error, so absent-key cleanup
was flagged for follow-up. The next revision added an authenticated absence check;
its successful real-CLI validation is recorded below.

### Final focused absent-alias recovery pass

`application_recovery.py` now executes both variants consecutively against the
same controller, private native session, published key A, and fresh gateway:

| Variant | Forwarded generation requests | Key counts before/held/recovered | Alias delete | Absence search | Pending cleanup |
| --- | --- | --- | --- | --- | --- |
| Kill after actual mint, before response delivery | 1 | 1 / 2 / 1 | HTTP 200 | Not needed | 0 |
| Kill before forwarding generation | 0 | 1 / 1 / 1 | HTTP 404 | Authenticated HTTP 200, explicitly empty | 0 |

For the second variant, the proxy signals when `/key/generate` arrives but never
forwards it, including after release. The test confirms the durable intent already
exists, rejects a concurrent resume as busy without resetting state, kills only
the CLI, and checks ordinary retry requires `--resume`. Dry resume changes nothing.
Real resume reuses A, makes no generation request, and follows the alias-delete
404 with exactly:

```text
GET /key/list?search=<persisted-exact-alias>&return_full_object=true&size=1
```

The real API's response had fields `current_page`, `keys`, `total_count`, and
`total_pages`; `keys` was a list of length **0**, and `total_count` was integer **0**.
The proxy verified the exact search parameters and an authentication header without
recording its value. Resume cleared the intent, inspection showed no pending
cleanup, A still authenticated, and generated target files were unchanged. Neither
variant minted any additional key during resume. No secret tokens or key objects
are included in the evidence output.

This run also passed native init/rerun preservation, gateway startup, reload/staged
bytes and DB identity, environment apply, and the complete local/SSH client runner
(dry runs, callbacks, no-op reuse, inspections, generated-settings Messages requests,
rotation and failed-preflight cleanup). It used the 131072-token native fixture
context and hostile inherited Compose selectors. The optional agent was deliberately
not invoked; its earlier smoke remains the agent evidence. Twelve portable
contract tests passed locally. All new fixture resources and native sessions were
cleaned up after the live run.

## Earlier software-QEMU blocker (superseded by native passes)

Under software emulation, PostgreSQL became healthy, but the pinned LiteLLM container exited during Prisma
migration with a Node/V8 fatal check:

```text
Check failed: it->second.Size() > offset.
v8::internal::ThreadIsolation::StartOfJitAllocationAt(unsigned long)
```

The first outer invocation timed out after 20 minutes without gateway readiness.
A fixture-only `NODE_OPTIONS=--jitless` retry failed because Prisma requires
WebAssembly (`ReferenceError: WebAssembly is not defined`, Node.js v26.11.1).
That unsuccessful workaround is not in the runner. The full run passed with native Docker.
