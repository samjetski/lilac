<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Anthropic Messages through LiteLLM

**Upstream contracts.** Anthropic’s [Models API](https://platform.claude.com/docs/en/api/models/list)
is a paginated account-level GET with `x-api-key` and `anthropic-version`. Its
input limit, output limit (`max_tokens`) and capability records describe an
upstream model, not necessarily the public gateway group. Claude Code's
[gateway protocol](https://code.claude.com/docs/en/llm-gateway-protocol),
[picker `behavesAs`](https://code.claude.com/docs/en/settings-reference#modelpicker)
and [background model setting](https://code.claude.com/docs/en/model-config#environment-variables)
are distinct: changing the picker capability hint must not change the alias
sent on the wire. OpenCode V2 documents a [per-model runtime](https://opencode.ai/docs/providers)
and [request-body variants](https://opencode.ai/docs/models#variants).

**Observed with LiteLLM v1.105.1, Claude Code 2.1.332 and OpenCode V2.4.3:**

- `/v1/models` listed `lilac-fixture`; `/model/info` exposed `litellm_params.model`
  as `anthropic/claude-sonnet-4-6`, reported separate group limits and identified
  adaptive thinking, low/max effort, vision and tool support. The identity is
  a *configured route*, not proof of which server answered: the test explicitly
  substituted a local Messages server for Anthropic's API.
- Both real native clients, using Lilac's generated settings and alias, streamed
  a file-read tool call through the pinned proxy and returned the tool result.
  The text case required an unpredictable value read from disk; the image case
  required an actual base64 image content block in the upstream request.
- Claude `--effort low` and OpenCode `#low` both reached the upstream as
  `thinking.type=adaptive` and `output_config.effort=low`. The upstream saw
  `anthropic-version` and cache-control markers. Each client also verified a
  nonce through the diagnostic Messages relay, one upstream request per client.
- In the same OpenCode text-tool fixture, removing the per-model package
  override made the OpenAI-compatible path complete the tool and low-effort
  checks, but no cache marker reached the upstream. This is why setup selects
  Messages per Anthropic model rather than replacing the entire provider.

**Live qualification: Anthropic-hosted Sonnet 4.6 (2026-12-04).** Both local
clients above used a public alias through the pinned LiteLLM proxy. Each
completed a streaming read of a disposable text file: Anthropic requested the
tool, received the unpredictable file content in the tool result, and returned
the value in the final native reply. Each exchange took two upstream requests,
with low adaptive effort, cache markers and an output ceiling of 512 tokens per
request. A separate nonce diagnostic verified one reply per client with the
usual 128-token ceiling.

The live API rejected two request shapes that the original fixture accepted.
Without its picker `behavesAs` hint, Claude Code sent a `system` role inside
`messages`; Sonnet 4.6 rejected it. OpenCode's diagnostic-only `steps: 1` added
a trailing `assistant` message, which this model rejects as prefill. Doctor
now preserves the selected Claude alias hint and relies on its existing
single-request relay for OpenCode Messages. The fixture rejects both shapes.

Image payloads were verified against the fixture. Cache hits and billing,
maximum-length output, and live SSH or sbx workloads were not measured.

[Reproduction and implementation](../implementation/anthropic.md) · [Operator guide](../anthropic.md)
