<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# lilac architecture

For observed behavior behind the design, see [gateway and native client runs](../specs/application-e2e.md), [credential backends](../specs/credentials.md), and [target runtime contracts](../specs/target-runtimes.md).

This document defines lilac's architecture, behavioural contracts, and testing requirements. It describes the intended system rather than the implementation status of individual features. Keep it current as the architecture evolves.

## 1. Direction

`lilac` manages a Docker-hosted LiteLLM gateway and configures coding agents to use it. Implement the host CLI in Go. Keep configuration native wherever possible: LiteLLM owns model routing and gateway features, clients own their preferences, and lilac owns reusable setup preferences and the connections between them.

Modularity belongs primarily in the implementation, not in a new schema that duplicates LiteLLM. Provider integrations offer optional discovery and enrichment; client adapters describe patches; delivery adapters apply those patches directly or package them for a future sandbox.

The architecture follows these principles:

- Native, directly editable LiteLLM configuration is the gateway configuration and its generic escape hatch.
- A small optional lilac configuration supplies selector-based defaults and client configuration sources, including wildcards for ephemeral targets.
- A local database records encountered targets, client installations, update history, operation outcomes, and key references. It does not store their complete configuration.
- Original client key values are retained in a platform-protected host secret store for reapplication and revocation tracking.
- Client rendering, target delivery, credential placement, and target lifecycle are separate capabilities.
- Ubuntu and macOS are the target baselines, with a small embedded Python helper for target operations.
- Configuration explanation and dry-run use the same resolution and planning code as application.
- Unit, integration, and real-target E2E suites are first-class deliverables.

## 2. Scope

Primary workflows:

1. Bootstrap and maintain LiteLLM/Postgres through Docker Compose.
2. Discover provider models and enrich native LiteLLM configuration with pricing and limits.
3. Configure Claude Code and OpenCode locally, over SSH, or through sandbox provisioning artifacts.
4. Apply reusable native client configuration directories, including instructions and skills.
5. Inspect effective preferences, patches, credentials operations, and delivery actions before applying them.
6. Track previously configured clients and regenerate, rotate, or revoke their credentials.

Initial runtime scope is one locally managed gateway per configuration root. A lilac daemon, remote gateway deployment, inference-server management, GUI, and executable third-party plugin protocol are deferred. Docker sbx support is part of the initial delivery architecture, not a later retrofit.

Architectural boundaries:

- Native LiteLLM YAML already describes models, credentials, and routing; maintaining a parallel model inventory adds synchronisation work.
- Client selectors describe classes of targets without requiring an entry for every VM.
- `config_sources` reuse clients' own configuration formats and directory layouts.
- sbx kit generation is not a remote filesystem transport. It also changes credential placement and network policy.
- Pricing and discovery are independent capabilities; an integration can support one without supporting the other.
- Local/SSH client configuration and sbx kit generation should share client semantics rather than duplicate client-specific patches.
- sbx secrets are write-only, and removing a sandbox removes its scoped secret. Host retention of lilac-created key values enables deliberate recovery without minting a replacement every time.

## 3. Ownership: what lives where

| Information | Authoritative home |
| --- | --- |
| Configured routes, router options, callbacks, credential references, other gateway features | Native LiteLLM YAML and any explicitly configured LiteLLM database features |
| Currently served routes and model metadata | Running LiteLLM gateway |
| Provider secrets and gateway environment | Existing environment/secret mechanism, initially compatible with `.env` |
| Setup defaults, target selectors, aliases, configuration source paths | Optional lilac preferences file |
| Agent preferences, instructions, skills | Native client files and user-owned source directories |
| Encountered targets, client locations, last updates, operation outcomes | lilac SQLite database |
| Original client key values | Host platform secret store |
| Key identities, ownership, lifecycle, host secret references | lilac SQLite database |

The database is an operational registry, not a second configuration source. Reapplying a recorded client resolves current selectors and current source files; it does not replay a historical full configuration. Reports distinguish current resolved intent, currently observed target state, and the last recorded operation.

Configuration layout, overridable using `--dir` or `LILAC_HOME`:

```text
~/.lilac/
  lilac.yaml                 # Optional reusable preferences
  litellm-config.yaml        # Native, user-editable LiteLLM configuration
  docker-compose.yml        # Bootstrap stack, subsequently editable
  .env                       # Existing gateway/provider environment convention
  state.db                   # Target/client registry and operation/key metadata
  .setup.lock                # Root-scoped flock held through setup effects/recovery
  runtime/config/            # Derived activation staging, directory-mounted by Compose
    litellm-config.yaml      # Copy of root native YAML; never edit this copy
  kits/                      # Generated delivery artifacts, including sbx kits
```

Secret-store entries live outside this tree. Runtime configuration is derived from the native source, never a metadata cache or independent desired configuration. The setup lock serializes effects and recovery without storing client content. Temporary staging and backups are protected like the files they contain; no permanent client config snapshots are introduced. Exported inspection reports are explicit user outputs, not an implicit archive of client files.

## 4. Native gateway configuration and provider extensions

### 4.1 Editing contract and escape hatch

`lilac init` creates a useful native LiteLLM configuration and Compose stack. Subsequent setup and metadata commands make bounded edits to recognised parts of those documents, preserving unrelated keys, comments, and ordering where practical. Whole-file regeneration is an explicit operation, not a side effect of rerunning setup.

Semantic preservation is required; byte-for-byte formatting preservation is not universal. No-op operations do not rewrite files. Syntax editors must preserve supported comments and reject constructs they cannot safely edit rather than silently changing their meaning.

