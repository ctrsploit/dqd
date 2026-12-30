# containerd v2.2.3

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/containerd-v2.2.3:latest | points to `v0.2.0` |
| dqd | ghcr.io/ctrsploit/containerd-v2.2.3:v0.2.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=runc/v1.3.5`) |
| dqd | ghcr.io/ctrsploit/containerd-v2.2.3:v0.1.0 | - |
| ctr | ghcr.io/ctrsploit/containerd-v2.2.3:ctr_v0.2.0 | v2-ready rootfs (`runc-v1.3.5:ctr_v0.2.0`) |
| ctr | ghcr.io/ctrsploit/containerd-v2.2.3:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up containerd/v2.2.3
$ ssh dqd-containerd-v2.2.3
```

Fallback without dqd CLI or SSH config:

```shell
$ cd containerd/v2.2.3
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### run a container

```shell
root@containerd-2-2-3:~# ctr i pull docker.io/library/hello-world:latest
root@containerd-2-2-3:~# ctr run docker.io/library/hello-world:latest hello

Hello from Docker!
This message shows that your installation appears to be working correctly.
...
```

### versions

```shell
root@containerd-2-2-3:~# containerd --version
<!-- VERIFY -->
root@containerd-2-2-3:~# runc --version
<!-- VERIFY -->
root@containerd-2-2-3:~# cat /etc/os-release
<!-- VERIFY -->
root@containerd-2-2-3:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=containerd/v2.2.3
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/containerd-v2.2.3:ctr_v0.2.0
```
