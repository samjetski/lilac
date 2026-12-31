<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Usage

## Build and prerequisites

Follow the [installation guide](install.md) to install or update Lilac. Install Claude Code separately or use setup's `--install`. Each local/SSH target needs Python
**3.10+**; on macOS, install an explicit interpreter (`brew install python@3.13`)
and select `--target-python python3.13`. The default is `python3`, without installation.
The invoking host needs an unlocked native Keychain or Linux Secret Service session.

Gateway operations use Docker Engine plus Compose and inherit Docker's selected
context/environment. Check `docker context show`, `docker info` and
`docker compose version`; select the intended context before activation. Configuration root order
is `--dir`, `LILAC_HOME`, then `~/.lilac`; examples use the default.

## Bootstrap and native routes

For Foundry/oMLX discovery or updating bindings after a gateway change, see
[Discover upstream models and refresh client metadata](model-refresh.md).

For an Anthropic-backed route, see [Connect Anthropic-hosted models](anthropic.md).

```sh
lilac init
# Alternatively, for a missing destination:
lilac init --litellm-config /absolute/path/to/native.yaml
```

Only missing `litellm-config.yaml`, `docker-compose.yml` and `.env` are created.
The default route list is empty. Import copies native YAML verbatim; it does not
rewrite credentials. In an imported source, set `general_settings.master_key` to
`os.environ/LITELLM_MASTER_KEY` so it matches the generated `.env` master key.
Rerunning init preserves existing files, including user Compose and environment edits.

Edit `~/.lilac/litellm-config.yaml`, for example:

```yaml
model_list:
  - model_name: coding
    litellm_params:
      model: openai/REPLACE_WITH_PROVIDER_AVAILABLE_MODEL
      api_key: os.environ/OPENAI_API_KEY
general_settings:
  master_key: os.environ/LITELLM_MASTER_KEY
```

Replace the upstream model placeholder with a model actually available to your
provider account. `coding` is the public route alias selected by clients. Add your
provider's `OPENAI_API_KEY` manually to the native `.env`; no paid key is supplied
here. Preserve all generated variables, especially root/project identity, master
key, salt and database password. The environment reader accepts literal assignments,
not shell commands or expansion. Native LiteLLM configuration remains authoritative.

## Docker Sandboxes (sbx)

On the machine running local `sbx`, use a gateway **HTTPS origin trusted by
the sbx host**. sbx 0.55 forwards plaintext HTTP requests without injecting
host credentials. The host `--probe-url` may still use loopback HTTP. Use
a hostname and port the proxy reaches under the same name as the TLS
certificate; a `host.docker.internal` → `localhost` rewrite can break TLS
hostname verification. Keep the lilac executable, state and host temp directory
outside writable sandbox mounts.

For the stock HTTP stack, start Lilac's loopback TLS listener in a separate
terminal on the sbx host. Supply a certificate and key for a DNS name that
resolves to `127.0.0.1` there and is routed through the guest proxy. The sbx
host must already trust the certificate chain.

```sh
lilac gateway serve-https --hostname "$GATEWAY_HOST" --cert "$CERT_PEM" --key "$KEY_PEM"
```

Use its printed **Gateway URL** and **Probe URL** for setup. The listener uses
port 4443 by default (`--port 0` chooses a free port) and forwards to the
gateway root's configured `LITELLM_PORT`. Keep it running while the sandbox
uses the gateway. Stopping it leaves the original Compose gateway running.

```sh
lilac client setup opencode --sbx dev --model coding \
  --gateway-url https://gateway.example.net --probe-url http://localhost:4000 --dry-run
# Repeat without --dry-run to prepare a new private kit and print the commands.
```

`claude` uses the same workflow. Setup resolves `sbx` and `sbx:NAME`
preferences and captures native sources and compatible models. Dry-run reads
the catalogue without writing a kit, contacting sbx, or minting a key. Real
preparation creates a fresh incarnation under `<lilac-dir>/kits/<kit-id>/`.
It is **prepared**, not running or verified. The printed `sbx create` command
uses the matching official workload with no host workspace mounted.

