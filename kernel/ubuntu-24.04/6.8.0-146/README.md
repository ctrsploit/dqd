# kernel ubuntu 24.04 6.8.0-146-generic

Standalone Builder v2 kernel bundle providing Ubuntu 24.04 (Noble) kernel
`6.8.0-146-generic` (`6.8.0-146.146`), the first Ubuntu Noble security update
containing the CVE-2026-52910 fix (`bpf: Free reuseport cBPF prog after RCU
grace period`, LP: #2164796).

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-146:latest | points to `v0.2.1` (`FROM scratch` pure Kernel Bundle) |
| dqd | ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-146:v0.2.1 | `FROM scratch` pure Kernel Bundle (`dqd/kernel/6.8.0-146-generic/` path alignment for cross-repo blob mount, reusing `ctr_v0.2.0`) |
| dqd-dbg | ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-146:latest-dbg | points to `v0.2.1-dbg` |
| dqd-dbg | ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-146:v0.2.1-dbg | shares Layer 0 with `v0.2.1` + separated `debug/vmlinux` & `.config` |
| dqd | ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-146:v0.2.0 | `FROM scratch` pure Kernel Bundle (`6.8.0-146-generic`, no `vmlinux`) |
| dqd-dbg | ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-146:v0.2.0-dbg | shares Layer 0 with `v0.2.0` + separated `debug/vmlinux` & `.config` |
| ctr | ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-146:ctr_v0.2.0 | kernel `.deb` + `vmlinux` rootfs input |
| dqd | ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-146:v0.1.0 | superseded by `v0.2.0` (`V2_MODE=kernel`) |
| ctr | ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-146:ctr_v0.1.0 | superseded by `ctr_v0.2.0` |

## usage

Build-time composition via `V2_KERNEL_ENV`:

```env
V2_KERNEL_ENV=kernel/ubuntu-24.04/6.8.0-146
```

Runtime kernel override via `dqd` CLI:

```shell
dqd up --kernel ubuntu-24.04/6.8.0-146 ubuntu/24.04
```

## build

```shell
make all ENV=kernel/ubuntu-24.04/6.8.0-146
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-146:ctr_v0.2.0
```
