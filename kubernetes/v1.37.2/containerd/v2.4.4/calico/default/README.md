# kubernetes v1.37.2 with containerd v2.4.4, calico

| type | image | note |
| ---- | ----- | ---- |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.4_calico:latest | point to v0.1.0 |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.4_calico:v0.1.0 | builder v2 layered, dqd-agent; calico v3.32.2 |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.4_calico:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up -w kubernetes/v1.37.2/containerd/v2.4.4/calico/default
$ dqd ssh kubernetes/v1.37.2/containerd/v2.4.4/calico/default
```

Fallback without dqd CLI or SSH config:

```shell
$ cd kubernetes/v1.37.2/containerd/v2.4.4/calico/default
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Deploy a pod

```shell
$ kubectl --kubeconfig=kubeconfig run --image=docker.io/library/nginx:latest nginx
<!-- VERIFY -->
$ kubectl --kubeconfig=kubeconfig get pods
<!-- VERIFY -->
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
make all ENV=kubernetes/v1.37.2/containerd/v2.4.4/calico/default
```


## for developers

```dockerfile
# syntax=docker/dockerfile:1-labs
FROM ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.4_calico:ctr_v0.1.0
...
RUN --security=insecure ["/bin/sh", "-c", "cat /dev/kmsg 2>/dev/null & exec /sbin/init --log-target=kmsg"]
```

* build logs (systemd + init.sh, written to `/dev/kmsg`) are surfaced to the build log via a backgrounded `cat /dev/kmsg`; use `dmesg -w` only when debugging interactively.
* use systemd service to execute commands
* ssh root/root 10.0.2.16 to debug
