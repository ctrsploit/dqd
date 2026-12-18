# podman v6.2.1

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/podman-v6.2.1:latest | points to `v0.1.0` |
| dqd | ghcr.io/ctrsploit/podman-v6.2.1:v0.1.0 | podman 6.2.1 (f45 updates rpm) on `ghcr.io/ctrsploit/fedora-45` (podman 6.2.x's native distro; 6.2-era crun/conmon/netavark from the f45 repos) |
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
<!-- VERIFY -->
```

### versions

```shell
[root@podman-6-2-1 ~]# podman version
<!-- VERIFY -->
[root@podman-6-2-1 ~]# crun --version
<!-- VERIFY -->
[root@podman-6-2-1 ~]# cat /etc/os-release
<!-- VERIFY -->
[root@podman-6-2-1 ~]# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=podman/v6.2.1
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/podman-v6.2.1:ctr_v0.1.0
```
