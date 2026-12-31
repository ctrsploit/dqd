# kubernetes v1.35.0 with containerd v2.2.0, calico

| type | image | note |
| ---- | ----- | ---- |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.0_containerd-v2.2.0_calico:latest | points to `v0.2.1` |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.0_containerd-v2.2.0_calico:v0.2.1 | Builder v2 rebuild (`dqd-builder:ctr_v2.1.2`, fixed seeded ext4 + `/var/lib/buildkit`, reusing `ctr_v0.2.0`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.0_containerd-v2.2.0_calico:v0.2.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=kubernetes/v1.35.0/containerd/v2.2.0/init`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.0_containerd-v2.2.0_calico:v0.1.0 | - |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.35.0_containerd-v2.2.0_calico:ctr_v0.2.0 | v2-ready rootfs (`kubernetes-v1.35.0_containerd-v2.2.0_init:ctr_v0.2.0`) |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.35.0_containerd-v2.2.0_calico:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up kubernetes/v1.35.0/containerd/v2.2.0/calico/default
$ ssh dqd-kubernetes-v1.35.0_containerd-v2.2.0_calico
```

Fallback without dqd CLI or SSH config:

```shell
$ cd kubernetes/v1.35.0/containerd/v2.2.0/calico/default
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### built-in pods

```shell
$ kubectl --kubeconfig=kubeconfig get pods -A
NAMESPACE         NAME                                                         READY   STATUS    RESTARTS      AGE
calico-system     calico-apiserver-77786b4bcc-2rbdf                            1/1     Running   1 (85s ago)   36m
calico-system     calico-apiserver-77786b4bcc-p4mw7                            1/1     Running   1 (85s ago)   36m
calico-system     calico-kube-controllers-796548b77c-5gwnz                     1/1     Running   1 (85s ago)   36m
calico-system     calico-node-pbxld                                            1/1     Running   1 (85s ago)   36m
calico-system     calico-typha-569f48d879-dq8gw                                1/1     Running   1 (85s ago)   36m
calico-system     goldmane-58f96f7c58-qkgb5                                    1/1     Running   1 (85s ago)   36m
calico-system     whisker-6c7cd99f5d-c7hs5                                     2/2     Running   2 (85s ago)   36m
kube-system       coredns-7d764666f9-8wbtr                                     1/1     Running   1 (85s ago)   73m
kube-system       coredns-7d764666f9-mv56q                                     1/1     Running   1 (85s ago)   73m
kube-system       etcd-kubernetes-1-35-0-containerd-2-2-0                      1/1     Running   2 (85s ago)   73m
kube-system       kube-apiserver-kubernetes-1-35-0-containerd-2-2-0            1/1     Running   2 (85s ago)   73m
kube-system       kube-controller-manager-kubernetes-1-35-0-containerd-2-2-0   1/1     Running   2 (85s ago)   73m
kube-system       kube-proxy-868c7                                             1/1     Running   2 (85s ago)   73m
kube-system       kube-scheduler-kubernetes-1-35-0-containerd-2-2-0            1/1     Running   2 (85s ago)   73m
tigera-operator   tigera-operator-6cf4cccc57-9pkgq                             1/1     Running   1 (85s ago)   36m
```

### run a container

```shell
$ kubectl --kubeconfig=kubeconfig run --image=docker.io/library/nginx:latest nginx
pod/nginx created
$ kubectl --kubeconfig=kubeconfig get pods
NAME    READY   STATUS    RESTARTS   AGE
nginx   1/1     Running   0          47s
```

### versions

```shell
root@kubernetes-1-35-0-containerd-2-2-0:~# helm version
<!-- VERIFY -->
root@kubernetes-1-35-0-containerd-2-2-0:~# kubectl version
<!-- VERIFY -->
root@kubernetes-1-35-0-containerd-2-2-0:~# containerd --version
<!-- VERIFY -->
root@kubernetes-1-35-0-containerd-2-2-0:~# runc --version
<!-- VERIFY -->
root@kubernetes-1-35-0-containerd-2-2-0:~# cat /etc/os-release
<!-- VERIFY -->
root@kubernetes-1-35-0-containerd-2-2-0:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=kubernetes/v1.35.0/containerd/v2.2.0/calico/default
```


### for developers

```dockerfile
# syntax=docker/dockerfile:1-labs
FROM ghcr.io/ctrsploit/kubernetes-v1.35.0_containerd-v2.2.0_calico:ctr_v0.2.0
...
RUN --security=insecure ["/bin/sh", "-c", "cat /dev/kmsg 2>/dev/null & exec /sbin/init --log-target=kmsg"]
```

* build logs (systemd + init.sh, written to `/dev/kmsg`) are surfaced to the build log via a backgrounded `cat /dev/kmsg`; use `dmesg -w` only when debugging interactively.
* use systemd service to execute commands
* ssh root/root 10.0.2.16 to debug