An engineer can add any LiteLLM-supported setting directly: routing policies, fallback groups, additional providers, callbacks, caching, or features lilac has never heard of. Unknown LiteLLM keys pass through unchanged. Validate lilac's own settings strictly; delegate native gateway semantics to the supported LiteLLM version.

**Unsupported by lilac automation must not mean unusable through its gateway.** An unknown provider can still supply models to clients through gateway discovery. Pricing or provider-specific diagnostics report unsupported capability and leave its config intact.

Do not introduce a second native override layer initially: directly editable native YAML is already the escape hatch. If repeatable generation from presets later needs overlays, use native LiteLLM fragments with documented precedence, recursive map merging, and whole-list replacement initially. Do not merge `model_list` by `model_name`: several deployments may intentionally share that public name. Standard Compose override files remain available through explicit Compose file selection.

LiteLLM explicitly supports repeated `model_name` values for load balancing. Distinguish:

- `model_name`: the client-facing model group, sent as the request's `model`; multiple entries can share it.
- `litellm_params.model`: the provider-qualified upstream model/deployment, such as `azure/coding-east`; this also need not uniquely identify an entry when endpoints or credentials differ.
- `model_info.id`: the individual deployment identifier, which can be explicitly assigned when stable identity is needed.
- `router_settings.model_group_alias`: additional public aliases for a model group.

