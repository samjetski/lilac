# SPDX-License-Identifier: GPL-3.0-or-later

FROM ubuntu:24.04@sha256:534baea6a22c03a63003dbc8dbe78fe34bc0d7e595d9a9dc9834884ff530eb55
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends openssh-server python3 ca-certificates dbus gnome-keyring libsecret-tools && rm -rf /var/lib/apt/lists/* && useradd --create-home --shell /bin/bash fixture && passwd -d fixture && mkdir -p /run/sshd && rm -f /etc/ssh/ssh_host_*key*
COPY start.py /opt/start.py
COPY secret_service.py /opt/secret_service.py
RUN chmod 0644 /opt/secret_service.py
CMD ["python3", "/opt/start.py"]
