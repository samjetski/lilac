<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Control plane and preference resolution

## Current scope

Lilac manages gateway bootstrap and lifecycle, client setup for Claude Code and
OpenCode V2, and diagnosis across local, SSH and sandbox targets. For the
operator workflows and delivery differences see [usage](../usage.md).
Cobra commands in `internal/cli` resolve preferences and call `internal/app.Service`;
`internal/client` plans native edits, `internal/targetio` handles local/SSH execution,
and `internal/gateway` owns native bootstrap, Compose and gateway API access.
The registry and native secret store retain metadata and credentials separately.
CLI subprocess integration tests use `//go:build integration`.

`client refresh` selects recorded bindings before any effects. On apply it takes
the same per-root lock as setup, rechecks the registry row and observed
incarnation, and performs a hash-conditional settings write with readback.
The target helper checks the recorded identity and user inside each read or
write, including on separate SSH connections. The operation reads no key
file or native store and makes no registry update. The only credential in a
Claude settings read stays inside the protected settings transformation.
`gateway refresh-metadata` is a separate explicit upstream-to-native step:
resolve one native deployment, match its upstream identity, plan bounded YAML
edits, and compare the source bytes under the setup lock before atomic
replacement. A semantic no-op preserves the original file. Neither refresh
command reloads the gateway. See [operator semantics](../model-refresh.md).

```sh
go run ./cmd/lilac version
go run ./cmd/lilac config explain --client claude --ssh dev.example.invalid --json
```

Foundation packages also implement bounded native configuration edits, an embedded
Python target helper and native host credential stores. Their shared fixtures and
hermetic protocol tests run in the portable suites. `scripts/check.py` is repository
automation, distinct from `internal/targetio/helper.py`.

The standalone `credential-probe` exercises the store boundary explicitly. The
E2E harness provisions gateway/SSH fixtures and prepares sbx kits. Separate
[application E2E runners](application-e2e.md) exercise actual setup. See [editing](config-editing.md),
[credentials](credentials.md), and [E2E infrastructure](e2e.md) for supported
contracts and which real-platform checks are still pending.

The credential callback reads active references from `state.db` without creating
or migrating it. Explicit registry APIs support transactional initialisation and
migration, reference rotation, ownership and cleanup for setup. Foreground macOS
`credential authorize --binding ID` is separate from non-interactive retrieval.
Portable callback tests use isolated databases and memory stores; native evidence
comes from opt-in probes and application runs.

`config explain` reads `<directory>/lilac.yaml`, choosing the directory from
`--dir`, then `LILAC_HOME`, then `~/.lilac`. A missing file means empty preferences;
explanation never creates it. Select exactly one of `--local`, `--ssh NAME`, or
`--sbx NAME`. At this stage `--sbx` accepts a name, not a workspace path. Optional
`--gateway-url` and `--probe-url` flags override file preferences.

JSON output includes `schema_version`, the input path, matching selectors,
resolved values, field origins, and an ordered contribution trace, including
overridden values. URL user information, query strings and fragments are redacted
in both text and JSON output. Source directories are listed, not read or applied.

The current preference reader rejects unknown fields, duplicate keys, multiple
documents, YAML anchors/aliases/tags and null mappings. Selectors use Go's
case-sensitive `path.Match` glob grammar; `*` and `?` do not cross `/`. Invocation
aliases and adapter-specific default values are not implemented yet. The YAML
dependency here is for preference parsing, not a commitment to a native gateway
configuration editor.
