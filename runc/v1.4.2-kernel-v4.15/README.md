# runc v1.4.2 (kernel v4.15)

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/runc-v1.4.2-kernel-v4.15:latest | points to `v0.2.0` |
| dqd | ghcr.io/ctrsploit/runc-v1.4.2-kernel-v4.15:v0.2.0 | Builder v2 + `dqd-agent` (4.15 kernel sample) |
| dqd | ghcr.io/ctrsploit/runc-v1.4.2-kernel-v4.15:v0.1.0 | v1 |
| ctr | ghcr.io/ctrsploit/runc-v1.4.2-kernel-v4.15:ctr_v0.2.0 | v2-ready rootfs (4.15 kernel + systemd + runc) |
| ctr | ghcr.io/ctrsploit/runc-v1.4.2-kernel-v4.15:ctr_v0.1.0 | v1 rootfs |

## usage

### Start and connect

Recommended:

```shell
$ dqd up runc/v1.4.2-kernel-v4.15
$ ssh dqd-runc-v1.4.2-kernel-v4.15
```

Fallback without dqd CLI or SSH config:

```shell
$ cd runc/v1.4.2-kernel-v4.15
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Run a container with runc

```shell
root@runc-1-4-2-kernel-4-15:~# mkdir -p rootfs/bin/
root@runc-1-4-2-kernel-4-15:~# cp /bin/busybox rootfs/bin/
root@runc-1-4-2-kernel-4-15:~# ln -s /bin/busybox rootfs/bin/sh
root@runc-1-4-2-kernel-4-15:~# runc spec
root@runc-1-4-2-kernel-4-15:~# runc run container-1


BusyBox v1.27.2 (Ubuntu 1:1.27.2-2ubuntu3.4) built-in shell (ash)
Enter 'help' for a list of built-in commands.

/ # 
```

### versions

```shell
root@runc-1-4-2-kernel-4-15:~# runc --version
<!-- VERIFY -->
root@runc-1-4-2-kernel-4-15:~# cat /etc/os-release
<!-- VERIFY -->
root@runc-1-4-2-kernel-4-15:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=runc/v1.4.2-kernel-v4.15
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/runc-v1.4.2-kernel-v4.15:ctr_v0.2.0
```
