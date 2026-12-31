# nerdctl v2.1.2

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/nerdctl-v2.1.2:latest | points to `v0.2.0` |
| dqd | ghcr.io/ctrsploit/nerdctl-v2.1.2:v0.2.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=containerd/v2.1.1`) |
| dqd | ghcr.io/ctrsploit/nerdctl-v2.1.2:v0.1.0 | migrate from docker_archive |
| dqd | ssst0n3/docker_archive:nerdctl-v2.1.2_v0.1.0 | - |
| ctr | ghcr.io/ctrsploit/nerdctl-v2.1.2:ctr_v0.2.0 | v2-ready rootfs (`containerd-v2.1.1:ctr_v0.3.0`) |
| ctr | ghcr.io/ctrsploit/nerdctl-v2.1.2:ctr_v0.1.0 | based on dqd `containerd-v2.1.1:ctr_v0.2.0` |
| ctr | ssst0n3/docker_archive:ctr_nerdctl-v2.1.2_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up nerdctl/v2.1.2
$ ssh dqd-nerdctl-v2.1.2
```

Fallback without dqd CLI or SSH config:

```shell
$ cd nerdctl/v2.1.2
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Run a container with nerdctl

```shell
root@nerdctl-2-1-2:~# nerdctl run hello-world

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

root@nerdctl-2-1-2:~# echo 'FROM hello-world' > Dockerfile
root@nerdctl-2-1-2:~# nerdctl build -t foo .
root@nerdctl-2-1-2:~# nerdctl images
REPOSITORY     TAG       IMAGE ID        CREATED           PLATFORM       SIZE       BLOB SIZE
foo            latest    5ab06286eb59    5 seconds ago     linux/amd64    16.38kB    3.491kB
hello-world    latest    96498ffd522e    38 seconds ago    linux/amd64    16.38kB    4.015kB
```

### versions

```shell
root@nerdctl-2-1-2:~# nerdctl --version
<!-- VERIFY -->
root@nerdctl-2-1-2:~# buildkitd --version
<!-- VERIFY -->
root@nerdctl-2-1-2:~# containerd --version
<!-- VERIFY -->
root@nerdctl-2-1-2:~# runc --version
<!-- VERIFY -->
root@nerdctl-2-1-2:~# cat /etc/os-release
<!-- VERIFY -->
root@nerdctl-2-1-2:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=nerdctl/v2.1.2
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/nerdctl-v2.1.2:ctr_v0.2.0
```
