<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Integration contracts and evidence

Use these records to check which versions, transports and operations were
actually exercised. A historical blocker applies to the recorded run; it is
not necessarily a limitation of the current client.

- [LiteLLM gateway and client qualification](application-e2e.md): native gateway routes, Messages/streaming fixtures, lifecycle and recovery.
- [Anthropic model and Messages contracts](anthropic.md): route identity, effort, image and tool round trips through LiteLLM.
- [Foundry and oMLX discovery](provider-discovery.md): deployed IDs, versions and server context windows.
- [SSH and Docker Sandboxes](target-runtimes.md): kit formats, target identity, runtime limits, proxy callbacks and replacement behavior.
- [Keychain, Secret Service and credential callbacks](credentials.md): authorization, headless access, registration and observed platform differences.
- [YAML library behavior](yaml.md): the evaluation behind Lilac's bounded source edits.

For the corresponding Lilac components and test procedures, see [Implementation](../implementation/README.md).