1. Review the kit's `credential-binding.json` and merge its single `bindings`
   entry into `~/.config/sbx/credentials.yaml` on the sbx host. Keep existing
   entries. It authorizes that service only for the gateway host and port.
2. Run the printed `sbx create --name … --kit …` command. This builds a v3
   mixin with a private Python helper for Linux amd64/arm64. The install hook
   merges native settings as the guest user. Existing guest documents must be
   ordinary JSON; a commented JSONC guest file or conflicting authentication
   setting fails closed. Host JSONC sources can be composed during preparation.
   `--install` is for local/SSH clients; sbx uses the workload's client.
3. Run the printed activation command, for example
   `lilac client setup opencode --sbx dev --activate-kit KIT_ID`.
   Activation reads the guest setup marker and checks the runtime UUID,
   registers `lilac credential get` as a sandbox-scoped, on-demand callback,
   and checks `/v1/models` from the guest with the public `proxy-managed`
   sentinel. The host probe must reject the sentinel directly. Only successful
   guest verification advances the verification timestamp.

Repeat activation to reuse the retained key. Add `--create-key` to rotate;
`--resume` reconciles an interrupted activation. A replacement sandbox with the
same name needs a new kit, credential service, and grant. Offline metadata is
available with `client list` and `client inspect --id KIT_ID` after activation.

`lilac client setup opencode --sbx dev --revoke-kit KIT_ID` disables the host
callback and revokes the managed gateway keys, even after sandbox removal.
Remove the inert service approval from `credentials.yaml` if no longer needed;
remove just that kit's scoped `sbx secret` entry if the sandbox still exists.

## Gateway lifecycle

### Diagnose the gateway or a client

```sh
lilac doctor
lilac doctor --local
lilac doctor --local --credentials
lilac doctor --ssh dev --client opencode --ssh-config ~/.ssh/config
lilac doctor --sbx dev
lilac doctor --sbx dev --client opencode
lilac doctor --client claude --sbx dev --binding KIT_ID --model qwen3-coder --json
lilac doctor --local --client claude --send-message
```

Bare `doctor` checks the selected configuration root, native and staged gateway
files, Docker context and Compose services, HTTP readiness, and the administrator
model catalogue. It needs no client and does not contact registered targets.

A target report checks each recorded binding, using its configured model
when available. No model argument is required; `--model` checks a different
route. With no model selection it checks catalogue access. Target-only JSON
contains a `bindings` array. Filtering by client or binding retains the
single-report format; if the client has multiple incarnations, use `--binding`
to select one. Prior guest verification is shown as history. A missing context limit is
informational. Local and SSH checks use the target helper, its observed identity,
the retained and delivered credential, and the catalogue as seen from the target.
Use `--probe-url` if the controller reaches the gateway at a different address
from the configured host probe. `--target-python` can select the target interpreter.

`--credentials` allows a foreground macOS Keychain prompt if the normal read
is denied. On local and SSH targets it also checks the delivered credential
with an authenticated `GET /v1/models` from that target, even if the retained
key cannot be read or does not match. The two results are reported separately;
a successful target request does not clear a host credential failure. No model
message is sent unless `--send-message` is also selected.

Ordinary diagnosis sends no model messages. `--send-message` requires an
explicit target, `--client`, and one identifiable model route. It can incur
provider charges, spend records and native session state. Doctor launches the
selected native client in a temporary workspace and home, using an isolated
copy of the checked route. A one-use loopback relay forwards only the selected
model's test turn, with a 128-token output ceiling. The report records whether
the reply matched and how long it took; it does not print the prompt, reply or key.

After the host checks for all bindings, doctor compares the current sandbox UUID to the recorded one.
A guest request needs a confirmed running sandbox and an atomic no-start exec
capability. **sbx 0.55 has no such flag**: doctor can diagnose replacement on
that version, but reports an inconclusive guest check rather than running an
exec that could start a stopped sandbox. A requested check that fails or cannot
be established returns a nonzero exit status, including in JSON mode.

```sh
lilac gateway start --timeout 10m
lilac gateway status
lilac gateway open
# Include raw Compose diagnostics:
lilac gateway start -v
# Suppress progress and the human success report:
lilac gateway start -q
```

