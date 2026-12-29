# centos stream9

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/centos-stream9:latest | points to `v0.3.0` |
| dqd | ghcr.io/ctrsploit/centos-stream9:v0.3.0 | Builder v2 + `dqd-agent` (`kernel-core` + `systemd` + `NetworkManager`) |
| dqd | ghcr.io/ctrsploit/centos-stream9:v0.2.0 | migrate from docker_archive (v1) |
| dqd | ssst0n3/docker_archive:centos-stream9_v0.2.0 | install the built-in ssh keys |
| dqd | ssst0n3/docker_archive:centos-stream9_v0.1.0 | - |
| ctr | ghcr.io/ctrsploit/centos-stream9:ctr_v0.3.0 | v2-ready rootfs (kernel + systemd + NetworkManager + ssh) |
| ctr | ghcr.io/ctrsploit/centos-stream9:ctr_v0.2.0 | v1 rootfs |
| ctr | ssst0n3/docker_archive:ctr_centos-stream9_v0.2.0 | install the built-in ssh keys |
| ctr | ssst0n3/docker_archive:ctr_centos-stream9_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up centos/stream9
$ ssh dqd-centos-stream9
```

Fallback without dqd CLI or SSH config:

```shell
$ cd centos/stream9
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### versions

```shell
root@centos-stream9:~# uname -a
<!-- VERIFY -->
root@centos-stream9:~# cat /etc/os-release
<!-- VERIFY -->
```

## build

```shell
make all ENV=centos/stream9
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/centos-stream9:ctr_v0.3.0
```
