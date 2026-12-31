<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Using Lilac

1. [Install or update Lilac](install.md), including macOS signing and Keychain access.
2. [Bootstrap the gateway and add a model route](usage.md#bootstrap-and-native-routes).
   For Claude models, see [Anthropic-hosted setup](anthropic.md).
3. Connect [Claude Code](usage.md#configure-claude-locally-or-over-ssh), [OpenCode V2](usage.md#configure-opencode-v2), or a [Docker Sandbox](usage.md#docker-sandboxes-sbx).
4. [Check connectivity and credentials](usage.md#diagnose-the-gateway-or-a-client). Use `--send-message` only when you want a potentially billable native turn.

For ongoing operations, see [model discovery and fleet metadata refresh](model-refresh.md),
[gateway lifecycle](usage.md#gateway-lifecycle) and
[binding inspection, key rotation and recovery](usage.md#keys-recovery-and-inspection).
Developers should start with [Contributing](contributing.md).
