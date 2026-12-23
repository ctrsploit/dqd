# Unprivileged rootless v2 builder image (M1.1-AC-1 / M1.1-AC-2).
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

FROM alpine:3.21 AS c-builder

RUN apk add --no-cache gcc musl-dev e2fsprogs-dev libarchive-dev
COPY builder/cmd/dqd-tar2ext4/main.c /src/dqd-tar2ext4.c
RUN mkdir -p /out && gcc -O2 -Wall -Wextra -Werror -o /out/dqd-tar2ext4 /src/dqd-tar2ext4.c -larchive -lext2fs -lcom_err

FROM alpine:3.21

RUN apk add --no-cache \
        erofs-utils \
        squashfs-tools \
        kmod \
        zstd \
        xz \
        e2fsprogs \
        libarchive \
        qemu-img && \
    adduser -D -u 1000 builder

COPY --from=go-builder /out/dqd-builder /usr/local/bin/dqd-builder
COPY --from=go-builder /out/dqd-launch /usr/local/bin/dqd-launch
COPY --from=go-builder /out/micro-initramfs.amd64.cpio.gz /dqd/initramfs/micro-initramfs.amd64.cpio.gz
COPY --from=c-builder /out/dqd-tar2ext4 /usr/local/bin/dqd-tar2ext4

USER 1000:1000
ENTRYPOINT ["/usr/local/bin/dqd-builder"]
