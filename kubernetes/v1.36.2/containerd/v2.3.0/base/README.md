# kubernetes v1.36.2 with containerd v2.3.0 base image

| type | image | note |
| ---- | ----- | ---- |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_base:latest | points to `v0.2.1` |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_base:v0.2.1 | Rebuilt onto `containerd/v2.3.0:ctr_v0.3.1` (`erofs-utils`) + `dqd-builder:ctr_v2.1.2` seeded ext4 + `/var/lib/buildkit` fix |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_base:v0.2.0 | Builder v2 base layer (`V2_PARENT_ENV=containerd/v2.3.0`) |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_base:ctr_v0.2.1 | v2-ready rootfs (`containerd-v2.3.0:ctr_v0.3.1`) |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_base:ctr_v0.2.0 | v2-ready rootfs (`containerd-v2.3.0:ctr_v0.3.0`) |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_base:ctr_v0.1.0 | - |

## build

```shell
make ctr ENV=kubernetes/v1.36.2/containerd/v2.3.0/base
```

### for developers

```dockerfile
FROM ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_base:ctr_v0.2.1
```
