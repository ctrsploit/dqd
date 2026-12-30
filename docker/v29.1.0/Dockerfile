# ============================================================================
# Configuration variables
# ============================================================================
ARG HOSTNAME=docker-29-1-0
ARG VERSION_DOCKER=29.1.0
# https://github.com/moby/moby/blob/docker-v29.1.0/Dockerfile#L166
ARG VERSION_CONTAINERD=2.2.0
# https://github.com/moby/moby/blob/docker-v29.1.0/Dockerfile#L24
ARG VERSION_BUILDX=0.29.1
# https://github.com/moby/moby/blob/docker-v29.1.0/Dockerfile#L27
ARG VERSION_COMPOSE=2.40.0
ARG VERSION_UBUNTU=24.04
ARG VERSION_IMAGE=0.5.1

# ============================================================================
# Internal variables
# ============================================================================
ARG BASE_IMAGE=ghcr.io/ctrsploit/ubuntu-${VERSION_UBUNTU}:ctr_v${VERSION_IMAGE}

# ================================
# Build Stages
# ================================
FROM ${BASE_IMAGE}
ARG HOSTNAME
ARG VERSION_DOCKER
ARG VERSION_CONTAINERD
ARG VERSION_BUILDX
ARG VERSION_COMPOSE
# Add Docker's official GPG key; Add the repository to Apt sources:
RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y ca-certificates curl && \
    install -m 0755 -d /etc/apt/keyrings && \
    curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc && \
    chmod a+r /etc/apt/keyrings/docker.asc && \
    echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu \
    $(. /etc/os-release && echo "$VERSION_CODENAME") stable" | \
    tee /etc/apt/sources.list.d/docker.list > /dev/null
# containerd.io 2.2.0 only exists in the pool with debian revision 2 (no -1 build)
RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y \
    docker-ce=5:${VERSION_DOCKER}-1~ubuntu.24.04~noble \
    docker-ce-cli=5:${VERSION_DOCKER}-1~ubuntu.24.04~noble \
    containerd.io=${VERSION_CONTAINERD}-2~ubuntu.24.04~noble \
    docker-buildx-plugin=${VERSION_BUILDX}-1~ubuntu.24.04~noble \
    docker-compose-plugin=${VERSION_COMPOSE}-1~ubuntu.24.04~noble && \
    apt-get clean -y && rm -rf /var/lib/apt/lists/*
RUN echo "${HOSTNAME}" > /etc/hostname
