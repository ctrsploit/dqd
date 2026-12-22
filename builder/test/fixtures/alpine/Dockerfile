# M1.1 v2-ready verification fixture: Alpine Linux (OpenRC)
FROM alpine:3.21

RUN apk add --no-cache \
        linux-virt \
        openrc \
        openssh \
        kmod \
        iproute2 \
        nftables \
        util-linux && \
    ssh-keygen -A && \
    echo 'root:root' | chpasswd && \
    KVER="$(ls /lib/modules | head -n1)" && \
    echo "dqd-fixture-alpine" > "/lib/modules/${KVER}/dqd-fixture-marker"
