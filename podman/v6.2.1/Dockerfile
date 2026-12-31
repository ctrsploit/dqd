# ================================
# Configuration Variables
# ================================
ARG HOSTNAME=podman-6-2-1
ARG VERSION_PODMAN=6.2.1
ARG VERSION_FEDORA=45
ARG VERSION_IMAGE=0.2.0

# ================================
# Internal Variables
# ================================
# podman 6.2.1's native distro is Fedora 45: the podman-6.2.1-1.fc45 rpm
# ships in the f45 updates repo together with its 6.2-era companion stack
# (crun, conmon, netavark/aardvark-dns, containers-common), so the whole
# engine comes from the distro. Unlike podman/v6.1.4 there is no source
# build: that env compiles the binary itself because its rpm never reached
# the f45 updates repo (koji fetches are Anubis-gated). The updates repo
# keeps only the current build, so this pin resolves for as long as 6.2.1
# is the newest f45 podman.
ARG BASE_IMAGE=ghcr.io/ctrsploit/fedora-${VERSION_FEDORA}:ctr_v${VERSION_IMAGE}

# ================================
# Build Stages
# ================================
FROM ${BASE_IMAGE} AS podman
ARG VERSION_PODMAN
RUN dnf -y install \
    podman-${VERSION_PODMAN} && \
    dnf clean all && rm -rf /var/cache/dnf/*

FROM podman AS rootless
ARG HOSTNAME
# Enable writing /proc/[pid]/uid_map and /proc/[pid]/gid_map for rootless podman.
RUN chmod 4755 /usr/bin/newuidmap /usr/bin/newgidmap
RUN useradd -m -U -d /home/user -s /bin/bash user
RUN mkdir -p /var/lib/systemd/linger && \
    touch /var/lib/systemd/linger/user && \
    chmod 644 /var/lib/systemd/linger/user
RUN echo ${HOSTNAME} > /etc/hostname
