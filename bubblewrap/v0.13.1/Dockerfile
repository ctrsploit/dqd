# ================================
# Configuration Variables
# ================================
ARG HOSTNAME=bubblewrap-0-13-1
ARG VERSION_BUBBLEWRAP=0.13.1
ARG VERSION_FEDORA=45
ARG VERSION_IMAGE=0.1.0
ARG VERSION_GO=1.26-bookworm

# ================================
# Internal Variables
# ================================
# bubblewrap 0.13.x's native distro set is Fedora 45: the f45 release repo
# ships bubblewrap 0.13.1-1.fc45, matching this upstream version exactly.
# The bwrap binary is still built from the upstream v0.13.1 source tag so
# the directory name and the binary version stay strictly coupled; the
# f45 stack only provides the build dependencies (meson, gcc, libcap,
# libselinux) and the runtime libs.
ARG BASE_IMAGE=ghcr.io/ctrsploit/fedora-${VERSION_FEDORA}:ctr_v${VERSION_IMAGE}
ARG URL_ARTIFACT_BUBBLEWRAP=https://github.com/containers/bubblewrap/archive/refs/tags/v${VERSION_BUBBLEWRAP}.tar.gz

# ================================
# Build Stages
# ================================
FROM golang:${VERSION_GO} AS builder
ARG URL_ARTIFACT_BUBBLEWRAP
ADD ${URL_ARTIFACT_BUBBLEWRAP} /tmp/bubblewrap.tar.gz
RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      meson ninja-build pkg-config libcap-dev libselinux1-dev && \
    rm -rf /var/lib/apt/lists/* && \
    mkdir -p /src/bubblewrap && \
    tar -xzf /tmp/bubblewrap.tar.gz -C /src/bubblewrap --strip-components=1 && \
    cd /src/bubblewrap && \
    meson setup build -Dtests=false -Dman=disabled -Dselinux=enabled && \
    meson compile -C build && \
    ./build/bwrap --version

FROM ${BASE_IMAGE} AS bubblewrap
ARG HOSTNAME
COPY --from=builder /src/bubblewrap/build/bwrap /usr/bin/bwrap
RUN chmod 755 /usr/bin/bwrap && \
    bwrap --version
# Plain user for unprivileged-userns mode demos: bwrap's security model
# (and most CVEs) assume a non-root caller; ssh lands as root, so demos
# must `su - user` first.
RUN useradd -m -U -d /home/user -s /bin/bash user
RUN echo ${HOSTNAME} > /etc/hostname
