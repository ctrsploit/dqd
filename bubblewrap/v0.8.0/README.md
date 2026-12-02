# bubblewrap v0.8.0

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/bubblewrap-v0.8.0:latest | points to `v0.1.0` |
| dqd | ghcr.io/ctrsploit/bubblewrap-v0.8.0:v0.1.0 | bubblewrap 0.8.0 (source build) on `ghcr.io/ctrsploit/debian-12.0` (0.8.0's era distro) |
| ctr | ghcr.io/ctrsploit/bubblewrap-v0.8.0:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up bubblewrap/v0.8.0
$ ssh dqd-bubblewrap-v0.8.0
```

Fallback without dqd CLI or SSH config:

```shell
$ cd bubblewrap/v0.8.0
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Run a sandbox with bwrap

bwrap has three runtime modes, decided by the uid that executes it:

- **privileged root mode**: caller is root. No user namespace by default
  (`--unshare-all` forces one), sandbox keeps full capabilities.
- **unprivileged user-namespace mode**: caller is a plain user. The sandbox is
  built inside a user namespace; payload ends with no capabilities.
- **setuid mode**: a historical mode where the binary was installed setuid-root
  to serve non-root callers on systems without unprivileged user namespaces.
  This image installs bwrap non-setuid (upstream default), so it is not in use
  here.

As root (privileged mode):

```shell
[root@bubblewrap-0-8-0 ~]# bwrap --ro-bind / / --proc /proc --dev /dev --share-net sh -c 'id; grep CapEff /proc/self/status'
uid=0(root) gid=0(root) groups=0(root)
CapEff:	000001ffffffffff
```

As a plain user (unprivileged mode — the mode flatpak and most CVEs assume):

```shell
[root@bubblewrap-0-8-0 ~]# su - user
uid=1000(user) gid=1000(user) groups=1000(user)
[user@bubblewrap-0-8-0 ~]$ bwrap --ro-bind / / --proc /proc --dev /dev --share-net sh -c 'id; grep CapEff /proc/self/status'
uid=1000(user) gid=1000(user) groups=1000(user)
CapEff:	0000000000000000
```

### versions

```shell
[root@bubblewrap-0-8-0 ~]# bwrap --version
bubblewrap 0.8.0
[root@bubblewrap-0-8-0 ~]# cat /etc/os-release
PRETTY_NAME="Debian GNU/Linux 12 (bookworm)"
NAME="Debian GNU/Linux"
VERSION_ID="12"
VERSION="12 (bookworm)"
VERSION_CODENAME=bookworm
ID=debian
HOME_URL="https://www.debian.org/"
SUPPORT_URL="https://www.debian.org/support"
BUG_REPORT_URL="https://bugs.debian.org/"
[root@bubblewrap-0-8-0 ~]# uname -a
Linux bubblewrap-0-8-0 6.1.0-57-amd64 #1 SMP PREEMPT_DYNAMIC Debian 6.1.192-3 (2026-11-26) x86_64 GNU/Linux
```

## build

```shell
make all ENV=bubblewrap/v0.8.0
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/bubblewrap-v0.8.0:ctr_v0.1.0
```
