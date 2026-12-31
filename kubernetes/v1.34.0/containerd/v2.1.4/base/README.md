# kubernetes v1.34.0 with containerd v2.1.4 base image

| type | image | note |
| ---- | ----- | ---- |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.34.0_containerd-v2.1.4_base:latest | points to `v0.2.0` |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.34.0_containerd-v2.1.4_base:v0.2.0 | Builder v2 base layer rebased onto `containerd/v2.1.4` (`ctr_v0.3.0`, fixes missing `udev`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.34.0_containerd-v2.1.4_base:v0.1.1 | Builder v2 standalone base (`ctr_v0.1.0`, missing `udev`) |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.34.0_containerd-v2.1.4_base:ctr_v0.2.0 | v2-ready rootfs (`containerd-v2.1.4:ctr_v0.3.0`) |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.34.0_containerd-v2.1.4_base:ctr_v0.1.0 | - |

## build

```shell
make ctr ENV=kubernetes/v1.34.0/containerd/v2.1.4/base
```

### for developers

```dockerfile
FROM ghcr.io/ctrsploit/kubernetes-v1.34.0_containerd-v2.1.4_base:ctr_v0.2.0
```
