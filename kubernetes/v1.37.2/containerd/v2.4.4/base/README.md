# kubernetes v1.37.2 with containerd v2.4.4 base image

| type | image | note |
| ---- | ----- | ---- |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.4_base:latest | point to v0.1.1 |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.4_base:v0.1.1 | Builder v2 rebuild (`dqd-builder:ctr_v2.1.2`, fixed seeded ext4 + `/var/lib/buildkit`, reusing `ctr_v0.1.0`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.4_base:v0.1.0 | builder v2 layered base bundle |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.4_base:ctr_v0.1.0 | - |

## build

```shell
make all ENV=kubernetes/v1.37.2/containerd/v2.4.4/base
```

### for developers

```dockerfile
FROM ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.4_base:ctr_v0.1.0
```