For example, two entries named `coding` can route to `azure/coding-east` and `azure/coding-west`, each with its own endpoint, credentials and deployment ID. A client selects `coding`; LiteLLM selects the deployment. Metadata readers must handle multiple entries per public group rather than silently retaining the last one. Conflicting limits or prices require explicit aggregation/unknown-value policy, not accidental last-write-wins behaviour. See [LiteLLM load balancing](https://docs.litellm.ai/docs/proxy/load_balancing).

### 4.2 Provider capabilities

Provider packages expose independently optional capabilities:

- Discover actual deployed/served models.
- Produce native LiteLLM route/credential fragments for setup.
- Resolve pricing and limits from appropriate sources.
- Explain authentication requirements and renewal.
- Plan provider diagnostics with declared effects.

A registry advertises capabilities rather than assuming every integration implements all of them. Provider packages own provider-specific options and transformations; orchestration does not contain repeated provider switches. Shared HTTP sources can serve several adapters without a global context containing every provider's fields.

Use small typed internal projections over a syntax-preserving YAML document. Retain unknown nodes during writes. Multiple credential entries/endpoints of the same LiteLLM provider must work independently; do not index configuration solely by provider prefix. Public route aliases, upstream deployment IDs, and underlying model IDs are distinct. A lilac integration such as oMLX may recognise routes implemented through a broader LiteLLM prefix without claiming every route with that prefix.

### 4.3 Models and metadata

Normal client setup asks the running gateway for its served models and metadata. Rendering functions consume that response as an immutable in-memory input. Explicit offline rendering may use native YAML or a supplied exported catalogue, identifying that its availability and database-managed routes are unverified. It does not silently substitute an old catalogue when the gateway fails.

Metadata refresh is explicit and writes bounded changes to native `model_info`. A failed fetch leaves existing values intact and reports the failure. Manual values are preserved by default; replacing existing values is an explicit refresh policy shown in the diff. Source and retrieval information belongs in the update report and, where supported, a small namespaced annotation in native metadata, not a parallel catalogue database.

Keep input window, total context, provider output cap, and client output budget separate. Unknown values are not zero. Prices need explicit currency/units and exact decimal handling; client serializers convert to the units required by the supported client version. Subscription consumption can have a priced equivalent without being billed API spend. Self-hosted means no provider per-token charge.

Provider-specific constraints:

- Anthropic pricing and limits come from different sources; retrieving an alias can identify its pinned model. Subscription credentials have client restrictions and renewal behaviour that differ from API keys.
- Foundry public catalogue entries are not necessarily deployed models. Control-plane discovery can reuse `az login`, independently of the data-plane API key.
- oMLX uses the server's actual served model ID and loaded context limit. Repository names and client output budgets are separate facts.
- OpenRouter limits may differ between serving providers; do not invent agreement.
- Bedrock region and inference mode affect pricing; metadata support can precede complete setup support.

## 5. Small, selector-based lilac configuration

### 5.1 Example

All entries are optional; command-line invocation selects the concrete client and target.

```yaml
clients:
  "*":
    probe_url: http://127.0.0.1:4000
  local:
    claude:
      statusline: true
  ssh:*.example.invalid:
    gateway_url: http://gateway.example.invalid:4000
    claude:
      config_sources:
        - ~/agent_configs/claude/
    opencode:
      config_sources:
        - ~/agent_configs/opencode/
  sbx:
    claude:
      config_sources:
        - ~/agent_configs/claude/
  sbx:claude-experiment-*:
    claude:
      statusline: true
```

Source-directory composition applies to both direct delivery and sbx kits. Common model restrictions/defaults can be expressed as optional client preferences; there is no duplicated model-route catalogue here.

### 5.2 Matching and precedence

Resolve a concrete target before matching: delivery kind, locator/name, intended user, and client. A named invocation alias, if supplied, expands to target/argument defaults first. Aliases are optional command conveniences, not registered target inventories; explicit flags override their defaults. Alias syntax can follow after the initial selector implementation, but resolution traces must accommodate it.

Apply settings in this order:

1. Adapter defaults.
2. Global `"*"` block.
3. Delivery-kind block, such as `ssh` or `sbx`.
4. Matching glob blocks in declaration order; later matches win.
5. Exact target block, if present.
6. Explicit invocation preferences, including alias defaults overridden by explicit flags.

Pattern length does not measure semantic specificity. Declaration order supplies a deterministic precedence for overlapping glob patterns, while an exact target match wins over patterns.

Define a platform-independent glob grammar (`*`, `?`, bracket classes) and case-sensitive matching on the canonical selector name. Do not rely on host-dependent filename matching. `config explain` shows the exact selector name and all matching blocks in application order.

Mappings merge recursively; scalars and ordinary lists replace. `config_sources` concatenate in order. Within a client block, `config_sources_reset: true` clears inherited sources before appending that block's entries. Preserve field-level origins, including overridden values, in the in-memory resolution trace. Reject malformed selectors, duplicate YAML keys, and unknown lilac preference keys.

### 5.3 Source-directory composition

Source directories are on the invoking host. Their relative paths map into the client's target configuration directory. Apply them in listed order; later sources win. JSON objects merge recursively and lists replace; other supported text files copy verbatim. The client adapter's gateway/model/authentication patch is applied last to protect connection settings from source overrides.

Handle JSONC using an explicit syntax-preserving editor when a client supports it. Invalid documents fail rather than becoming empty objects. Validate source paths and symlinks so files cannot escape their intended source/destination roots. Report unsupported file types explicitly. Resolve source files once per operation into a content manifest so changes between preview and execution are detected.

For sbx, source content is packaged into the artifact; host paths cannot be dereferenced later inside the guest. A kit captures a point-in-time source snapshot and model list. Rebuilding it is necessary when either changes. General source files may themselves contain sensitive content, so rendered kits are protected host artifacts even when lilac credentials are absent.

## 6. Layered client generation and delivery

### 6.1 Pipeline

```text
Invocation / optional alias + selector preferences
                         |
                 Resolved invocation + origins
                         |
Gateway catalogue + source manifest + target facts
                         |
             Client adapter + authentication mode
                         |
                  Client intent bundle
                         |
       Delivery adapter + credential placement strategy
                         |
          Operation plan + inspection representation
                         |
           Execute, observe result, update registry
```

A client intent bundle describes what should change in client terms. It does not contain SSH commands, sbx policy syntax, or literal secret values. The delivery planner decides when and how those changes can be applied.

### 6.2 Core contracts

| Concept | Contents and responsibilities |
| --- | --- |
| Target descriptor | Delivery kind, locator, intended user, logical identity, optional instance identity; no full config |
| Target facts | OS, home/path conventions, helper capabilities and versions, existing-file availability; may be unknown until provisioning |
| Resolved invocation | Final preferences and provenance, chosen client/target, connection details |
| Gateway catalogue | Served model facts and observation provenance for this operation |
| Client intent bundle | Ordered file overlays, structured field patches, supporting artifacts, credential slots, prerequisites and checks |
| Authentication mode | Client-managed credential or host-proxy injection, with protocol/header requirements |
| Delivery plan | Ordered typed operations, preconditions, execution/deferred phase, dependencies and expected effects |
| Execution result | Completed, failed, skipped, deferred and unverified actions; registry updates and cleanup needed |

File intents distinguish structured field updates/removals from whole-file writes. Paths are target-relative logical paths, not host-expanded strings. Credential slots reference a secret identity and placement; resolution to actual bytes happens only in the executor at the required boundary.

Illustrative Go boundaries, not a public SDK:

```go
type ClientAdapter interface {
    Describe() ClientDescriptor
    Build(ClientContext) (ClientBundle, error)
}

type DeliveryAdapter interface {
    Describe() DeliveryDescriptor
    Plan(DeliveryContext, ClientBundle) (OperationPlan, error)
}

type SecretStore interface {
    Get(context.Context, SecretRef) ([]byte, error)
    Put(context.Context, SecretRef, []byte) error
    Delete(context.Context, SecretRef) error
}
```

Observation, execution, provisioning, and verification use separate small capability interfaces. Pure `Build` and `Plan` functions consume supplied observations; they do not read files or call APIs themselves. Providers, clients, and delivery backends register capabilities without requiring changes to CLI orchestration.

### 6.3 Local and SSH delivery

Local delivery reads current files and applies the bundle directly. SSH uses the installed OpenSSH client, preserving aliases, agents, jump hosts, and host-key verification. Remote IO distinguishes missing files from permission/connectivity failures.

The executor prepares all documents before replacing any, checks pre-write hashes, writes protected temporary files on the destination filesystem, and atomically replaces each file. Multi-file writes are not globally atomic: keep operation-scoped recovery material and report partial completion. Preserve unrelated settings. The contract permits lilac to overwrite its documented gateway fields on explicit setup; no permanent full three-way configuration database is required.

The shared bundle specifies exactly which client fields lilac controls. It can include explicit removal of an obsolete lilac field, but does not infer that any unrelated setting is safe to delete. Conflicts such as an incompatible `apiKeyHelper` are surfaced explicitly. Removing a source file does not automatically remove a previously copied target file; full directory synchronisation and general detach are deferred.

### 6.4 sbx delivery

sbx delivery emits a mixin kit, guest setup payload, network rules, and credential-injection declarations. It does not pretend a not-yet-created sandbox has a readable filesystem. The guest helper merges patches with files present at setup time, including changes made by the base agent kit or other mixins.

Authentication mode is host-proxy injection. Retain the key in lilac's host secret store; the credential adapter can either copy its value to sbx's sandbox-scoped secret store or register a host command that retrieves it from lilac. Validate command registration, output format, refresh and scope semantics against the supported sbx version before choosing the default. Do not embed the key in guest files, the kit, or guest environment variables. For Claude, the client adapter must account for the different headers and the base kit's credential-helper behaviour.

The sbx adapter distinguishes the guest-visible gateway address from the host proxy's policy resource. The expected macOS arrangement uses `host.docker.internal` from the guest, `localhost:<port>` for authorisation, and a loopback gateway bind on the host. Validate this mapping against each supported sbx version. Service bindings and per-sandbox secrets are distinct; a global secret can become an unwanted fallback when a scoped secret disappears. These are version-tested backend behaviours, not generic networking assumptions.

Kit generation is recorded as `prepared`, not `applied`. Guest setup success is a separate result. If lilac does not run creation or cannot observe the guest result, status remains unverified. Regenerating a kit does not update already running sandboxes; an explicit update capability can be added when supported.

The initial user workflow generates the kit, registers credentials, and prints the `sbx create` command. Sandbox creation remains separate from preparation; a lifecycle adapter can automate it without changing the bundle or credential contracts.

Different selectors may yield different kits for the same client. Name artifacts by resolved bundle digest or binding identity instead of a single mutable per-client path. They contain no lilac key values; per-instance credentials remain separate. Referenced artifacts must not be garbage-collected while a pending operation still needs them.

Credential service identities belong to a target incarnation, not just its reusable sandbox name. A replacement gets a fresh service/binding identity and key; the old incarnation's registration and grant are retired explicitly. The same logical sandbox name can be retained. This policy is exercised by the [live recreation checks](../specs/target-runtimes.md#focused-recreation-same-logical-name-new-credential-incarnation); reuse of both name and service produced an unresolved runtime anomaly in the tested sbx release.

### 6.5 Future environments

Treat environment discovery/lifecycle and configuration delivery separately. An OrbStack VM may be reachable through ordinary SSH; it need not get a new client renderer or a new patch engine. A future sandbox system might need a provisioning artifact, filesystem execution, proxy credentials, or some combination.

A delivery descriptor advertises supported phases and capabilities: observe existing files, apply now, package for creation, execute checks, inject credentials, and discover instance identity. Unsupported combinations fail during planning with a specific explanation. Do not force every backend to implement no-op methods or model every future runtime before it exists.

An environment adapter can resolve a name into an SSH endpoint or instance identifier and delegate delivery to existing components. Keep the matrix of client × delivery × authentication capabilities executable as contract tests.

## 7. Target dependencies and helper protocol

Use Go for the host tool and a small Python 3.10+ standard-library helper for Ubuntu/macOS targets. The baseline is Ubuntu 22.04/24.04 and macOS 14+, subject to any stricter requirements of the selected sandbox runtime. Compatibility tests establish the supported version matrix. This avoids cross-compiling a target binary and divergent `sed`, `yq`, shell quoting, and JSON merge behaviour. macOS must be probed: a suitable `python3` installation is not guaranteed and must be installed explicitly.

Embed the helper in the host binary. Send it through SSH or inline/package it in an sbx kit. A minimal shell bootstrap locates Python and launches the helper; transformations and file operations occur in Python. Missing dependencies produce a concrete setup command; installation is an explicit action rather than a hidden side effect of config generation.

Use a versioned request/result protocol shared by direct and deferred execution. It carries ordered file intents, expected hashes where known, modes, and credential slots supplied separately at execution. Results identify per-operation outcomes and actual paths. Do not log secret-bearing payloads. The helper must preserve the distinction between absent, unreadable, and malformed files.

A single JSON patch semantic contract must hold for host application and guest execution. Prefer sharing the helper for supported target operations; if Go implements local equivalents, run the same fixture corpus and differential tests against both. Python's standard library does not preserve JSONC: either package a maintained, licence-compatible syntax editor, or do lossless edits on the host when current files are observable. Deferred JSONC patching needs a working editor before advertising that combination; never strip comments with a regex.

Go target helpers or POSIX-only paths remain options if measurements justify them. They must implement the same protocol and pass the same conformance suite. Initial expected targets are Ubuntu and macOS, including supported Intel/ARM variants; native Windows target application is a later capability rather than an implicit promise of Go cross-compilation.

## 8. Operational database and target identity

Use SQLite with schema migrations and transactions; prefer a maintained pure-Go driver to keep host builds straightforward. The registry is automatic: a successful or failed real invocation can introduce a target/client without any inventory declaration. Pure explain and dry-run commands do not mutate it.

Minimum records:

| Record | Fields |
| --- | --- |
| Target | Stable lilac ID, delivery kind, locator, selector name, user, discovered instance identity if available, first/last seen, last observation status |
| Client binding | Target ID, client type, config location or kit reference, gateway identity, first configured, last attempted update, last successful update, last verification, status |
| Key | Gateway identity, remote key ID/alias, host secret reference, ownership, scope, related bindings, creation/rotation/revocation status |
| Operation | ID, binding, action kinds, start/end, input/content digests, completed steps, redacted outcome, outstanding recovery/cleanup |

Store locations, versions and digests necessary to explain history; do not store full resolved preferences, source contents, client file bodies, or plaintext secrets. Hash equality indicates matching inputs, not proof of live target state. No plaintext-secret hashes are needed in public reports.

Separate logical address from instance identity. An SSH alias can later refer to a replacement VM; an sbx name can be reused after removal. Where available, record backend instance IDs or host identity observations. Repeated setup of the same known incarnation reuses its key; a detected replacement gets a new key by default. Explicit retained-key reuse supports recovery or intentional recreation. Keep previous keys tracked until explicitly revoked or retired by a verified replacement workflow. SSH host keys still follow OpenSSH verification; the registry is not a replacement trust store. When instance identity cannot be established, show that uncertainty rather than claiming that a recreated target is the old one.

Bindings include the intended user and config location, so two users or two deliberately separate client installations on one machine need not share a key. A target can have several client bindings. Record actual updates separately from attempts and kit preparation; failed operations must not advance the last-successful-update timestamp.

Bindings have stable opaque internal IDs (for example UUIDs), but the normal CLI addresses them by client and target: `lilac client inspect claude --ssh dev.example.invalid`, `lilac client inspect opencode --local`, or `lilac client inspect claude --sbx claude-project`. `lilac client list` shows client, target, user/location, status, last update and a short ID; `--json` includes the full ID. `inspect --id <id>` provides exact historical selection. Do not use a mutable `{target}:{client}` display label as the primary key. If several bindings match, show candidates and accept a location/user discriminator or ID rather than guessing. An unambiguous current incarnation can be selected normally; retired incarnations remain addressable by ID.

Commands can list known clients, inspect recent outcomes, retry a recorded locator using current preferences, and identify stale targets. A missing ephemeral target is not evidence its LiteLLM key has been revoked. Forgetting local history, removing a sandbox, and revoking a gateway key are distinct actions. Prevent forgetting the only revocation reference without an explicit decision about the retained key record.

## 9. Client key retention and lifecycle

### 9.1 Host secret storage

Retain original client keys in a platform-protected host store: macOS Keychain and Linux Secret Service are the initial backends; a Windows implementation can follow host support. SQLite stores only opaque references and remote key metadata. Namespace secret entries by lilac installation/gateway and stable key identity, not a display name alone.

A headless Linux environment may have no unlocked Secret Service session. Report the missing capability and document provisioning an appropriate service/session. Never silently fall back to plaintext. Unit/integration tests use an isolated test implementation; OS-store behaviour is verified in the provisioned platform suite. An encrypted file backend is a possible later explicit option, not an assumed fallback.

Provider credentials and the gateway master key remain separate from client key retention. Renderers never receive the master key. Secret resolution occurs at execution, and diagnostics redact known secrets and secret-bearing fields across files, environment values, URLs and subprocess output. Debug verbosity does not disable redaction.

### 9.2 Creation, reuse and recovery

For an existing binding, prefer its retained key. An existing readable client credential can be explicitly adopted into the host store after validating its association; do not replace it merely because the registry is new. When only a write-only sbx secret exists, its original value cannot be recovered: report it as external/unrecoverable and offer explicit replacement, rather than pretending retention is complete.

Before creating a key, establish that the host store can accept writes. Persist operation intent; mint the key; store its value immediately; record its remote identity; then deliver it. If storage fails, attempt to revoke the new key and record unresolved cleanup. SQLite, the OS store, and LiteLLM are not a distributed transaction. Attach a stable operation/binding marker to generated keys where supported, so interrupted creation can be reconciled without recovering plaintext from LiteLLM.

Reapplication reuses the retained key and can restore a missing sandbox-scoped secret or client auth file. A present but unverifiable credential is distinct from a known-valid one. Define key scope using the supported LiteLLM API; selected route restrictions can be applied when requested without forcing a copied model inventory into the registry.

Rotation creates and retains a replacement, delivers it, and verifies the client path before revoking the old lilac-managed key. For deferred sandbox provisioning, keep the old key until creation/update is verified or the user explicitly completes retirement. If old and new instances must overlap, represent their keys separately rather than treating preparation as a completed rotation.

Revocation targets the recorded gateway key identity, updates its state, then removes host and backend copies as appropriate. Retain a non-secret tombstone for history. Shared/imported keys require explicit ownership information; do not revoke another binding's key accidentally. A dry-run describes key operations without minting keys, changing secret stores, or writing registry rows.

### 9.3 Pull-based credentials and registration hooks

Credential delivery has three forms: write a value to a client auth store, register a value with a host-side proxy, or register a command that supplies the value on demand. These forms are independent of filesystem delivery. An SSH-configured client may later use a proxy registrar; it does not necessarily receive its key through SSH.

Define a small registrar capability for registering/updating/removing value or command sources against a concrete target/client scope, reporting its registration handle and refresh semantics. Execute it on the control plane where the proxy lives, not implicitly inside the SSH guest. sbx is the first backend; future VM gateway proxies can implement the same hook without changing client patch generation or SSH file IO. No generic arbitrary-shell hook in user preferences is needed to establish this extension point.

The host helper interface is `lilac credential get --binding <id> --non-interactive`. This deliberately secret-bearing interface writes only the expected credential to stdout, errors to stderr, and exits non-zero without a value on failure. sbx-specific formats can be handled by a thin formatter. The callback never discovers models, reads target files, starts Docker, mints keys, or performs schema migrations. Use an absolute executable/config-root path when registering it, and resolve the binding's active credential so a completed rotation can update future lookups without rewriting the callback.

For local clients, an adapter may configure a supported `apiKeyHelper` to invoke this command instead of storing a key in the client's settings. Authentication compatibility must be checked: Claude subscription/passthrough workflows can have helpers that conflict with upstream login credentials, so helper mode is not a blanket replacement for those workflows. A generated lilac helper is recognised separately from an unrelated user helper.

Initial preference is direct lookup from the OS store, benchmarked in the actual background callback context. macOS keychain-unlock state and per-item application access permissions are different: do not promise a daily/session prompt interval solely from using Keychain. Stable signed executable identity and suitable item access policy should permit repeated authorised reads without prompting while the store is available; verify behaviour after lock, logout and binary upgrades. Background callbacks must not trigger an interactive prompt loop. Provide a foreground unlock/authorisation diagnostic and an actionable failure when interaction is required.

A foreground reauthorisation after a binary upgrade is acceptable for the initial version. Background callbacks continue to fail promptly without UI until access is restored; they must not mint replacement gateway keys merely to work around local authorisation. Stable signing can improve upgrade continuity but is not a prerequisite for the first application workflow.

There is no credential broker by default. If measurements or store policy require one, it must use a protected local IPC endpoint, bounded in-memory lifetime, explicit lock/unlock, rotation/revocation invalidation and documented session-expiry behaviour. Separate CLI invocations cannot share an in-process cache. Do not add a daemon or persistent plaintext cache merely to optimise an unmeasured cost. Benchmark warm/cold retrieval, concurrent callers and locked-store failures on the supported hosts.

Proxy/client caches mean callback-based rotation is not instantaneous. Record the registrar's refresh/invalidations and verify that the new key is actually in use before revoking the old one, or explicitly account for its bounded cache interval. Tests cover stale caches, command failure, key-store locking, binary replacement, prompt frequency, and callback output purity.

Prefer command-based sbx credential retrieval with `--refresh on-demand`: live Linux checks verify source failure propagation and key rotation without rewriting the command. A time-based cache is an explicit policy choice, since revoking the callback's local reference does not invalidate an already cached credential. Gateway-side key revocation remains the authoritative way to reject that key. The native source-store checks and sbx protocol checks do not establish the contents of sbx's encrypted persistence or signed macOS callback behaviour; those remain separate release qualifications.

## 10. Inspection, planning and execution

### 10.1 Explain versus plan

Provide a dedicated inspection surface, rather than hiding effective configuration in debug logs:

```sh
lilac config explain --client claude --ssh dev.example.invalid
lilac client setup claude --ssh dev.example.invalid --dry-run
lilac client setup claude --sbx ./workspace --dry-run --json
lilac client list
lilac client inspect claude --ssh dev.example.invalid
lilac client inspect --id <binding-id>
```

These command interfaces expose the following behaviours:

- **Explain:** resolve aliases, selectors, adapter defaults, source ordering, and flags. Show the final lilac preferences and origin of each value. Normally requires no target or gateway access.
- **Setup --dry-run:** additionally observe permitted inputs, build client patches, package delivery artifacts in memory, and enumerate all intended operations. Keep the internal plan abstraction but omit a redundant `client plan` command initially; it would otherwise be only an alias with identical semantics.
- **Inspect:** show registry location/history and, when requested, read the actual current target files or kit. It distinguishes observed configuration from what a fresh invocation would generate.
- **Verbose/debug:** add progress, dependency versions, timings and diagnostic context. They are not required to obtain the final configuration or patches.

### 10.2 Plan output

A versioned JSON representation and readable text view show:

1. Canonical target/client identity, alias expansion, and instance-identity confidence.
2. Matching selectors, merge order, final preferences, and field-level provenance.
3. Source-directory manifest and overwritten source fields.
4. Gateway catalogue origin and observation time, selected/filtered models and reasons.
5. Exact file destinations, structured patches, and redacted before/after diffs when current files are known.
6. Generated kit content and guest patch operations for deferred delivery.
7. Credential actions as references: reuse, create, copy to sbx, rotate or revoke.
8. Other operations: dependency checks, file writes, grants, network declarations, optional installation, verification and registry updates.
9. Unresolved preconditions, expected effects, and which steps execute now versus at guest provisioning.

For an unborn sandbox, the final guest file cannot be known: display the exact patch and merge semantics, not a fabricated complete config. A later inspect/verification step can show the actual merged result. Likewise, a planned new key is a symbolic slot, never a real key created for preview.

Plans are recomputed before application and checked against observed file/source hashes. An exported JSON plan is an inspection artifact initially, not a promise that it can be executed later unchanged. Retrospective history has operation summaries and digests; exact old effective configuration requires an explicitly saved report.

### 10.3 Effects and failures

Dry-run permits documented read-only gateway/target observations but no file writes, database updates, secret-store mutation, installs, container actions, or credential creation. `--offline` uses only supplied/local inputs and marks unavailable observations as unknown. Pure rendering accepts a supplied context/catalogue and never fetches metadata itself.

All successful executions derive from the same typed plan used for inspection. Apply records step outcomes, retries only retry-safe actions, and reports pending cleanup. Protect against concurrent lilac updates and external file edits. Do not claim global rollback across remote files, secret stores, Docker, and LiteLLM.

## 11. Gateway runtime and networking

Continue using Docker Compose with LiteLLM's database image and persistent Postgres. Bootstrap supported pinned versions rather than `latest`; keep version changes explicit. Compose project and volume identities remain stable across config edits. Apply environment/Compose changes with recreation as needed; a simple container restart does not update environment definitions.

The availability goal is proportionate disruption, not zero downtime: restart or recreate only the services needed for a change, leave the database running when unchanged, and accept brief gateway downtime. No rolling replacement, redundant gateway instances, or zero-downtime machinery is required.

Minimise routine downtime with this command contract:

| Operation | Compose action |
| --- | --- |
| Apply Compose/environment changes | `docker compose up -d`: recreate changed services, leave unchanged services running |
| `gateway reload`, or YAML-only LiteLLM config update | `docker compose restart --no-deps litellm`, then verify readiness/config visibility |
| `gateway start` | `docker compose up -d` |
| `gateway stop` | `docker compose down`, retaining named volumes |
| `gateway restart` | `docker compose down` followed by `docker compose up -d`; intentional full-stack restart |

Environment changes require recreation of the affected container; Docker cannot mutate an existing container's environment in place. Compose detects resolved service configuration changes, not just image changes. An unchanged database service stays running during `up -d`, but a change to its own config/image can recreate it too. Do not use `down` for ordinary apply/reload. Keep image pulls/upgrades explicit. See Docker's [up](https://docs.docker.com/reference/cli/docker/compose/up/) and [restart](https://docs.docker.com/reference/cli/docker/compose/restart/) contracts.

Configuration mounts must make replaced host files visible inside the container. Prefer an appropriate dedicated directory bind mount rather than relying on single-file bind mounts following atomic file replacements. Verify the effective file inside the container; if a selected mount/runtime combination cannot support reload, recreate only LiteLLM (`up -d --no-deps --force-recreate litellm`) once its database is healthy. Combined config/environment changes take the apply/recreate path and do not need an additional restart. A YAML reload is a process restart with brief downtime and possible interruption of active streams, not a zero-downtime hot reload; test grace periods and readiness explicitly.

Validate native config/Compose before activation where supported and wait for readiness. Compare the running route catalogue with configured routes to report drift, while recognising native database-managed routes. Do not delete or silently import UI-created routes. Test YAML/database precedence for the chosen LiteLLM version. Configuration rollback is not database migration rollback.

`gateway stop` retains data. Destruction is explicit. Gateway runtime commands do not implicitly reconfigure all previously seen clients; updating them is a separate selected or batch operation.

Keep these addresses distinct: Docker host binds, host probe/admin URL, target-visible gateway URL, and container-visible upstream endpoint. A provider's discovery URL may also differ from its container endpoint. Local/SSH/sandbox presets supply defaults, but network assumptions belong to delivery/environment adapters. sbx's host proxy can make a loopback bind sufficient where an ordinary VM connection would require another interface.

Doctor checks config, Compose services, native/runtime drift, known client locations, helper availability, credential status, and target connectivity. Ordinary checks make no completion requests. Explicit inference probes are separate and identify their potential cost; local models can be listed without loading weights. Report skipped, stale, unknown, failed, and healthy states separately.

## 12. Go implementation structure

Go provides a distributable host binary, typed contracts, embedded helpers/assets, HTTP clients, process execution and cancellation. Python remains a deliberate target implementation detail. The largest dependency risks to validate early are syntax-preserving YAML/JSONC edits, platform secret-store access from headless sessions, and consistent Go/Python patch semantics.

Use Cobra, a maintained node-preserving YAML library, standard-library HTTP/JSON, SQLite, and narrow adapters around OpenSSH, Docker Compose and sbx. Use `go:embed` for helpers and presets. No dynamic Go plugins or public extension SDK initially; compiled adapters plus native configuration are sufficient extension mechanisms.

Cobra and Bubble Tea address different layers. Cobra supplies commands, flags, help and shell completion; Bubble Tea supplies an event-driven terminal UI with model/update/view state. Cobra owns the scriptable command surface; Bubble Tea can provide a setup wizard, model picker or interactive inspection view. They compose: a Cobra command can launch a Bubble Tea program using the same application services. Neither is part of domain or planner logic. Non-TTY, `--json`, dry-run output, and credential callbacks remain usable without launching a TUI. Test UI state transitions independently and add PTY tests for interaction/cancellation when a TUI is introduced.

```text
cmd/lilac/
internal/
  cli/                    # Commands and presentation
  config/                 # Preferences, selectors, aliases, provenance
  model/                  # In-memory catalogues, target facts, client intents
  providers/              # Optional native config/discovery/metadata capabilities
  clients/                # Client semantics and patch builders
  delivery/               # Local, SSH, sbx planning and packaging
  environments/           # Optional discovery/lifecycle adapters
  plan/                   # Typed operations, inspection, execution ordering
  gateway/                # Native YAML editing, API, key management
  runtime/compose/        # Gateway lifecycle
  registry/               # SQLite migrations and operational records
  secrets/                # Platform stores and credential placement
  targetio/               # Local/SSH execution, helper protocol
  doctor/                 # Checks consuming shared capabilities
  assets/                 # Python helper, schemas, presets
tests/
  fixtures/               # Shared Go/Python/client/delivery cases
  integration/            # Hermetic multi-component tests
  e2e/                    # Real runtime/SSH/sbx tests
  infra/                  # Repeatable E2E provisioning and teardown
```

Keep interfaces at their consumers and avoid a general dependency-injection framework. Separate data transformation from observation/execution. New clients must not need their own SSH/sbx pipelines; new delivery methods must not copy Claude/OpenCode rendering logic.

## 13. Full testing strategy

### 13.1 Required suite boundaries

| Suite | Coverage | Required environment |
| --- | --- | --- |
| Unit | Resolution, provenance, native config edits, bundles, delivery plans, metadata, identity/key state machines | Go and the documented Python version for helper tests; no Docker, SSH server, live gateway, OS keychain or provider accounts |
| Integration | Multiple real lilac components, built CLI, temporary SQLite, real helper/file IO, loopback HTTP fixtures, protocol-level doubles for external tools/stores | Same portable toolchain; no privileged services, network accounts or nested virtualisation |
| E2E | Actual LiteLLM/Postgres, platform secret stores, real OpenSSH targets, real sbx creation and proxy injection | Provisioned infrastructure with explicitly checked prerequisites |

Unit and integration must run completely in an ordinary Ubuntu/macOS development sandbox and GitHub Actions. External network access is unnecessary after dependency installation. Do not put Docker-required tests into the mandatory integration suite or silently skip them there. Native platform backends receive deterministic contract tests in the portable suites and real-service tests in E2E.

### 13.2 Unit and integration cases

- Selector overlap, exact-match precedence, aliases, flags, source concatenation/reset, and complete provenance.
- Native LiteLLM unknown-field preservation, comments, duplicate public route names, multiple credentials, and bounded metadata edits.
- Exact price-unit conversions, unknown limits, client output budgets, and unsupported-provider passthrough.
- Client × delivery × authentication capability matrix, including identical client semantics across direct application and sbx.
- Real Python helper against temporary homes: JSON/JSONC handling, malformed/unreadable files, modes, symlinks, missing parents, quoting and Unicode paths.
- Golden inspection reports, source/patch digests, redaction with injected test secrets, and differences between deferred patches and observed final files.
- SQLite migration/transaction behaviour, target reincarnation, attempted versus successful timestamps, and registry survival across process restarts.
- Key reuse, host-store failure, failure after minting, interrupted delivery, rotation, revocation, and write-only imported credentials.
- Credential-command protocol, non-interactive failures, registrar contracts and cache-aware rotation; benchmark retrieval without invoking unrelated services.
- Dry-run/offline invariants using dependencies that fail on forbidden effects.
- CLI subprocess tests using isolated homes, fixed clocks and random seeds, local fixture HTTP servers, and controlled command-runner responses.

Run a shared patch fixture corpus through every helper/executor implementation. Introduce failure injection at operation boundaries rather than testing only happy-path mock responses. Tests must not touch the developer's actual config, database, credentials, Docker project or sandbox names.

### 13.3 Real E2E matrix

Required scenarios include:

1. Real LiteLLM/Postgres routes requests to a deterministic local mock inference upstream; no paid account is required.
2. Real SSH setup on Ubuntu and macOS: source composition, client file preservation, permissions, helper bootstrap, credential delivery, idempotent second apply, inspect and key rotation/revocation.
3. Real sbx creation with a generated kit: guest merge against base-kit settings, gateway reachability, scoped key injection, successful inference request, absence of the real key in guest configuration, and recorded verification.
4. Ephemeral sandbox removal/recreation: detect incarnation changes, restore a retained key only under the chosen reuse policy, and handle backend scoped-secret deletion without losing revocation tracking.
5. Mid-operation interruption and rerun: retained host key, partial file updates, stale source/target hashes, failed secret placement, and pending cleanup.
6. Known gateway features added manually remain usable after lilac setup and metadata updates.
7. Gateway YAML reload changes only the LiteLLM process, environment apply recreates only affected containers, and an unchanged database container retains its identity/uptime. Verify atomic-replacement config visibility and readiness after both paths.
8. Command-sourced sbx/local credentials, where supported: background retrieval, scope, store lock/unlock, refresh, rotation and absence of repeated permission prompts in the authorised state.

Use ordinary protocol probes for deterministic inference-path assertions; these do not prove agent runtime compatibility. Add explicit supported-client startup/smoke tests where licensing and unattended execution permit, and report unavailable client smoke coverage separately. Live cloud-provider drift checks are optional scheduled jobs, not prerequisites for the core suites.

An Ubuntu SSH container can cover real OpenSSH quickly, but cannot replace macOS-target tests or sbx's actual microVM/proxy path. Use a real macOS machine/VM for the macOS target lane and an sbx-capable host for the sandbox lane.

### 13.4 Easy infrastructure lifecycle

Ship a small test harness with commands equivalent to:

```sh
just test-unit
just test-integration
just e2e-doctor
just e2e-up ssh-ubuntu
just e2e-run ssh-ubuntu
just e2e-run ssh-macos
just e2e-up sbx
just e2e-run sbx
just e2e-down
```

The harness generates an isolated run ID, SSH keys/known-hosts file, temporary homes, gateway/database, fixture upstream, and backend-specific targets. Output a machine-readable inventory consumed by tests; do not require hand-editing test code with hostnames or ports. Support attaching an existing macOS test host through that inventory.

Pin tested runtime versions; provision prerequisites or print exact installation/setup steps where host authorisation is required. sbx initial grants and an unlocked host secret store may require a one-time interactive setup, after which repeated runs should be unattended. Preflight must fail clearly if that setup is incomplete.

Provision/teardown are idempotent, scoped by run ID, and clean resources after failures. Supply an explicit keep-on-failure option and a stale-run cleanup command. Retain redacted logs, plans, helper results and service versions as test artifacts. Never use or prune unrelated developer resources.

### 13.5 CI policy

Every pull request runs unit and integration suites on Ubuntu and macOS GitHub Actions, using the documented Go/Python versions. CI executes all mandatory tests; missing portable dependencies fail setup rather than skip coverage. Include formatting, static checks, and race tests where supported.

Real-runtime E2E runs through the same harness locally and on dedicated/self-hosted sbx-capable and macOS infrastructure. Standard hosted runners need not support nested virtualisation. Run required lanes on trusted changes/nightly and before release; define required status checks on the appropriate workflow. Untrusted pull requests must not execute on persistent credential-bearing runners. Use isolated disposable runs and publish explicit passed/failed/not-run status, never a skipped E2E lane presented as success.

External client schemas, provider APIs, and LiteLLM/sbx behaviour are version-tested implementation contracts. Keep compatibility tests and supported-version documentation current as those dependencies evolve.