| Command | Effect |
| --- | --- |
| `gateway start`, `gateway apply` | Compose `up -d`; recreate changed services |
| `gateway reload` | Restart only LiteLLM (`restart --no-deps litellm`) after staging YAML |
| `gateway stop` | Compose `down`, retaining named volumes |
| `gateway restart` | Full-stack `down` then `up -d`, retaining volumes |

Start/apply/reload/restart accept a positive `--timeout` (default **2m**) for total
activation and readiness. All mutating gateway commands support `--dry-run`.
Progress goes to stderr: terminals refresh elapsed time every second; redirected
output gets phase messages and updates every ten seconds. `-v` / `--verbose`
also streams raw Compose stdout/stderr to stderr (potentially including credentials)
and uses plain-text progress. `-q` / `--quiet` suppresses progress and human success
output, but keeps errors and explicit `--json` reports. The flags are mutually
exclusive. Dry runs and status probes do not emit progress.
Use apply for Compose/environment changes and reload for YAML-only changes.
Activation copies root YAML to `runtime/config/litellm-config.yaml`; the dedicated
directory mount makes atomic replacements visible. This is derived staging, not
a new desired-configuration language or metadata cache. Edit the root source;
custom Compose must retain this mount. Keep the generated Compose project stable.
Status reports HTTP `/health/readiness` only, not container inventory or route equality.

`gateway open` launches the local `/ui` dashboard with macOS `open` or Linux
`xdg-open`, using the same configured port as gateway status (including a
`LITELLM_PORT` environment override). It does not start the gateway or sign you in.

`lilac config path` prints absolute paths for `lilac.yaml`, `litellm-config.yaml`,
`docker-compose.yml` and `.env`, one per line, without reading or creating them.
`--json` returns an object with `preferences`, `litellm`, `compose` and
`environment` fields. Directory precedence is `--dir`, `LILAC_HOME`, then
`~/.lilac`.

## Configure Claude locally or over SSH

Setup shows phase progress and elapsed time on stderr, using the same terminal
refresh and redirected-output intervals as gateway operations. `-q` / `--quiet`
suppresses progress and human reports, while errors and explicit JSON remain.
`-v` / `--verbose` adds live operation details (key lifecycle actions, file writes
and verification) in plain text. It does **not** expose raw installer, SSH or
credential-helper output. The flags are mutually exclusive; `--dry-run` emits
only the plan/report, without progress. Quick inspection commands and the
credential callback retain their existing output contracts.

Add `--install` to install native Claude Code if missing:

```sh
lilac client setup claude --local --install --model coding --dry-run
lilac client setup claude --local --install --model coding
lilac client setup claude --ssh dev-box --install --gateway-url http://gateway.example:4000 --model coding
```

This uses the official native installer, on the **stable** channel, as the target
user without sudo. It supports macOS/Linux x64 and arm64; the target needs
Python 3.10+, bash, curl or wget, and HTTPS access to Claude's download service.
The bootstrap is fetched from the official redirect destination of
`https://claude.ai/install.sh`; its native installer verifies the binary checksum.
Existing `claude` executables on PATH or at `~/.local/bin/claude` are reused,
not upgraded. Applying setup checks `claude --version`. An unusable launcher is
reported as an error rather than replaced.

Dry-run only checks executable presence and installer prerequisites: it never
downloads or runs the installer or Claude. Reports include an `installation`
object (`path`, `status`: `planned`, `present`, or `installed`) and installation
effects. Without `--install`, setup does not inspect or install the executable.
Ensure `~/.local/bin` is on the target PATH; lilac does not edit shell profiles.
With `--install`, the default setup timeout is **10m** instead of 2m; an explicit
`--timeout` still takes precedence, and the installer itself is capped at 10m.

Installation runs under the setup lock and recorded attempt, before new keys or
configuration writes. Installer failure stops setup. Installed binaries are not
rolled back if later configuration fails; retry reuses them. After interruption,
use `--resume` as usual. Raw installer output is withheld from reports.

