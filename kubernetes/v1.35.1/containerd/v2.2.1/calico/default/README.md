# kubernetes v1.35.1 with containerd v2.2.1, calico

| type | image | note |
| ---- | ----- | ---- |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico:latest | points to `v0.2.1` |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico:v0.2.1 | Builder v2 rebuild (`dqd-builder:ctr_v2.1.2`, fixed seeded ext4 + `/var/lib/buildkit`, reusing `ctr_v0.2.0`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico:v0.2.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=kubernetes/v1.35.1/containerd/v2.2.1/init`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico:v0.1.0 | - |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico:ctr_v0.2.0 | v2-ready rootfs (`kubernetes-v1.35.1_containerd-v2.2.1_init:ctr_v0.2.0`) |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up kubernetes/v1.35.1/containerd/v2.2.1/calico/default
$ ssh dqd-kubernetes-v1.35.1_containerd-v2.2.1_calico
```

Fallback without dqd CLI or SSH config:

```shell
$ cd kubernetes/v1.35.1/containerd/v2.2.1/calico/default
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### built-in pods

```shell
$ kubectl --kubeconfig=kubeconfig get pods -A
NAMESPACE         NAME                                                         READY   STATUS    RESTARTS        AGE
calico-system     calico-apiserver-cd88f9f5f-dnlxv                             1/1     Running   0               12h
calico-system     calico-apiserver-cd88f9f5f-p5dt9                             1/1     Running   0               12h
calico-system     calico-kube-controllers-57f889fd64-gbf6h                     1/1     Running   0               12h
calico-system     calico-node-gfhsl                                            1/1     Running   0               12h
calico-system     calico-typha-7f959dd765-7pzj5                                1/1     Running   1 (2m39s ago)   12h
calico-system     goldmane-58f96f7c58-fwfjc                                    1/1     Running   0               12h
calico-system     whisker-747d65498f-8xnxg                                     2/2     Running   0               54s
kube-system       coredns-7d764666f9-4pdss                                     1/1     Running   0               12h
kube-system       coredns-7d764666f9-msknr                                     1/1     Running   0               12h
kube-system       etcd-kubernetes-1-35-1-containerd-2-2-1                      1/1     Running   2 (2m39s ago)   12h
kube-system       kube-apiserver-kubernetes-1-35-1-containerd-2-2-1            1/1     Running   2 (2m39s ago)   12h
kube-system       kube-controller-manager-kubernetes-1-35-1-containerd-2-2-1   1/1     Running   2 (2m39s ago)   12h
kube-system       kube-proxy-9r6g8                                             1/1     Running   2 (2m39s ago)   12h
kube-system       kube-scheduler-kubernetes-1-35-1-containerd-2-2-1            1/1     Running   2 (2m40s ago)   12h
tigera-operator   tigera-operator-6cf4cccc57-x4p56                             1/1     Running   1 (2m39s ago)   12h
```

### run a container

```shell
$ kubectl --kubeconfig=kubeconfig run --image=docker.io/library/nginx:latest nginx
pod/nginx created
$ kubectl --kubeconfig=kubeconfig get pods
NAME    READY   STATUS    RESTARTS   AGE
nginx   1/1     Running   0          39s
```

### versions

```shell
root@kubernetes-1-35-1-containerd-2-2-1:~# helm version
<!-- VERIFY -->
root@kubernetes-1-35-1-containerd-2-2-1:~# kubectl version
<!-- VERIFY -->
root@kubernetes-1-35-1-containerd-2-2-1:~# containerd --version
<!-- VERIFY -->
root@kubernetes-1-35-1-containerd-2-2-1:~# runc --version
<!-- VERIFY -->
root@kubernetes-1-35-1-containerd-2-2-1:~# cat /etc/os-release
<!-- VERIFY -->
root@kubernetes-1-35-1-containerd-2-2-1:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=kubernetes/v1.35.1/containerd/v2.2.1/calico/default
```


### for developers

```dockerfile
# syntax=docker/dockerfile:1-labs
FROM ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico:ctr_v0.2.0
...
RUN --security=insecure ["/bin/sh", "-c", "cat /dev/kmsg 2>/dev/null & exec /sbin/init --log-target=kmsg"]
```

* build logs (systemd + init.sh, written to `/dev/kmsg`) are surfaced to the build log via a backgrounded `cat /dev/kmsg`; use `dmesg -w` only when debugging interactively.
* use systemd service to execute commands
* ssh root/root 10.0.2.16 to debug
