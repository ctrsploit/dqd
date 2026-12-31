# kubernetes v1.36.2 with containerd v2.3.0, calico

| type | image | note |
| ---- | ----- | ---- |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_calico:latest | points to `v0.2.1` |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_calico:v0.2.1 | Rebuilt onto `init:ctr_v0.2.1` (`erofs-utils`) + `dqd-builder:ctr_v2.1.2` seeded ext4 + `/var/lib/buildkit` fix |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_calico:v0.2.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=kubernetes/v1.36.2/containerd/v2.3.0/init`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_calico:v0.1.1 | apply CRDs from crd.projectcalico.org.v1 before installing tigera-operator (fixes v3.32.1 silent install failure) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_calico:v0.1.0 | calico v3.32.1 CRDs not installed; tigera-operator never came up |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_calico:ctr_v0.2.1 | v2-ready rootfs (`kubernetes-v1.36.2_containerd-v2.3.0_init:ctr_v0.2.1`) |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_calico:ctr_v0.2.0 | v2-ready rootfs (`kubernetes-v1.36.2_containerd-v2.3.0_init:ctr_v0.2.0`) |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_calico:ctr_v0.1.1 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up kubernetes/v1.36.2/containerd/v2.3.0/calico/default
$ ssh dqd-kubernetes-v1.36.2_containerd-v2.3.0_calico
```

Fallback without dqd CLI or SSH config:

```shell
$ cd kubernetes/v1.36.2/containerd/v2.3.0/calico/default
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### built-in pods

```shell
$ kubectl --kubeconfig=kubeconfig get pods -A
NAMESPACE         NAME                                                         READY   STATUS    RESTARTS      AGE
calico-system     calico-apiserver-6b4b4cbf4b-s5hm9                            1/1     Running   0             90m
calico-system     calico-apiserver-6b4b4cbf4b-xrvj5                            1/1     Running   0             90m
calico-system     calico-kube-controllers-6768fdf6-kfc4d                       1/1     Running   0             90m
calico-system     calico-node-9cwx5                                            1/1     Running   0             90m
calico-system     calico-typha-69496777cb-vg4dr                                1/1     Running   1 (11m ago)   90m
calico-system     goldmane-7d7d59c89-svlls                                     1/1     Running   0             90m
calico-system     whisker-8f67c469f-gzr9f                                      2/2     Running   0             9m59s
kube-system       coredns-589f44dc88-bx4pz                                     1/1     Running   0             9h
kube-system       coredns-589f44dc88-gxg5s                                     1/1     Running   0             9h
kube-system       etcd-kubernetes-1-36-2-containerd-2-3-0                      1/1     Running   2 (11m ago)   9h
kube-system       kube-apiserver-kubernetes-1-36-2-containerd-2-3-0            1/1     Running   2 (11m ago)   9h
kube-system       kube-controller-manager-kubernetes-1-36-2-containerd-2-3-0   1/1     Running   2 (11m ago)   9h
kube-system       kube-proxy-d6jcb                                             1/1     Running   2 (11m ago)   9h
kube-system       kube-scheduler-kubernetes-1-36-2-containerd-2-3-0            1/1     Running   2 (11m ago)   9h
tigera-operator   tigera-operator-57886bd678-cpsw2                             1/1     Running   1 (11m ago)   90m
```

### run a container

```shell
$ kubectl --kubeconfig=kubeconfig run --image=docker.io/library/nginx:latest nginx
pod/nginx created
$ kubectl --kubeconfig=kubeconfig get pods
NAME    READY   STATUS    RESTARTS   AGE
nginx   1/1     Running   0          5s
```

### versions

```shell
root@kubernetes-1-36-2-containerd-2-3-0:~# helm version
<!-- VERIFY -->
root@kubernetes-1-36-2-containerd-2-3-0:~# kubectl version
<!-- VERIFY -->
root@kubernetes-1-36-2-containerd-2-3-0:~# containerd --version
<!-- VERIFY -->
root@kubernetes-1-36-2-containerd-2-3-0:~# runc --version
<!-- VERIFY -->
root@kubernetes-1-36-2-containerd-2-3-0:~# cat /etc/os-release
<!-- VERIFY -->
root@kubernetes-1-36-2-containerd-2-3-0:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=kubernetes/v1.36.2/containerd/v2.3.0/calico/default
```


### for developers

```dockerfile
# syntax=docker/dockerfile:1-labs
FROM ghcr.io/ctrsploit/kubernetes-v1.36.2_containerd-v2.3.0_calico:ctr_v0.2.1
...
RUN --security=insecure ["/bin/sh", "-c", "cat /dev/kmsg 2>/dev/null & exec /sbin/init --log-target=kmsg"]
```

* build logs (systemd + init.sh, written to `/dev/kmsg`) are surfaced to the build log via a backgrounded `cat /dev/kmsg`; use `dmesg -w` only when debugging interactively.
* use systemd service to execute commands
* ssh root/root 10.0.2.16 to debug
