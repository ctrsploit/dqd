# ============================================================================
# Configuration variables
# ============================================================================
ARG VERSION_UBUNTU=24.04
ARG VERSION_KERNEL=6.8.0-142
ARG VERSION_KERNEL_ABI=6.8.0-142-generic
ARG VERSION_KERNEL_BUILD=6.8.0-142.142

# ============================================================================
# Internal variables
# ============================================================================
ARG BASE_IMAGE=ubuntu:${VERSION_UBUNTU}
# 6.8.0-142.142 is the last Ubuntu 24.04 (Noble) kernel before 6.8.0-146.146
# (LP: #2164796, CVE-2026-52910). Superseded in the archive pool; served by
# the Launchpad librarian.
ARG URL_KERNEL_BASE=https://launchpad.net/ubuntu/+archive/primary/+files
ARG URL_KERNEL_MODULES=${URL_KERNEL_BASE}/linux-modules-${VERSION_KERNEL_ABI}_${VERSION_KERNEL_BUILD}_amd64.deb
ARG URL_KERNEL_IMAGE=${URL_KERNEL_BASE}/linux-image-unsigned-${VERSION_KERNEL_ABI}_${VERSION_KERNEL_BUILD}_amd64.deb
ARG URL_KERNEL_DBGSYM=http://ddebs.ubuntu.com/pool/main/l/linux/linux-image-unsigned-${VERSION_KERNEL_ABI}-dbgsym_${VERSION_KERNEL_BUILD}_amd64.ddeb

# ================================
# Build Stages
# ================================
FROM ${BASE_IMAGE}
ARG VERSION_KERNEL_ABI
ARG URL_KERNEL_MODULES
ARG URL_KERNEL_IMAGE
ARG URL_KERNEL_DBGSYM

RUN TMP_DIR="$(mktemp -d)" && \
    apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        ca-certificates \
        curl \
        kmod && \
    curl -fsSL --retry 5 --retry-delay 3 --retry-all-errors -C - "${URL_KERNEL_MODULES}" -o "${TMP_DIR}/linux-modules.deb" && \
    curl -fsSL --retry 5 --retry-delay 3 --retry-all-errors -C - "${URL_KERNEL_IMAGE}" -o "${TMP_DIR}/linux-image.deb" && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        "${TMP_DIR}/linux-modules.deb" \
        "${TMP_DIR}/linux-image.deb" && \
    depmod -a "${VERSION_KERNEL_ABI}" && \
    curl -fsSL --retry 5 --retry-delay 3 --retry-all-errors -C - "${URL_KERNEL_DBGSYM}" -o "${TMP_DIR}/linux-dbgsym.ddeb" && \
    dpkg-deb --fsys-tarfile "${TMP_DIR}/linux-dbgsym.ddeb" \
        | tar -C / --wildcards -xf - "*usr/lib/debug/boot/vmlinux-${VERSION_KERNEL_ABI}" && \
    test -f "/boot/vmlinuz-${VERSION_KERNEL_ABI}" && \
    test -f "/boot/config-${VERSION_KERNEL_ABI}" && \
    test -f "/usr/lib/debug/boot/vmlinux-${VERSION_KERNEL_ABI}" && \
    apt-get clean && \
    rm -rf "${TMP_DIR}" /var/lib/apt/lists/*
