# ubuntu 26.04

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/ubuntu-26.04:latest | points to `v0.2.0` |
| dqd | ghcr.io/ctrsploit/ubuntu-26.04:v0.2.0 | Builder v2 + `dqd-agent` (`linux-image-virtual` + `systemd-resolved`) |
| dqd | ghcr.io/ctrsploit/ubuntu-26.04:v0.1.0 | Ubuntu 26.04.1 LTS (resolute) base (v1) |
| ctr | ghcr.io/ctrsploit/ubuntu-26.04:ctr_v0.2.0 | v2-ready rootfs (kernel + systemd + systemd-resolved + ssh) |
| ctr | ghcr.io/ctrsploit/ubuntu-26.04:ctr_v0.1.0 | v1 rootfs |

## usage

### Start and connect

Recommended:

```shell
$ dqd up ubuntu/26.04
$ ssh dqd-ubuntu-26.04
```

Fallback without dqd CLI or SSH config:

```shell
$ cd ubuntu/26.04
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### versions

```shell
root@ubuntu26-04:~# uname -a
<!-- VERIFY -->
root@ubuntu26-04:~# cat /etc/os-release
<!-- VERIFY -->
```

## build

```shell
make all ENV=ubuntu/26.04
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/ubuntu-26.04:ctr_v0.2.0
```
