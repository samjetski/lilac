<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Working on Lilac

Start with [Contributing](docs/contributing.md) for toolchain requirements,
the [check commands](docs/contributing.md#commands), and fixture conventions.
The [architecture](docs/implementation/architecture.md) describes the intended
system; use the [usage guide](docs/usage.md) for the shipped CLI.

Start each new Lilac-authored file that supports comments with
`SPDX-License-Identifier: GPL-3.0-or-later` in the file's comment syntax.
Keep shebangs and required first-line directives first. Do not add comments
to strict JSON or checksum files, or replace third-party licence notices.

| When changing | Read first |
| --- | --- |
| Commands, selectors or orchestration | [Control plane and preference resolution](docs/implementation/control-plane.md) |
| A client's settings or how they reach a target | [Bounded configuration editing and target protocol](docs/implementation/config-editing.md) |
| Secret delivery, callbacks or registry history | [Host credential storage](docs/implementation/credentials.md) |
| Doctor output or native message checks | [Doctor design](docs/implementation/doctor-design.md) |
| Integration coverage | [Testing guide](docs/implementation/testing.md), [application fixtures](docs/implementation/application-e2e.md) and [E2E harness](docs/implementation/e2e.md) |

Put operator instructions in `docs/`, upstream contracts and version-specific
observations in [specs](docs/specs/README.md), and Lilac design decisions and
reproduction procedures in [implementation](docs/implementation/README.md).
Link a decision to its evidence. Distinguish fixture results from live-provider
results, and keep credentials, transcripts and private deployment details out
of examples and reports.
