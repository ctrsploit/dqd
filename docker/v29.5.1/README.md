# docker v29.5.1

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/docker-v29.5.1:latest | points to `v0.2.0` |
| dqd | ghcr.io/ctrsploit/docker-v29.5.1:v0.2.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=ubuntu/24.04`) |
| dqd | ghcr.io/ctrsploit/docker-v29.5.1:v0.1.0 | fixed CVE-2026-41567 (patched in 29.5.1) |
| ctr | ghcr.io/ctrsploit/docker-v29.5.1:ctr_v0.2.0 | v2-ready rootfs (`ubuntu-24.04:ctr_v0.5.1`) |
| ctr | ghcr.io/ctrsploit/docker-v29.5.1:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up docker/v29.5.1
$ ssh dqd-docker-v29.5.1
```

Fallback without dqd CLI or SSH config:

```shell
$ cd docker/v29.5.1
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

```shell
root@docker-29-5-1:~# docker run -ti hello-world
Unable to find image 'hello-world:latest' locally
latest: Pulling from library/hello-world
4f55086f7dd0: Pulling fs layer
4f55086f7dd0: Download complete
4f55086f7dd0: Pull complete
d5e71e642bf5: Download complete
Digest: sha256:5dd0d3e6e255913fc30f90b9f2b1d359cc2cbdb48090cc4b65f1676e203243cc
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
root@docker-29-5-1:~# docker version
<!-- VERIFY -->
root@docker-29-5-1:~# containerd --version
<!-- VERIFY -->
root@docker-29-5-1:~# runc --version
<!-- VERIFY -->
root@docker-29-5-1:~# cat /etc/os-release
<!-- VERIFY -->
root@docker-29-5-1:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=docker/v29.5.1
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/docker-v29.5.1:ctr_v0.2.0
```
