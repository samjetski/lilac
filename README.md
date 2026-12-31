<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Lilac

Lilac runs a LiteLLM gateway and configures Claude Code and OpenCode V2 to use it. Connect a client on your machine, on an SSH host, or in a Docker Sandbox. Each binding has its own gateway credential; clients do not need your upstream provider key.

## Get started

[Install Lilac](docs/install.md). To run a gateway you need Docker Engine and Compose. For local and SSH setup, the client machine needs Python 3.10+, and the controller needs macOS Keychain or Linux Secret Service.

```sh
lilac init
lilac config path
```

`init` creates missing files under `~/.lilac` without adding model routes. [Add a route and its provider credential](docs/usage.md#bootstrap-and-native-routes), then start and check the gateway:

```sh
lilac gateway start --timeout 10m
lilac doctor
```

Preview the settings Lilac would deliver, then apply them. For Claude Code, substitute `claude` for `opencode`:

```sh
lilac client setup opencode --local --dry-run
lilac client setup opencode --local --install
lilac doctor --local --client opencode
```

## Using Lilac

- [Discover upstream models and preview or apply fleet metadata updates](docs/model-refresh.md).
- [Connect Anthropic-hosted models](docs/anthropic.md), including effort controls and Claude background requests.
- [Configure Claude Code locally or over SSH](docs/usage.md#configure-claude-locally-or-over-ssh) or [configure OpenCode V2](docs/usage.md#configure-opencode-v2).
- [Prepare, activate and revoke a sandbox kit](docs/usage.md#docker-sandboxes-sbx).
- [Diagnose the gateway or a client](docs/usage.md#diagnose-the-gateway-or-a-client), including credential checks and an optional test message.
- [Inspect bindings, rotate keys and recover interrupted setup](docs/usage.md#keys-recovery-and-inspection).

Working on Lilac itself? See [Contributing](docs/contributing.md) for development setup, implementation guides and tests.

## Licence

Lilac is free software licensed under the [GNU General Public License](LICENCE),
either version 3 or (at your option) any later version (`GPL-3.0-or-later`).
