# docker 29.10.2

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/docker-v29.10.2:latest | points to `v0.1.0` |
| dqd | ghcr.io/ctrsploit/docker-v29.10.2:v0.1.0 | Docker 29.10.2 on Ubuntu 26.04 (resolute) |
| ctr | ghcr.io/ctrsploit/docker-v29.10.2:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up docker/v29.10.2
$ ssh dqd-docker-v29.10.2
```

Fallback without dqd CLI or SSH config:

```shell
$ cd docker/v29.10.2
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Run a container

```shell
root@docker-29-10-2:~# docker run -ti hello-world
<!-- VERIFY -->
```

### versions

```shell
root@docker-29-10-2:~# docker version
<!-- VERIFY -->
root@docker-29-10-2:~# containerd --version
<!-- VERIFY -->
root@docker-29-10-2:~# runc --version
<!-- VERIFY -->
root@docker-29-10-2:~# cat /etc/os-release
<!-- VERIFY -->
root@docker-29-10-2:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=docker/v29.10.2
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/docker-v29.10.2:ctr_v0.1.0
```
