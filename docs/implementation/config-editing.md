<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Bounded configuration editing

These packages implement the native-document and target-helper contracts in
[architecture.md](architecture.md), especially sections 4.1, 5.3, 6.3 and 7.
Editors are pure in-memory transformations; target observation and writes are
separate. Fixtures live in `tests/fixtures/edit/`. No service or Docker is needed.

The implemented application uses `internal/app.Service` to compose sources, plan
Claude edits, retain a key, apply prepared files and verify target authentication
and primary settings. See [usage](../usage.md) for commands and
[application E2E](../specs/application-e2e.md) for real Linux local/SSH evidence. Pure editor
tests are portable and do not establish runtime or OS-store qualification.

## Application source composition

`--config-source DIR` (repeatable) replaces preference `config_sources`; configured
sources otherwise follow selector order. Roots are directories on the invoking
host, with `~/` expansion supported. Missing, unreadable, symlinked or invalid
sources fail. Regular UTF-8 file trees preserve relative paths beneath the selected
target settings directory; `settings.json` maps to the primary `--settings` path.
Instruction and skill text files copy verbatim, with later sources winning.
JSON/JSONC object sources merge recursively and arrays replace. Source JSONC is
parsed as patch data; its comments are not transplanted. Supported existing target
JSONC comments and unknown fields survive; destructive comment edits are rejected.
The gateway/model/authentication patch applies last. Removing a source file does
not delete its previously copied target file.

An incompatible `apiKeyHelper` or custom authentication header is an explicit
conflict. Dry-run uses the same prepared edits without writes or key creation.
Its primary-settings before/after objects are exact after redaction, not textual
diffs: unknown environment values, opaque commands and permission rules are
redacted, and other source bodies are withheld. The target's full document is
preserved except for planned patches; report redaction does not edit it.

## Go APIs

`internal/edit` exposes:

```go
type Result struct {
    Bytes   []byte
    Changed bool
}

func SetYAML(input []byte, path []string, replacement []byte) (Result, error)
func MergeJSON(input, patch []byte) (Result, error)
func MergeJSONC(input, patch []byte) (Result, error)
func RemoveJSON(input []byte, path []string) (Result, error)
func RemoveJSONC(input []byte, path []string) (Result, error)
```

Errors return no partial output. A supported no-op returns the original bytes;
callers must treat input/result byte slices as immutable. Paths are literal key
segments, including empty keys, with no JSON Pointer or dotted-path escaping.
JSON removals traverse objects only. A missing member is a no-op; traversing an
existing non-object is an error. Empty paths cannot replace/remove the root.

### Shared JSON semantics

- Merge requires object roots. Objects merge recursively; arrays and scalars
  replace as complete values. Unknown members survive. Existing member order is
  retained; new members append in patch order.
- `null` is a value. Only an explicit remove operation deletes a member.
- Numbers use exact decimal semantics, including large integers, fractions,
  negative zero and exponent spellings. `1`, `1.00`, and `1e0` compare equal;
  booleans do not equal numbers. No conversion through binary floating point is
  performed. Explicit exponents are bounded to ±1,000,000 in both implementations.
  Ordinary memory/depth limits still apply; this is a config editor, not a parser
  for untrusted, unbounded streams.
- Duplicate keys (including escaped spellings), malformed input, non-finite
  numbers, invalid UTF-8 and unpaired Unicode surrogates fail. Validation includes
  untouched subtrees and patches. Invalid files never become empty objects.
- Go edits JSON/JSONC through HuJSON syntax trees. JSONC accepts line/block
  comments and trailing commas. Patches always use ordinary JSON.
- Python uses standard-library `json`, exact `int`/`Decimal` parsing, explicit
  type-aware equality, and a small exact-number serializer. On a changed ordinary
  JSON document it emits compact JSON plus a newline. Formatting can therefore
  differ from Go, but shared fixture semantics and no-op bytes must agree.

### JSONC preservation and rejection

The supported HuJSON version is the dependency selected in `go.mod`. The editor
modifies AST values/members without whole-document `Format` or `Standardize`.
Unchanged lexemes, unknown members, surrounding comments, closing-container
comments, trailing document comments and whitespace survive. A scalar update on
the client fixture changes exactly the scalar bytes. Insertions preserve existing
syntax but do not attempt indentation beautification.

Replacing a container with internal comments is rejected when its value changes.
Removing a member that owns comments is rejected. This deliberately conservative
policy avoids guessing which remaining field should inherit a user's comment.
Comments on surviving members and container tails remain. Every changed result
is reparsed/validated before being returned; unsafe output syntax is an error.
No-op updates to commented containers are allowed.

