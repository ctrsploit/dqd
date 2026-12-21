# Dual-track dqd v2 runtime base image (supports both v2 vm-manifest.json and v1 vm.qcow2).
# Build context: dqd repository root.
FROM golang:1.23-alpine AS go-builder

WORKDIR /src
COPY builder/ ./builder/
COPY runtime/ ./runtime/

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
        go build -C /src/builder -ldflags='-s -w' -o /out/dqd-builder ./cmd/dqd-builder && \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
        go build -C /src/runtime -ldflags='-s -w' -o /out/dqd-init.amd64 ./cmd/dqd-init && \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
        go build -C /src/runtime -ldflags='-s -w' -o /out/dqd-launch ./cmd/dqd-launch && \
    /out/dqd-builder pack-initramfs \
        --init-bin /out/dqd-init.amd64 \
        --out /out/micro-initramfs.amd64.cpio.gz

FROM alpine:3.21

RUN apk add --no-cache \
        qemu-system-x86_64 \
        qemu-img \
        e2fsprogs \
        cloud-utils-localds

COPY dqd/v0.4.0/start.sh /start.sh
COPY --from=go-builder /out/dqd-launch /usr/local/bin/dqd-launch
COPY --from=go-builder /out/micro-initramfs.amd64.cpio.gz /dqd/initramfs/micro-initramfs.amd64.cpio.gz

RUN chmod +x /start.sh /usr/local/bin/dqd-launch

ENTRYPOINT ["/usr/local/bin/dqd-launch"]