```sh
lilac client setup claude --local --target-python python3.13 --model coding --dry-run --json
lilac client setup claude --local --target-python python3.13 --model coding
lilac client setup claude --ssh dev-box --target-python python3 \
  --gateway-url http://gateway.example:4000 --model coding --dry-run
```

Replace `dev-box` and the gateway URL explicitly. SSH setup requires a target-reachable
`--gateway-url` or selector preference; lilac does not infer hostnames. The generated
Compose bind is loopback-only. Remote clients need an explicitly reachable bind or
tunnel. `--probe-url` is the invoking host's admin/probe address, distinct from the
target URL; include the intended port in both. URL base-path prefixes are supported.
`--ssh-config PATH` uses an invocation-only OpenSSH configuration; it is not persisted
and must be supplied again when needed. Setup defaults to `~/.claude/settings.json`;
`--settings` selects another target path. Its timeout defaults to 2m (10m with
`--install`), maximum 30m;
cleanup and attempt recording can use bounded grace periods after cancellation.

Setup discovers served Claude-compatible models; `--model` overrides an existing
selection, otherwise a valid existing model or the first sorted compatible model
is used. It sets native gateway/auth/model fields and available context metadata.
An existing `apiKeyHelper` or conflicting custom authentication headers causes an
explicit conflict; resolve it yourself before retrying.

Reusable `lilac.yaml` preferences can select Python and host source directories:

```yaml
clients:
  local:
    python: python3.13
    claude:
      config_sources: [~/agent-config/claude]
```

`--config-source DIR` repeats and replaces configured sources. Sources are local to
the invoking host (roots may use `~`); file trees preserve relative paths under the
target settings directory, including instruction/skill files. Later sources win;
JSON/JSONC objects merge, lists replace, text copies verbatim, then gateway patches
apply. Missing/invalid sources fail. Supported JSONC target comments survive;
destructive comment edits fail. Removing a source does not delete old target files.
`lilac config explain --client claude --local --json` shows preference provenance.

Dry-run reads inputs but writes no target files, key-store values or database rows
and mints no keys. Reports show exact redacted before/after primary-settings objects
and planned operations, not a byte-for-byte text diff. Unknown environment values,
opaque commands and permission rules are redacted; text source bodies are withheld.
Redaction affects reports only: full target content survives except planned patches.

## Keys, recovery and inspection

An unknown existing token on first setup requires `--adopt-key` (verify and retain)
or `--create-key` (replace). A clean installation creates a managed key; repeat setup
reuses it. Retained values live in the host native store; SQLite holds references
and lifecycle metadata. Direct local/SSH delivery writes the client token to protected
native settings. Adopted keys are not automatically revoked by that binding.
Managed keys are intended for one binding and should not be shared with other clients.

Use setup with `--create-key` to rotate. Old managed keys are revoked only after
successful target verification; failed cleanup remains tracked. Retry setup to
reconcile pending old managed-key cleanup after successful delivery. An interrupted
pending attempt requires `--resume`; the root `.setup.lock` flock prevents takeover
of an active owner. Durable exact-alias recovery covers crashes before and after mint.
Target identity changes fail explicitly; a replacement workflow is not implemented.
Identity uses a hash of the public SSH host key where available, otherwise Linux's
machine ID or macOS's platform UUID. The raw machine ID/UUID is not recorded.
If no stable identity can be read, setup warns that sameness cannot be verified.
An older binding without an identity may show this warning once more while
recording the newly available identity; subsequent setup can check it normally.

```sh
lilac client list
lilac client inspect claude --local
lilac client inspect --id UNIQUE_ID_PREFIX --live
lilac client inspect claude --ssh dev-box --live --ssh-config /absolute/path/to/ssh-config
```

List and default inspect are offline. Inspect shows pending cleanup; `--live` observes
identity and current redacted primary settings. On desktop macOS, an existing binding
can use `lilac credential authorize --binding ID`; choose **Always Allow** for future
background reads. This creates/rotates nothing. Linux unlock uses desktop/Secret
Service tools; no Linux authorization UI is implemented. See [credentials](implementation/credentials.md)
for callback deadlines and qualification limits, and [application E2E](specs/application-e2e.md)
for actual native Linux local/SSH and one-turn streaming-agent evidence. Portable
tests are separate; full macOS application/UI and SSH agent-binary coverage remain open.

