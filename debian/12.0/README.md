# debian 12.0

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/debian-12.0:latest | points to `v0.3.0` |
| dqd | ghcr.io/ctrsploit/debian-12.0:v0.3.0 | Builder v2 + `dqd-agent` (kernel via `kernel/debian-12/6.1.0-50`) |
| dqd | ghcr.io/ctrsploit/debian-12.0:v0.2.0 | migrate from docker_archive (v1) |
| dqd | ssst0n3/docker_archive:debian-12.0_v0.2.0 | install the built-in ssh key |
| dqd | ssst0n3/docker_archive:debian-12.0_v0.1.0 | - |
| ctr | ghcr.io/ctrsploit/debian-12.0:ctr_v0.3.0 | v2-ready rootfs (systemd + systemd-resolved + ssh) |
| ctr | ghcr.io/ctrsploit/debian-12.0:ctr_v0.2.0 | v1 rootfs |
| ctr | ssst0n3/docker_archive:ctr_debian-12.0_v0.2.0 | install the built-in ssh key |
| ctr | ssst0n3/docker_archive:ctr_debian-12.0_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up debian/12.0
$ ssh dqd-debian-12.0
```

Fallback without dqd CLI or SSH config:

```shell
$ cd debian/12.0
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### versions

```shell
root@debian12-0:~# uname -a
<!-- VERIFY -->
root@debian12-0:~# cat /etc/os-release
<!-- VERIFY -->
```

## build

```shell
make all ENV=debian/12.0
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/debian-12.0:ctr_v0.3.0
```
