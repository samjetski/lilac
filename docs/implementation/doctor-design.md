<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Doctor: system, target, and end-to-end diagnostics

Related evidence: [gateway and client qualification](../specs/application-e2e.md), [native-store access](../specs/credentials.md), and [sbx runtime behavior](../specs/target-runtimes.md). For commands see [diagnosing a gateway or client](../usage.md#diagnose-the-gateway-or-a-client).

**Decision:** start with the system, narrow by target, then optionally by client or model. Report the furthest check that actually succeeded. Gateway readiness, host catalogue membership, authenticated target catalogue access, and a native model reply are four different observations.

## Interface

`lilac doctor` checks the controller and gateway. `--local`, `--ssh NAME`, or `--sbx NAME` selects a target. Start with the target's recorded bindings. Use each binding's model by default; a model override diagnoses a specific route. Reuse setup's selector precedence and source provenance. A single-client query matching multiple incarnations requires a binding ID; the target overview reports all of them.

For sbx, doctor reads preferences, the kit and registry, and makes **current HTTP requests from the host** to `/v1/models` and `/model/info`. After host checks it checks the daemon, sandbox UUID, running state and scoped registration. `last_verified` is historical evidence, not today's guest result. On an eligible target it checks that the host rejects the public sentinel and attempts a guest catalogue request only with a verified no-start exec capability. That request can invoke the existing credential callback. **sbx 0.55 lacks that capability**: replacement can be diagnosed, but a running, matching sandbox still cannot receive a live guest PASS or a doctor test message. Ordinary diagnosis does not run a native client or send a message.

## Command and scope

**Run checks in order.** First collect configuration, registry history and host-side findings for the entire selected scope. Then run bounded, noninteractive runtime and target probes whose prerequisites passed. Do not let an unreachable host hide a local configuration error or let one broken binding suppress checks for another. A blocked probe gets `NOT RUN` with its reason; history never substitutes for a current observation. For genuinely offline inspection use `config explain` and `client list`/`inspect`.

| Invocation | Question answered |
|---|---|
| `lilac doctor` | Is this Lilac installation configured, and is its gateway usable from this host? No client binding required. |
| `lilac doctor --local` | What is configured for clients on this machine? This is distinct from diagnosing the controller and gateway. |
| `lilac doctor --ssh NAME` or `--sbx NAME` | What do we know about this target, its clients and their routes? A target need not have completed setup to get a useful prerequisites report. |
| Add `--client claude\|opencode` or `--model ID` | Narrow a target report, or investigate a particular public model. Otherwise use discovered/recorded clients and their configured models. |
| Add `--send-message --client CLIENT` to an explicit target | Send one test message through the selected client and verify its reply. May incur provider charges and create session state. |
| Add `--credentials` to an explicit target | Permit a foreground Keychain read if necessary. For local and SSH, verify the configured target credential independently of the retained-key comparison. |

Target selectors are mutually exclusive. An overview may list multiple incarnations; never pick the newest as authority for a live credential check. Require `--binding` when necessary to disambiguate a single-client operation. `--client` alone does not imply `--local`. With no target the system report should identify uninitialized, configured-but-stopped, and reachable-but-unhealthy installations separately, not fail early on the first missing file.

## Coverage for shipped features

Both columns are part of a normal run for the selected scope. With no target, inspect the selected Docker context and gateway services; do not contact registered SSH hosts or sandboxes.

| Area | Check first | Then probe when eligible |
|---|---|---|
| Controller and runtime dependencies | Lilac version, OS/architecture, resolved root and its origin; Docker CLI and Compose availability/versions for this stack. Distinguish build-only Go/SDK from runtime prerequisites. SSH and sbx are optional unless selected. | Docker daemon reachable in the **selected context**; Engine/Compose versions, project and service state. No pulls, starts, browser launch or context switches. |
| Preferences and native configuration | Check root paths, safe permissions, presence and parseability of `.env`, Compose and LiteLLM YAML. Use the existing literal env parser and selector precedence. Validate native config sources, ordering/reset, missing files, conflicts and supported JSON/JSONC semantics. Report field names/origins, never values of secrets or file bodies. | Compare effective runtime configuration with intended configuration where observable; never stage files or apply a merge to diagnose drift. |
| Gateway and model catalogue | Distinguish source YAML from staged YAML, configured port from override, master-key availability from acceptance, `/health/readiness` from `/v1/models`, and optional `/model/info` from served IDs. Note an empty route list separately. Compare configured aliases with served groups, not with individual deployments. | Distinguish Docker service health from HTTP readiness. Check the configured HTTPS listener, hostname and certificate from the relevant vantage point. A host TLS success is not sbx trust or upstream inference. Preserve project/volume identity; no database writes or migrations. |
| Credentials and lifecycle | Read registry metadata: native-store backend, binding ownership (managed/adopted), pending/failed/revoked operations and last success. A stored reference is not proof the key is readable. Report missing bindings without inventing a failure on a fresh install. | For the selected binding only, check existing noninteractive native-store access (macOS Keychain/Linux Secret Service) and authenticated catalogue access where supported. Distinguish unavailable, locked, denied and revoked when the backend does. Only explicit `--credentials` permits a foreground authorization dialog. No key creation/rotation, callback registration, resume or repair. |
| Local delivery | Inspect local paths, permissions, client install receipts/version hints and configured Python. Read declared native settings without running the agent; unknown installed version is not “missing.” | Exercise the existing target helper with the selected Python (3.10+); check effective user/home, settings and the gateway route **as that client**. A host request with the master key cannot substitute for this check. |
| SSH delivery | Resolve alias, preference sources, helper selection, target/probe URLs, and recorded identity before opening a connection. Accept invocation-only SSH configuration explicitly. | Bounded, noninteractive SSH to the selected host with host-key checking; verify user/identity before credential use, then remote Python, installed client, paths, permissions and target-origin authenticated catalogue. Distinguish SSH, helper, auth and routing failures. No changes to known hosts or installation. |
| sbx delivery | Inspect prepared kit vs activated binding, selectors, HTTPS authority, scoped service declaration, recorded UUID and proxy sentinel design. A prepared kit is not a working sandbox. | Check login/daemon availability, current incarnation and running state, scoped registration/binding metadata and policy if inspectable without exposing secrets. Validate host sentinel denial before guest auth. Skip guest exec if it can start the sandbox; never change policy, trust or services. |
| Claude Code | Native settings/source composition, gateway URL, model selection, credential slot, conflicting auth headers/helpers and support for context overrides. Unknown context limit stays unknown. | Observe effective target settings and executable/version where safe. A test message through Claude verifies the native messages path. |
| OpenCode V2 | Native XDG/config path, ambiguous JSON vs JSONC, `providers.lilac`, `lilac/<model>`, provider conflicts, and target-specific key-file permissions or sbx sentinel. Identify V1/incompatible installations; do not inspect unrelated account databases. | Observe effective provider/model visibility where safe. A registered model or correct key reference is not a working stream; a test message through OpenCode verifies a native reply. |

Missing prerequisites block only dependent checks: for example, a stopped Docker daemon must not hide a YAML error, and an absent sbx binary must not fail a healthy gateway-only installation. Reuse `config explain`, gateway status/catalogue, registry readers, target helpers and native planners; do not invoke mutating setup commands as probes.

## Explicit end-to-end inference

Require one target, one harness, and one unambiguous route (use the configured model unless overridden). Check identity and route first; do not fall back to a vendor account or another model. Use a disposable working directory, a fixed short nonce prompt, a deadline and bounded output. Disable tools and project instructions where the harness supports it; if the route or isolation cannot be established, report that instead of running an uncontrolled turn. Report the harness, target, model, elapsed time and whether the expected reply arrived, not the transcript or credentials. A direct LiteLLM HTTP completion is not a harness test. Inference can incur provider cost, spend records and native session state; it is separately authorized, never part of the read-only guarantee. No automatic retries.

## Three acceptance examples

These are illustrative report lines, not transcripts. Each line names its evidence source. `UNKNOWN` means the source did not establish an answer; `NOT RUN` means no check was attempted.

| Case | Expected report | What the operator learns |
|---|---|---|
| **Guest route works; model limit unknown** | `PASS host /v1/models: qwen3-coder listed` · `UNKNOWN host /model/info: no reliable context limit for this group` · `PASS live guest /v1/models: qwen3-coder listed via proxy` · `NOT RUN native Claude inference` | The selected route permits guest catalogue access. Claude's fallback of 1M tokens is a client assumption, not a measured limit. Missing metadata alone does not fail a working route. |
| **Host works; guest HTTPS fails** | `PASS host /v1/models: qwen3-coder listed` · `FAIL live guest /v1/models: proxy returned 502` · `UNKNOWN upstream cause` · `NOT RUN native inference` | Inspect the proxy's upstream connection. Report a certificate trust failure only if the probe can establish it; a 502 alone is insufficient. A prior successful verification cannot override today's failure. |
| **Same name, different sandbox** | `HISTORY last verified: <time>, UUID A` · `FAIL live identity: dev is now UUID B` · `NOT RUN guest request: binding belongs to A` | Stop before credential use. Prepare a fresh kit for B; do not reassign A's grant. A missing or unreadable inventory is `UNKNOWN`, not proof of replacement. |

## Delivery and acceptance

1. **No-target system report first.** Test missing root (no implicit `init`), malformed config, wrong port, readiness success with rejected master key, empty catalogue, and optional metadata unavailable. Include unsupported/missing optional tools without failing unrelated checks.
2. **Local, then SSH; both native clients.** Share check definitions and redaction, vary execution location. Exercise absent bindings, inaccessible native store, Python/version mismatches, target identity change and differing host/target routes. Verify that the system report opens no SSH connection and that target probes follow the host-side checks, including across multiple bindings.
3. **Extend sbx evidence and add the test message.** Retain the replacement/no-auto-start regressions. Use isolated credentials and a deterministic fixture for each native harness; prove zero inference calls in ordinary diagnosis and exactly one on an eligible `--send-message` run. Keep paid/provider tests opt-in.

- **Host:** reuse preference resolution, `gateway.Client.Catalogue`, and its model-group aggregation. Keep `/v1/models` membership separate from optional `/model/info`. Report a known group limit only under the existing conservative aggregation rules; do not infer provider or capacity from an alias.
- **Guest:** read the binding's recorded target and `last_verified`; compare UUIDs before and after the live probe. Require direct host rejection of the sentinel before attributing guest success to proxy authentication. Preserve typed failure details (HTTP status or TLS error class) rather than parsing or printing raw stderr, headers, response bodies, or keys.
- **Report contract:** human and JSON output agree on check, scope/source, observation time, result and reason. Distinguish `HISTORY`, `NOT RUN` and `UNKNOWN` from `FAIL`; include a specific operator action when the cause is known. Return nonzero for a failed or inconclusive **requested check**; missing optional metadata is informational. Preserve existing sbx JSON shapes. Verify redaction, bounded execution and no mutations for all read-only modes.

After that slice, trace one served alias from upstream metadata through LiteLLM's model group to each client. Use the first discrepancy to specify explicit metadata refresh: which source is authoritative, what an operator would change, and how to preview it. Batch operations can then reuse a tested single-client contract.
