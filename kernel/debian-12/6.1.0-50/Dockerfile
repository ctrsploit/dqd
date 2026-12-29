# ============================================================================
# Configuration variables
# ============================================================================
ARG VERSION_DEBIAN=12-slim
ARG VERSION_KERNEL=6.1.0-50
ARG VERSION_KERNEL_ABI=6.1.0-50-amd64
ARG VERSION_KERNEL_BUILD=6.1.176-1

# ============================================================================
# Internal variables
# ============================================================================
ARG BASE_IMAGE=debian:${VERSION_DEBIAN}
ARG URL_KERNEL_BASE=https://deb.debian.org/debian/pool/main/l/linux
ARG URL_KERNEL_IMAGE=${URL_KERNEL_BASE}/linux-image-${VERSION_KERNEL_ABI}-unsigned_${VERSION_KERNEL_BUILD}_amd64.deb
ARG URL_KERNEL_DBGSYM=${URL_KERNEL_BASE}/linux-image-${VERSION_KERNEL_ABI}-dbg_${VERSION_KERNEL_BUILD}_amd64.deb

# ================================
# Build Stages
# ================================
FROM ${BASE_IMAGE}
ARG VERSION_KERNEL_ABI
ARG URL_KERNEL_IMAGE
ARG URL_KERNEL_DBGSYM

RUN TMP_DIR="$(mktemp -d)" && \
    apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        ca-certificates \
        curl \
        kmod \
        linux-base && \
    curl -fsSL --retry 5 --retry-delay 3 --retry-all-errors -C - "${URL_KERNEL_IMAGE}" -o "${TMP_DIR}/linux-image.deb" && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        "${TMP_DIR}/linux-image.deb" && \
    depmod -a "${VERSION_KERNEL_ABI}" && \
    curl -fsSL --retry 5 --retry-delay 3 --retry-all-errors -C - "${URL_KERNEL_DBGSYM}" -o "${TMP_DIR}/linux-dbg.deb" && \
    dpkg-deb --fsys-tarfile "${TMP_DIR}/linux-dbg.deb" \
        | tar -C / --wildcards -xf - "*usr/lib/debug/boot/vmlinux-${VERSION_KERNEL_ABI}" && \
    test -f "/boot/vmlinuz-${VERSION_KERNEL_ABI}" && \
    test -f "/boot/config-${VERSION_KERNEL_ABI}" && \
    test -f "/usr/lib/debug/boot/vmlinux-${VERSION_KERNEL_ABI}" && \
    apt-get clean && \
    rm -rf "${TMP_DIR}" /var/lib/apt/lists/*
