# ubuntu 20.04

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/ubuntu-20.04:latest | points to `v0.4.1` |
| dqd | ghcr.io/ctrsploit/ubuntu-20.04:v0.4.1 | Builder v2 rebuild (`dqd-builder:ctr_v2.1.2`, auto-selects built-in `squashfs`, reusing `ctr_v0.4.0`) |
| dqd | ghcr.io/ctrsploit/ubuntu-20.04:v0.4.0 | Builder v2 + `dqd-agent` (`linux-image-virtual` + `systemd`) |
| dqd | ghcr.io/ctrsploit/ubuntu-20.04:v0.3.0 | migrate from docker_archive (v1) |
| dqd | ssst0n3/docker_archive:ubuntu-20.04_v0.2.0 | install the built-in ssh key |
| dqd | ssst0n3/docker_archive:ubuntu-20.04_v0.1.0 | - |
| ctr | ghcr.io/ctrsploit/ubuntu-20.04:ctr_v0.4.0 | v2-ready rootfs (kernel + systemd + ssh) |
| ctr | ghcr.io/ctrsploit/ubuntu-20.04:ctr_v0.3.0 | v1 rootfs |
| ctr | ssst0n3/docker_archive:ctr_ubuntu-20.04_v0.2.0 | install the built-in ssh key |
| ctr | ssst0n3/docker_archive:ctr_ubuntu-20.04_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up ubuntu/20.04
$ ssh dqd-ubuntu-20.04
```

Fallback without dqd CLI or SSH config:

```shell
$ cd ubuntu/20.04
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### versions

```shell
root@ubuntu20-04:~# uname -a
<!-- VERIFY -->
root@ubuntu20-04:~# cat /etc/os-release
<!-- VERIFY -->
```

## build

```shell
make all ENV=ubuntu/20.04
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/ubuntu-20.04:ctr_v0.4.0
```
