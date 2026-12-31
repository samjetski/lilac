<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Discover upstream models and refresh client metadata

**To update existing clients after a gateway change**, use the public alias
from LiteLLM, not the provider's model or deployment ID. For example:

```sh
lilac client list
lilac client refresh --model coding --local
lilac client refresh --model coding --local --apply
```

The first refresh previews changes for both local clients. It reads the running
gateway and the actual settings files. `--apply` reads them again, writes only
changed settings, and verifies the resulting bytes. A second run on unchanged
inputs reports `unchanged`. Neither operation sends inference, creates a
binding, rotates a key, or reimports configuration sources.

### What changes?

| Client | Scope of refresh |
| --- | --- |
| Claude Code | The selected alias's picker label, description and `behavesAs` hint. For a gateway-only lineup the preview also shows any change to Claude's **client-wide** context setting. A custom picker model or default leaves that global setting alone. |
| OpenCode V2 | The one `providers.lilac.models` entry, including known input/output limits, tools and image input, and the applicable package and adaptive effort variants. The default, other models, other providers, endpoint and key-file reference stay in place. |

`null` in a change means a field is absent; `<set>` means the previous text is
withheld. An unavailable metadata endpoint is an error, not an instruction
to clear known limits. If the alias isn't already configured or the binding's
route has changed, review `client setup ... --dry-run` instead.

### Fleet preview, apply and retry

```sh
lilac client refresh --all --model coding --json
lilac client refresh --all --client opencode --model coding --apply
lilac client refresh --ssh build-host --model coding --apply
lilac client refresh --binding ID1 --binding ID2 --model coding --apply
```

Each binding has its own result. A failed target does not roll back successful
targets or prevent the remaining ones from running. Retry its `--binding`, or
repeat the batch: already-current bindings require no write. An unknown
explicit binding ID rejects the selection before any write. Historical
inactive bindings are skipped. For an active sandbox the comparison is against
its **captured kit overlay**, not a live guest file. `kit_unchanged` means the
overlay matches; `kit_rebuild` shows the needed changes and returns nonzero on
`--apply`. Use [sandbox kit setup](usage.md#docker-sandboxes-sbx) for a new kit.
Refresh never starts or replaces a sandbox.

SSH uses the recorded user, identity, settings location and interpreter.
`--ssh-config` and `--target-python` are invocation overrides. `probe_url` is
resolved on the controller; pass `--probe-url` if setup used an invocation-only
endpoint. A batch reuses a successful catalogue read for bindings with the
same probe URL. Use separate invocations for gateways with different
administrative credentials.

### Find the upstream ID

Discovery is a separate read-only operation. It does not add a route, rewrite
native `model_info`, or treat provider metadata as proof of gateway support.

- **Anthropic:** `lilac provider models anthropic --json` lists models available
  to the API account. See [Anthropic setup](anthropic.md).
- **Azure AI Foundry:** Use the Azure CLI login with permission to list
  deployments on the named account. For metadata discovery, Azure **Reader**
  at the Foundry account scope is sufficient; inference access is separate:
  ```sh
  lilac provider models foundry --resource-group GROUP --account ACCOUNT --subscription SUBSCRIPTION --json
  ```
  `id` is the **deployment name**. `model`, `version`, provisioning state and
  chat capability are separate when reported. `--subscription` defaults to
  the current Azure CLI subscription. A deployment list does not establish
  data-plane authentication or an input/output budget.
- **oMLX:** `lilac provider models omlx --base-url http://127.0.0.1:8000/v1 --json`.
  Alternatively set `OMLX_LOCAL_API_BASE`. If the server needs a bearer token,
  set `OMLX_LOCAL_API_KEY`. Both variables can come from the environment or
  the gateway `.env`. Use the returned `id` (possibly an alias); a model's
  `context_window` is the server's `max_model_len`, **not** a separate usable
  input allowance or output cap. An omitted limit is unknown.

For both Foundry and oMLX, use the appropriate native
[LiteLLM route](usage.md#bootstrap-and-native-routes) and keep the upstream
credential on the gateway. Setup and refresh use gateway-reported metadata;
an explicit tool or image capability is useful even when the other is unknown.
OpenAI-compatible routes keep their protocol.

### Refresh the gateway's native metadata

If the gateway itself is missing metadata, start one step earlier. Choose
one public alias that maps to exactly one deployment in `litellm-config.yaml`:

```sh
lilac gateway refresh-metadata --model coding --source anthropic
lilac gateway refresh-metadata --model coding --source anthropic --apply
lilac gateway reload
lilac client refresh --model coding --local
```

The first command previews the upstream evidence. The second writes only its
supported fields under that route's `model_info`. Existing values are
preserved unless `--replace-existing` is explicitly selected; preview with
that flag before applying it. Missing upstream data is never treated as a
zero or a request to remove a field. The write does not start or reload the
gateway. Use `gateway reload` to restart LiteLLM with the changed YAML,
then preview and apply the client changes.

| Source | Matching rule and fields |
| --- | --- |
| `anthropic` | Exact upstream ID on a direct `anthropic/` route. Imports reported input/output limits, vision, thinking and supported effort flags. Does not set tools or pricing by assumption. |
| `foundry --resource-group GROUP` | `azure/` or `azure_ai/` deployment ID and Azure public-cloud account from the route's HTTPS `api_base`. Accepts `--subscription`. A successfully provisioned deployment can supply its underlying model/version and its chat mode. Informational model/version fields do not change routing or billing configuration. |
| `omlx` | `hosted_vllm/` or `openai/` served ID **and** a route `api_base` matching `OMLX_LOCAL_API_BASE`. Writes `lilac_context_window`; LiteLLM serves this field and Lilac renders it as OpenCode `limit.context`, independently of input/output. |

Gateway refresh supports explicit native model IDs and literal or
`os.environ/NAME` API bases. Ambiguous multi-deployment aliases, missing
upstream matches, failed discovery and concurrent source edits leave the
source intact. Database-managed deployments are not native file entries.
