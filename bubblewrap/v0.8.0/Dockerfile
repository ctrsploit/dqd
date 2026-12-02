# ================================
# Configuration Variables
# ================================
ARG HOSTNAME=bubblewrap-0-8-0
ARG VERSION_BUBBLEWRAP=0.8.0
ARG VERSION_DEBIAN_BUILD=12-slim
ARG VERSION_DEBIAN=12.0
ARG VERSION_IMAGE=0.2.0

# ================================
# Internal Variables
# ================================
# bubblewrap 0.8.0 (Feb 2023) predates the meson migration: it still uses the
# autotools chain (autogen.sh -> configure -> make). The era-matching distro
# is Debian 12 bookworm, whose release repo ships bubblewrap 0.8.0-2 — an exact
# match for this upstream tag. The bwrap binary is still built from the
# upstream v0.8.0 source so the directory name and the binary version stay
# strictly coupled; the Debian base only provides the runtime libs (libcap,
# libselinux) and the SSH/login stack.
ARG BASE_IMAGE=ghcr.io/ctrsploit/debian-${VERSION_DEBIAN}:ctr_v${VERSION_IMAGE}
ARG BUILDER_IMAGE=debian:${VERSION_DEBIAN_BUILD}
ARG URL_ARTIFACT_BUBBLEWRAP=https://github.com/containers/bubblewrap/archive/refs/tags/v${VERSION_BUBBLEWRAP}.tar.gz

# ================================
# Build Stages
# ================================
FROM ${BUILDER_IMAGE} AS builder
ARG URL_ARTIFACT_BUBBLEWRAP
RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      build-essential autoconf automake libtool pkg-config \
      libcap-dev libselinux1-dev ca-certificates curl && \
    rm -rf /var/lib/apt/lists/* && \
    mkdir -p /src/bubblewrap && \
    curl -fsSL "$URL_ARTIFACT_BUBBLEWRAP" -o /tmp/bubblewrap.tar.gz && \
    tar -xzf /tmp/bubblewrap.tar.gz -C /src/bubblewrap --strip-components=1 && \
    cd /src/bubblewrap && \
    ./autogen.sh \
      --disable-man \
      --without-bash-completion-dir \
      --without-zsh-completion-dir \
      --enable-selinux && \
    make -j"$(nproc)" && \
    ./bwrap --version

FROM ${BASE_IMAGE} AS bubblewrap
ARG HOSTNAME
# Runtime libs the source build links against (libcap, libselinux).
RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      libcap2 libselinux1 && \
    rm -rf /var/lib/apt/lists/*
COPY --from=builder /src/bubblewrap/bwrap /usr/bin/bwrap
RUN chmod 755 /usr/bin/bwrap && \
    bwrap --version
# Plain user for unprivileged-userns mode demos: bwrap's security model
# (and most CVEs) assume a non-root caller; ssh lands as root, so demos
# must `su - user` first.
RUN useradd -m -U -d /home/user -s /bin/bash user
RUN echo ${HOSTNAME} > /etc/hostname
