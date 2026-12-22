# M1.1 v2-ready verification fixture: CentOS Stream 9 (systemd + udev + NetworkManager)
FROM quay.io/centos/centos:stream9

RUN dnf install -y --setopt=install_weak_deps=False \
        kernel-core \
        kernel-modules \
        systemd \
        systemd-udev \
        NetworkManager \
        openssh-server \
        kmod \
        iproute \
        nftables \
        passwd && \
    dnf clean all && \
    ssh-keygen -A && \
    echo 'root:root' | chpasswd && \
    KVER="$(ls /usr/lib/modules | head -n1)" && \
    echo "dqd-fixture-centos9" > "/usr/lib/modules/${KVER}/dqd-fixture-marker"
