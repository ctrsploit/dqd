# ubuntu 26.04

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/ubuntu-26.04:latest | points to `v0.1.0` |
| dqd | ghcr.io/ctrsploit/ubuntu-26.04:v0.1.0 | Ubuntu 26.04.1 LTS (resolute) base |
| ctr | ghcr.io/ctrsploit/ubuntu-26.04:ctr_v0.1.0 | - |

## usage

### Start and connect

Recommended:

```shell
$ dqd up ubuntu/26.04
$ ssh dqd-ubuntu-26.04
```

Fallback without dqd CLI or SSH config:

```shell
$ cd ubuntu/26.04
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### versions

```shell
root@ubuntu26-04:~# uname -a
Linux ubuntu26-04 7.0.0-48-generic #48-Ubuntu SMP PREEMPT_DYNAMIC Wed Dec  2 13:12:37 UTC 2026 x86_64 GNU/Linux
root@ubuntu26-04:~# cat /etc/os-release
PRETTY_NAME="Ubuntu 26.04.1 LTS"
NAME="Ubuntu"
VERSION_ID="26.04"
VERSION="26.04.1 LTS (Resolute Raccoon)"
VERSION_CODENAME=resolute
ID=ubuntu
ID_LIKE=debian
HOME_URL="https://www.ubuntu.com/"
SUPPORT_URL="https://help.ubuntu.com/"
BUG_REPORT_URL="https://bugs.launchpad.net/ubuntu/"
PRIVACY_POLICY_URL="https://www.ubuntu.com/legal/terms-and-policies/privacy-policy"
UBUNTU_CODENAME=resolute
LOGO=ubuntu-logo
```

## build

```shell
make all ENV=ubuntu/26.04
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/ubuntu-26.04:ctr_v0.1.0
```
