<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Use Anthropic-hosted Claude through Lilac

Keep your Anthropic API key on the gateway. Claude Code and OpenCode use the
scoped gateway credentials that `client setup` already manages. An Anthropic API
account with billing and access to your chosen model is required for real turns.

## Choose and serve a model

If you know the Anthropic model ID, use it directly. To see what your account
can access, run `lilac provider models anthropic`. It reads `ANTHROPIC_API_KEY`
from the invoking environment or the gateway `.env` and calls Anthropic's
Models API. `--json` includes available limits and capability metadata. This
sends no message and does not register a route.

**New gateway:** for example, if your account lists `claude-sonnet-4-6`:

```sh
lilac init --anthropic-model claude-sonnet-4-6
lilac config path
```

Add `ANTHROPIC_API_KEY` to the private gateway `.env` printed by `config path`,
preserving the other entries. The generated route uses the upstream ID as its
public name. Start the gateway with `lilac gateway start`.

**Existing gateway:** `init` preserves your configuration. Add a route under
the existing `model_list` in `litellm-config.yaml`, for example:

```yaml
  - model_name: coding
    litellm_params:
      model: anthropic/claude-sonnet-4-6
      api_key: os.environ/ANTHROPIC_API_KEY
```

Add the key to `.env` and run `lilac gateway apply` so Compose picks up the
environment change. Use the **public name** (`coding` in this example) on
clients. With a new gateway, substitute the full model ID in the commands below.

## Connect the clients

```sh
lilac client setup claude --local --model coding --dry-run
lilac client setup claude --local --model coding
lilac client setup opencode --local --model coding
lilac doctor --local --credentials
```

Use `--ssh NAME` instead of `--local` for remote clients. For a sandbox follow
the [kit and HTTPS procedure](usage.md#docker-sandboxes-sbx).

| Setting | What to do |
| --- | --- |
| Primary and background model | Claude Code sends the public name. To pin its Haiku/background work, add `--background-model PUBLIC_ID` to setup. Choose a served, compatible route; it can be the primary model or a cheaper one. On an Anthropic primary route, setup defaults Haiku to the selected alias if no background preference exists; an existing preference is preserved. |
| Tools, images and streaming | On a recognized Anthropic route both clients use Messages. OpenCode keeps the ID `lilac/coding`; other providers in the same catalogue keep their existing protocol. Known tool and image support is reflected in the generated OpenCode model. |
| Thinking and effort | Claude Code can use the recognized upstream model's native controls for a gateway alias. In OpenCode choose an advertised variant, for example `opencode run --model 'lilac/coding#low' 'Explain this project'`. `low`, `xhigh` and `max` appear only when gateway metadata supports that level and adaptive thinking. Selecting no variant leaves the native default. Real turns may incur charges. |
| Limits and compaction | Setup reads input and output limits separately. Across deployments it uses the smallest known limit only when all deployments report one. OpenCode uses these as input/output budgets; Lilac does not infer a total context window by adding them. With an Anthropic primary, Claude Code gets a client-wide override only if all compatible routes report the same input limit. |
| Caching and request parameters | Leave native cache breakpoints, thinking budgets, sampling and beta headers at their defaults unless your model or gateway requires a change. Cache markers reaching the upstream do not guarantee a billable cache hit. |

`lilac doctor --local --client opencode --model coding` shows the gateway
group's reported identity, limits and adaptive effort levels. To verify one
actual native reply, add `--send-message` (may incur charges). If the expected
model or variants are missing, check the upstream catalogue, the gateway
catalogue and the generated settings in that order; rerun setup after changing
the gateway. See [what was verified](specs/anthropic.md).
