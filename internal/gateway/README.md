<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Gateway slice

`Init` creates only missing bootstrap files. The native source is
`litellm-config.yaml`; `runtime/config/litellm-config.yaml` is derived staging,
replaced atomically on start, apply, reload and restart. Edit the source, not
staging. The dedicated directory mount sees subsequent atomic replacements.
No providers or routes are inferred. Imported native files are copied verbatim.

`Runtime.Execute` uses an injectable `Runner`, inherits Docker's environment,
validates Compose before activation, and waits for `/health/readiness`.
Status probes readiness without creating directories or staging files. Stop and
restart preserve named volumes. Reports never include Compose output or keys.
Dry runs validate local inputs but do not invoke Compose or create artifacts.
Start, apply, reload and restart accept `--timeout` (default `2m`, positive Go
duration such as `10m`) for the total Compose activation and readiness wait.
Status reports HTTP readiness only, not container inventory. Stop does not
require a master key, valid probe port, or valid native YAML; the Compose file
and its own interpolation requirements must still be valid. Identical staging
bytes preserve the existing file rather than replacing it.

The root identity and its derived Compose project name live only in `.env`.
Keep them stable to preserve project/volume identity. Existing bootstrap files
are user-owned and never regenerated. A custom Compose file must retain the
dedicated directory mount for source staging to become visible on reload.

The environment reader accepts assignments, optional `export`, comments and
single/double quoted literal values. It does not execute or expand shell syntax.
Use literal values for the master key and port. Docker performs its own native
Compose interpolation. Native YAML accepts unknown keys and aliases; validation
rejects duplicate mapping keys, complex mapping keys and multiple documents.

API catalogue metadata reads only the public `model_info` fields
`max_input_tokens`, `supported_clients`, `mode`, `display_name` and `description`.
Client restrictions accept a single client ID or a list, retaining arbitrary
client IDs. Absent restrictions are unrestricted; invalid restrictions (including
explicit null) fail closed to no clients and emit a warning. Duplicate public
names intersect client restrictions and take the minimum input limit only when
every deployment has a known positive limit. Conflicting modes, including a
known mode mixed with an unknown mode, clear the mode and restrict the group to
no clients with a warning. Conflicting labels/descriptions are omitted. Missing
metadata gives unknown limits and unrestricted clients. Only served model IDs
are returned; no fields are copied from `litellm_params`.

Virtual keys default to gateway-wide access, with a binding alias and
`managed_by: lilac` metadata. Key retention/reuse belongs to the application:
validate a retained value with `CheckKey`; call `GenerateKey` only when needed.
`Key.Value` is excluded from JSON. `Key.ID` uses `token_id` when returned by the
gateway and otherwise remains unknown. No inference requests are made.

Readiness establishes service availability, not native/database route precedence
or in-container content equality. Those require the real-runtime E2E suite.
