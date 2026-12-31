# podman v5.5.1

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/podman-v5.5.1:latest | points to `v0.2.1` |
| dqd | ghcr.io/ctrsploit/podman-v5.5.1:v0.2.1 | Fix rootless `newuidmap`/`newgidmap` setuid+fcaps conflict (drop `chmod 4755`, keep CentOS 9 native fcaps) |
| dqd | ghcr.io/ctrsploit/podman-v5.5.1:v0.2.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=centos/stream9`) |
| dqd | ghcr.io/ctrsploit/podman-v5.5.1:v0.1.0 | migrate from docker_archive |
| dqd | ssst0n3/docker_archive:podman-v5.5.1_v0.1.0 | - |
| ctr | ghcr.io/ctrsploit/podman-v5.5.1:ctr_v0.2.1 | v2-ready rootfs (`centos-stream9:ctr_v0.3.0`, native `newuidmap`/`newgidmap` fcaps) |
| ctr | ghcr.io/ctrsploit/podman-v5.5.1:ctr_v0.2.0 | v2-ready rootfs (`centos-stream9:ctr_v0.3.0`) |
| ctr | ghcr.io/ctrsploit/podman-v5.5.1:ctr_v0.1.0 | - |
| ctr | ssst0n3/docker_archive:ctr_podman-v5.5.1_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up podman/v5.5.1
$ ssh dqd-podman-v5.5.1
```

Fallback without dqd CLI or SSH config:

```shell
$ cd podman/v5.5.1
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Run a container with podman

```shell
[root@podman-5-5-1 ~]# podman run hello-world
Resolved "hello-world" as an alias (/etc/containers/registries.conf.d/000-shortnames.conf)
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
root@podman-5-5-1:~# podman version
<!-- VERIFY -->
root@podman-5-5-1:~# crun --version
<!-- VERIFY -->
root@podman-5-5-1:~# cat /etc/os-release
<!-- VERIFY -->
root@podman-5-5-1:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=podman/v5.5.1
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/podman-v5.5.1:ctr_v0.2.1
```
