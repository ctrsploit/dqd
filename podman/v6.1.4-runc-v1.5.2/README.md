# podman v6.1.4 with runc v1.5.2

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/podman-v6.1.4-runc-v1.5.2:latest | points to `v0.2.0` |
| dqd | ghcr.io/ctrsploit/podman-v6.1.4-runc-v1.5.2:v0.2.0 | Builder v2 + `dqd-agent` (`V2_PARENT_ENV=podman/v6.1.4`) |
| dqd | ghcr.io/ctrsploit/podman-v6.1.4-runc-v1.5.2:v0.1.1 | v0.1.0 with the runtime set through `/etc/containers/containers.conf.d/10-runtime.conf`: Fedora's vendor drop-in `00-vendor.conf` sets `[engine] runtime = "crun"` and is loaded after `/etc/containers/containers.conf`, so the bare config file was silently overridden (engine still resolved crun) |
| dqd | ghcr.io/ctrsploit/podman-v6.1.4-runc-v1.5.2:v0.1.0 | superseded: `[engine] runtime = "runc"` in `/etc/containers/containers.conf` had no effect |
| ctr | ghcr.io/ctrsploit/podman-v6.1.4-runc-v1.5.2:ctr_v0.2.0 | v2-ready rootfs (`podman-v6.1.4:ctr_v0.2.0`) |
| ctr | ghcr.io/ctrsploit/podman-v6.1.4-runc-v1.5.2:ctr_v0.1.1 | - |
| ctr | ghcr.io/ctrsploit/podman-v6.1.4-runc-v1.5.2:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up podman/v6.1.4-runc-v1.5.2
$ ssh dqd-podman-v6.1.4-runc-v1.5.2
```

Fallback without dqd CLI or SSH config:

```shell
$ cd podman/v6.1.4-runc-v1.5.2
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Run a container with podman (runc)

```shell
[root@podman-6-1-4-runc-v1-5-2 ~]# podman info --format '{{.Host.OCIRuntime.Name}}'
runc
[root@podman-6-1-4-runc-v1-5-2 ~]# podman run hello-world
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
root@podman-6-1-4-runc-v1-5-2:~# podman version
<!-- VERIFY -->
root@podman-6-1-4-runc-v1-5-2:~# runc --version
<!-- VERIFY -->
root@podman-6-1-4-runc-v1-5-2:~# cat /etc/os-release
<!-- VERIFY -->
root@podman-6-1-4-runc-v1-5-2:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=podman/v6.1.4-runc-v1.5.2
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/podman-v6.1.4-runc-v1.5.2:ctr_v0.2.0
```
