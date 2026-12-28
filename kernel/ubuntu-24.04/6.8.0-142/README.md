# kernel ubuntu 24.04 6.8.0-142-generic

Standalone Builder v2 kernel bundle providing Ubuntu 24.04 (Noble) kernel
`6.8.0-142-generic` (`6.8.0-142.142`), the last Ubuntu Noble kernel build
preceding the CVE-2026-52910 fix (`6.8.0-146.146`, LP: #2164796).

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-142:latest | points to `v0.1.0` |
| dqd | ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-142:v0.1.0 | Builder v2 kernel bundle (`6.8.0-142-generic`) |
| ctr | ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-142:ctr_v0.1.0 | kernel `.deb` rootfs input |

## usage

Consumed as a Builder v2 kernel base via `V2_KERNEL_ENV=kernel/ubuntu-24.04/6.8.0-142`
in downstream `.env` files (for example `vul/cve-2026-52910`).

## build

```shell
make all ENV=kernel/ubuntu-24.04/6.8.0-142
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-142:ctr_v0.1.0
```
