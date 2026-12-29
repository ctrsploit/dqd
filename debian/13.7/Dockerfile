# ================================
# Configuration Variables
# ================================
ARG HOSTNAME=debian13-7
ARG VERSION_DEBIAN=13.7-slim
ARG SSH_PASSWORD=root
ARG SSH_PUB_KEY='ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPtOfmNu0t6Z3bEg47tdMkTNZdv7+Fd3KWTD0xNk5Woe default@dqd'

# ================================
# Internal Variables
# ================================
ARG BASE_IMAGE=debian:${VERSION_DEBIAN}

# ================================
# Build Stages
# ================================
FROM ${BASE_IMAGE} AS build
ARG SSH_PASSWORD
ARG SSH_PUB_KEY
ARG HOSTNAME

# install kernel, init, networking, ssh, and common packages (v2-ready rootfs)
RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        linux-image-amd64 \
        systemd \
        systemd-sysv \
        udev \
        iproute2 \
        kmod \
        systemd-resolved \
        dbus \
        ca-certificates \
        openssh-server \
        xterm \
        vim \
        jq && \
    rm -rf /var/lib/apt/lists/* && \
    echo "PermitRootLogin yes" >> /etc/ssh/sshd_config && \
    echo "root:${SSH_PASSWORD}" | chpasswd && \
    mkdir -p /root/.ssh && \
    chmod 700 /root/.ssh && \
    echo "${SSH_PUB_KEY}" >> /root/.ssh/authorized_keys && \
    chmod 600 /root/.ssh/authorized_keys && \
    echo "${HOSTNAME}" > /etc/hostname
