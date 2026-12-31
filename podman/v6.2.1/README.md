# podman v6.2.1

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/podman-v6.2.1:latest | points to `v0.2.0` |
| dqd | ghcr.io/ctrsploit/podman-v6.2.1:v0.2.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=fedora/45`) |
| dqd | ghcr.io/ctrsploit/podman-v6.2.1:v0.1.0 | podman 6.2.1 (f45 updates rpm) on `ghcr.io/ctrsploit/fedora-45` (podman 6.2.x's native distro; 6.2-era crun/conmon/netavark from the f45 repos) |
| ctr | ghcr.io/ctrsploit/podman-v6.2.1:ctr_v0.2.0 | v2-ready rootfs (`fedora-45:ctr_v0.2.0`) |
| ctr | ghcr.io/ctrsploit/podman-v6.2.1:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up podman/v6.2.1
$ ssh dqd-podman-v6.2.1
```

Fallback without dqd CLI or SSH config:

```shell
$ cd podman/v6.2.1
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Run a container with podman

```shell
[root@podman-6-2-1 ~]# podman run hello-world
Resolved "hello-world" as an alias (/usr/share/containers/registries.conf.d/000-shortnames.conf)
Trying to pull quay.io/podman/hello:latest...
Getting image source signatures
Copying blob sha256:81df7ff16254ed9756e27c8de9ceb02a9568228fccadbf080f41cc5eb5118a44
Copying config sha256:5dd467fce50b56951185da365b5feee75409968cbab5767b9b59e325fb2ecbc0
Writing manifest to image destination
!... Hello Podman World ...!

         .--"--.
       / -     - \
      / (O)   (O) \
   ~~~| -=(,Y,)=- |
    .---. /`  \   |~~
 ~/  o  o \~~~~.----. ~~
  | =(X)= |~  / (O (O) \
   ~~~~~~~  ~| =(Y_)=-  |
  ~~~~    ~~~|   U      |~~

Project:   https://github.com/containers/podman
Website:   https://podman.io
Desktop:   https://podman-desktop.io
Documents: https://docs.podman.io
YouTube:   https://youtube.com/@Podman
X/Twitter: @Podman_io
Mastodon:  @Podman_io@fosstodon.org
```

### versions

```shell
root@podman-6-2-1:~# podman version
<!-- VERIFY -->
root@podman-6-2-1:~# crun --version
<!-- VERIFY -->
root@podman-6-2-1:~# cat /etc/os-release
<!-- VERIFY -->
root@podman-6-2-1:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=podman/v6.2.1
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/podman-v6.2.1:ctr_v0.2.0
```
