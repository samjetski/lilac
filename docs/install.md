<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Install and update Lilac

Install Git and Go **1.27.2+** first. On macOS, install Xcode Command Line Tools
(`xcode-select --install`) for native Keychain support. Then:

```sh
curl -fsSL https://raw.githubusercontent.com/samjetski/lilac/main/install.sh | bash
export PATH="$HOME/.local/bin:$PATH"
```

The installer builds from the GitHub repository's default branch and installs
`~/.local/bin/lilac` without sudo. Add the PATH line to your shell profile.
Rerun to update; the existing binary is replaced only after a successful build.
You can select a tag, branch or commit, another Git remote, or an install directory:

```sh
curl -fsSL https://raw.githubusercontent.com/samjetski/lilac/main/install.sh \
  | bash -s -- --remote https://github.com/YOU/lilac.git --version YOUR_TAG --bin-dir "$HOME/bin"
```

Each option is independent; omit `--remote` to use the official repository.
Private remotes use your existing Git authentication.

For a reproducible release install, select the published tag with `--version`
and check `lilac version` (or `lilac version --json`). An explicit candidate
tag still reports that candidate after the same commit is promoted to stable.
An untagged Git installation reports `dev-<commit>`; a modified working-copy
installation adds `-dirty`. See the [release policy](contributing.md#review-and-release).

To install from the current working copy, including uncommitted changes, run from
the repository root:

```sh
./install-local.sh
# Optional destination:
./install-local.sh --bin-dir "$HOME/bin"
```

**macOS signing:** Both installers create or reuse **lilac Local Signing** in your
default user keychain. They sign and verify the staged binary as `com.samjetski.lilac`
before replacing the installed copy. No Apple Developer account, sudo, or root
certificate trust change is needed. The new private key is non-exportable.
Only install sources you want to grant the same Keychain access as your existing build.

Run the installer in your desktop session so Keychain can ask permission to use
the signing key. Choose **Allow** to approve that use; prompt timing is controlled
by macOS, not by Bash sessions. On the first switch from an ad-hoc build, run
`lilac credential authorize --all` and choose **Always Allow** for the existing
lilac credentials. Subsequent builds signed with the same identity should retain
that access. A signing or verification failure leaves your installed binary in place.

To skip identity setup and signing (for example, on a headless Mac), use
`./install-local.sh --no-code-signing` or pipe `install.sh` to
`bash -s -- --no-code-signing`. Such builds do not retain the signing identity.
Linux builds do not use macOS signing.


Continue with [gateway bootstrap and native routes](usage.md#bootstrap-and-native-routes).
