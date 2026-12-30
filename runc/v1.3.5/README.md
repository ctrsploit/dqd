# runc v1.3.5

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/runc-v1.3.5:latest | points to `v0.2.0` |
| dqd | ghcr.io/ctrsploit/runc-v1.3.5:v0.2.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=ubuntu/24.04`) |
| dqd | ghcr.io/ctrsploit/runc-v1.3.5:v0.1.0 | - |
| ctr | ghcr.io/ctrsploit/runc-v1.3.5:ctr_v0.2.0 | v2-ready rootfs (`ubuntu-24.04:ctr_v0.5.1`) |
| ctr | ghcr.io/ctrsploit/runc-v1.3.5:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up runc/v1.3.5
$ ssh dqd-runc-v1.3.5
```

Fallback without dqd CLI or SSH config:

```shell
$ cd runc/v1.3.5
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### run a container

```shell
root@runc-1-3-5:~# mkdir -p rootfs/bin/
root@runc-1-3-5:~# cp /bin/busybox rootfs/bin/
root@runc-1-3-5:~# ln -s /bin/busybox rootfs/bin/sh
root@runc-1-3-5:~# runc spec
root@runc-1-3-5:~# runc run container-1


BusyBox v1.36.1 (Ubuntu 1:1.36.1-6ubuntu3.1) built-in shell (ash)
Enter 'help' for a list of built-in commands.

~ # 
```

### versions

```shell
root@runc-1-3-5:~# runc --version
<!-- VERIFY -->
root@runc-1-3-5:~# cat /etc/os-release
<!-- VERIFY -->
root@runc-1-3-5:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=runc/v1.3.5
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/runc-v1.3.5:ctr_v0.2.0
```
