# M1.2 layered verification fixture: docker/v29.4.1 on top of v2-ready ubuntu-24.04
ARG BASE_IMAGE=dqd-fixture-ubuntu-24.04:m1-1
FROM ${BASE_IMAGE}

ARG VERSION_DOCKER=29.4.1
ARG VERSION_CONTAINERD=2.2.3
ARG VERSION_BUILDX=0.33.0
ARG VERSION_COMPOSE=5.1.3

RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl && \
    install -m 0755 -d /etc/apt/keyrings && \
    curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc && \
    chmod a+r /etc/apt/keyrings/docker.asc && \
    echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu $(. /etc/os-release && echo "$VERSION_CODENAME") stable" > /etc/apt/sources.list.d/docker.list && \
    apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        docker-ce=5:${VERSION_DOCKER}-1~ubuntu.24.04~noble \
        docker-ce-cli=5:${VERSION_DOCKER}-1~ubuntu.24.04~noble \
        containerd.io=${VERSION_CONTAINERD}-1~ubuntu.24.04~noble \
        docker-buildx-plugin=${VERSION_BUILDX}-1~ubuntu.24.04~noble \
        docker-compose-plugin=${VERSION_COMPOSE}-1~ubuntu.24.04~noble \
        iptables \
        busybox-static && \
    rm -rf /var/lib/apt/lists/* && \
    echo "docker-29-4-1" > /etc/hostname
