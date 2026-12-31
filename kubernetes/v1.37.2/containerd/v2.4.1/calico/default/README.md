# kubernetes v1.37.2 with containerd v2.4.1, calico

| type | image | note |
| ---- | ----- | ---- |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.1_calico:latest | points to `v0.2.1` |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.1_calico:v0.2.1 | Builder v2 rebuild (`dqd-builder:ctr_v2.1.2`, fixed seeded ext4 + `/var/lib/buildkit`, reusing `ctr_v0.2.0`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.1_calico:v0.2.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=kubernetes/v1.37.2/containerd/v2.4.1/init`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.1_calico:v0.1.0 | calico v3.32.2, CRDs from crd.projectcalico.org.v1 applied before tigera-operator |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.1_calico:ctr_v0.2.0 | v2-ready rootfs (`kubernetes-v1.37.2_containerd-v2.4.1_init:ctr_v0.2.0`) |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.1_calico:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up kubernetes/v1.37.2/containerd/v2.4.1/calico/default
$ ssh dqd-kubernetes-v1.37.2_containerd-v2.4.1_calico
```

Fallback without dqd CLI or SSH config:

```shell
$ cd kubernetes/v1.37.2/containerd/v2.4.1/calico/default
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Deploy a pod

```shell
$ kubectl --kubeconfig=kubeconfig run --image=docker.io/library/nginx:latest nginx
pod/nginx created
$ kubectl --kubeconfig=kubeconfig get pods
NAME    READY   STATUS    RESTARTS   AGE
nginx   1/1     Running   0          21s
```

### built-in pods

```shell
$ kubectl --kubeconfig=kubeconfig get pods -A
NAMESPACE         NAME                                                         READY   STATUS    RESTARTS        AGE
calico-system     calico-apiserver-75bfd46d59-fc8p5                            1/1     Running   0               145m
calico-system     calico-apiserver-75bfd46d59-zspgl                            1/1     Running   0               145m
calico-system     calico-kube-controllers-756bffd544-ndzt2                     1/1     Running   0               145m
calico-system     calico-node-2j9rc                                            1/1     Running   0               145m
calico-system     calico-typha-6d548c8958-bf29k                                1/1     Running   1 (2m47s ago)   145m
calico-system     goldmane-6cd7bbbb4b-pmwjp                                    1/1     Running   0               145m
calico-system     whisker-5dcf687c5-svjq9                                      2/2     Running   0               110s
kube-system       coredns-559f6c778d-jr64w                                     1/1     Running   0               20h
kube-system       coredns-559f6c778d-xcvk5                                     1/1     Running   0               20h
kube-system       etcd-kubernetes-1-37-2-containerd-2-4-1                      1/1     Running   2 (2m47s ago)   20h
kube-system       kube-apiserver-kubernetes-1-37-2-containerd-2-4-1            1/1     Running   2 (2m48s ago)   20h
kube-system       kube-controller-manager-kubernetes-1-37-2-containerd-2-4-1   1/1     Running   2 (2m47s ago)   20h
kube-system       kube-proxy-vkhmg                                             1/1     Running   2 (2m47s ago)   20h
kube-system       kube-scheduler-kubernetes-1-37-2-containerd-2-4-1            1/1     Running   2 (2m48s ago)   20h
tigera-operator   tigera-operator-74c8fbcbcc-9kzbc                             1/1     Running   1 (2m47s ago)   145m
```

### versions

```shell
root@kubernetes-1-37-2-containerd-2-4-1:~# helm version
<!-- VERIFY -->
root@kubernetes-1-37-2-containerd-2-4-1:~# kubectl version
<!-- VERIFY -->
root@kubernetes-1-37-2-containerd-2-4-1:~# containerd --version
<!-- VERIFY -->
root@kubernetes-1-37-2-containerd-2-4-1:~# runc --version
<!-- VERIFY -->
root@kubernetes-1-37-2-containerd-2-4-1:~# cat /etc/os-release
<!-- VERIFY -->
root@kubernetes-1-37-2-containerd-2-4-1:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=kubernetes/v1.37.2/containerd/v2.4.1/calico/default
```


## for developers

```dockerfile
# syntax=docker/dockerfile:1-labs
FROM ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.1_calico:ctr_v0.2.0
...
RUN --security=insecure ["/bin/sh", "-c", "cat /dev/kmsg 2>/dev/null & exec /sbin/init --log-target=kmsg"]
```

* build logs (systemd + init.sh, written to `/dev/kmsg`) are surfaced to the build log via a backgrounded `cat /dev/kmsg`; use `dmesg -w` only when debugging interactively.
* use systemd service to execute commands
* ssh root/root 10.0.2.16 to debug
