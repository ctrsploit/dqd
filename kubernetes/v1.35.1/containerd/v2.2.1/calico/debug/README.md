# Kubernetes v1.35.1 with Containerd v2.2.1 (Calico, Debug)

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico_debug:latest | points to `v0.3.1` |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico_debug:v0.3.1 | Builder v2 rebuild (`dqd-builder:ctr_v2.1.2`, fixed seeded ext4 + `/var/lib/buildkit`, reusing `ctr_v0.3.0`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico_debug:v0.3.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=kubernetes/v1.35.1/containerd/v2.2.1/calico/default`) |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico_debug:v0.2.0 | debug kubelet,containerd |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico_debug:v0.1.0 | debug kubelet |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico_debug:ctr_v0.3.0 | v2-ready rootfs (`kubernetes-v1.35.1_containerd-v2.2.1_calico:ctr_v0.2.0`) |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico_debug:ctr_v0.2.0 | - |
| ctr | ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico_debug:ctr_v0.1.0 | - |

## Usage

### Start and connect

Recommended:

```shell
$ dqd up kubernetes/v1.35.1/containerd/v2.2.1/calico/debug
$ ssh dqd-kubernetes-v1.35.1_containerd-v2.2.1_calico_debug
```

Fallback without dqd CLI or SSH config:

```shell
$ cd kubernetes/v1.35.1/containerd/v2.2.1/calico/debug
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Debug Kubelet with Delve

```shell
root@kubernetes-1-35-1-containerd-2-2-1:~# systemctl stop kubelet
root@kubernetes-1-35-1-containerd-2-2-1:~# ln -sf /usr/local/bin/debug.sh /usr/bin/kubelet
root@kubernetes-1-35-1-containerd-2-2-1:~# systemctl start kubelet
root@kubernetes-1-35-1-containerd-2-2-1:~# journalctl -u kubelet -f
API server listening at: [::]:2345
...
```

### Debug Containerd with Delve

```shell
root@kubernetes-1-35-1-containerd-2-2-1:~# systemctl stop containerd
root@kubernetes-1-35-1-containerd-2-2-1:~# ln -sf /usr/local/bin/debug.sh /usr/local/bin/containerd
root@kubernetes-1-35-1-containerd-2-2-1:~# /usr/local/bin/containerd --config /etc/containerd/config.toml
API server listening at: [::]:2346
...
```

> Using `systemctl start containerd` is also ok, but will raise a systemctl's timeout error. It's as an expected behavior, because `containerd.service` uses `Type=notify`, and launching containerd via Delve can cause systemd startup timeout.

### GoLand remote attach

kubelet

```text
Run/Debug Configurations -> Go Remote
Host: 127.0.0.1
Port: 13516
```

containerd

```text
Run/Debug Configurations -> Go Remote
Host: 127.0.0.1
Port: 13517
```

### Restore Kubelet

```shell
root@kubernetes-1-35-1-containerd-2-2-1:~# systemctl stop kubelet
root@kubernetes-1-35-1-containerd-2-2-1:~# cp /usr/local/bin/kubelet.real /usr/bin/kubelet
root@kubernetes-1-35-1-containerd-2-2-1:~# chmod +x /usr/bin/kubelet
root@kubernetes-1-35-1-containerd-2-2-1:~# systemctl start kubelet
```

### Restore Containerd

```shell
root@kubernetes-1-35-1-containerd-2-2-1:~# systemctl stop containerd
root@kubernetes-1-35-1-containerd-2-2-1:~# cp /usr/local/bin/containerd.real /usr/local/bin/containerd
root@kubernetes-1-35-1-containerd-2-2-1:~# chmod +x /usr/local/bin/containerd
root@kubernetes-1-35-1-containerd-2-2-1:~# systemctl start containerd
```

### Built-in Pods

```shell
$ kubectl --kubeconfig=kubeconfig get pods -A
NAMESPACE         NAME                                                         READY   STATUS    RESTARTS       AGE
calico-system     calico-apiserver-cd88f9f5f-dnlxv                             1/1     Running   0              18h
calico-system     calico-apiserver-cd88f9f5f-p5dt9                             1/1     Running   0              18h
calico-system     calico-kube-controllers-57f889fd64-gbf6h                     1/1     Running   0              18h
calico-system     calico-node-gfhsl                                            1/1     Running   0              18h
calico-system     calico-typha-7f959dd765-7pzj5                                1/1     Running   1 (2m4s ago)   18h
calico-system     goldmane-58f96f7c58-fwfjc                                    1/1     Running   0              18h
calico-system     whisker-747d65498f-cx6wb                                     2/2     Running   0              21s
kube-system       coredns-7d764666f9-4pdss                                     1/1     Running   0              19h
kube-system       coredns-7d764666f9-msknr                                     1/1     Running   0              19h
kube-system       etcd-kubernetes-1-35-1-containerd-2-2-1                      1/1     Running   2 (2m4s ago)   19h
kube-system       kube-apiserver-kubernetes-1-35-1-containerd-2-2-1            1/1     Running   2 (2m4s ago)   19h
kube-system       kube-controller-manager-kubernetes-1-35-1-containerd-2-2-1   1/1     Running   2 (2m4s ago)   19h
kube-system       kube-proxy-9r6g8                                             1/1     Running   2 (2m4s ago)   19h
kube-system       kube-scheduler-kubernetes-1-35-1-containerd-2-2-1            1/1     Running   2 (2m4s ago)   19h
tigera-operator   tigera-operator-6cf4cccc57-x4p56                             1/1     Running   1 (2m4s ago)   18h
```

### Deploy a Pod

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
root@kubernetes-1-35-1-containerd-2-2-1:~# nerdctl --version
<!-- VERIFY -->
root@kubernetes-1-35-1-containerd-2-2-1:~# buildkitd --version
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

## Build

```shell
make all ENV=kubernetes/v1.35.1/containerd/v2.2.1/calico/debug
```

### For Developers

```dockerfile
# syntax=docker/dockerfile:1-labs
FROM ghcr.io/ctrsploit/kubernetes-v1.35.1_containerd-v2.2.1_calico_debug:ctr_v0.3.0
...
RUN --security=insecure ["/bin/sh", "-c", "cat /dev/kmsg 2>/dev/null & exec /sbin/init --log-target=kmsg"]
```

* build logs (systemd + init.sh, written to `/dev/kmsg`) are surfaced to the build log via a backgrounded `cat /dev/kmsg`; use `dmesg -w` only when debugging interactively.
* use systemd service to execute commands
* ssh root/root 10.0.2.16 to debug
