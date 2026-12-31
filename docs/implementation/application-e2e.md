<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Application E2E procedures

See the [versioned gateway and client results](../specs/application-e2e.md) for what these runs established.

## Reproduce

Use an explicitly authorized Linux or Mac Docker host. Native Linux is recommended
for this pinned image because of the [observed emulation failure](../specs/application-e2e.md#earlier-software-qemu-blocker-superseded-by-native-passes).
Linux client tests require unprivileged Python 3.10+, SSH tools, `dbus-daemon`,
`gnome-keyring-daemon`, and `secret-tool`.

Build the platform-appropriate CLI after verifying the binary directory:

```sh
ls bin
go build -o bin/lilac ./cmd/lilac
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/lilac-linux-amd64 ./cmd/lilac
```

When using another host, transfer a current `git archive HEAD`, the crossbuilt
binary, and these application test scripts into a new protected directory. Do not
copy unrelated untracked files. Verify parent directories before creating assets.

Run on the Docker host, with `LILAC_BINARY` pointing to the appropriate executable:

```sh
python3 tests/e2e/application_gateway.py \
  --lilac "$LILAC_BINARY" --docker-context "$DOCKER_CONTEXT" \
  --build-upstream --keep
```

Alternatively, `--upstream-image "$FIXTURE_IMAGE"` can reuse an image built from
the repository's SSH fixture Dockerfile. The gateway runner creates a protected
root under canonical HOME. Successful private output supplies `FIXTURE_ROOT` and
the selected port. Do not publish deployment paths, addresses, or credentials.

```sh
python3 tests/e2e/application_clients.py \
  --root "$FIXTURE_ROOT" --lilac "$LILAC_BINARY" \
  --docker-context "$DOCKER_CONTEXT"
python3 tests/e2e/application_lifecycle.py \
  --root "$FIXTURE_ROOT" --lilac "$LILAC_BINARY" \
  --docker-context "$DOCKER_CONTEXT"
```

The client runner is intended for a fresh fixture. It starts a private native
Secret Service scope, creates a controller root whose `.env` contains only the
gateway master key, and exercises local and SSH targets. No secret is printed.
The SSH fixture's keys and settings exist only within the disposable fixture.

Allow at least 20 minutes **per activation** plus cleanup time in the outer
supervisor. Start/reload/apply/restart use `--timeout 20m`; `stop` does not accept
that flag at the tested revision. Gateway dry runs do not activate containers.
The runner suppresses raw CLI/Compose output and emits passed stages only after
assertions complete. `--keep` retains a gateway fixture only on success; ordinary
gateway failures clean up its exact Compose resources. External interruption may
require manual fixture teardown.

### Fixture identity and Compose isolation

`application_fixture.py` clears **all** inherited `COMPOSE_*` variables, plus
gateway credential/port overrides used by the runner. Every fixture Compose call
passes explicit `--project-directory`, `--project-name`, `--env-file`, and `--file`.
Client, lifecycle, upstream-refresh, probe, and teardown code share these helpers.

Immediately after actual `init`, before creating project resources, the runner
exclusively creates the protected `application-owner.json` marker. Schema 1 records
the canonical root path, directory device/inode, generated project/root identity,
and creator tool/UID. It is not regenerated from mutable `.env` during cleanup.
Validation requires an owned mode-private direct fixture directory under canonical
HOME; symlink roots/metadata, foreign or missing markers, copied-root identities,
and changed `.env` project identities are rejected before Docker is invoked.
Teardown uses `down --volumes` and omits `--remove-orphans`; the SSH target is a
declared service in the fixture Compose file.

The portable tests mock Docker execution and prove hostile environment variables
cannot redirect a valid teardown, while foreign/missing markers, changed projects,
and symlinks cause **no Docker call**. This marker format applies to newly created
fixtures. Earlier unmarked live fixtures were already removed; the cleanup helper
does not adopt an unmarked root.

### Protocol assertion

`application_messages.py` runs on the configured target and reads the actual
generated settings' model, base URL, auth token, model picker, and context limit.
It sends an Anthropic Messages request, requiring an assistant message containing
the exact deterministic text. It rejects redirects and inherited HTTP proxies.

```sh
python3 tests/e2e/application_messages.py --settings "$GENERATED_SETTINGS"
```

The pinned LiteLLM version translates this route into upstream OpenAI Responses.
`application_upstream.py` supports JSON Responses and Chat Completions, plus a
narrow Responses SSE sequence for the agent smoke. The original chat-only mock produced HTTP 404 at `/v1/responses`; this
was a fixture gap, fixed entirely in the owned application test files.

### Optional actual Claude agent smoke

The real CLI smoke passed with **Claude Code 2.1.296**, using the official native
Linux x64 distribution (no Node/npm or global installation). Its SHA-256 was
verified against both the versioned official manifest and the pinned test value:

```text
24972e3bc859fab2b46ed4c1e51f7d6130f06d3bd550811a114640de3370d0de
```

Distribution metadata:

- Installer reference: `https://claude.ai/install.sh`
- Manifest: `https://downloads.claude.ai/claude-code-releases/2.1.296/manifest.json`
- Binary: `https://downloads.claude.ai/claude-code-releases/2.1.296/linux-x64/claude`

The fixture downloader places the verified executable in a new private prefix;
it does not run shell-integration installation or change user profiles. Check the
parent directory first:

```sh
ls -ld "$AGENT_PARENT"
python3 tests/e2e/application_agent.py --download-dir "$AGENT_PARENT/claude-fixture"
```

Start a **fresh** gateway fixture with `--context-tokens 131072` in addition to the
normal gateway runner flags. The original 8192-token fixture was correctly
propagated into generated settings, but Claude Code stopped locally with
`Prompt is too long` before an API call. The larger context is declared in native
gateway YAML, discovered by Lilac, and written by normal setup; the agent helper
does not patch generated settings or override the model/base URL/token/context.
For standalone protocol checks on this fixture, also pass
`--context-tokens 131072` to `application_messages.py`.

Enable the optional local-lane smoke:

```sh
python3 tests/e2e/application_clients.py \
  --root "$FIXTURE_ROOT" --lilac "$LILAC_BINARY" \
  --docker-context "$DOCKER_CONTEXT" \
  --claude-binary "$AGENT_PARENT/claude-fixture/claude"
```

The actual CLI's `--help` was checked before selecting invocation flags. The
smoke uses `--print --output-format json`, `--tools ""`, `--permission-mode dontAsk`,
`--restricted`, an empty strict MCP configuration, `--setting-sources ""`, and
`--settings` pointing directly at the Lilac-generated file. It disables session
persistence, slash commands, and Chrome integration and supplies a short system
prompt. No model, gateway URL, or auth credential is passed separately to the CLI.
It uses a new HOME, `CLAUDE_CONFIG_DIR`, XDG directories, and empty working directory;
its environment is allowlisted rather than inherited. Nonessential traffic,
autoupdates, telemetry, and error reporting are disabled. No OAuth credentials,
developer keys, ordinary user configuration, or existing MCP servers are copied.
The subprocess has a 120-second deadline, tools are disabled, and the result must
report one turn. No login/license refusal was encountered.

Observed result: exit 0, `is_error=false`, `num_turns=1`, response text
`lilac fixture response`. Generated settings bytes, mtime, and inode were unchanged.
The gateway recorded five successful `/v1/messages` requests across the full
run: four nonstreaming local/SSH protocol probes and one agent request. The
upstream's metadata-only counter recorded exactly four JSON `/v1/responses`
requests and one streaming `/v1/responses` request. The narrow SSE fixture emits
created/in-progress, message/content-part, text-delta/done, and completed events;
it never emits tool calls. All remaining local/SSH acceptance assertions passed
in this agent-enabled run. This is a one-turn CLI smoke, not interactive or
tool-execution coverage.

Probe contract tests (not a substitute for live evidence):

```sh
python3 -m unittest discover -s tests/infra -p 'test_application*.py'
```

## Cleanup and redacted inventory

Client and lifecycle runners explicitly delete their gateway keys. The client
runner stops its private native session, deleting its private keyring data. The
gateway cleanup removes the exact generated Compose project, its volumes, and
the fixture root:

```sh
python3 tests/e2e/application_gateway.py \
  --docker-context "$DOCKER_CONTEXT" --cleanup-root "$FIXTURE_ROOT"
```

If externally interrupted during client tests, stop any still-running private
session first using `tests/infra/credential_session.py stop --scope "$SCOPE"`.
Never remove another session or use global Docker prune. Volume deletion is
explicit fixture teardown, not normal gateway lifecycle behavior.

The recorded runs removed fixture directories, containers, volumes, networks,
keys and temporary SSH access, and stopped private credential sessions.
