# kubernetes v1.37.2 with containerd v2.4.4, calico

| type | image | note |
| ---- | ----- | ---- |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.4_calico:latest | point to v0.1.1 |
| dqd | ghcr.io/ctrsploit/kubernetes-v1.37.2_containerd-v2.4.4_calico:v0.1.1 | Builder v2 rebuild (`dqd-builder:ctr_v2.1.2`, fixed seeded ext4 + `/var/lib/buildkit`, reusing `ctr_v0.1.0`) |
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
pod/nginx created
$ kubectl --kubeconfig=kubeconfig get pods
NAME    READY   STATUS    RESTARTS   AGE
nginx   1/1     Running   0          13s
```

### Inspect built-in pods

```shell
$ kubectl --kubeconfig=kubeconfig get pods -A
NAMESPACE         NAME                                                         READY   STATUS    RESTARTS       AGE
calico-system     calico-apiserver-758cbf6dc9-jzfrk                            1/1     Running   0              23m
calico-system     calico-apiserver-758cbf6dc9-n68pt                            1/1     Running   0              23m
calico-system     calico-kube-controllers-7fcc8974cf-jzqtl                     1/1     Running   0              23m
calico-system     calico-node-knqbx                                            1/1     Running   0              23m
calico-system     calico-typha-97c8c557c-8hwkl                                 1/1     Running   1 (116s ago)   23m
calico-system     goldmane-6cd7bbbb4b-9nkgh                                    1/1     Running   0              23m
calico-system     whisker-5c89969d5f-6knh5                                     2/2     Running   0              30s
kube-system       coredns-559f6c778d-8shls                                     1/1     Running   0              73m
kube-system       coredns-559f6c778d-9jngw                                     1/1     Running   0              73m
kube-system       etcd-kubernetes-1-37-2-containerd-2-4-4                      1/1     Running   2 (116s ago)   73m
kube-system       kube-apiserver-kubernetes-1-37-2-containerd-2-4-4            1/1     Running   2 (116s ago)   73m
kube-system       kube-controller-manager-kubernetes-1-37-2-containerd-2-4-4   1/1     Running   2 (116s ago)   73m
kube-system       kube-proxy-xr7hh                                             1/1     Running   2 (116s ago)   73m
kube-system       kube-scheduler-kubernetes-1-37-2-containerd-2-4-4            1/1     Running   2 (116s ago)   73m
tigera-operator   tigera-operator-74c8fbcbcc-ddslz                             1/1     Running   1 (116s ago)   23m
```

### versions

```shell
root@kubernetes-1-37-2-containerd-2-4-4:~# helm version
version.BuildInfo{Version:"v3.18.4", GitCommit:"d80839cf37d860c8aa9a0503fe463278f26cd5e2", GitTreeState:"clean", GoVersion:"go1.24.4"}
root@kubernetes-1-37-2-containerd-2-4-4:~# kubectl version
Client Version: v1.37.2
Kustomize Version: v5.8.1
Server Version: v1.37.2
root@kubernetes-1-37-2-containerd-2-4-4:~# containerd --version
containerd github.com/containerd/containerd/v2 v2.4.4 575b6ec1f834632945ce544c157809932e75af95
root@kubernetes-1-37-2-containerd-2-4-4:~# runc --version
runc version 1.6.1
commit: v1.6.1-0-g37b7bd4e
spec: 1.3.0
go: go1.26.12
libseccomp: 2.6.2
libpathrs: 0.2.7
root@kubernetes-1-37-2-containerd-2-4-4:~# cat /etc/os-release
PRETTY_NAME="Ubuntu 24.04.5 LTS"
NAME="Ubuntu"
VERSION_ID="24.04"
VERSION="24.04.5 LTS (Noble Numbat)"
VERSION_CODENAME=noble
ID=ubuntu
ID_LIKE=debian
HOME_URL="https://www.ubuntu.com/"
SUPPORT_URL="https://help.ubuntu.com/"
BUG_REPORT_URL="https://bugs.launchpad.net/ubuntu/"
PRIVACY_POLICY_URL="https://www.ubuntu.com/legal/terms-and-policies/privacy-policy"
UBUNTU_CODENAME=noble
LOGO=ubuntu-logo
root@kubernetes-1-37-2-containerd-2-4-4:~# uname -a
Linux kubernetes-1-37-2-containerd-2-4-4 6.8.0-163-generic #163-Ubuntu SMP PREEMPT_DYNAMIC Mon Dec  7 15:11:42 UTC 2026 x86_64 x86_64 x86_64 GNU/Linux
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
