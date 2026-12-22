# runc v1.5.2

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/runc-v1.5.2:latest | points to `v0.2.1` |
| dqd | ghcr.io/ctrsploit/runc-v1.5.2:v0.2.1 | builder v2 layered, systemd-resolved DNS |
| dqd | ghcr.io/ctrsploit/runc-v1.5.2:v0.2.0 | builder v2 layered |
| dqd | ghcr.io/ctrsploit/runc-v1.5.2:v0.1.0 | - |
| ctr | ghcr.io/ctrsploit/runc-v1.5.2:ctr_v0.2.1 | - |
| ctr | ghcr.io/ctrsploit/runc-v1.5.2:ctr_v0.2.0 | - |
| ctr | ghcr.io/ctrsploit/runc-v1.5.2:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up runc/v1.5.2
$ ssh dqd-runc-v1.5.2
```

Fallback without dqd CLI or SSH config:

```shell
$ cd runc/v1.5.2
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Run a container with runc

```shell
root@runc-1-5-2:~# mkdir -p rootfs/bin/
root@runc-1-5-2:~# cp /bin/busybox rootfs/bin/
root@runc-1-5-2:~# ln -s /bin/busybox rootfs/bin/sh
root@runc-1-5-2:~# runc spec
root@runc-1-5-2:~# runc run container-1


BusyBox v1.36.1 (Ubuntu 1:1.36.1-6ubuntu3.1) built-in shell (ash)
Enter 'help' for a list of built-in commands.

~ #
```

### versions

```shell
root@runc-1-5-2:~# runc --version
runc version 1.5.2
commit: v1.5.2-0-g29dd3dc
spec: 1.3.0
go: go1.26.8
libseccomp: 2.6.1
libpathrs: 0.2.6
root@runc-1-5-2:~# cat /etc/os-release
PRETTY_NAME="Ubuntu 24.04.5 LTS"
NAME="Ubuntu"
VERSION_ID="24.04"
VERSION="24.04.5 LTS (Noble Numbat)"
VERSION_CODENAME=noble
ID=ubuntu
ID_LIKE=debian
HOME_URL="https://www.ubuntu.com/"
SUPPORT_URL="https://help.ubuntu.com/"
BUG_REPORT_URL="https://bugs.launchpad.net/ubuntu/"
PRIVACY_POLICY_URL="https://www.ubuntu.com/legal/terms-and-policies/privacy-policy"
UBUNTU_CODENAME=noble
LOGO=ubuntu-logo
root@runc-1-5-2:~# uname -a
Linux runc-1-5-2 6.8.0-163-generic #163-Ubuntu SMP PREEMPT_DYNAMIC Mon Dec  7 15:11:42 UTC 2026 x86_64 x86_64 x86_64 GNU/Linux
```

## build

```shell
make all ENV=runc/v1.5.2
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/runc-v1.5.2:ctr_v0.2.1
```
