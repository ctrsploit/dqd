# ================================
# Configuration Variables
# ================================
ARG HOSTNAME=runc-1-6-1
ARG VERSION_RUNC=1.6.1
ARG VERSION_UBUNTU=24.04
ARG VERSION_IMAGE_UBUNTU=0.5.1
ARG REGISTRY=ghcr.io
ARG NAMESPACE=ctrsploit

# ================================
# Internal Variables
# ================================
ARG IMAGE_UBUNTU=${REGISTRY}/${NAMESPACE}/ubuntu-${VERSION_UBUNTU}:ctr_v${VERSION_IMAGE_UBUNTU}

# ================================
# Build Stages
# ================================
FROM ${IMAGE_UBUNTU}
ARG HOSTNAME
ARG VERSION_RUNC
ARG TARGETARCH=amd64
ARG URL_ARTIFACT_RUNC=https://github.com/opencontainers/runc/releases/download/v${VERSION_RUNC}/runc.${TARGETARCH}
RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends busybox-static && \
    apt-get clean -y && rm -rf /var/lib/apt/lists/*
ADD ${URL_ARTIFACT_RUNC} /tmp/runc.${TARGETARCH}
RUN install -m 755 /tmp/runc.${TARGETARCH} /usr/local/sbin/runc && rm /tmp/runc.${TARGETARCH}
RUN echo "${HOSTNAME}" > /etc/hostname
