# ================================
# Configuration Variables
# ================================
ARG HOSTNAME=runc-1-4-2-kernel-4-15
ARG VERSION_RUNC=1.4.2
ARG VERSION_UBUNTU=18.04
ARG VERSION_IMAGE_UBUNTU=0.3.0
ARG VERSION_KERNEL=4.15.0-213

# ================================
# Internal Variables
# ================================
ARG IMAGE_UBUNTU=ghcr.io/ctrsploit/ubuntu-${VERSION_UBUNTU}:ctr_v${VERSION_IMAGE_UBUNTU}
ARG URL_ARTIFACT_RUNC=https://github.com/opencontainers/runc/releases/download/v${VERSION_RUNC}/runc.amd64

# ================================
# Build Stages
# ================================
FROM ${IMAGE_UBUNTU}
ARG HOSTNAME
ARG URL_ARTIFACT_RUNC
ARG VERSION_KERNEL
RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        busybox-static \
        ca-certificates \
        iproute2 \
        linux-image-${VERSION_KERNEL}-generic \
        systemd \
        systemd-sysv \
        udev && \
    apt-get clean -y && \
    rm -rf /var/lib/apt/lists/*
ADD ${URL_ARTIFACT_RUNC} /tmp/runc.amd64
RUN install -m 755 /tmp/runc.amd64 /usr/local/sbin/runc && rm /tmp/runc.amd64
RUN echo "${HOSTNAME}" > /etc/hostname
