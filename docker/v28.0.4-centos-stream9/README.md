# docker v28.0.4 CentOS Stream 9

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/docker-v28.0.4-centos-stream9:latest | points to `v0.3.0` |
| dqd | ghcr.io/ctrsploit/docker-v28.0.4-centos-stream9:v0.3.0 | Builder v2 + `dqd-agent` (standalone full-rootfs SELinux pre-labeling) |
| dqd | ghcr.io/ctrsploit/docker-v28.0.4-centos-stream9:v0.2.0 | migrate from docker_archive |
| dqd | ssst0n3/docker_archive:docker-v28.0.4-centos-stream9_v0.2.0 | - |
| ctr | ghcr.io/ctrsploit/docker-v28.0.4-centos-stream9:ctr_v0.3.0 | v2-ready rootfs (`centos-stream9:ctr_v0.3.0`) |
| ctr | ghcr.io/ctrsploit/docker-v28.0.4-centos-stream9:ctr_v0.2.0 | - |
| ctr | ssst0n3/docker_archive:ctr_docker-v28.0.4-centos-stream9_v0.2.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up docker/v28.0.4-centos-stream9
$ ssh dqd-docker-v28.0.4-centos-stream9
```

Fallback without dqd CLI or SSH config:

```shell
$ cd docker/v28.0.4-centos-stream9
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Run a container

```shell
[root@docker-28-0-4-centos-stream9 ~]# docker run -i hello-world
Unable to find image 'hello-world:latest' locally
latest: Pulling from library/hello-world
4f55086f7dd0: Pulling fs layer
4f55086f7dd0: Verifying Checksum
4f55086f7dd0: Download complete
4f55086f7dd0: Pull complete
Digest: sha256:0e760fdfbc48ba8041e7c6db999bb40bfca508b4be580ac75d32c4e29d202ce1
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
root@docker-28-0-4-centos-stream9:~# docker version
<!-- VERIFY -->
root@docker-28-0-4-centos-stream9:~# cat /etc/os-release
<!-- VERIFY -->
root@docker-28-0-4-centos-stream9:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=docker/v28.0.4-centos-stream9
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/docker-v28.0.4-centos-stream9:ctr_v0.3.0
```
