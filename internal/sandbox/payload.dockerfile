# syntax=docker/dockerfile:1
# SPDX-License-Identifier: GPL-3.0-or-later

# The official agent templates do not guarantee Python on PATH. Assemble a
# private interpreter for the guest helper, without changing the agent runtime.
FROM busybox:1.37 AS python-amd64
ADD --checksum=sha256:6b9a3ca15bd1a14613d89ad374d7bd2e020e7a5ac7df2ad0159fd10d8605a182 https://github.com/astral-sh/python-build-standalone/releases/download/20261201/cpython-3.13.18%2B20261201-x86_64-unknown-linux-gnu-install_only_stripped.tar.gz /python.tgz
FROM busybox:1.37 AS python-arm64
ADD --checksum=sha256:13df21530cd9a7b6eb08dc9ee3d8a20ddfc68bf4ab8b06c209d026d59a893291 https://github.com/astral-sh/python-build-standalone/releases/download/20261201/cpython-3.13.18%2B20261201-aarch64-unknown-linux-gnu-install_only_stripped.tar.gz /python.tgz
FROM python-${TARGETARCH} AS unpack
RUN tar -xzf /python.tgz -C /
FROM scratch
COPY --from=unpack /python /opt/lilac/python
COPY --chown=1000:1000 payload/ /usr/share/lilac/
