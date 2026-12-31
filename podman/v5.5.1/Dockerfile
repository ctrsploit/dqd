# ================================
# Configuration Variables
# ================================
ARG HOSTNAME=podman-5-5-1
ARG VERSION_PODMAN=5.5.1
ARG VERSION_PODMAN_RELEASE=1.el9
ARG VERSION_CENTOS=stream9
ARG VERSION_IMAGE=0.3.0
ARG URL_ARTIFACT_PODMAN=https://kojihub.stream.centos.org/kojifiles/packages/podman/${VERSION_PODMAN}/${VERSION_PODMAN_RELEASE}/x86_64/podman-${VERSION_PODMAN}-${VERSION_PODMAN_RELEASE}.x86_64.rpm

# ================================
# Internal Variables
# ================================
ARG BASE_IMAGE=ghcr.io/ctrsploit/centos-${VERSION_CENTOS}:ctr_v${VERSION_IMAGE}

# ================================
# Build Stages
# ================================
FROM ${BASE_IMAGE} AS podman
ARG URL_ARTIFACT_PODMAN
RUN dnf -y install \
    ${URL_ARTIFACT_PODMAN} && \
    dnf clean all && rm -rf /var/cache/dnf/*

FROM podman AS rootless
ARG HOSTNAME
# CentOS Stream 9 ships newuidmap/newgidmap with 0755 + cap_setuid=ep/cap_setgid=ep
# (preserved by Builder v2 xattrs); avoid chmod 4755 which creates a setuid+fcaps conflict.
RUN useradd -m -U -d /home/user -s /bin/bash user
RUN mkdir -p /var/lib/systemd/linger && \
    touch /var/lib/systemd/linger/user && \
    chmod 644 /var/lib/systemd/linger/user
RUN echo ${HOSTNAME} > /etc/hostname
