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
Client: Docker Engine - Community
 Version:           29.10.2
 API version:       1.57
 Go version:        go1.27.5
 Git commit:        57d3ebd
 Built:             Thu Dec 10 20:26:27 2026
 OS/Arch:           linux/amd64
 Context:           default

Server: Docker Engine - Community
 Engine:
  Version:          29.10.2
  API version:      1.57 (minimum version 1.40)
  Go version:       go1.27.5
  Git commit:       d47b472
  Built:            Thu Dec 10 20:26:27 2026
  OS/Arch:          linux/amd64
  Experimental:     false
 containerd:
  Version:          v2.4.3
  GitCommit:        4c315d1b6e22360ebab31214e9e4302f503988df
 runc:
  Version:          1.5.3
  GitCommit:        v1.5.3-0-g46365c62
 docker-init:
  Version:          0.19.0
  GitCommit:        de40ad0
root@docker-29-10-2:~# containerd --version
containerd containerd v2.4.3 4c315d1b6e22360ebab31214e9e4302f503988df
root@docker-29-10-2:~# runc --version
runc version 1.5.3
commit: v1.5.3-0-g46365c62
spec: 1.3.0
go: go1.27.5
libseccomp: 2.6.0
root@docker-29-10-2:~# cat /etc/os-release
PRETTY_NAME="Ubuntu 26.04.1 LTS"
NAME="Ubuntu"
VERSION_ID="26.04"
VERSION="26.04.1 LTS (Resolute Raccoon)"
VERSION_CODENAME=resolute
ID=ubuntu
ID_LIKE=debian
HOME_URL="https://www.ubuntu.com/"
SUPPORT_URL="https://help.ubuntu.com/"
BUG_REPORT_URL="https://bugs.launchpad.net/ubuntu/"
PRIVACY_POLICY_URL="https://www.ubuntu.com/legal/terms-and-policies/privacy-policy"
UBUNTU_CODENAME=resolute
LOGO=ubuntu-logo
root@docker-29-10-2:~# uname -a
Linux docker-29-10-2 7.0.0-48-generic #48-Ubuntu SMP PREEMPT_DYNAMIC Wed Dec  2 13:12:37 UTC 2026 x86_64 GNU/Linux
```

## build

```shell
make all ENV=docker/v29.10.2
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/docker-v29.10.2:ctr_v0.1.0
```