### YAML supported subset

`SetYAML` adds/replaces one mapping member or replaces one existing sequence item.
Parents must exist. Sequence segments are canonical zero-based decimal indexes
(`"0"`, `"1"`, …). For example:

```go
result, err := edit.SetYAML(input,
    []string{"model_list", "0", "model_info", "input_cost_per_token"},
    []byte("0.000003"))
```

The replacement is one YAML document/value. Lists replace as complete values;
there is no merge-by-name. The gateway fixture has two `model_name: coding`
entries with independent `model_info.id`, upstream endpoints and credentials.
Tests prove a metadata edit to one deployment leaves both entries intact.
Callers selecting by deployment ID must resolve and validate that identity before
constructing an index path; the editor does not infer identity from public names.

The supported document has string mapping keys and a single YAML document.
Duplicate keys, complex/non-string keys and YAML merge keys (`<<`) are rejected.
Unknown values, scalar styles, tags and comment-bearing nodes are retained.
Changed documents are re-emitted and may normalize indentation/formatting.
No-op detection compares node kind/tag/value and children, ignoring presentation
and comments in the replacement; it does not resolve alternative YAML numeric
spellings or reorder mappings to infer equivalence.

An anchor or alias on the traversal path, in the replaced subtree, or in the
replacement is an error, including apparent no-ops. Unrelated anchors/aliases can
remain intact. This prevents updating an anchor and accidentally changing every
alias consumer. Replacing a container with descendant comments is rejected;
outer comments on an edited node are explicitly transferred. YAML deletion,
multi-document streams, automatic parent creation and general YAML patching are
outside this API.

For the library behavior behind these boundaries see the [YAML evaluation](../specs/yaml.md).

## Embedded target protocol v1

`internal/targetio.Helper` is embedded Python source; `targetio.Run(ctx, python,
Request)` executes it locally with `python -I -c`, sends one JSON request on stdin,
and decodes one JSON report from stdout. The executable is explicit; this API
does not install or discover Python. Python **3.10+**, POSIX directory-descriptor
operations and `fcntl` are required. The local/SSH transport uses this embedded
helper with an explicit target Python (`--target-python`, preference `python`,
then `python3`). It does not install Python. macOS users should install/select a
known interpreter, for example `python3.13`.

The protocol intentionally handles **one file per request**. Example:

```json
{
  "version": 1,
  "root": "/home/example",
  "path": ".config/client/settings.json",
  "op": "merge",
  "format": "json",
  "expected_sha256": "missing",
  "mode": 384,
  "patch": {"provider": {"enabled": true, "optional": null}}
}
```

By default, the root and all parents must already exist. Prepared application may
set `create_parents: true` to create missing directory components at mode 0700;
this option is valid only for `write_prepared`. `root` is absolute (including `/`),
`path` is relative to it, and every component must be symlink-free; resolve a
legitimate symlinked home explicitly at observation time. Empty, dot, dot-dot and absolute destination
paths are rejected. No tilde, environment or shell expansion occurs. Quotes and
Unicode in paths are ordinary characters. `.lilac-*` destination basenames are
reserved.

| Operation | Additional fields | Behavior |
| --- | --- | --- |
| `merge` | `patch` object | Deferred ordinary-JSON recursive merge |
| `remove` | nonempty `keys` string array | Deferred ordinary-JSON member removal |
| `write_prepared` | `content_base64`, mandatory `expected_sha256`, optional `create_parents` | Exact host-prepared UTF-8 bytes; format `json`, `jsonc` or `text` |

`expected_sha256` is a lowercase SHA-256 hex digest of the observed bytes, or
`"missing"` to require absence. It is optional only for deferred merge/remove.
Missing JSON is treated as an empty object; an empty merge or removal against a
missing file does not create it. Empty, malformed and unreadable existing files
are distinct from missing files.

**Deferred JSONC editing is explicitly unsupported.** It returns
`deferred_jsonc_unsupported`. The host must observe current bytes, run the HuJSON
editor, and supply prepared bytes with the observation hash. The helper trusts
the host's JSONC validation and does not parse or strip comments. Ordinary prepared
JSON is parsed/validated by the helper as well. Raw `write_prepared` is a trusted
executor boundary, not a JSONC validation service. Prepared text is UTF-8 checked
but not interpreted as JSON; deferred text edits are also unsupported.

