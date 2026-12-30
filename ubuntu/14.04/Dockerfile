# ================================
# Configuration Variables
# ================================
ARG HOSTNAME=ubuntu14-04
ARG VERSION_UBUNTU=14.04
ARG SSH_PASSWORD=root
ARG SSH_PUB_KEY='ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPtOfmNu0t6Z3bEg47tdMkTNZdv7+Fd3KWTD0xNk5Woe default@dqd'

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

# install kernel, upstart init, networking, ssh, and common packages (v2-ready rootfs)
RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        linux-image-virtual \
        upstart \
        udev \
        ifupdown \
        isc-dhcp-client \
        iproute2 \
        openssh-server \
        xterm \
        vim \
        jq && \
    rm -rf /var/lib/apt/lists/* && \
    sed -i 's/PermitRootLogin/# PermitRootLogin/g' /etc/ssh/sshd_config && \
    echo "PermitRootLogin yes" >> /etc/ssh/sshd_config && \
    echo "root:${SSH_PASSWORD}" | chpasswd && \
    mkdir -p /root/.ssh && \
    chmod 700 /root/.ssh && \
    echo "${SSH_PUB_KEY}" >> /root/.ssh/authorized_keys && \
    chmod 600 /root/.ssh/authorized_keys && \
    echo "${HOSTNAME}" > /etc/hostname
