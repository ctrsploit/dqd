# containerd v2.4.4

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/containerd-v2.4.4:latest | points to `v0.1.0` |
| dqd | ghcr.io/ctrsploit/containerd-v2.4.4:v0.1.0 | builder v2 layered, dqd-agent |
| ctr | ghcr.io/ctrsploit/containerd-v2.4.4:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up -w containerd/v2.4.4
$ dqd ssh containerd/v2.4.4
```

Fallback without dqd CLI or SSH config:

```shell
$ cd containerd/v2.4.4
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Run a container with ctr

```shell
root@containerd-2-4-4:~# ctr i pull docker.io/library/hello-world:latest
<!-- VERIFY -->
root@containerd-2-4-4:~# ctr run --rm docker.io/library/hello-world:latest hello
<!-- VERIFY -->
```

### versions

```shell
root@containerd-2-4-4:~# containerd --version
<!-- VERIFY -->
root@containerd-2-4-4:~# runc --version
<!-- VERIFY -->
root@containerd-2-4-4:~# cat /etc/os-release
<!-- VERIFY -->
root@containerd-2-4-4:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=containerd/v2.4.4
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/containerd-v2.4.4:ctr_v0.1.0
```
