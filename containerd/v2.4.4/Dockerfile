# ================================
# Configuration Variables
# ================================
ARG HOSTNAME=containerd-2-4-4
ARG VERSION_CONTAINERD=2.4.4
# https://github.com/containerd/containerd/blob/v2.4.4/script/setup/runc-version
ARG VERSION_RUNC=1.6.1
ARG VERSION_IMAGE_RUNC=0.1.0
ARG REGISTRY=ghcr.io
ARG NAMESPACE=ctrsploit

# ================================
# Internal Variables
# ================================
ARG BASE_IMAGE=${REGISTRY}/${NAMESPACE}/runc-v${VERSION_RUNC}:ctr_v${VERSION_IMAGE_RUNC}

# ================================
# Build Stages
# ================================
FROM ${BASE_IMAGE}
ARG HOSTNAME
ARG VERSION_CONTAINERD
ARG TARGETARCH=amd64
ARG URL_ARTIFACT_CONTAINERD=https://github.com/containerd/containerd/releases/download/v${VERSION_CONTAINERD}/containerd-${VERSION_CONTAINERD}-linux-${TARGETARCH}.tar.gz
# install containerd
ADD ${URL_ARTIFACT_CONTAINERD} /tmp/containerd.tar.gz
RUN tar Cxzvf /usr/local /tmp/containerd.tar.gz \
    && rm /tmp/containerd.tar.gz
# config systemd (upstream https://github.com/containerd/containerd/blob/v2.4.4/containerd.service)
COPY containerd.service /usr/local/lib/systemd/system/containerd.service
RUN mkdir -p /etc/systemd/system/multi-user.target.wants \
    && ln -sf /usr/local/lib/systemd/system/containerd.service /etc/systemd/system/multi-user.target.wants/containerd.service \
    && echo "${HOSTNAME}" > /etc/hostname
