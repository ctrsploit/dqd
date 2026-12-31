# kubernetes v1.36.4 with containerd v2.3.2, calico

| type | image | note |
| ---- | ----- | ---- |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.4_containerd-v2.3.2_calico:latest | points to `v0.2.1` |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.4_containerd-v2.3.2_calico:v0.2.1 | Builder v2 rebuild (`dqd-builder:ctr_v2.1.2`, fixed seeded ext4 + `/var/lib/buildkit`, reusing `ctr_v0.2.0`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.4_containerd-v2.3.2_calico:v0.2.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=kubernetes/v1.36.4/containerd/v2.3.2/init`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.4_containerd-v2.3.2_calico:v0.1.2 | calico v3.32.2, CRDs from crd.projectcalico.org.v1 applied before tigera-operator |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.36.4_containerd-v2.3.2_calico:ctr_v0.2.0 | v2-ready rootfs (`kubernetes-v1.36.4_containerd-v2.3.2_init:ctr_v0.2.0`) |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.36.4_containerd-v2.3.2_calico:ctr_v0.1.2 | - |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.36.4_containerd-v2.3.2_calico:v0.1.0 | CI failed: missing ssh_config entry |

## usage

### Start and connect

Recommended:

```shell
$ dqd up kubernetes/v1.36.4/containerd/v2.3.2/calico/default
$ ssh dqd-kubernetes-v1.36.4_containerd-v2.3.2_calico
```

Fallback without dqd CLI or SSH config:

```shell
$ cd kubernetes/v1.36.4/containerd/v2.3.2/calico/default
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Deploy a pod

```shell
$ kubectl --kubeconfig=kubeconfig run --image=docker.io/library/nginx:latest nginx
pod/nginx created
$ kubectl --kubeconfig=kubeconfig get pods
NAME    READY   STATUS    RESTARTS   AGE
nginx   1/1     Running   0          25s
```

### built-in pods

```shell
$ kubectl --kubeconfig=kubeconfig get pods -A
NAMESPACE         NAME                                                         READY   STATUS    RESTARTS        AGE
calico-system     calico-apiserver-5f9456867b-bz7w8                            1/1     Running   0               2d11h
calico-system     calico-apiserver-5f9456867b-fp9dp                            1/1     Running   0               2d11h
calico-system     calico-kube-controllers-6b459975bb-h9tgf                     1/1     Running   0               2d11h
calico-system     calico-node-g879t                                            1/1     Running   0               2d11h
calico-system     calico-typha-7479894747-2js6d                                1/1     Running   1 (2m52s ago)   2d11h
calico-system     goldmane-686c69bb96-tjd6d                                    1/1     Running   0               2d11h
calico-system     whisker-8c5b4f589-fs4cx                                      2/2     Running   0               100s
default           nginx                                                        1/1     Running   0               42s
kube-system       coredns-589f44dc88-5pzgj                                     1/1     Running   0               2d12h
kube-system       coredns-589f44dc88-hbnr4                                     1/1     Running   0               2d12h
kube-system       etcd-kubernetes-1-36-4-containerd-2-3-2                      1/1     Running   2 (2m52s ago)   2d12h
kube-system       kube-apiserver-kubernetes-1-36-4-containerd-2-3-2            1/1     Running   2 (2m52s ago)   2d12h
kube-system       kube-controller-manager-kubernetes-1-36-4-containerd-2-3-2   1/1     Running   2 (2m52s ago)   2d12h
kube-system       kube-proxy-rp6nv                                             1/1     Running   2 (2m52s ago)   2d12h
kube-system       kube-scheduler-kubernetes-1-36-4-containerd-2-3-2            1/1     Running   2 (2m52s ago)   2d12h
tigera-operator   tigera-operator-d78bcd95d-rvzbs                              1/1     Running   1 (2m52s ago)   2d11h
```

### versions

```shell
root@kubernetes-1-36-4-containerd-2-3-2:~# helm version
<!-- VERIFY -->
root@kubernetes-1-36-4-containerd-2-3-2:~# kubectl version
<!-- VERIFY -->
root@kubernetes-1-36-4-containerd-2-3-2:~# containerd --version
<!-- VERIFY -->
root@kubernetes-1-36-4-containerd-2-3-2:~# runc --version
<!-- VERIFY -->
root@kubernetes-1-36-4-containerd-2-3-2:~# cat /etc/os-release
<!-- VERIFY -->
root@kubernetes-1-36-4-containerd-2-3-2:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=kubernetes/v1.36.4/containerd/v2.3.2/calico/default
```


## for developers

```dockerfile
# syntax=docker/dockerfile:1-labs
FROM ghcr.io/ctrsploit/kubernetes-v1.36.4_containerd-v2.3.2_calico:ctr_v0.2.0
...
RUN --security=insecure ["/bin/sh", "-c", "cat /dev/kmsg 2>/dev/null & exec /sbin/init --log-target=kmsg"]
```

* build logs (systemd + init.sh, written to `/dev/kmsg`) are surfaced to the build log via a backgrounded `cat /dev/kmsg`; use `dmesg -w` only when debugging interactively.
* use systemd service to execute commands
* ssh root/root 10.0.2.16 to debug
