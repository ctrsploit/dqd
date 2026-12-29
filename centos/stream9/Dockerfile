# ================================
# Configuration Variables
# ================================
ARG HOSTNAME=centos-stream9
ARG VERSION_CENTOS=stream9
ARG SSH_PASSWORD=root
ARG SSH_PUB_KEY='ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPtOfmNu0t6Z3bEg47tdMkTNZdv7+Fd3KWTD0xNk5Woe default@dqd'

# ================================
# Internal Variables
# ================================
ARG BASE_IMAGE=quay.io/centos/centos:${VERSION_CENTOS}

# ================================
# Build Stages
# ================================
FROM ${BASE_IMAGE} AS build
ARG SSH_PASSWORD
ARG SSH_PUB_KEY
ARG HOSTNAME

# install kernel, init, networking, ssh, and common packages (v2-ready rootfs)
RUN dnf install -y epel-release && \
    dnf install -y --setopt=install_weak_deps=False \
        kernel-core \
        kernel-modules \
        kmod \
        systemd \
        systemd-udev \
        NetworkManager \
        iproute \
        ca-certificates \
        openssh-server \
        xterm \
        vim \
        jq && \
    dnf clean all && \
    echo "PermitRootLogin yes" >> /etc/ssh/sshd_config && \
    echo "root:${SSH_PASSWORD}" | chpasswd && \
    mkdir -p /root/.ssh && \
    chmod 700 /root/.ssh && \
    echo "${SSH_PUB_KEY}" >> /root/.ssh/authorized_keys && \
    chmod 600 /root/.ssh/authorized_keys && \
    echo "${HOSTNAME}" > /etc/hostname
