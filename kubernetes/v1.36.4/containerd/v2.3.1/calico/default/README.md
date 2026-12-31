# kubernetes v1.36.4 with containerd v2.3.1, calico

| type | image | note |
| ---- | ----- | ---- |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.4_containerd-v2.3.1_calico:latest | points to `v0.2.1` |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.4_containerd-v2.3.1_calico:v0.2.1 | Builder v2 rebuild (`dqd-builder:ctr_v2.1.2`, fixed seeded ext4 + `/var/lib/buildkit`, reusing `ctr_v0.2.0`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.4_containerd-v2.3.1_calico:v0.2.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=kubernetes/v1.36.4/containerd/v2.3.1/init`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.4_containerd-v2.3.1_calico:v0.1.0 | calico v3.32.2, CRDs from crd.projectcalico.org.v1 applied before tigera-operator |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.36.4_containerd-v2.3.1_calico:ctr_v0.2.0 | v2-ready rootfs (`kubernetes-v1.36.4_containerd-v2.3.1_init:ctr_v0.2.0`) |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.36.4_containerd-v2.3.1_calico:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up kubernetes/v1.36.4/containerd/v2.3.1/calico/default
$ ssh dqd-kubernetes-v1.36.4_containerd-v2.3.1_calico
```

Fallback without dqd CLI or SSH config:

```shell
$ cd kubernetes/v1.36.4/containerd/v2.3.1/calico/default
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Deploy a pod

```shell
$ kubectl --kubeconfig=kubeconfig run --image=docker.io/library/nginx:latest nginx
pod/nginx created
$ kubectl --kubeconfig=kubeconfig get pods
NAME    READY   STATUS    RESTARTS   AGE
nginx   1/1     Running   0          5s
```

### built-in pods

```shell
$ kubectl --kubeconfig=kubeconfig get pods -A
NAMESPACE         NAME                                                         READY   STATUS    RESTARTS      AGE
calico-system     calico-apiserver-6476954998-gclrs                            1/1     Running   0             40m
calico-system     calico-apiserver-6476954998-p9lnq                            1/1     Running   0             40m
calico-system     calico-kube-controllers-5c975689c8-nh6lb                     1/1     Running   0             40m
calico-system     calico-node-59tkh                                            1/1     Running   0             40m
calico-system     calico-typha-6cff8cf689-wqj8x                                1/1     Running   1 (17m ago)   40m
calico-system     goldmane-686c69bb96-jstmz                                    1/1     Running   0             40m
calico-system     whisker-d7cf48669-dk7z8                                      2/2     Running   0             16m
kube-system       coredns-589f44dc88-b6h9v                                     1/1     Running   0             93m
kube-system       coredns-589f44dc88-k65ds                                     1/1     Running   0             93m
kube-system       etcd-kubernetes-1-36-4-containerd-2-3-1                      1/1     Running   2 (17m ago)   93m
kube-system       kube-apiserver-kubernetes-1-36-4-containerd-2-3-1            1/1     Running   2 (17m ago)   93m
kube-system       kube-controller-manager-kubernetes-1-36-4-containerd-2-3-1   1/1     Running   2 (17m ago)   93m
kube-system       kube-proxy-wz9w5                                             1/1     Running   2 (17m ago)   93m
kube-system       kube-scheduler-kubernetes-1-36-4-containerd-2-3-1            1/1     Running   2 (17m ago)   93m
tigera-operator   tigera-operator-d78bcd95d-2j7r7                              1/1     Running   1 (17m ago)   40m
```

### versions

```shell
root@kubernetes-1-36-4-containerd-2-3-1:~# helm version
<!-- VERIFY -->
root@kubernetes-1-36-4-containerd-2-3-1:~# kubectl version
<!-- VERIFY -->
root@kubernetes-1-36-4-containerd-2-3-1:~# containerd --version
<!-- VERIFY -->
root@kubernetes-1-36-4-containerd-2-3-1:~# runc --version
<!-- VERIFY -->
root@kubernetes-1-36-4-containerd-2-3-1:~# cat /etc/os-release
<!-- VERIFY -->
root@kubernetes-1-36-4-containerd-2-3-1:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=kubernetes/v1.36.4/containerd/v2.3.1/calico/default
```


## for developers

```dockerfile
# syntax=docker/dockerfile:1-labs
FROM ghcr.io/ctrsploit/kubernetes-v1.36.4_containerd-v2.3.1_calico:ctr_v0.2.0
...
RUN --security=insecure ["/bin/sh", "-c", "cat /dev/kmsg 2>/dev/null & exec /sbin/init --log-target=kmsg"]
```

* build logs (systemd + init.sh, written to `/dev/kmsg`) are surfaced to the build log via a backgrounded `cat /dev/kmsg`; use `dmesg -w` only when debugging interactively.
* use systemd service to execute commands
* ssh root/root 10.0.2.16 to debug
