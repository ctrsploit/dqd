# debian 11.0

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/debian-11.0:latest | points to `v0.2.1` |
| dqd | ghcr.io/ctrsploit/debian-11.0:v0.2.1 | Builder v2 + `dqd-agent` (`archive.debian.org`, `linux-image-amd64` + `systemd`) |
| dqd | ghcr.io/ctrsploit/debian-11.0:v0.1.0 | migrate from docker_archive (v1) |
| dqd | ssst0n3/docker_archive:debian-11.0_v0.1.0 | - |
| ctr | ghcr.io/ctrsploit/debian-11.0:ctr_v0.2.1 | v2-ready rootfs (kernel + systemd + ssh) |
| ctr | ghcr.io/ctrsploit/debian-11.0:ctr_v0.1.0 | v1 rootfs |
| ctr | ssst0n3/docker_archive:ctr_debian-11.0_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up debian/11.0
$ ssh dqd-debian-11.0
```

Fallback without dqd CLI or SSH config:

```shell
$ cd debian/11.0
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### versions

```shell
root@debian11-0:~# uname -a
<!-- VERIFY -->
root@debian11-0:~# cat /etc/os-release
<!-- VERIFY -->
```

## build

```shell
make all ENV=debian/11.0
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/debian-11.0:ctr_v0.2.1
```
