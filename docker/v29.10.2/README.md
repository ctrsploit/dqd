# docker 29.10.2

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/docker-v29.10.2:latest | points to `v0.2.0` |
| dqd | ghcr.io/ctrsploit/docker-v29.10.2:v0.2.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=ubuntu/26.04`) |
| dqd | ghcr.io/ctrsploit/docker-v29.10.2:v0.1.0 | Docker 29.10.2 on Ubuntu 26.04 (resolute) |
| ctr | ghcr.io/ctrsploit/docker-v29.10.2:ctr_v0.2.0 | v2-ready rootfs (`ubuntu-26.04:ctr_v0.2.0`) |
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
root@docker-29-10-2:~# docker run --rm hello-world
Unable to find image 'hello-world:latest' locally
latest: Pulling from library/hello-world
4f55086f7dd0: Pulling fs layer
4f55086f7dd0: Download complete
4f55086f7dd0: Pull complete
d5e71e642bf5: Download complete
Digest: sha256:8c1bdbe92e92a6c632bd8ece95b3547a40c7607df1e44fd91f649a030a4abdd1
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
FROM ghcr.io/ctrsploit/docker-v29.10.2:ctr_v0.2.0
```
