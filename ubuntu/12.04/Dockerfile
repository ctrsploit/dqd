# ================================
# Configuration Variables
# ================================
ARG HOSTNAME=ubuntu12-04
ARG VERSION_UBUNTU=12.04
ARG SSH_PASSWORD=root
ARG SSH_PUB_KEY='ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBIzH7+rSfx12KuhxvF8Zl/0IFWUKI3iX8alPP9UCX2vkw3E7FY+PY2e4UFnqNNYbqzVvqkA1g9reSIm6bc334LM= default@dqd'

# ================================
# Internal Variables
# ================================
ARG BASE_IMAGE=ubuntu:${VERSION_UBUNTU}

# ================================
# Build Stages
# ================================
FROM ${BASE_IMAGE} AS build
ARG SSH_PASSWORD
ARG SSH_PUB_KEY
ARG HOSTNAME

# apt sources (Ubuntu 12.04 precise moved to old-releases)
RUN sed -i -E 's/(archive|security)\.ubuntu\.com/old-releases.ubuntu.com/g' /etc/apt/sources.list

# install kernel, upstart init, networking, ssh, and common packages (v2-ready rootfs)
RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        linux-image-virtual \
        upstart \
        udev \
        ifupdown \
        isc-dhcp-client \
        iproute \
        openssh-server \
        xterm \
        vim && \
    rm -rf /var/lib/apt/lists/* && \
    echo "PermitRootLogin yes" >> /etc/ssh/sshd_config && \
    echo "root:${SSH_PASSWORD}" | chpasswd && \
    mkdir -p /root/.ssh && \
    chmod 700 /root/.ssh && \
    echo "${SSH_PUB_KEY}" >> /root/.ssh/authorized_keys && \
    chmod 600 /root/.ssh/authorized_keys && \
    echo "${HOSTNAME}" > /etc/hostname