To reauthorise every active binding in the selected config directory:

```sh
lilac credential authorize --all
lilac credential authorize --all --json --timeout 10m
```

When an existing client key needs authorization, interactive `client setup`
on the controller's macOS desktop retries the read with a native Keychain dialog.
Choose **Allow** for this setup or **Always Allow** for future access. This also
works for `--ssh` targets when lilac itself is running locally. Dry runs, JSON,
quiet mode and redirected input/output do not request a dialog.

`--all` and `--binding` are mutually exclusive. The batch runs sequentially,
deduplicates shared credential references, and skips revoked bindings and old
superseded keys. Ordinary failures are reported per binding and remaining
bindings are attempted; any failure returns a nonzero exit status. The timeout
is for the entire batch (default 2m, maximum 10m); after it expires, no further
prompts are started. A pending system dialog cannot be dismissed by lilac.
JSON contains `authorized`, `failed` and `results` with binding IDs, statuses
and credential-free errors. A missing/empty registry is a successful empty batch.
No registry or credential values are changed, and macOS may still prompt
separately for each item.

## Configure OpenCode V2

With a running LiteLLM gateway:

```sh
lilac client setup opencode --local --dry-run --json
lilac client setup opencode --local --model coding
lilac client setup opencode --ssh dev-box --gateway-url http://gateway:4000 --model coding
lilac client inspect opencode --local --live
```

The preview reads the live catalogue and the selected target's global configuration.
It uses `$XDG_CONFIG_HOME/opencode` (default `~/.config/opencode`), selects an
existing `opencode.json` or `opencode.jsonc`, and proposes `opencode.jsonc` for a
new configuration. If both exist, choose one with `--settings`. For a server that
uses a different environment from the target shell, pass its config path explicitly.

Native `config_sources` from the `opencode` selector and `--config-source` compose
with the target using the same JSONC merge rules as Claude. Either source
filename `opencode.json` or `opencode.jsonc` maps to the selected primary file;
conflicting destinations fail. The proposed `lilac` provider uses the V2
OpenAI-compatible runtime and the target-visible `/v1` endpoint. Its `settings.apiKey`
references a private file beside the selected configuration, for example
`{file:./opencode.jsonc.lilac-key}`. There is no environment variable to export.
It lists compatible public model IDs.
An existing unrelated default model is preserved unless `--model` selects a
gateway ID. A differently configured provider already named `lilac` is reported
as a conflict.

`result.files[].managed_patch` shows the generated provider settings; paths and
change flags describe additional files. The preview does not print existing
OpenCode config bodies or write files. Apply retains the original credential in the
controller's native store and writes the target key file with mode `0600` before
publishing the configuration. Neither OpenCode's account database nor legacy
`auth.json` is used. Live inspection reports provider presence and model count
without reading back the key for display.

Repeat setup to reuse the credential, use `--create-key` to rotate, or `--adopt-key`
to adopt a verified existing key from the designated key file. Use `--resume` for an
interrupted setup. If an already-running OpenCode session still uses an old key
after rotation, use `/reload`.

Add `--install` on local or SSH setup to install the native OpenCode V2 CLI if
missing. For example, `lilac client setup opencode --local --install`. Lilac
checks `PATH`, then `~/.opencode/bin/opencode`. On apply it verifies `--version`;
an existing V1 stops setup with `OpenCode V1 detected` and is not replaced.
Dry-run reports the version from matching Homebrew or npm package metadata, or
from lilac's receipt for a binary it installed. Replacing or editing that binary
invalidates its receipt. A non-V2 version produces a warning; if no usable
metadata exists the preview says the version is unchecked. The `installation`
JSON object includes `version` and `version_source` when known. Only apply
executes `--version`.
New installs use the [official V2 installer](https://opencode.ai/v2/install)
with `--no-modify-path` and require bash, curl and tar. Add `~/.opencode/bin`
to your shell PATH if needed. `--dry-run` never downloads or executes OpenCode.
The same installation report, 10-minute default timeout, and retry behavior
as Claude apply.
