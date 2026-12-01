# bubblewrap v0.13.1

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/bubblewrap-v0.13.1:latest | points to `v0.1.0` |
| dqd | ghcr.io/ctrsploit/bubblewrap-v0.13.1:v0.1.0 | bubblewrap 0.13.1 (source build) on `ghcr.io/ctrsploit/fedora-45` (0.13.x's native distro) |
| ctr | ghcr.io/ctrsploit/bubblewrap-v0.13.1:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up bubblewrap/v0.13.1
$ ssh dqd-bubblewrap-v0.13.1
```

Fallback without dqd CLI or SSH config:

```shell
$ cd bubblewrap/v0.13.1
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Run a sandbox with bwrap

bwrap has three runtime modes, decided by the uid that executes it (not by
the binary's own bits — upstream installs it non-setuid):

- **privileged root mode**: caller is root. No user namespace by default
  (`--unshare-all` forces one), sandbox keeps full capabilities.
- **unprivileged user-namespace mode**: caller is a plain user. The sandbox is
  built inside a user namespace; payload ends with no capabilities.

As root (privileged mode):

```shell
[root@bubblewrap-0-13-1 ~]# bwrap --ro-bind / / --proc /proc --dev /dev --share-net sh -c 'id; grep CapEff /proc/self/status'
<!-- VERIFY -->
```

As a plain user (unprivileged mode — the mode flatpak and most CVEs assume):

```shell
[user@bubblewrap-0-13-1 ~]$ su - user
<!-- VERIFY -->
[user@bubblewrap-0-13-1 ~]$ bwrap --ro-bind / / --proc /proc --dev /dev --share-net sh -c 'id; grep CapEff /proc/self/status'
<!-- VERIFY -->
```

### versions

```shell
[root@bubblewrap-0-13-1 ~]# bwrap --version
<!-- VERIFY -->
[root@bubblewrap-0-13-1 ~]# cat /etc/os-release
<!-- VERIFY -->
[root@bubblewrap-0-13-1 ~]# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=bubblewrap/v0.13.1
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/bubblewrap-v0.13.1:ctr_v0.1.0
```
