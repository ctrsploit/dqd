# runc v1.3.0-rc.1 CentOS Stream 9 SELinux

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/centos-stream9-runc-v1.3.0-rc.1-selinux:latest | points to `v0.2.0` |
| dqd | ghcr.io/ctrsploit/centos-stream9-runc-v1.3.0-rc.1-selinux:v0.2.0 | Builder v2 + `dqd-agent` (offline SELinux pre-labeling, zero copy-up) |
| dqd | ghcr.io/ctrsploit/centos-stream9-runc-v1.3.0-rc.1-selinux:v0.1.0 | migrate from docker_archive (v1) |

## usage

```shell
$ dqd up runc/centos-stream9-v1.3.0-rc.1-selinux
$ ssh dqd-centos-stream9-runc-v1.3.0-rc.1-selinux
```

### versions

```shell
root@runc-centos-stream9-v1-3-0-rc-1-selinux:~# getenforce
<!-- VERIFY -->
root@runc-centos-stream9-v1-3-0-rc-1-selinux:~# runc --version
<!-- VERIFY -->
root@runc-centos-stream9-v1-3-0-rc-1-selinux:~# cat /etc/os-release
<!-- VERIFY -->
root@runc-centos-stream9-v1-3-0-rc-1-selinux:~# uname -a
<!-- VERIFY -->
```

## build

```shell
make all ENV=runc/centos-stream9-v1.3.0-rc.1-selinux
```
