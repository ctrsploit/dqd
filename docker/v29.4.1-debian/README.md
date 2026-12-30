# docker v29.4.1 Debian

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/docker-v29.4.1-debian:latest | points to `v0.2.0` |
| dqd | ghcr.io/ctrsploit/docker-v29.4.1-debian:v0.2.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=debian/12.0`) |
| dqd | ghcr.io/ctrsploit/docker-v29.4.1-debian:v0.1.0 | dynamic linked runc |
| ctr | ghcr.io/ctrsploit/docker-v29.4.1-debian:ctr_v0.2.0 | v2-ready rootfs (`debian-12.0:ctr_v0.3.0`) |
| ctr | ghcr.io/ctrsploit/docker-v29.4.1-debian:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up docker/v29.4.1-debian
$ ssh dqd-docker-v29.4.1-debian
```

Fallback without dqd CLI or SSH config:

```shell
$ cd docker/v29.4.1-debian
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Run a container

```shell
root@docker-29-4-1-debian:~# docker run -ti hello-world
Unable to find image 'hello-world:latest' locally
latest: Pulling from library/hello-world
4f55086f7dd0: Pull complete
d5e71e642bf5: Download complete
Digest: sha256:96498ffd522e70807ab6384a5c0485a79b9c7c08ca79ba08623edcad1054e62d
Status: Downloaded newer image for hello-world:latest

Hello from Docker!
This message shows that your installation appears to be working correctly.

To generate this message, Docker took the following steps:
 1. The Docker client contacted the Docker daemon.
 2. The Docker daemon pulled the "hello-world" image from the Docker Hub.
    (amd64)
 3. The Docker daemon created a new container from that image which runs the
    executable that produces the output you are currently reading.
 4. The Docker daemon streamed that output to the Docker client, which sent it
    to your terminal.

To try something more ambitious, you can run an Ubuntu container with:
 $ docker run -it ubuntu bash

Share images, automate workflows, and more with a free Docker ID:
 https://hub.docker.com/

For more examples and ideas, visit:
 https://docs.docker.com/get-started/
```

### versions

```shell
root@docker-29-4-1-debian:~# docker version
<!-- VERIFY -->
root@docker-29-4-1-debian:~# containerd --version
<!-- VERIFY -->
root@docker-29-4-1-debian:~# runc --version
<!-- VERIFY -->
root@docker-29-4-1-debian:~# cat /etc/os-release
<!-- VERIFY -->
root@docker-29-4-1-debian:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=docker/v29.4.1-debian
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/docker-v29.4.1-debian:ctr_v0.2.0
```
