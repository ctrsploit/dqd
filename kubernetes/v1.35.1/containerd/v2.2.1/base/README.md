# kubernetes v1.35.1 with containerd v2.2.1 base image

| type | image | note |
| ---- | ----- | ---- |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_base:latest | points to `v0.2.1` |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_base:v0.2.1 | Builder v2 rebuild (`dqd-builder:ctr_v2.1.2`, fixed seeded ext4 + `/var/lib/buildkit`, reusing `ctr_v0.2.0`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_base:v0.2.0 | Builder v2 base layer (`V2_PARENT_ENV=containerd/v2.2.1`) |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_base:ctr_v0.2.0 | v2-ready rootfs (`containerd-v2.2.1:ctr_v0.2.0`) |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_base:ctr_v0.1.0 | - |

## build

```shell
make ctr ENV=kubernetes/v1.35.1/containerd/v2.2.1/base
```

### for developers

```dockerfile
FROM ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_base:ctr_v0.2.0
```
