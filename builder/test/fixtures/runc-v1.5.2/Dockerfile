# M1.2 layered verification fixture: runc/v1.5.2 on top of v2-ready ubuntu-24.04
ARG BASE_IMAGE=dqd-fixture-ubuntu-24.04:m1-1
FROM ${BASE_IMAGE}

ARG VERSION_RUNC=1.5.2
ARG URL_ARTIFACT_RUNC=https://github.com/opencontainers/runc/releases/download/v${VERSION_RUNC}/runc.amd64

RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends busybox-static curl ca-certificates && \
    curl -fsSL "${URL_ARTIFACT_RUNC}" -o /usr/local/sbin/runc && \
    chmod 0755 /usr/local/sbin/runc && \
    apt-get purge -y curl && apt-get autoremove -y && \
    rm -rf /var/lib/apt/lists/* && \
    echo "runc-1-5-2" > /etc/hostname
