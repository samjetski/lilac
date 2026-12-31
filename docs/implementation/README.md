<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Implementation guides

| Component | Lilac design and procedures | Integration evidence |
| --- | --- | --- |
| Controller and gateway | [Architecture](architecture.md), [command dispatch and preferences](control-plane.md) | [Gateway lifecycle and client runs](../specs/application-e2e.md) |
| Anthropic-hosted models | [Route selection and fixture recipe](anthropic.md) | [Messages and client qualification](../specs/anthropic.md) |
| Native configuration and delivery | [Editors and target helper](config-editing.md) | [YAML behavior](../specs/yaml.md), [SSH and sandbox runtimes](../specs/target-runtimes.md) |
| Credential lifecycle | [Registry and native stores](credentials.md), [desktop probe](keychain-desktop.md) | [Credential backend behavior](../specs/credentials.md) |
| Diagnostics | [Doctor design and exit status](doctor-design.md) | [Gateway observations](../specs/application-e2e.md), [sandbox observations](../specs/target-runtimes.md) |

For development setup and portable checks, start with [Contributing](../contributing.md).
For opt-in checks, see [test selection](testing.md), [isolated infrastructure](e2e.md)
and [application E2E procedures](application-e2e.md).
