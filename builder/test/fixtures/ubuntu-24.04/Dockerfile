# M1.1 v2-ready verification fixture: Ubuntu 24.04 (systemd + udev)
FROM ubuntu:24.04

ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update && \
    apt-get install -y --no-install-recommends \
        linux-image-virtual \
        systemd \
        systemd-sysv \
        udev \
        systemd-resolved \
        openssh-server \
        kmod \
        iproute2 \
        nftables \
        ca-certificates && \
    rm -rf /var/lib/apt/lists/* && \
    mkdir -p /run/sshd && \
    ssh-keygen -A && \
    echo 'root:root' | chpasswd && \
    KVER="$(ls /usr/lib/modules | head -n1)" && \
    echo "dqd-fixture-ubuntu" > "/usr/lib/modules/${KVER}/dqd-fixture-marker"
