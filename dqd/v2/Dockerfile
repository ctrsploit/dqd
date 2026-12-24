# Dual-track multi-arch dqd v2 runtime base image (supports amd64/arm64 v2 vm-manifest.json and v1 vm.qcow2).
# Build context: dqd repository root.
FROM --platform=$BUILDPLATFORM golang:1.23-alpine AS go-builder

ARG TARGETARCH
WORKDIR /src
COPY builder/ ./builder/
COPY runtime/ ./runtime/

RUN TARGET_GOARCH="${TARGETARCH:-$(go env GOARCH)}" && \
    CGO_ENABLED=0 GOOS=linux \
        go build -C /src/builder -ldflags='-s -w' -o /out/dqd-builder ./cmd/dqd-builder && \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
        go build -C /src/runtime -ldflags='-s -w' -o /out/dqd-init.amd64 ./cmd/dqd-init && \
    CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
        go build -C /src/runtime -ldflags='-s -w' -o /out/dqd-init.arm64 ./cmd/dqd-init && \
    CGO_ENABLED=0 GOOS=linux GOARCH="${TARGET_GOARCH}" \
        go build -C /src/runtime -ldflags='-s -w' -o /out/dqd-launch ./cmd/dqd-launch && \
    /out/dqd-builder pack-initramfs \
        --init-bin /out/dqd-init.amd64 \
        --out /out/micro-initramfs.amd64.cpio.gz && \
    /out/dqd-builder pack-initramfs \
        --init-bin /out/dqd-init.arm64 \
        --out /out/micro-initramfs.arm64.cpio.gz

FROM alpine:3.21

RUN apk add --no-cache \
        qemu-system-x86_64 \
        qemu-system-aarch64 \
        qemu-img \
        e2fsprogs \
        cloud-utils-localds && \
    rm -f /usr/share/qemu/edk2-aarch64-code.fd

COPY dqd/v0.4.0/start.sh /start.sh
COPY --from=go-builder /out/dqd-launch /usr/local/bin/dqd-launch
COPY --from=go-builder /out/micro-initramfs.amd64.cpio.gz /dqd/initramfs/micro-initramfs.amd64.cpio.gz
COPY --from=go-builder /out/micro-initramfs.arm64.cpio.gz /dqd/initramfs/micro-initramfs.arm64.cpio.gz

RUN chmod +x /start.sh

ENTRYPOINT ["/usr/local/bin/dqd-launch"]
