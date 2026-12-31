# ================================
# Configuration Variables
# ================================
ARG HOSTNAME=containerd-2-3-0
ARG VERSION_CONTAINERD=2.3.0
# https://github.com/containerd/containerd/blob/v2.3.0/script/setup/runc-version
ARG VERSION_RUNC=1.4.2
ARG VERSION_IMAGE_RUNC=0.2.0

# ================================
# Internal Variables
# ================================
ARG URL_ARTIFACT_CONTAINERD=https://github.com/containerd/containerd/releases/download/v${VERSION_CONTAINERD}/containerd-${VERSION_CONTAINERD}-linux-amd64.tar.gz
ARG URL_ARTIFACT_SYSTEMD=https://raw.githubusercontent.com/containerd/containerd/refs/tags/v${VERSION_CONTAINERD}/containerd.service
ARG BASE_IMAGE=ghcr.io/ctrsploit/runc-v${VERSION_RUNC}:ctr_v${VERSION_IMAGE_RUNC}

# ================================
# Build Stages
# ================================
FROM ${BASE_IMAGE}
ARG HOSTNAME
ARG URL_ARTIFACT_CONTAINERD
ARG URL_ARTIFACT_SYSTEMD
# install erofs-utils (fixes containerd v2.3.0 #13346 missing mkfs.erofs breaking transfer/CRI plugins)
RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends erofs-utils && \
    rm -rf /var/lib/apt/lists/*
# install containerd
ADD ${URL_ARTIFACT_CONTAINERD} /tmp/containerd.tar.gz
RUN tar Cxzvf /usr/local /tmp/containerd.tar.gz \
    && rm /tmp/containerd.tar.gz
# config systemd
ADD ${URL_ARTIFACT_SYSTEMD} /usr/local/lib/systemd/system/containerd.service
RUN mkdir -p /etc/systemd/system/multi-user.target.wants \
    && ln -sf /usr/local/lib/systemd/system/containerd.service /etc/systemd/system/multi-user.target.wants/containerd.service \
    && echo "${HOSTNAME}" > /etc/hostname
