<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Anthropic route selection and qualification

Keep discovery opt-in. `provider models anthropic` queries the official origin
only, rejects redirects, bounds pagination, and never invokes setup. Ordinary
setup uses the selected LiteLLM gateway's catalogue; it does not need an
Anthropic credential on the target. See the [observed contracts](../specs/anthropic.md).

`internal/gateway/client.go` projects the upstream model field, not the whole
deployment configuration. A public group's deployments must agree on a
recognized Anthropic model ID to enable native hints. Conflicting provider
metadata, a Bedrock/Foundry deployment, an arbitrary public alias or missing
metadata must not select the Anthropic runtime. Intersect effort support and
aggregate limits independently. `internal/client` owns the emitted picker,
model package, variants and reconciliation; the doctor relay must use the
package actually configured for the selected model.

## Reproduce the tool and image round trips

Use a disposable Linux Docker host with Claude Code, OpenCode V2, Python 3.10+
and a built Lilac CLI. Pick two free loopback ports (`44100` for LiteLLM and
`44101` for the upstream below). The [checked-in fixture configuration](../../tests/e2e/anthropic_gateway.yaml) uses these ports. Run from the repository root.

Start only this temporary gateway. The upstream model string is intentional:
it exercises the real Anthropic adapter and metadata lookup without sending a
request to Anthropic. Run the proxy in one terminal:

```sh
export LITELLM_MASTER_KEY=sk-disposable-tool-fixture
docker run --rm --network host -e LITELLM_MASTER_KEY \
  -v "$PWD/tests/e2e/anthropic_gateway.yaml:/fixture.yaml:ro" \
  ghcr.io/berriai/litellm@sha256:b7b9e2c306343721802253d0dd9436b9634a2eb4e14da7c7cf06c5c7b7530802 \
  --config /fixture.yaml --host 127.0.0.1 --port 44100
```

In another terminal, from the repository root:

```sh
LITELLM_MASTER_KEY=sk-disposable-tool-fixture python3 -B tests/e2e/anthropic_tools.py \
  bin/lilac --gateway-port 44100 --upstream-port 44101
```

The runner previews setup for each native binary, materializes the proposed
settings in a fresh home with the **fixture-only** credential, and checks the
real native tool exchange. Stop the foreground proxy afterwards. This fixture
tests planning and transport; the separate [application suites](application-e2e.md)
cover issuance and storage of scoped keys.
