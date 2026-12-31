<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Foundry and oMLX model identity

| Source | Projection in Lilac |
| --- | --- |
| Azure CLI [`az cognitiveservices account deployment list`](https://learn.microsoft.com/en-us/cli/azure/cognitiveservices/account/deployment#az-cognitiveservices-account-deployment-list) and [deployment resource schema](https://learn.microsoft.com/en-us/rest/api/aiservices/accountmanagement/deployments/list) | Scope the control-plane request to resource group, account and optional subscription. Preserve the deployment `name` separately from `properties.model.{name,version,format}`, `provisioningState` and the optional `capabilities.chatCompletion`. String or boolean flags are accepted; missing flags do not imply false. A regional models catalogue cannot answer which deployments the operator has. |
| [oMLX model list implementation](https://github.com/jundot/omlx/blob/1dae1402ddbb6226733c1f7bdeee21bad5df8219/omlx/server.py#L3935-L4010) | `/v1/models` returns public IDs, which can be aliases or profiles. `max_model_len` comes from the server's effective context window. Listing establishes advertisement, not a model's current residency, tool support, or billing. |

The Azure command contract and HTTP projections are tested against a fixture
Azure CLI and a loopback server. These are not claims of live Azure inference
or oMLX performance. The pinned LiteLLM fixture separately exercised
`model_info.lilac_context_window` through `/model/info` into OpenCode V2's
`limit.context`, alongside distinct input/output limits. An SSH refresh against
a disposable Linux guest also verified preview → apply → no-op and preservation
of its existing credential slot, using a loopback gateway catalogue.

Live Foundry qualification (2026-12-31): an authorized identity
listed a provisioned deployment and imported its underlying model and
version. After `gateway reload`, the pinned LiteLLM proxy served both fields
and retained the deployment ID as the route. An existing OpenCode binding
previewed and applied a stale label correction, preserved its credential and
required no second write. No data-plane inference was performed.

Live oMLX qualification (2026-12-31): discovery and native import agreed on
a served model's context window. After a disposable LiteLLM gateway
reloaded the imported metadata, an existing OpenCode binding gained only
`limit.context` in its limits. Preview and repeat apply preserved the settings
file and its inode; the delivered key stayed unchanged. A separate direct
chat completion verified the expected reply using the same upstream sub-key.
See the [operator guide](../model-refresh.md).