The transport also exposes read-only `observe`, `read` and `verify` operations.
They create no directories or edit locks. Observation returns home/user/platform
and available target identity. Read accepts absolute, home-relative or `~/` paths,
distinguishes missing from unreadable, and returns bytes through the private JSON
protocol. This read-path expansion is separate from the root-relative apply API.
Verification sends authenticated `GET <base-url>/v1/models`, retaining an optional
base-path prefix; it rejects redirects and ignores inherited HTTP proxies. Supply
the intended target-visible port explicitly in the URL. Keys and request payloads
travel on stdin, never in command arguments. Verification proves HTTP access,
not a completion or an actual agent run.

Example success report:

```json
{
  "version": 1,
  "status": "applied",
  "path": ".config/client/settings.json",
  "before_sha256": "missing",
  "after_sha256": "<lowercase SHA-256>"
}
```

Statuses are `applied`, `noop`, and `error`. Errors have a stable `code`, exit
nonzero, and never echo content, parser excerpts or exception paths. Success
reports include the requested root-relative path and before/after hashes. Examples
of error codes include `hash_mismatch`, `duplicate_key`, `invalid_json`,
`parent_missing`, `permission_denied`, `unsafe_path`, `unsafe_file`,
`prehash_required`, and `python_3_10_required`. `Run` returns both the structured
error report and a Go error. Launch/protocol failures are separate Go errors.

### Write guarantees and boundaries

- Directory components and the final file are opened using `dir_fd` and
  `O_NOFOLLOW`. Non-regular, multiply linked and foreign-owned destination files
  are rejected. Symlink roots, parents, final files and lock files are tested.
- Cooperating helper processes serialize using a protected, persistent
  `.lilac-edit.lock` in the destination directory. Exclusive lock creation handles
  the concurrent-open case exercised on macOS. The lock contains no config data;
  callers must not unlink it while helpers may be running.
- Read and transform under the lock, verify the expected hash, stage on the same
  filesystem with exclusive creation, flush/fsync, recheck current bytes, then
  atomically replace. Temporary data starts at `0600`; supported final modes are
  decimal `384` (`0600`, default) and `256` (`0400`). Changed legacy `0644` files
  become protected; ACLs/xattrs and prior inode metadata are not copied.
- No-op leaves the destination bytes, inode, modification time and mode alone.
  The coordination lock may still be created. No-op does not repair an existing
  permissive file mode.
- Staging is removed on handled pre-replace failures. A crash can leave a protected
  `.lilac-*` staging file for later cleanup. A directory-fsync error after replacement
  reports `applied` with `durability: "unverified"`, not a false rollback claim.
- Atomic replacement is per file. The application prepares all documents first,
  records outcomes and coordinates partial-completion/key recovery above this API.
  Neither helper nor application promises batch transactions or automatic rollback.
- Hash checks plus the lock prevent lost updates among cooperating helpers and
  detect observed external changes. POSIX rename offers no hash-conditioned CAS:
  a noncooperating writer can still race between final check and rename. Directory
  descriptors avoid following substituted symlinks, but hostile same-user
  directory renames/lock replacement and in-place writers are not fully excluded.
  Treat the root and its directory ownership as trusted target configuration.

## Conformance and integration

Run using the repository's Go toolchain:

```sh
PYTHON=python3.13 go test ./internal/edit ./internal/targetio
PYTHON=python3.13 go test ./internal/edit -run TestYAMLLibraryComparison -v
PYTHON=python3.13 go test -race ./internal/edit ./internal/targetio
```

Tests choose `LILAC_TEST_PYTHON`, then `PYTHON`, then `python3`. Only the unconfigured
default may fall back to `python3.13` if unavailable/older than 3.10. An explicit
missing/old interpreter is a hard failure, never a skip. A version-gate test also
exercises rejection of a simulated 3.9 interpreter.

The shared merge corpus runs through both Go formats and the real embedded helper
in temporary homes. It covers exact large numbers, numeric-spelling no-ops,
null, recursive objects, whole lists, boolean distinctions, Unicode and duplicate
keys. Integration verifies exact prepared JSONC writes, stale hashes, atomic inode
replacement, protected modes, no-op inode/mtime, malformed/unreadable files,
missing parents, quoted/Unicode paths, symlinks/hardlinks, concurrent helpers and
cleanup after an injected replace failure. These are hermetic local tests; Linux
and Python 3.10 platform coverage remains a CI/platform-matrix responsibility.
