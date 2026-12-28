# kernel ubuntu 24.04 6.8.0-146-generic

Standalone Builder v2 kernel bundle providing Ubuntu 24.04 (Noble) kernel
`6.8.0-146-generic` (`6.8.0-146.146`), the first Ubuntu Noble security update
containing the CVE-2026-52910 fix (`bpf: Free reuseport cBPF prog after RCU
grace period`, LP: #2164796).

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-146:latest | points to `v0.1.0` |
| dqd | ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-146:v0.1.0 | Builder v2 kernel bundle (`6.8.0-146-generic`) |
| ctr | ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-146:ctr_v0.1.0 | kernel `.deb` rootfs input |

## usage

Consumed as a Builder v2 kernel base via `V2_KERNEL_ENV=kernel/ubuntu-24.04/6.8.0-146`
in downstream `.env` files (for example `vul/cve-2026-52910-fix`).

## build

```shell
make all ENV=kernel/ubuntu-24.04/6.8.0-146
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-146:ctr_v0.1.0
```
