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
uid=0(root) gid=0(root) groups=0(root)
CapEff:	000001ffffffffff
```

As a plain user (unprivileged mode — the mode flatpak and most CVEs assume):

```shell
[user@bubblewrap-0-13-1 ~]$ su - user
uid=1000(user) gid=1000(user) groups=1000(user)
[user@bubblewrap-0-13-1 ~]$ bwrap --ro-bind / / --proc /proc --dev /dev --share-net sh -c 'id; grep CapEff /proc/self/status'
uid=1000(user) gid=1000(user) groups=1000(user)
CapEff:	0000000000000000
```

### versions

```shell
[root@bubblewrap-0-13-1 ~]# bwrap --version
bubblewrap 0.13.1
[root@bubblewrap-0-13-1 ~]# cat /etc/os-release
NAME="Fedora Linux"
VERSION="45 (Container Image)"
RELEASE_TYPE=stable
ID=fedora
VERSION_ID=45
VERSION_CODENAME=""
PRETTY_NAME="Fedora Linux 45 (Container Image)"
ANSI_COLOR="0;38;2;60;110;180"
LOGO=fedora-logo-icon
CPE_NAME="cpe:/o:fedoraproject:fedora:45"
DEFAULT_HOSTNAME="fedora"
HOME_URL="https://fedoraproject.org/"
DOCUMENTATION_URL="https://docs.fedoraproject.org/en-US/fedora/f45/"
SUPPORT_URL="https://ask.fedoraproject.org/"
BUG_REPORT_URL="https://bugzilla.redhat.com/"
REDHAT_BUGZILLA_PRODUCT="Fedora"
REDHAT_BUGZILLA_PRODUCT_VERSION=45
REDHAT_SUPPORT_PRODUCT="Fedora"
REDHAT_SUPPORT_PRODUCT_VERSION=45
SUPPORT_END=2027-12-08
VARIANT="Container Image"
VARIANT_ID=container
[root@bubblewrap-0-13-1 ~]# uname -a
Linux bubblewrap-0-13-1 7.3.6-300.fc45.x86_64 #1 SMP PREEMPT_DYNAMIC Mon Nov 23 18:24:22 UTC 2026 x86_64 GNU/Linux
```

## build

```shell
make all ENV=bubblewrap/v0.13.1
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/bubblewrap-v0.13.1:ctr_v0.1.0
```
