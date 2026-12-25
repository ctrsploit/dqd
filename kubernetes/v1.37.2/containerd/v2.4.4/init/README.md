# kubernetes v1.37.2 with containerd v2.4.4 (init)

| type | image | note |
| ---- | ----- | ---- |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.4_init:latest | point to v0.1.0 |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.4_init:v0.1.0 | builder v2 layered, dqd-agent |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.4_init:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up -w kubernetes/v1.37.2/containerd/v2.4.4/init
$ dqd ssh kubernetes/v1.37.2/containerd/v2.4.4/init
```

Fallback without dqd CLI or SSH config:

```shell
$ cd kubernetes/v1.37.2/containerd/v2.4.4/init
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Inspect built-in pods

```shell
$ kubectl --kubeconfig=kubeconfig get pods -A
<!-- VERIFY -->
```

### versions

```shell
root@kubernetes-1-37-2-containerd-2-4-4:~# helm version
<!-- VERIFY -->
root@kubernetes-1-37-2-containerd-2-4-4:~# kubectl version
<!-- VERIFY -->
root@kubernetes-1-37-2-containerd-2-4-4:~# containerd --version
<!-- VERIFY -->
root@kubernetes-1-37-2-containerd-2-4-4:~# runc --version
<!-- VERIFY -->
root@kubernetes-1-37-2-containerd-2-4-4:~# cat /etc/os-release
<!-- VERIFY -->
root@kubernetes-1-37-2-containerd-2-4-4:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=kubernetes/v1.37.2/containerd/v2.4.4/init
```


## for developers

```dockerfile
# syntax=docker/dockerfile:1-labs
FROM ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.4_init:ctr_v0.1.0
...
RUN --security=insecure ["/bin/sh", "-c", "cat /dev/kmsg 2>/dev/null & exec /sbin/init --log-target=kmsg"]
```

* build logs (systemd + init.sh, written to `/dev/kmsg`) are surfaced to the build log via a backgrounded `cat /dev/kmsg`; use `dmesg -w` only when debugging interactively.
* use systemd service to execute commands
* ssh root/root 10.0.2.16 to debug

## Tricks

### 1. Use a cache mount to avoid overlayfs-on-overlayfs errors

If you encounter the following error:

```
[ 2237.540485] overlayfs: filesystem on '/var/lib/containerd/io.containerd.snapshotter.v1.overlayfs/snapshots/72/fs' not supported as upperdir
```

it typically means an **overlayfs** is being mounted over another **overlayfs**.
You can solve this issue by using a **cache mount** within your build process.

**Example:**

```Dockerfile
# copy image snapshots
RUN --mount=type=cache,id=kubernetes-v1.37.2-containerd-v2.4.4-snapshots,target=/trick \
    cp -a /var/lib/containerd/io.containerd.snapshotter.v1.overlayfs/* /trick/
# kubeadm init under ext4 fs
RUN --mount=type=cache,id=kubernetes-v1.37.2-containerd-v2.4.4-snapshots,target=/var/lib/containerd/io.containerd.snapshotter.v1.overlayfs \
    # fix kube-proxy `Failed to load kernel module`
    --mount=type=bind,src=/modules,target=/lib/modules \
    --security=insecure \
    ["/bin/sh", "-c", "cat /dev/kmsg 2>/dev/null & exec /sbin/init --log-target=kmsg"]
# skip overlayfs whiteout files (c 0,0)
RUN --mount=type=cache,id=kubernetes-v1.37.2-containerd-v2.4.4-snapshots,target=/trick \
    # all these files are safe to delete, list each file path here for more clear
    rm -f /trick/snapshots/*/work/work/#* && \
    # use tar to preserve file capabilities
    tar --xattrs --xattrs-include='*' -C /trick -cf - . | tar --xattrs --xattrs-include='*' -C /var/lib/containerd/io.containerd.snapshotter.v1.overlayfs/ -xf -
```

This approach stores containerd snapshots in a temp cache directory, avoiding nested overlayfs layers and improving build consistency.

> NOTE: mknod is not allowed on overlayfs, even when running as a privileged container.
