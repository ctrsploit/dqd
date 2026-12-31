# kernel debian 12 6.1.0-50-amd64

Standalone Builder v2 pure Kernel Bundle providing Debian 12 (Bookworm) kernel
`6.1.0-50-amd64` (`6.1.176-1`).

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/kernel-debian-12-6.1.0-50:latest | points to `v0.1.1` (`FROM scratch` pure Kernel Bundle) |
| dqd | ghcr.io/ctrsploit/kernel-debian-12-6.1.0-50:v0.1.1 | `FROM scratch` pure Kernel Bundle (`dqd/kernel/6.1.0-50-amd64/` path alignment for cross-repo blob mount, reusing `ctr_v0.1.0`) |
| dqd-dbg | ghcr.io/ctrsploit/kernel-debian-12-6.1.0-50:latest-dbg | points to `v0.1.1-dbg` |
| dqd-dbg | ghcr.io/ctrsploit/kernel-debian-12-6.1.0-50:v0.1.1-dbg | shares Layer 0 with `v0.1.1` + separated `debug/vmlinux` & `.config` |
| dqd | ghcr.io/ctrsploit/kernel-debian-12-6.1.0-50:v0.1.0 | `FROM scratch` pure Kernel Bundle (`6.1.0-50-amd64`, no `vmlinux`) |
| dqd-dbg | ghcr.io/ctrsploit/kernel-debian-12-6.1.0-50:v0.1.0-dbg | shares Layer 0 with `v0.1.0` + separated `debug/vmlinux` & `.config` |
| ctr | ghcr.io/ctrsploit/kernel-debian-12-6.1.0-50:ctr_v0.1.0 | kernel `.deb` + `vmlinux` rootfs input |

## usage

Build-time composition via `V2_KERNEL_ENV`:

```env
V2_KERNEL_ENV=kernel/debian-12/6.1.0-50
```

Runtime kernel override via `dqd` CLI:

```shell
dqd up --kernel debian-12/6.1.0-50 debian/12.0
```

## build

```shell
make all ENV=kernel/debian-12/6.1.0-50
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/kernel-debian-12-6.1.0-50:ctr_v0.1.0
```
