<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# SSH and Docker Sandboxes: integration evidence

These are historical observations of the versions named below. The v2 kit experiments are not instructions for deploying current v3 kits. See the [harness procedures](../implementation/e2e.md) to reproduce them.

## Production sandbox contract (v3 kits, sbx 0.55)

The scoped service is per kit. The guest presents a public sentinel to an HTTPS
gateway; the host callback checks the sandbox incarnation before returning the
retained credential. A same-name replacement has a different UUID and needs a
fresh grant. Activation and native streaming have been exercised with this
path; that evidence does not make `sbx exec` a read-only diagnostic operation.
On 0.55, `exec` starts a stopped sandbox and has no atomic `--no-start` flag.
A preceding state check cannot rule out a concurrent stop. See the
[doctor design](../implementation/doctor-design.md) for how Lilac reports this,
and the [operator procedure](../usage.md#docker-sandboxes-sbx) to set up a kit.

### Static contract and initial runtime blockers

The public authoritative v2 tree checked at commit
[`358a89d1cda7f47b37a5a4b60b2ce63be4eab818`](https://github.com/docker/sbx-kits-contrib/tree/358a89d1cda7f47b37a5a4b60b2ce63be4eab818)
contains no JSON Schema. Its normative
[`SPEC-v2.md`](https://github.com/docker/sbx-kits-contrib/blob/358a89d1cda7f47b37a5a4b60b2ce63be4eab818/spec/SPEC-v2.md)
names the Go parser/validator as authoritative. The portable implementation
checks its own closed emitted subset against those documented structures;
this is not advertised as full upstream-schema validation. Tests cover the
mixin restrictions, scalar `requires.agent`, explicit inject header/format,
matching policy/binding resource, user-1000 install hook, secret absence,
path/quote handling, and prepared-vs-verified distinction.

`doctor sbx`, `up sbx`, and `run sbx` return nonzero with blockers. They do not
simulate creation or register grants/secrets. No credentials are required to
run preflight. Provision the CLI explicitly using the
[current installation guide](https://docs.docker.com/ai/sandboxes/install/), then
check `sbx version`; installation alone does not remove this lane's contract
blocker.

Public sources checked:

- [Kits v2](https://docs.docker.com/ai/sandboxes/customize/kits-v2/): schema 2 is
  supported from sbx 0.36; mixins use `schemaVersion: "2"`, `kind: mixin`,
  `credentials`, `permissions.network`, and `setup.install`/`setup.files`.
  `sbx kit validate <path>` and `sbx create <workload> <workspace> --name <name>
  --kit <path>` are documented. Built-in agent names select v2 kits.
- [Kits v3](https://docs.docker.com/ai/sandboxes/customize/) and the
  [authoritative specification](https://github.com/docker/sandbox-kit-spec): v3
  requires sbx 0.45+, capability declarations and a v3 workload. V2 and v3 cannot
  be mixed.
- [Credentials](https://docs.docker.com/ai/sandboxes/configuration/credentials/):
  `sbx secret set <service> --sandbox <name>` stores a scoped secret;
  `--command '<absolute helper>' --refresh on-demand` is a documented dynamic
  source. Commands print the credential to stdout. The daemon executes them
  from a fresh temporary directory. The default dynamic-source cache is 55
  minutes. `sbx secret rm <service> --sandbox <name>` removes that scoped entry;
  a global entry can then become a fallback.
- [Network policy](https://docs.docker.com/ai/sandboxes/governance/concepts/):
  exact host:port resources and organizational policy precedence are explicit.
  Kit/local allows do not override organization restrictions.

For clarity, this is the **documented v2 service declaration shape** used by the
generator (which also emits affinity and setup fields). The domain is an example,
not a claim about localhost mapping:

```yaml
schemaVersion: "2"
kind: mixin
name: lilac-inference-fixture
credentials:
  - service: lilac-inference-fixture
    apiKey:
      name: FIXTURE_API_KEY
      proxyManaged: true
      inject:
        - domain: gateway.example.test
          header: Authorization
          format: "Bearer %s"
permissions:
  network:
    allow: [gateway.example.test]
```

Third-party credential bindings separately authorize the service/mechanism/
domains in `~/.config/sbx/credentials.yaml`; they do not hold secret values.
The public example shape is:

```yaml
bindings:
  lilac-inference-fixture:
    apiKey:
      domains: [gateway.example.test]
```

Unattended creation can start with a missing required credential and only a
warning; successful creation is **not** proof of injection. The harness does
not write that global binding file. Current docs also warn that Linux sbx can
fall back to a plaintext permissions-protected file when Secret Service is
absent; that is not an acceptable substitute for lilac OS-store E2E.

At the initial preparation-only stage, the blockers were: no installed/runtime-verified sbx release here; no
verified guest `host.docker.internal` → host `localhost:<port>` policy and
credential-domain mapping; no demonstrated unattended binding isolation;
no observed scoped-secret deletion/global-fallback behavior; and no verified
per-run isolation of daemon/config/OS-store state. A future lane must establish
these before claiming kit setup, secret absence in the guest, or proxy inference
success. Use a run-specific service name and fixture virtual key, never provider
credentials. Base-kit managed client files also need supported generation hooks
(for example `OPENCODE_CONFIG`), rather than being overwritten by a mixin.

### Validation record

On macOS, All **36 portable tests passed** with Python 3.13, including pure sbx
preparation, JSON guest setup, and isolated native-probe command wiring;
`doctor ssh-ubuntu`, `doctor ssh-macos`, and `doctor sbx`
returned exit 2 when their prerequisites were unavailable.

Native Linux validation (2026-10-15):
The unmodified `up ssh-ubuntu` → `run ssh-ubuntu --inventory <returned inventory>`
→ `down --inventory <same inventory>` sequence exited 0 throughout:

- Real Compose health checks, LiteLLM readiness/model catalogue, and verified
  OpenSSH/Python target preflight passed with the [harness image pins](../implementation/e2e.md#imageversion-selection).
- SSH protocol probe passed catalogue, deterministic inference, invalid-key
  rejection, and virtual-key deletion followed by rejection after revocation.
- Unprivileged container Secret Service smoke passed store/read/clear in its
  private session; `native_credential_probe: not-run`.
- Exact-project teardown passed. Post-down label queries found no project
  containers, networks, or volumes; no pending virtual-key file remained.
  No global prune was used.

No runtime failures or code fixes were needed. This is infrastructure/protocol
evidence, not application E2E, macOS attach, native Go credential-backend, or sbx
evidence. The sbx lifecycle was not attempted in this run.

### Live macOS attach and target helper (2026-10-15)

The harness selected a supported target Python explicitly over SSH.

- `up ssh-macos`, `run ssh-macos`, and exact-inventory `down` all exited 0.
- Verified SSH and loopback reverse forwarding passed catalogue, deterministic
  inference, invalid-key rejection, and rejection after virtual-key revocation.
- The real embedded helper passed merge, unrelated field/file preservation,
  no-op byte/inode/mtime stability, prehash mismatch without mutation, 0600/0400
  modes, and disposable-directory cleanup over SSH. Tested helper SHA-256:
  `9fdca922dc498157238c14e2ab547e3de56f28ac62c4f41228585bbe44ffd76e`.
- Temporary SSH access and fixture resources were cleaned up after the run.
- All 38 portable tests passed on macOS Python 3.13 and Ubuntu Python 3.14.

This covers infrastructure/protocol and the target helper, not full application
E2E, client setup orchestration, or macOS credential storage.

### Offline sbx CLI check (2026-10-14)

Downloaded the official [v0.48.0 release](https://github.com/docker/sbx-releases/releases/tag/v0.48.0)
`DockerSandboxes-darwin.tar.gz` into an isolated temporary tree. Its SHA-256
matched the GitHub release asset metadata:
`4036e2c1a9d8b3fd188e06df6e0631d7e63040df5b1447322209cd7673a501bc`.
The archive has an arm64 CLI; the complete app passed
`codesign --verify --deep --strict`. No package installation was performed.

With temporary HOME/XDG/TMPDIR paths, preserved PATH, closed stdin, and a
per-process macOS sandbox denying network access, child-process spawning and
writes outside that tree:

- `sbx --version` exited 1 (`unknown flag: --version`). `sbx version` exited 0:
  `sbx version v0.48.0 5caf923e0587d376848f6f388eca3e0f5ca00e2d`.
- `sbx --help` and `sbx kit validate --help` exited 0. The latter accepts a
  local directory and `--format json`.
- Generated an unmodified v2 fixture using `scripts/e2e.py --root <temp>/fixtures
  prepare sbx --gateway-url http://gateway.example.test:44000/v1
  --policy-resource gateway.example.test:44000 --sbx-executable <temp-cli>`.
  `sbx kit validate <generated-kit> --format json` exited 1 with
  `error: not signed in to Docker` and `try: sbx login`.
  An analytics warning also reported that spawning `/usr/sbin/ioreg` was denied.

**Authoritative schema validation remains blocked by sign-in; no fixture
validation verdict was returned.** No login, daemon/VM, sandbox creation,
credential registration, or host-global configuration/grant change was performed.
The generated operations remain pending. This records an actual CLI version,
not runtime compatibility, guest setup, credential injection, or inference
evidence. Harness preflight and newly generated operation plans use `sbx version`,
with portable regression assertions for the exact argv. Regenerate older plans
before a live run.

### Live sbx callback, cache and rotation (2026-10-15)

Real sbx v0.48.0 on an authorized Linux host passed the three protocol gates:
proxy injection, callback refresh/cache behavior, and active-key rotation with
gateway revocation. The controller used real LiteLLM through an existing
loopback SSH reverse tunnel. The callback was the actual lilac credential command,
wrapped in a private persistent Linux Secret Service session; the fixture seeder
published native-store references through the registry. No static sbx secret was
registered. These are synthetic fixture-protocol checks, not coding-agent E2E.

`tests/e2e/sbx_live.py` is an explicit, destructive-to-its-fixture live runner:

```sh
python3.13 -B tests/e2e/sbx_live.py \
  --host '<authorized SSH alias>' \
  --sandbox '<unique lilac-e2e-name>' --sandbox-id '<exact runtime UUID>' \
  --service '<unique per-incarnation lilac-e2e-service>' \
  --run '<absolute remote prepared run>' \
  --guest '<absolute guest payload/guest.py>' \
  --session-root '<absolute remote native fixture root>' \
  --session-scope '<absolute remote private session scope>' \
  --gateway 'http://127.0.0.1:<controller gateway port>' \
  --master-key '<local fixture master-key file>' \
  --evidence '<new private local JSONL file>'
```

Prerequisites are an already running disposable sandbox, its prepared binding
snippet, authorized exact network rule, healthy fixture gateway/tunnel, and a
running native fixture session. The remote fixture root must provide
`credential_session.py`, `session/`, `state/`, and
`bin/{credential-fixture-linux-amd64,lilac-callback-linux-amd64}`. The runner is
currently specific to this Linux fixture layout. SSH uses the operator's normal
verified host configuration. All subprocess/network operations have timeouts.
`--service` separates the credential service, registry binding, native-store
identity and gateway-key alias from the logical sandbox name. It defaults to the
sandbox name for compatibility. `--session-scope` defaults to `session/` beneath
the fixture root; use a new private scope when starting another native session.

The runner verifies name plus runtime UUID, refuses an existing scoped source or
global fallback for its service, and merges only that service into the binding
file. Existing JSON/YAML-subset bindings are preserved; unfamiliar YAML is refused
without editing it. If the operator created the exact fixture binding before
sandbox creation, `--binding-precreated` explicitly adopts it for cleanup.
The standard `~/.config/sbx/credentials.yaml` location worked on this runtime.

Gateway keys are minted into process memory and supplied to the native seeder
only through SSH stdin, without a newline. The master key is read inside Python.
No minted key is written to a token file, argv, or evidence. Successful guest
probes require the exact deterministic response and sentinel-only config slot;
a separate assertion checks the guest `LILAC_E2E_API_KEY` sentinel.

The final fresh-name run recorded these UTC observations:

| Gate | Observation |
| --- | --- |
| Baseline | 03:00:53: guest probe failed without registration; direct gateway sentinel authentication was rejected. |
| Injection | 03:00:58: key 1 produced the exact fixture response through the proxy; guest environment sentinel passed at 03:00:59. |
| Default cache | Primed at 03:01:02; still succeeded at 03:01:04 after registry revocation and an actual callback failure with empty stdout. CLI reports default **55m**; the full 55-minute expiry was not waited out. |
| On-demand | Switching to `on-demand` with the source still revoked caused the guest to fail at 03:01:06. |
| Short duration | `1s` source succeeded at 03:01:11; after registry revocation and a two-second sleep, failed at 03:01:14. This establishes expiry behavior, not an exact millisecond boundary. |
| Rotation | Fresh native reference/key 2 succeeded at 03:01:18 without changing the callback command; still succeeded at 03:01:20 after deleting key 1 at LiteLLM and checking its rejection directly. |
| Active revocation | Deleting key 2 at LiteLLM caused direct rejection and guest failure at 03:01:22. |
| Cleanup | Completed at 03:01:29 with no cleanup failures. |

The original supplied sandbox also passed injection/default-cache/on-demand/
rotation/revocation at 02:51:36–02:51:48. Its first cleanup report incorrectly
treated a second deletion of already-deleted gateway keys as failure. LiteLLM's
delete operation was not idempotently successful in that case. The runner now
tracks successful deletions and rechecks rejection without deleting twice;
portable regression tests cover retry and cleanup continuation.

**Replay finding:** several recreations reusing the original sandbox/service name
returned HTTP 401 after registration, including after stop/start and after
precreating the binding. A fresh sandbox/service name passed the full sequence
without restart. The cause of the same-name replay anomaly is not established;
do not present binding precreation or restart as its fix. The focused recreation
check below verifies a narrower replacement policy that permits logical-name reuse.

**Persistence evidence is narrower than protocol evidence.** sbx printed its
Linux disk-fallback notice for the dynamic source. Its fallback records had age
encryption framing. In-memory inspection of that store, including JSON/base64
decoding where applicable, found no minted plaintext key bytes. The encrypted
payload was not decrypted, and the secret listing exposes only name/scope/type;
therefore this does **not** prove that encrypted records contain only command
metadata or establish absence from every daemon file. Real lilac values were
retrieved from the isolated native Secret Service, not a lilac plaintext backend.
The runner's `passed` result denotes the protocol gates and cleanup; a complete
encrypted-record persistence audit remains unverified.

Cleanup revoked every minted key, deleted native references, removed the exact
scoped sbx source and owned binding, identity-checked and removed each sandbox,
then stopped the private native session. Independent postchecks found no
sandboxes, no stored sbx secrets, no fixture binding file, an empty stopped session,
and zero keys in the dedicated gateway's key-list response. No fixture network
rules remained. The pre-existing global deny-all policy remained present.
Gateway and reverse-tunnel lifecycle remain with the controlling operator.
Private JSONL evidence and redacted registry state remain outside the repository;
do not publish the native fixture or gateway state trees.

#### Focused recreation: same logical name, new credential incarnation

A subsequent actual A → cleanup A → B test reused the **original logical sandbox
name**, including the name from the earlier failed replays, while assigning each
incarnation a fresh v2 kit UUID and credential service. The service also identified
its independent lilac registry binding, native-store service/account, and gateway
key alias. Both kits were derived privately from the prepared fixture without
changing the builder; `sbx create --name <logical-name>` supplied the logical-name
override. Bindings were approved before creation. Both callbacks used a new private
native session scope, kept running across the two incarnations and stopped afterward.

| Step (UTC, 2026-10-15) | Actual observation |
| --- | --- |
| A created, 03:08:16 | Logical name reused with fresh service A and runtime UUID A. |
| A inference, 03:08:22 and 03:08:25 | Exact fixture response twice; environment remained sentinel-only. |
| A cleanup, complete 03:08:30 | Gateway key revoked and rejection checked; scoped source, native reference, owned binding, and identity-checked sandbox removed. Callback failed with empty stdout. |
| B created, 03:08:41 | Same logical name, fresh service B and distinct runtime UUID B; A's old key still rejected. |
| B inference, 03:08:47 and 03:08:48 | Exact fixture response twice; environment remained sentinel-only. |
| B cleanup/session stop, complete 03:08:54 | All owned resources removed; private session stopped; no cleanup failures. |

Both incarnations first failed the guest probe without a registered source and
rejected the sentinel directly at the gateway. Both then used sandbox-scoped
`--command` sources with `--refresh on-demand` and the actual native-store callback.
Neither needed a sandbox restart, daemon restart, cache purge, or global
authentication change.

**Verified replacement policy:** retain a logical sandbox name if desired, but
allocate a unique credential service/binding/native-reference identity for every
target incarnation. Revoke and unregister the old incarnation and remove its owned
binding before starting the replacement. This passed the focused real recreation
gate; it is an architecture constraint supported by observed behavior, **not proof
of a particular cache defect**. Same-service recreation remains an unresolved
failing case from the earlier replays.
The encrypted-record persistence limitation above is unchanged.
