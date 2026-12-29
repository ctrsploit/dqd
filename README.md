# dqd: reproducible container runtime environments

[docker_archive](https://github.com/ssst0n3/docker_archive) is being migrated here. For older images, please refer to the previous docker_archive project.

## Runtime Setup

The `dqd` CLI (Go, in `cli/`) runs both v1 and Builder v2 environments without requiring a repository checkout. Build and CI orchestration for repository environments live in `Makefile` (`script/v2_build.sh` for v2, legacy `d2vm` for v1). The legacy bash CLI is kept at `bin/dqd-sh` (deprecated, prints a warning).

### Install

```bash
go install github.com/ctrsploit/dqd/cli/cmd/dqd@latest
script/install_ssh_config.sh   # optional: ssh aliases (ssh dqd-<image>) via the repo's keys
```

From a checkout you can also `make cli` and put `bin/dqd` on `PATH` yourself; `script/install_cli.sh` (symlink into `~/.local/bin`) is deprecated.

`script/install_ssh_config.sh` copies the dqd SSH keys into `~/.ssh/keys` and adds this repository's `ssh_config/config` as an `Include` in `~/.ssh/config` — only needed for the `ssh dqd-<image>` aliases, the CLI's own `dqd ssh <env>` works without it.

### Start And Connect

```bash
dqd list                          # component summary (--v2, --search, --all, --json)
dqd up -w ubuntu/24.04            # start and wait until ready
dqd ssh ubuntu/24.04              # interactive shell (uses dqd-agent when enabled, falls back to SSH)
dqd ps                            # running environments (use -a to include stopped)
dqd stop ubuntu/24.04             # stop while keeping container & writable disk state
dqd start ubuntu/24.04            # resume stopped container
dqd down ubuntu/24.04             # remove container and active writable disk state
```

SSH aliases use the image name from each environment's `.env` with a `dqd-` prefix. For example, `runc/v1.3.0` uses `ssh dqd-runc-v1.3.0`.

### KVM Mode

`dqd up` automatically uses `docker-compose.kvm.yml` when `/dev/kvm` exists and the environment has a KVM overlay. Use `--kvm=false` when you need to force non-KVM startup:

```bash
dqd up runc/v1.3.0 --kvm=false
```

## Standalone CLI (Go)

The Go CLI (`cli/`) runs environments **without a repository checkout**: each release binary embeds a config snapshot (every environment's `docker-compose.yml`, KVM overlays and the catalog index) generated at build time. Environments still execute their own compose files verbatim via `docker compose`.

### Install

```bash
go install github.com/ctrsploit/dqd/cli/cmd/dqd@latest
```

Or download a release binary from [releases](https://github.com/ctrsploit/dqd/releases) (tagged `cli-v*`), or build from a checkout:

```bash
make cli          # builds bin/dqd, refreshing the embedded snapshot first
```

All three produce the same self-contained binary: the config snapshot (`cli/internal/embedded/live/`) is generated text, committed to the repository and verified by `make check-catalog`.

### Use

```bash
# Common workflow
dqd list                                      # component summary (uses TTL-cached remote catalog; --remote forces refresh)
dqd list runc                                 # expand one component (also: --v2, --search <q>, --all, --json)
dqd up -w ubuntu/24.04                        # start and wait for readiness (works for clusters too)
dqd ready ubuntu/24.04                        # wait for dqd-agent or SSH readiness
dqd ssh ubuntu/24.04                          # interactive shell (no sshpass needed)
dqd ssh ubuntu/24.04 uname -a                 # run a remote command (preserves remote exit code)
dqd scp ./file ubuntu/24.04:/root/file        # upload (env:path marks the VM side; -r for directories)
dqd scp ubuntu/24.04:/root/file ./file        # download
dqd logs -f ubuntu/24.04                      # QEMU serial console & runtime logs (--tail, --service)
dqd info ubuntu/24.04                         # image, ports, v2 overrides, snapshots, live status (--json)
dqd ps -a                                     # running and stopped environments (--json)
dqd stop ubuntu/24.04 && dqd start ubuntu/24.04
dqd down ubuntu/24.04                         # stop, remove containers, and clear active writable disk

# v2 kernel research, snapshots, custom builds & whole-disk export (host only needs Docker)
dqd kernel extract --name k79 --from-image ghcr.io/ctrsploit/cve-2026-23111_6.8.0-79:ctr_v0.1.0
dqd kernel import --name myk --kernel-image ./bzImage --vmlinux ./vmlinux --version 6.8.0-custom
dqd up -w --kernel k79 --cmdline nokaslr --gdb ubuntu/24.04
dqd gdb ubuntu/24.04                          # attach host gdb to the live QEMU GDB stub
dqd snapshot save ubuntu/24.04 clean          # save / restore / list / rm v2 writable disk snapshots
dqd snapshot restore ubuntu/24.04 clean
dqd builder prebuild --profile ubuntu -o Dockerfile
dqd builder vm --from ghcr.io/ctrsploit/ubuntu-24.04:ctr_v0.5.1 -t my-vm:v2 --enable-agent
dqd builder export --from ghcr.io/ctrsploit/ubuntu-24.04:v0.5.1 -o ubuntu-24.04.qcow2
```

The binary is stateless: running and stopped environments are discovered from the docker daemon via compose project labels. `dqd kernel` and `dqd builder` forward work to the unprivileged offline `ghcr.io/ctrsploit/dqd-builder` container (`--network=none --cap-drop=ALL`), keeping `cli/go.mod` free of build toolchains or CGo dependencies. For v2 images with `dqd-agent` enabled, `dqd ready`/`ssh`/`scp` use the `virtio-serial` channel and fall back silently to SSH/SFTP when unavailable (or when `DQD_NO_AGENT=1` is set).

### Remote Updates

The embedded snapshot can drift behind the repository. When it does, the CLI asks (interactive terminals only; non-interactive runs keep the snapshot and print a notice):

```
remote config differs for ubuntu/24.04 (embedded f365dfeb, remote a1994be)
[r] use remote this time  [e] keep embedded  [R] always remote  [E] always embedded
```

- `dqd update` refreshes the remote catalog cache (`catalog-remote.json`, automatically consumed by `dqd list`, `dqd ps`, and shell completions) and re-fetches remote-cached environments; `dqd update --check` only reports differences.
- `dqd list` automatically revalidates the remote catalog cache via ETag once per `DQD_CATALOG_TTL` (default `1h`) and falls back gracefully to the local cache or embedded snapshot when offline, printing a stderr notice whenever remote checks are skipped or unreachable. Pass `--remote` to force an upstream check.
- Environment variables: `DQD_RAW_BASE` (raw-content mirror, e.g. a ghproxy prefix), `DQD_REF` (git ref, default `main`), `DQD_CATALOG_TTL` (remote catalog auto-refresh interval, default `1h`), `GITHUB_TOKEN` (private forks), `DQD_CACHE`/`DQD_CONFIG` (cache and config dirs), `DQD_BUILDER_IMAGE` (override `dqd-builder` image), `DQD_V2_RUNTIME_IMAGE` (override v2 QEMU runtime image), `DQD_NO_AGENT=1` (force SSH fallback), `--no-update` (never contact the remote for this run).

### Catalog

`catalog.json` at the repository root is the machine-readable index of all environments (regenerated by `make generate-catalog`, verified by `make check-catalog`). It is the remote source for update checks; commit it together with environment changes.

## Images

### vul

| image |
|-----|
| [cve-2026-143204](./vul/cve-2026-143204/) |
| [cve-2026-143204-fix](./vul/cve-2026-143204-fix/) |
| [cve-2026-124275](./vul/cve-2026-124275/) |
| [cve-2026-122192](./vul/cve-2026-122192/) |
| [cve-2026-99999/kernel-6.12.107-debian](./vul/cve-2026-99999/kernel-6.12.107-debian/) |
| [cve-2026-64564](./vul/cve-2026-64564/) |
| [cve-2026-64564-fix](./vul/cve-2026-64564-fix/) |
| [ghsa-2phj-cp9f-qq6w](./vul/ghsa-2phj-cp9f-qq6w/) |
| [cve-2026-53488](./vul/cve-2026-53488/) |
| [cve-2026-53488-fix](./vul/cve-2026-53488-fix/) |
| [cve-2026-52910](./vul/cve-2026-52910/) |
| [cve-2026-52910-fix](./vul/cve-2026-52910-fix/) |
| [cve-2026-50195](./vul/cve-2026-50195/) |
| [cve-2026-50195-fix](./vul/cve-2026-50195-fix/) |
| [cve-2026-46300](./vul/cve-2026-46300/) |
| [cve-2026-43500](./vul/cve-2026-43500/) |
| [cve-2026-43284](./vul/cve-2026-43284/) |
| [cve-2026-41579](./vul/cve-2026-41579/) |
| [cve-2026-41579-fix](./vul/cve-2026-41579-fix/) |
| [cve-2026-41567](./vul/cve-2026-41567/) |
| [cve-2026-41567-fix](./vul/cve-2026-41567-fix/) |
| [cve-2026-31431](./vul/cve-2026-31431/) |
| [cve-2026-24260](./vul/cve-2026-24260/) |
| [cve-2026-23111/kernel-5.15.0-173](./vul/cve-2026-23111/kernel-5.15.0-173/) |
| [cve-2026-23111/kernel-5.15.0-176-fix](./vul/cve-2026-23111/kernel-5.15.0-176-fix/) |
| [cve-2026-23111/kernel-6.8.0-79](./vul/cve-2026-23111/kernel-6.8.0-79/) |
| [cve-2026-23111/kernel-6.8.0-101](./vul/cve-2026-23111/kernel-6.8.0-101/) |
| [cve-2026-23111/kernel-6.8.0-107-fix](./vul/cve-2026-23111/kernel-6.8.0-107-fix/) |
| [cve-2026-23111/kernel-6.12.8-debian](./vul/cve-2026-23111/kernel-6.12.8-debian/) |
| [cve-2025-62725](./vul/cve-2025-62725/) |
| [cve-2025-47290](./vul/cve-2025-47290/) |
| [cve-2025-47290-fix](./vul/cve-2025-47290-fix/) |
| [cve-2025-23266](./vul/cve-2025-23266/) |
| [cve-2025-23266-mitigation](./vul/cve-2025-23266-mitigation/) |
| [cve-2025-1974](./vul/cve-2025-1974/) |
| [cve-2024-40635](./vul/cve-2024-40635/) |
| [cve-2024-23650](./vul/cve-2024-23650/) |
| [cve-2024-0132](./vul/cve-2024-0132/) |
| [cve-2024-0132-fix](./vul/cve-2024-0132-fix/) |
| [cve-2022-39253](./vul/cve-2022-39253/) |
| [cve-2022-0847](./vul/cve-2022-0847/) |
| [cve-2022-0492](./vul/cve-2022-0492/) |
| [cve-2021-30465/podman-v3.0.1](./vul/cve-2021-30465/podman-v3.0.1/) |
| [cve-2021-30465/docker-v20.10.6](./vul/cve-2021-30465/docker-v20.10.6/) |
| [cve-2021-30465/cri-o-v1.20.9](./vul/cve-2021-30465/cri-o-v1.20.9/) |
| [cve-2021-30465/kubernetes-v1.21.1-containerd-v1.5.1](./vul/cve-2021-30465/kubernetes-v1.21.1-containerd-v1.5.1/) |
| [cve-2021-30465-fix/podman-v3.0.1](./vul/cve-2021-30465-fix/podman-v3.0.1/) |
| [cve-2021-30465-fix/cri-o-v1.20.9](./vul/cve-2021-30465-fix/cri-o-v1.20.9/) |
| [cve-2021-30465-fix/kubernetes-v1.21.1-containerd-v1.5.2](./vul/cve-2021-30465-fix/kubernetes-v1.21.1-containerd-v1.5.2/) |
| [cve-2021-30465-fix/docker-v20.10.6](./vul/cve-2021-30465-fix/docker-v20.10.6/) |
| [cve-2020-15257](./vul/cve-2020-15257/) |
| [cve-2020-8558](./vul/cve-2020-8558/) |
| [cve-2019-14271](./vul/cve-2019-14271/) |
| [cve-2019-14271-fix](./vul/cve-2019-14271-fix/) |
| [cve-2019-5736](./vul/cve-2019-5736/) |
| [cve-2016-8867](./vul/cve-2016-8867/) |
| [shocker-v1.0.1-lxc](./vul/shocker/v1.0.1-lxc/) |
| [shocker-v1.0.0-lxc](./vul/shocker/v1.0.0-lxc/) |
| [shocker-v0.12.0](./vul/shocker/v0.12.0/) |
| [shocker-v0.12.0-lxc](./vul/shocker/v0.12.0-lxc/) |
| [shocker-v0.11.1](./vul/shocker/v0.11.1/) |
| [shocker-v0.11.1-lxc](./vul/shocker/v0.11.1-lxc/) |
| [shocker-v0.9.0](./vul/shocker/v0.9.0/) |
| [shocker-v0.9.0-lxc](./vul/shocker/v0.9.0-lxc/) |
| [shocker-v0.7.2](./vul/shocker/v0.7.2/) |
| [shocker-v0.7.1](./vul/shocker/v0.7.1/) |
| [fork-bomb](./vul/fork-bomb/) |

### ubuntu

| image |
|-----|
| [ubuntu-26.04](./ubuntu/26.04/) |
| [ubuntu-24.04](./ubuntu/24.04/) |
| [ubuntu-22.04](./ubuntu/22.04/) |
| [ubuntu-22.04-dbg](./ubuntu/22.04-dbg/) |
| [ubuntu-20.04](./ubuntu/20.04/) |
| [ubuntu-18.04](./ubuntu/18.04/) |
| [ubuntu-16.04](./ubuntu/16.04/) |
| [ubuntu-14.04](./ubuntu/14.04/) |
| [ubuntu-12.04](./ubuntu/12.04/) |

### debian

| image |
|-----|
| [debian-13.7](./debian/13.7/) |
| [debian-12.0](./debian/12.0/) |
| [debian-11.0](./debian/11.0/) |

### centos

| image |
|-----|
| [centos-stream9](./centos/stream9/) |
| [centos-8](./centos/8/) |

### fedora

| image |
|-----|
| [fedora-45](./fedora/45/) |

### ctf

| image |
|-----|
| [cve-2021-30465/docker-v20.10.6](./ctf/cve-2021-30465/docker-v20.10.6/) |
| [cve-2021-30465/podman-v3.0.1](./ctf/cve-2021-30465/podman-v3.0.1/) |
| [ctf-ghsa-2phj-cp9f-qq6w](./ctf/ghsa-2phj-cp9f-qq6w/) |
| [ctf-cve-2026-53488](./ctf/cve-2026-53488/) |
| [ctf-cve-2026-50195](./ctf/cve-2026-50195/) |
| [cve-2026-41567](./ctf/cve-2026-41567/) |
| [cve-2025-47290](./ctf/cve-2025-47290/) |
| [cve-2024-0132](./ctf/cve-2024-0132/) |
| [cve-2019-14271](./ctf/cve-2019-14271/) |
| [Be-a-Docker-Escaper](./ctf/Be-a-Docker-Escaper/) |
| [your-gpu-my-shell](./ctf/your-gpu-my-shell/) |

### runc

| image |
|-----|
| [runc-v1.6.1](./runc/v1.6.1/) |
| [runc-v1.5.2](./runc/v1.5.2/) |
| [runc-v1.5.1](./runc/v1.5.1/) |
| [runc-v1.4.3](./runc/v1.4.3/) |
| [runc-v1.4.2](./runc/v1.4.2/) |
| [runc-v1.4.2-kernel-v4.15](./runc/v1.4.2-kernel-v4.15/) |
| [runc-v1.3.5](./runc/v1.3.5/) |
| [runc-v1.3.4](./runc/v1.3.4/) |
| [runc-v1.3.3](./runc/v1.3.3/) |
| [runc-v1.3.0](./runc/v1.3.0/) |
| [runc-v1.3.0-rc.2](./runc/v1.3.0-rc.2/) |
| [runc-v1.3.0-rc.2-criu](./runc/v1.3.0-rc.2-criu/) |
| [runc-v1.3.0-rc.1](./runc/v1.3.0-rc.1/) |
| [runc-v1.3.0-rc.1-centos-stream9](./runc/centos-stream9-v1.3.0-rc.1/) |
| [runc-v1.3.0-rc.1-centos-stream9-selinux](./runc/centos-stream9-v1.3.0-rc.1-selinux/) |
| [runc-v1.3.0-rc.1-criu](./runc/v1.3.0-rc.1-criu/) |
| [runc-v1.3.0-rc.1-debian-11.0](./runc/debian-11.0-v1.3.0-rc.1/) |
| [runc-v1.3.0-rc.1-debian-11.0-criu-v3.14](./runc/debian-11.0-v1.3.0-rc.1-criu-v3.14/) |
| [runc-v1.2.6](./runc/v1.2.6/) |
| [runc-v1.2.6-debian-11.0](./runc/debian-11.0-v1.2.6/) |
| [runc-v1.2.6-debian-11.0-criu-v3.14](./runc/debian-11.0-v1.2.6-criu-v3.14/) |
| [runc-v1.2.5](./runc/v1.2.5/) |
| [runc-v1.2.4](./runc/v1.2.4/) |
| [runc-v1.2.3](./runc/v1.2.3/) |
| [runc-v1.2.2](./runc/v1.2.2/) |
| [runc-v1.2.1](./runc/v1.2.1/) |
| [runc-v1.2.0](./runc/v1.2.0/) |
| [runc-v1.2.0-centos-stream9](./runc/centos-stream9-v1.2.0/) |
| [runc-v1.2.0-centos-stream9-selinux](./runc/centos-stream9-v1.2.0-selinux/) |
| [runc-v1.2.0-rc.3](./runc/v1.2.0-rc.3/) |
| [runc-v1.2.0-rc.2](./runc/v1.2.0-rc.2/) |
| [runc-v1.2.0-rc.1](./runc/v1.2.0-rc.1/) |
| [runc-v1.1.15](./runc/v1.1.15/) |
| [runc-v1.1.14](./runc/v1.1.14/) |
| [runc-v1.1.13](./runc/v1.1.13/) |
| [runc-v1.1.12](./runc/v1.1.12/) |
| [runc-v1.1.11](./runc/v1.1.11/) |
| [runc-v1.1.10](./runc/v1.1.10/) |
| [runc-v1.1.9](./runc/v1.1.9/) |
| [runc-v1.1.9-ubuntu-20.04](./runc/ubuntu-20.04-v1.1.9/) |
| [runc-v1.1.8](./runc/v1.1.8/) |
| [runc-v1.1.7](./runc/v1.1.7/) |
| [runc-v1.1.6](./runc/v1.1.6/) |
| [runc-v1.1.5](./runc/v1.1.5/) |
| [runc-v1.1.4](./runc/v1.1.4/) |
| [runc-v1.1.3](./runc/v1.1.3/) |
| [runc-v1.1.2](./runc/v1.1.2/) |
| [runc-v1.1.1](./runc/v1.1.1/) |
| [runc-v1.1.0](./runc/v1.1.0/) |
| [runc-v1.1.0-7d09ba1](./runc/v1.1.0-7d09ba1/) |
| [runc-v1.1.0-7396ca9](./runc/v1.1.0-7396ca9/) |
| [runc-v1.1.0-a6f4081](./runc/v1.1.0-a6f4081/) |
| [runc-v1.1.0-ab3cd8d](./runc/v1.1.0-ab3cd8d/) |
| [runc-v1.1.0-d3d7f7d](./runc/v1.1.0-d3d7f7d/) |
| [runc-v1.1.0-rc.1](./runc/v1.1.0-rc.1/) |
| [runc-v1.0.3](./runc/v1.0.3/) |
| [runc-v1.0.2](./runc/v1.0.2/) |
| [runc-v1.0.1](./runc/v1.0.1/) |
| [runc-v1.0.0](./runc/v1.0.0/) |
| [runc-v1.0.0-rc95](./runc/v1.0.0-rc95/) |
| [runc-v1.0.0-rc94](./runc/v1.0.0-rc94/) |
| [runc-v1.0.0-rc93](./runc/v1.0.0-rc93/) |
| [runc-v1.0.0-rc92](./runc/v1.0.0-rc92/) |
| [runc-v1.0.0-rc91](./runc/v1.0.0-rc91/) |
| [runc-v1.0.0-rc90](./runc/v1.0.0-rc90/) |
| [runc-v1.0.0-rc10](./runc/v1.0.0-rc10/) |
| [runc-v1.0.0-rc9](./runc/v1.0.0-rc9/) |
| [runc-v1.0.0-rc8](./runc/v1.0.0-rc8/) |
| [runc-v1.0.0-rc7](./runc/v1.0.0-rc7/) |
| [runc-v1.0.0-rc6](./runc/v1.0.0-rc6/) |
| [runc-v1.0.0-rc5](./runc/v1.0.0-rc5/) |
| [runc-v1.0.0-rc4](./runc/v1.0.0-rc4/) |
| [runc-v1.0.0-rc3](./runc/v1.0.0-rc3/) |
| [runc-v1.0.0-rc3-dbg](./runc/v1.0.0-rc3-dbg/) |
| [runc-v1.0.0-rc2](./runc/v1.0.0-rc2/) |
| [runc-v1.0.0-rc2-dbg](./runc/v1.0.0-rc2-dbg/) |
| [runc-v1.0.0-rc1](./runc/v1.0.0-rc1/) |
| [runc-v0.1.1](./runc/v0.1.1/) |
| [runc-v0.1.0](./runc/v0.1.0/) |
| [runc-v0.0.9](./runc/v0.0.9/) |
| [runc-v0.0.8](./runc/v0.0.8/) |
| [runc-v0.0.7](./runc/v0.0.7/) |
| [runc-v0.0.6](./runc/v0.0.6/) |
| [runc-v0.0.5](./runc/v0.0.5/) |
| [runc-v0.0.4](./runc/v0.0.4/) |
| [runc-v0.0.3](./runc/v0.0.3/) |
| [runc-v0.0.2](./runc/v0.0.2/) |
| [runc-v0.0.2.1](./runc/v0.0.2.1/) |
| [runc-v0.0.1](./runc/v0.0.1/) |

### buildx

| image |
|-----|
| [buildx-v0.38.1](./buildx/v0.38.1/) |

### buildkit

| image |
|-----|
| [buildkit-v0.34.1](./buildkit/v0.34.1/) |
| [buildkit-v0.33.0](./buildkit/v0.33.0/) |
| [buildkit-v0.21.1](./buildkit/v0.21.1/) |
| [buildkit-v0.21.0](./buildkit/v0.21.0/) |
| [buildkit-v0.21.0-rc2](./buildkit/v0.21.0-rc2/) |
| [buildkit-v0.21.0-rc1](./buildkit/v0.21.0-rc1/) |
| [buildkit-v0.20.2](./buildkit/v0.20.2/) |
| [buildkit-v0.12.5](./buildkit/v0.12.5/) |
| [buildkit-v0.12.5-debug](./buildkit/v0.12.5-debug/) |
| [buildkit-v0.12.4](./buildkit/v0.12.4/) |
| [buildkit-v0.12.4-debug](./buildkit/v0.12.4-debug/) |
| [buildkit-v0.12.0](./buildkit/v0.12.0/) |
| [buildkit-v0.11.0](./buildkit/v0.11.0/) |
| [buildkit-v0.11.0-rc2](./buildkit/v0.11.0-rc2/) |
| [buildkit-v0.11.0-rc1](./buildkit/v0.11.0-rc1/) |
| [buildkit-v0.10.6](./buildkit/v0.10.6/) |
| [buildkit-v0.10.5](./buildkit/v0.10.5/) |
| [buildkit-v0.10.3](./buildkit/v0.10.3/) |
| [buildkit-v0.10.0](./buildkit/v0.10.0/) |
| [buildkit-v0.9.0](./buildkit/v0.9.0/) |
| [buildkit-v0.7.0](./buildkit/v0.7.0/) |
| [buildkit-v0.5.0](./buildkit/v0.5.0/) |
| [buildkit-v0.4.0](./buildkit/v0.4.0/) |
| [buildkit-v0.3.0](./buildkit/v0.3.0/) |

### containerd

| image |
|-----|
| [containerd-v2.4.4](./containerd/v2.4.4/) |
| [containerd-v2.4.1](./containerd/v2.4.1/) |
| [containerd-v2.3.5](./containerd/v2.3.5/) |
| [containerd-v2.3.2](./containerd/v2.3.2/) |
| [containerd-v2.3.1](./containerd/v2.3.1/) |
| [containerd-v2.3.0](./containerd/v2.3.0/) |
| [containerd-v2.2.3](./containerd/v2.2.3/) |
| [containerd-v2.2.1](./containerd/v2.2.1/) |
| [containerd-v2.2.0](./containerd/v2.2.0/) |
| [containerd-v2.1.5](./containerd/v2.1.5/) |
| [containerd-v2.1.4](./containerd/v2.1.4/) |
| [containerd-v2.1.3](./containerd/v2.1.3/) |
| [containerd-v2.1.2](./containerd/v2.1.2/) |
| [containerd-v2.1.1](./containerd/v2.1.1/) |
| [containerd-v2.1.1-debug](./containerd/v2.1.1-debug/) |
| [containerd-v2.1.0](./containerd/v2.1.0/) |
| [containerd-v2.1.0-debug](./containerd/v2.1.0-debug/) |
| [containerd-v2.1.0-rc.1](./containerd/v2.1.0-rc.1/) |
| [containerd-v2.1.0-rc.0](./containerd/v2.1.0-rc.0/) |
| [containerd-v2.1.0-beta.1](./containerd/v2.1.0-beta.1/) |
| [containerd-v2.1.0-beta.0](./containerd/v2.1.0-beta.0/) |
| [containerd-v2.0.5](./containerd/v2.0.5/) |
| [containerd-v2.0.4](./containerd/v2.0.4/) |
| [containerd-v2.0.4-fuse-overlayfs](./containerd/v2.0.4-fuse-overlayfs/) |
| [containerd-v2.0.3](./containerd/v2.0.3/) |
| [containerd-v2.0.2](./containerd/v2.0.2/) |
| [containerd-v1.7.18](./containerd/v1.7.18/) |
| [containerd-v1.7.16](./containerd/v1.7.16/) |
| [containerd-v1.7.15](./containerd/v1.7.15/) |
| [containerd-v1.7.13](./containerd/v1.7.13/) |
| [containerd-v1.7.8](./containerd/v1.7.8/) |
| [containerd-v1.7.6](./containerd/v1.7.6/) |
| [containerd-v1.7.3](./containerd/v1.7.3/) |
| [containerd-v1.7.1](./containerd/v1.7.1/) |
| [containerd-v1.7.0](./containerd/v1.7.0/) |
| [containerd-v1.6.21](./containerd/v1.6.21/) |
| [containerd-v1.6.19](./containerd/v1.6.19/) |
| [containerd-v1.6.16](./containerd/v1.6.16/) |
| [containerd-v1.6.12](./containerd/v1.6.12/) |
| [containerd-v1.6.9](./containerd/v1.6.9/) |
| [containerd-v1.6.8](./containerd/v1.6.8/) |
| [containerd-v1.6.7](./containerd/v1.6.7/) |
| [containerd-v1.6.6](./containerd/v1.6.6/) |
| [containerd-v1.6.4](./containerd/v1.6.4/) |
| [containerd-v1.6.2](./containerd/v1.6.2/) |
| [containerd-v1.6.0](./containerd/v1.6.0/) |
| [containerd-v1.5.9](./containerd/v1.5.9/) |
| [containerd-v1.5.8](./containerd/v1.5.8/) |
| [containerd-v1.5.7](./containerd/v1.5.7/) |
| [containerd-v1.5.6](./containerd/v1.5.6/) |
| [containerd-v1.5.4](./containerd/v1.5.4/) |
| [containerd-v1.5.2](./containerd/v1.5.2/) |
| [containerd-v1.5.1](./containerd/v1.5.1/) |
| [containerd-v1.5.0-rc.1](./containerd/v1.5.0-rc.1/) |
| [containerd-v1.5.0-beta.2](./containerd/v1.5.0-beta.2/) |
| [containerd-v1.4.3](./containerd/v1.4.3/) |
| [containerd-v1.4.0](./containerd/v1.4.0/) |
| [containerd-v1.3.8](./containerd/v1.3.8/) |
| [containerd-v1.3.3](./containerd/v1.3.3/) |
| [containerd-v1.3.0](./containerd/v1.3.0/) |
| [containerd-v1.2.0](./containerd/v1.2.0/) |
| [containerd-v1.1.0](./containerd/v1.1.0/) |
| [containerd-v1.0.1](./containerd/v1.0.1/) |
| [containerd-v1.0.0](./containerd/v1.0.0/) |
| [containerd-v0.2.9](./containerd/v0.2.9/) |
| [containerd-v0.2.4](./containerd/v0.2.4/) |

### nerdctl

| image |
|-----|
| [nerdctl-v2.1.2](./nerdctl/v2.1.2/) |
| [nerdctl-v2.1.2-apparmor](./nerdctl/v2.1.2-apparmor/) |
| [nerdctl-v2.1.1](./nerdctl/v2.1.1/) |
| [nerdctl-v2.0.5](./nerdctl/v2.0.5/) |
| [nerdctl-v2.0.4](./nerdctl/v2.0.4/) |
| [nerdctl-v2.0.4_runc-v1.2.5-debug](./nerdctl/v2.0.4_runc-v1.2.5-debug/) |
| [nerdctl-v2.0.3](./nerdctl/v2.0.3/) |
| [nerdctl-v2.0.3_containerd-v2.0.3](./nerdctl/v2.0.3_containerd-v2.0.3/) |
| [nerdctl-v1.7.4](./nerdctl/v1.7.4/) |
| [nerdctl-v1.7.3](./nerdctl/v1.7.3/) |
| [nerdctl-v1.7.0](./nerdctl/v1.7.0/) |
| [nerdctl-v1.6.0](./nerdctl/v1.6.0/) |
| [nerdctl-v1.5.0](./nerdctl/v1.5.0/) |
| [nerdctl-v1.4.0](./nerdctl/v1.4.0/) |
| [nerdctl-v1.3.0](./nerdctl/v1.3.0/) |
| [nerdctl-v1.2.0](./nerdctl/v1.2.0/) |
| [nerdctl-v1.1.0](./nerdctl/v1.1.0/) |
| [nerdctl-v1.0.0](./nerdctl/v1.0.0/) |
| [nerdctl-v0.23.0](./nerdctl/v0.23.0/) |
| [nerdctl-v0.22.0](./nerdctl/v0.22.0/) |
| [nerdctl-v0.21.0](./nerdctl/v0.21.0/) |
| [nerdctl-v0.20.0](./nerdctl/v0.20.0/) |
| [nerdctl-v0.19.0](./nerdctl/v0.19.0/) |
| [nerdctl-v0.18.0](./nerdctl/v0.18.0/) |
| [nerdctl-v0.17.0](./nerdctl/v0.17.0/) |
| [nerdctl-v0.16.0](./nerdctl/v0.16.0/) |
| [nerdctl-v0.15.0](./nerdctl/v0.15.0/) |
| [nerdctl-v0.14.0](./nerdctl/v0.14.0/) |
| [nerdctl-v0.13.0](./nerdctl/v0.13.0/) |
| [nerdctl-v0.12.0](./nerdctl/v0.12.0/) |
| [nerdctl-v0.11.0](./nerdctl/v0.11.0/) |
| [nerdctl-v0.10.0](./nerdctl/v0.10.0/) |
| [nerdctl-v0.9.0](./nerdctl/v0.9.0/) |
| [nerdctl-v0.7.0-beta.0](./nerdctl/v0.7.0-beta.0/) |
| [nerdctl-v0.5.0](./nerdctl/v0.5.0/) |

### docker

| image |
|-----|
| [docker-v29.10.2](./docker/v29.10.2/) |
| [docker-v29.9.2-debian-13.7](./docker/v29.9.2-debian-13.7/) |
| [docker-v29.10.0](./docker/v29.10.0/) |
| [docker-v29.8.0-rc.1](./docker/v29.8.0-rc.1/) |
| [docker-v29.7.2](./docker/v29.7.2/) |
| [docker-v29.7.1](./docker/v29.7.1/) |
| [docker-v29.7.0](./docker/v29.7.0/) |
| [docker-v29.6.2](./docker/v29.6.2/) |
| [docker-v29.5.2](./docker/v29.5.2/) |
| [docker-v29.5.2-criu](./docker/v29.5.2-criu/) |
| [docker-v29.5.1](./docker/v29.5.1/) |
| [docker-v29.5.0](./docker/v29.5.0/) |
| [docker-v29.4.1](./docker/v29.4.1/) |
| [docker-v29.4.1-debian](./docker/v29.4.1-debian/) |
| [docker-v29.1.0](./docker/v29.1.0/) |
| [docker-v28.3.2](./docker/v28.3.2/) |
| [docker-v28.3.2-cron](./docker/v28.3.2-cron/) |
| [docker-v28.2.2](./docker/v28.2.2/) |
| [docker-v28.2.2-containerd-v2.1.0](./docker/v28.2.2-containerd-v2.1.0/) |
| [docker-v28.2.0](./docker/v28.2.0/) |
| [docker-v28.1.1](./docker/v28.1.1/) |
| [docker-v28.0.4](./docker/v28.0.4/) |
| [docker-v28.0.4-centos-stream9](./docker/v28.0.4-centos-stream9/) |
| [docker-v28.0.4-centos-stream9-runc-v1.2.5-debug](./docker/v28.0.4-centos-stream9-runc-v1.2.5-debug/) |
| [docker-v28.0.4-debug](./docker/v28.0.4-debug/) |
| [docker-v28.0.1](./docker/v28.0.1/) |
| [docker-v28.0.0](./docker/v28.0.0/) |
| [docker-v28.0.0-rc.1](./docker/v28.0.0-rc.1/) |
| [docker-v27.5.1](./docker/v27.5.1/) |
| [docker-v27.5.0](./docker/v27.5.0/) |
| [docker-v27.3.1](./docker/v27.3.1/) |
| [docker-v27.1.0](./docker/v27.1.0/) |
| [docker-v27.0.3](./docker/v27.0.3/) |
| [docker-v26.1.4](./docker/v26.1.4/) |
| [docker-v24.0.5](./docker/v24.0.5/) |
| [docker-v23.0.6](./docker/v23.0.6/) |
| [docker-v23.0.6-aufs](./docker/v23.0.6-aufs/) |
| [docker-v23.0.3](./docker/v23.0.3/) |
| [docker-v23.0.0](./docker/v23.0.0/) |
| [docker-v23.0.0-devicemapper](./docker/v23.0.0-devicemapper/) |
| [docker-v20.10.24](./docker/v20.10.24/) |
| [docker-v20.10.19](./docker/v20.10.19/) |
| [docker-v20.10.17](./docker/v20.10.17/) |
| [docker-v20.10.12](./docker/v20.10.12/) |
| [docker-v20.10.7](./docker/v20.10.7/) |
| [docker-v20.10.6](./docker/v20.10.6/) |
| [docker-v19.03.13](./docker/v19.03.13/) |
| [docker-v19.03.13-debug](./docker/v19.03.13-debug/) |
| [docker-v19.03.1](./docker/v19.03.1/) |
| [docker-v19.03.0](./docker/v19.03.0/) |
| [docker-v17.06.0](./docker/v17.06.0/) |
| [docker-v1.12.6](./docker/v1.12.6/) |
| [docker-v1.12.5](./docker/v1.12.5/) |
| [docker-v1.12.4](./docker/v1.12.4/) |
| [docker-v1.12.3](./docker/v1.12.3/) |
| [docker-v1.12.3-rc1](./docker/v1.12.3-rc1/) |
| [docker-v1.12.2](./docker/v1.12.2/) |
| [docker-v1.12.2-rc3](./docker/v1.12.2-rc3/) |
| [docker-v1.12.2-rc2](./docker/v1.12.2-rc2/) |
| [docker-v1.12.1](./docker/v1.12.1/) |
| [docker-v1.0.1](./docker/v1.0.1/) |
| [docker-v1.0.1-lxc](./docker/v1.0.1-lxc/) |
| [docker-v1.0.0](./docker/v1.0.0/) |
| [docker-v1.0.0-lxc](./docker/v1.0.0-lxc/) |
| [docker-v0.12.0](./docker/v0.12.0/) |
| [docker-v0.12.0-lxc](./docker/v0.12.0-lxc/) |
| [docker-v0.11.1](./docker/v0.11.1/) |
| [docker-v0.11.1-lxc](./docker/v0.11.1-lxc/) |
| [docker-v0.9.0](./docker/v0.9.0/) |
| [docker-v0.9.0-lxc](./docker/v0.9.0-lxc/) |
| [docker-v0.7.2](./docker/v0.7.2/) |
| [docker-v0.7.1](./docker/v0.7.1/) |

### firecracker

| image |
|-----|
| [firecracker-v1.16.1](./firecracker/v1.16.1/) |

### kata

| image |
|-----|
| [kata-v4.3.1](./kata/v4.3.1/) |

### bubblewrap

| image |
|-----|
| [bubblewrap-v0.13.1](./bubblewrap/v0.13.1/) |
| [bubblewrap-v0.8.0](./bubblewrap/v0.8.0/) |

### podman

| image |
|-----|
| [podman-v6.2.1](./podman/v6.2.1/) |
| [podman-v6.1.4](./podman/v6.1.4/) |
| [podman-v6.1.4-runc-v1.5.2](./podman/v6.1.4-runc-v1.5.2/) |
| [podman-v5.5.1](./podman/v5.5.1/) |
| [podman-v5.5.1-debug](./podman/v5.5.1-debug/) |
| [podman-v5.4.0](./podman/v5.4.0/) |
| [podman-v3.4.2](./podman/v3.4.2/) |

### cri-o

| image |
|-----|
| [cri-o-v1.20.9](./cri-o/v1.20.9/) |

### ingress-nginx

| image |
|-----|
| [ingress-nginx-v1.11.4](./ingress-nginx/v1.11.4/) |
| [ingress-nginx-v1.11.3](./ingress-nginx/v1.11.3/) |

### harbor

| image |
|-----|
| [harbor-v2.15.3](./harbor/v2.15.3/) |
| [harbor-v2.15.2](./harbor/v2.15.2/) |

### docker-compose

| image |
|-----|
| [docker-compose-v2.40.2](./docker-compose/v2.40.2/) |
| [docker-compose-v2.40.1](./docker-compose/v2.40.1/) |
| [docker-compose-v2.40.0](./docker-compose/v2.40.0/) |
| [docker-compose-v2.39.4](./docker-compose/v2.39.4/) |

### kubenertes

#### v1.37.2

| image | note |
|-----|------|
| [kubernetes-v1.37.2_containerd-v2.4.4_calico](./kubernetes/v1.37.2/containerd/v2.4.4/calico/default) | calico installed |
| [kubernetes-v1.37.2_containerd-v2.4.4_init](./kubernetes/v1.37.2/containerd/v2.4.4/init) | kubeadm init, without CNI |
| [kubernetes-v1.37.2_containerd-v2.4.4_base](./kubernetes/v1.37.2/containerd/v2.4.4/base) | k8s components installed |
| [kubernetes-v1.37.2_containerd-v2.4.1_calico](./kubernetes/v1.37.2/containerd/v2.4.1/calico/default) | calico installed |
| [kubernetes-v1.37.2_containerd-v2.4.1_init](./kubernetes/v1.37.2/containerd/v2.4.1/init) | kubeadm init, without CNI |
| [kubernetes-v1.37.2_containerd-v2.4.1_base](./kubernetes/v1.37.2/containerd/v2.4.1/base) | k8s components installed |

#### v1.36.4

| image | note |
|-----|------|
| [kubernetes-v1.36.4_containerd-v2.3.1_calico](./kubernetes/v1.36.4/containerd/v2.3.1/calico/default) | calico installed |
| [kubernetes-v1.36.4_containerd-v2.3.1_init](./kubernetes/v1.36.4/containerd/v2.3.1/init) | kubeadm init, without CNI |
| [kubernetes-v1.36.4_containerd-v2.3.1_base](./kubernetes/v1.36.4/containerd/v2.3.1/base) | k8s components installed |

#### v1.36.2

| image | note |
|-----|------|
| [kubernetes-v1.36.2_containerd-v2.3.0_calico](./kubernetes/v1.36.2/containerd/v2.3.0/calico/default) | calico installed |
| [kubernetes-v1.36.2_containerd-v2.3.0_init](./kubernetes/v1.36.2/containerd/v2.3.0/init) | kubeadm init, without CNI |
| [kubernetes-v1.36.2_containerd-v2.3.0_base](./kubernetes/v1.36.2/containerd/v2.3.0/base) | k8s components installed |

#### v1.35.1

| image | note |
|-----|------|
| [kubernetes-v1.35.1_containerd-v2.2.1_calico_debug](./kubernetes/v1.35.1/containerd/v2.2.1/calico/debug) | debug kubelet,containerd |

#### v1.35.0

| image | note |
|-----|------|
| [kubernetes-v1.35.0_containerd-v2.2.0_calico_nerdctl-v2.2.0](./kubernetes/v1.35.0/containerd/v2.2.0/calico/nerdctl-v2.2.0) | calico + nerdctl installed |
| [kubernetes-v1.35.0_containerd-v2.2.0_calico](./kubernetes/v1.35.0/containerd/v2.2.0/calico/default) | calico installed |
| [kubernetes-v1.35.0_containerd-v2.2.0_init](./kubernetes/v1.35.0/containerd/v2.2.0/init) | kubeadm init, without CNI |
| [kubernetes-v1.35.0_containerd-v2.2.0_base](./kubernetes/v1.35.0/containerd/v2.2.0/base) | k8s components installed |

#### v1.34.0

| image | note |
|-----|------|
| [kubernetes-v1.34.0_containerd-v2.1.4_cluster](./kubernetes/v1.34.0/containerd/v2.1.4/cluster) | master + worker cluster |
| [kubernetes-v1.34.0_containerd-v2.1.4_calico_nerdctl-v2.1.4](./kubernetes/v1.34.0/containerd/v2.1.4/calico/nerdctl-v2.1.4) | calico + nerdctl installed |
| [kubernetes-v1.34.0_containerd-v2.1.4_calico](./kubernetes/v1.34.0/containerd/v2.1.4/calico/default) | calico installed |
| [kubernetes-v1.34.0_containerd-v2.1.4_init](./kubernetes/v1.34.0/containerd/v2.1.4/init) | kubeadm init, without CNI |
| [kubernetes-v1.34.0_containerd-v2.1.4_base](./kubernetes/v1.34.0/containerd/v2.1.4/base) | k8s components installed |

#### v1.33.8

| image | note |
|-----|------|
| [kubernetes-v1.33.8_containerd-v2.2.1_calico_debug](./kubernetes/v1.33.8/containerd/v2.2.1/calico/debug) | debug kubelet,containerd |
| [kubernetes-v1.33.8_containerd-v2.2.1_calico](./kubernetes/v1.33.8/containerd/v2.2.1/calico/default) | calico installed |
| [kubernetes-v1.33.8_containerd-v2.2.1_init](./kubernetes/v1.33.8/containerd/v2.2.1/init) | kubeadm init, without CNI |
| [kubernetes-v1.33.8_containerd-v2.2.1_base](./kubernetes/v1.33.8/containerd/v2.2.1/base) | k8s components installed |

#### v1.33.7

| image | note |
|-----|------|
| [kubernetes-v1.33.7_containerd-v2.1.5_calico](./kubernetes/v1.33.7/containerd/v2.1.5/calico/default) | calico installed |
| [kubernetes-v1.33.7_containerd-v2.1.5_init](./kubernetes/v1.33.7/containerd/v2.1.5/init) | kubeadm init, without CNI |
| [kubernetes-v1.33.7_containerd-v2.1.5_base](./kubernetes/v1.33.7/containerd/v2.1.5/base) | k8s components installed |

#### v1.33.4

| image | note |
|-----|------|
| [kubernetes-v1.33.4_containerd-v2.1.4_calico](./kubernetes/v1.33.4/containerd/v2.1.4/calico/default) | calico installed |
| [kubernetes-v1.33.4_containerd-v2.1.4_init](./kubernetes/v1.33.4/containerd/v2.1.4/init) | kubeadm init, without CNI |
| [kubernetes-v1.33.4_containerd-v2.1.4_base](./kubernetes/v1.33.4/containerd/v2.1.4/base) | k8s components installed |

#### v1.33.3

| image | note |
|-----|------|
| [kubernetes-v1.33.3_containerd-v2.1.3_calico](./kubernetes/v1.33.3/containerd/v2.1.3/calico/default) | calico installed |
| [kubernetes-v1.33.3_containerd-v2.1.3_init](./kubernetes/v1.33.3/containerd/v2.1.3/init) | kubeadm init, without CNI |
| [kubernetes-v1.33.3_containerd-v2.1.3_base](./kubernetes/v1.33.3/containerd/v2.1.3/base) | k8s components installed |
| [kubernetes-v1.33.3_containerd-v2.1.2_calico](./kubernetes/v1.33.3/containerd/v2.1.2/calico/default) | kubeadm init, with calico |
| [kubernetes-v1.33.3_containerd-v2.1.2_init](./kubernetes/v1.33.3/containerd/v2.1.2/init) | kubeadm init, without CNI |
| [kubernetes-v1.33.3_containerd-v2.1.2_base](./kubernetes/v1.33.3/containerd/v2.1.2/base) | k8s components installed |
| [kubernetes-v1.33.3_containerd-v2.1.1_calico](./kubernetes/v1.33.3/containerd/v2.1.1/calico/default) | kubeadm init, with calico |
| [kubernetes-v1.33.3_containerd-v2.1.1_init](./kubernetes/v1.33.3/containerd/v2.1.1/init) | kubeadm init, without CNI |
| [kubernetes-v1.33.3_containerd-v2.1.1_base](./kubernetes/v1.33.3/containerd/v2.1.1/base) | k8s components installed |

#### v1.33.1

| image | note |
|-----|------|
| [kubernetes-v1.33.1_containerd-v2.1.0_calico_nerdctl-v2.1.1](./kubernetes/v1.33.1/containerd/v2.1.0/calico/nerdctl-v2.1.1) | calico + nerdctl installed |
| [kubernetes-v1.33.1_containerd-v2.1.0_calico_apparmor](./kubernetes/v1.33.1/containerd/v2.1.0/calico/apparmor) | calico + apparmor installed |
| [kubernetes-v1.33.1_containerd-v2.1.0_calico](./kubernetes/v1.33.1/containerd/v2.1.0/calico/default) | kubeadm init, with calico |
| [kubernetes-v1.33.1_containerd-v2.1.0_init](./kubernetes/v1.33.1/containerd/v2.1.0/init) | kubeadm init, without CNI |
| [kubernetes-v1.33.1_containerd-v2.1.0_base](./kubernetes/v1.33.1/containerd/v2.1.0/base) | k8s components installed |

#### v1.32.4

| image | note |
|-----|------|
| [kubernetes-v1.32.4_containerd-v2.0.4_calico_nerdctl-v2.0.4](./kubernetes/v1.32.4/containerd/v2.0.4/calico/nerdctl-v2.0.4) | calico + nerdctl installed |
| [kubernetes-v1.32.4_containerd-v2.0.4_calico](./kubernetes/v1.32.4/containerd/v2.0.4/calico/default) | calico installed |
| [kubernetes-v1.32.4_containerd-v2.0.4_init](./kubernetes/v1.32.4/containerd/v2.0.4/init) | kubeadm init, without CNI |
| [kubernetes-v1.32.4_containerd-v2.0.4_base](./kubernetes/v1.32.4/containerd/v2.0.4/base) | k8s components installed |

#### v1.32.3

| image | note |
|-----|------|
| [kubernetes-v1.32.3_containerd-v2.0.3_calico](./kubernetes/v1.32.3/containerd/v2.0.3/calico/default) | calico installed |
| [kubernetes-v1.32.3_containerd-v2.0.3_init](./kubernetes/v1.32.3/containerd/v2.0.3/init) | kubeadm init, without CNI |
| [kubernetes-v1.32.3_containerd-v2.0.3_base](./kubernetes/v1.32.3/containerd/v2.0.3/base) | k8s components installed |

#### v1.32.2

| image | note |
|-----|------|
| [kubernetes-v1.32.2_containerd-v2.0.4_init](./kubernetes/v1.32.2/containerd/v2.0.4/init) | kubeadm init, without CNI |
| [kubernetes-v1.32.2_containerd-v2.0.4_base](./kubernetes/v1.32.2/containerd/v2.0.4/base) | k8s components installed |
| [kubernetes-v1.32.2_containerd-v2.0.3_calico_nerdctl-v2.0.3](./kubernetes/v1.32.2/containerd/v2.0.3/calico/nerdctl-v2.0.3) | calico + nerdctl installed |
| [kubernetes-v1.32.2_containerd-v2.0.3_calico_debug](./kubernetes/v1.32.2/containerd/v2.0.3/calico/debug) | debug kubelet,containerd |
| [kubernetes-v1.32.2_containerd-v2.0.3_calico](./kubernetes/v1.32.2/containerd/v2.0.3/calico/default) | calico installed |
| [kubernetes-v1.32.2_containerd-v2.0.3_init](./kubernetes/v1.32.2/containerd/v2.0.3/init) | kubeadm init, without CNI |
| [kubernetes-v1.32.2_containerd-v2.0.3_base](./kubernetes/v1.32.2/containerd/v2.0.3/base) | k8s components installed |

#### v1.31.0

| image | note |
|-----|------|
| [kubernetes-v1.31.0_containerd-v1.7.18_calico](./kubernetes/v1.31.0/containerd/v1.7.18/calico/default/) | k8s v1.31.0 with calico |
| [kubernetes-v1.31.0_containerd-v1.7.18_init](./kubernetes/v1.31.0/containerd/v1.7.18/init/) | kubeadm init |
| [kubernetes-v1.31.0_containerd-v1.7.18_base](./kubernetes/v1.31.0/containerd/v1.7.18/base/) | k8s v1.31.0 components installed |

#### v1.30.0

| image | note |
|-----|------|
| [kubernetes-v1.30.0_containerd-v1.7.15_calico](./kubernetes/v1.30.0/containerd/v1.7.15/calico/default/) | k8s v1.30.0 with calico |
| [kubernetes-v1.30.0_containerd-v1.7.15_init](./kubernetes/v1.30.0/containerd/v1.7.15/init/) | kubeadm init |
| [kubernetes-v1.30.0_containerd-v1.7.15_base](./kubernetes/v1.30.0/containerd/v1.7.15/base/) | k8s v1.30.0 components installed |

#### v1.29.0

| image | note |
|-----|------|
| [kubernetes-v1.29.0_containerd-v1.7.1_calico](./kubernetes/v1.29.0/containerd/v1.7.1/calico/default/) | k8s v1.29.0 with calico |
| [kubernetes-v1.29.0_containerd-v1.7.1_init](./kubernetes/v1.29.0/containerd/v1.7.1/init/) | kubeadm init |
| [kubernetes-v1.29.0_containerd-v1.7.1_base](./kubernetes/v1.29.0/containerd/v1.7.1/base/) | k8s v1.29.0 components installed |

#### v1.28.0

| image | note |
|-----|------|
| [kubernetes-v1.28.0_containerd-v1.6.21_calico](./kubernetes/v1.28.0/containerd/v1.6.21/calico/default/) | k8s v1.28.0 with calico |
| [kubernetes-v1.28.0_containerd-v1.6.21_init](./kubernetes/v1.28.0/containerd/v1.6.21/init/) | kubeadm init |
| [kubernetes-v1.28.0_containerd-v1.6.21_base](./kubernetes/v1.28.0/containerd/v1.6.21/base/) | k8s v1.28.0 components installed |

#### v1.27.0

| image | note |
|-----|------|
| [kubernetes-v1.27.0_containerd-v1.6.19_calico](./kubernetes/v1.27.0/containerd/v1.6.19/calico/default/) | k8s v1.27.0 with calico |
| [kubernetes-v1.27.0_containerd-v1.6.19_init](./kubernetes/v1.27.0/containerd/v1.6.19/init/) | kubeadm init |
| [kubernetes-v1.27.0_containerd-v1.6.19_base](./kubernetes/v1.27.0/containerd/v1.6.19/base/) | k8s v1.27.0 components installed |

#### v1.26.0

| image | note |
|-----|------|
| [kubernetes-v1.26.0_containerd-v1.6.9_calico](./kubernetes/v1.26.0/containerd/v1.6.9/calico/default/) | k8s v1.26.0 with calico |
| [kubernetes-v1.26.0_containerd-v1.6.9_init](./kubernetes/v1.26.0/containerd/v1.6.9/init/) | kubeadm init |
| [kubernetes-v1.26.0_containerd-v1.6.9_base](./kubernetes/v1.26.0/containerd/v1.6.9/base/) | k8s v1.26.0 components installed |

#### v1.25.0

| image | note |
|-----|------|
| [kubernetes-v1.25.0_containerd-v1.6.7_calico](./kubernetes/v1.25.0/containerd/v1.6.7/calico/default/) | k8s v1.25.0 with calico |
| [kubernetes-v1.25.0_containerd-v1.6.7_init](./kubernetes/v1.25.0/containerd/v1.6.7/init/) | kubeadm init |
| [kubernetes-v1.25.0_containerd-v1.6.7_base](./kubernetes/v1.25.0/containerd/v1.6.7/base/) | k8s v1.25.0 components installed |

#### v1.24.0

| image | note |
|-----|------|
| [kubernetes-v1.24.0_containerd-v1.6.4_calico](./kubernetes/v1.24.0/containerd/v1.6.4/calico/default/) | calico installed |
| [kubernetes-v1.24.0_containerd-v1.6.4_init](./kubernetes/v1.24.0/containerd/v1.6.4/init/) | kubeadm init |
| [kubernetes-v1.24.0_containerd-v1.6.4_base](./kubernetes/v1.24.0/containerd/v1.6.4/base/) | k8s v1.24.0 components installed |

#### v1.23.0

| image | note |
|-----|------|
| [kubernetes-v1.23.0_containerd-v1.5.2_calico](./kubernetes/v1.23.0/containerd/v1.5.2/calico/default/) | calico installed, requires cgroup v1 |
| [kubernetes-v1.23.0_containerd-v1.5.2_init](./kubernetes/v1.23.0/containerd/v1.5.2/init/) | kubeadm init, requires cgroup v1 |
| [kubernetes-v1.23.0_containerd-v1.5.2_base](./kubernetes/v1.23.0/containerd/v1.5.2/base/) | k8s v1.23.0 components installed |

#### v1.22.0

| image | note |
|-----|------|
| [kubernetes-v1.22.0_containerd-v1.5.2_calico](./kubernetes/v1.22.0/containerd/v1.5.2/calico/default/) | calico installed, requires cgroup v1 |
| [kubernetes-v1.22.0_containerd-v1.5.2_init](./kubernetes/v1.22.0/containerd/v1.5.2/init/) | kubeadm init, requires cgroup v1 |
| [kubernetes-v1.22.0_containerd-v1.5.2_base](./kubernetes/v1.22.0/containerd/v1.5.2/base/) | k8s v1.22.0 components installed |

#### v1.21.1

| image | note |
|-----|------|
| [kubernetes-v1.21.1_containerd-v1.5.2_calico](./kubernetes/v1.21.1/containerd/v1.5.2/calico/default/) | calico installed, requires cgroup v1 (runc 1.0.0-rc95) |
| [kubernetes-v1.21.1_containerd-v1.5.2_init](./kubernetes/v1.21.1/containerd/v1.5.2/init/) | kubeadm init, requires cgroup v1 (runc 1.0.0-rc95) |
| [kubernetes-v1.21.1_containerd-v1.5.2_base](./kubernetes/v1.21.1/containerd/v1.5.2/base/) | k8s v1.21.1 + containerd v1.5.2 components installed (runc 1.0.0-rc95) |
| [kubernetes-v1.21.1_containerd-v1.5.1_calico](./kubernetes/v1.21.1/containerd/v1.5.1/calico/default/) | calico installed, requires cgroup v1 |
| [kubernetes-v1.21.1_containerd-v1.5.1_init](./kubernetes/v1.21.1/containerd/v1.5.1/init/) | kubeadm init, requires cgroup v1 |
| [kubernetes-v1.21.1_containerd-v1.5.1_base](./kubernetes/v1.21.1/containerd/v1.5.1/base/) | k8s v1.21.1 components installed |

#### v1.20.2

| image | note |
|-----|------|
| [kubernetes-v1.20.2_containerd-v1.4.0_calico](./kubernetes/v1.20.2/containerd/v1.4.0/calico/default/) | calico installed, requires cgroup v1 |
| [kubernetes-v1.20.2_containerd-v1.4.0_init](./kubernetes/v1.20.2/containerd/v1.4.0/init/) | kubeadm init, requires cgroup v1 |
| [kubernetes-v1.20.2_containerd-v1.4.0_base](./kubernetes/v1.20.2/containerd/v1.4.0/base/) | k8s v1.20.2 components installed |

#### v1.19.1

| image | note |
|-----|------|
| [kubernetes-v1.19.1_containerd-v1.4.0_calico](./kubernetes/v1.19.1/containerd/v1.4.0/calico/default/) | calico installed, requires cgroup v1 |
| [kubernetes-v1.19.1_containerd-v1.4.0_init](./kubernetes/v1.19.1/containerd/v1.4.0/init/) | kubeadm init, requires cgroup v1 |
| [kubernetes-v1.19.1_containerd-v1.4.0_base](./kubernetes/v1.19.1/containerd/v1.4.0/base/) | k8s v1.19.1 components installed |

#### v1.18.2

| image | note |
|-----|------|
| [kubernetes-v1.18.2-cluster](./kubernetes/v1.18.2/containerd/v1.3.3/cluster) | master + worker cluster, requires cgroup v1 |
| [kubernetes-v1.18.2_containerd-v1.3.3_calico](./kubernetes/v1.18.2/containerd/v1.3.3/calico/default/) | calico installed, requires cgroup v1 |
| [kubernetes-v1.18.2_containerd-v1.3.3_init](./kubernetes/v1.18.2/containerd/v1.3.3/init/) | kubeadm init, requires cgroup v1 |
| [kubernetes-v1.18.2_containerd-v1.3.3_base](./kubernetes/v1.18.2/containerd/v1.3.3/base/) | k8s v1.18.2 components installed |

### nvidia-container-toolkit

| image |
|-----|
| [kubernetes-v1.35.1_containerd-v2.2.1_base](./kubernetes/v1.35.1/containerd/v2.2.1/base) | k8s components installed |
| [kubernetes-v1.35.1_containerd-v2.2.1_calico](./kubernetes/v1.35.1/containerd/v2.2.1/calico/default) | calico installed |
| [kubernetes-v1.35.1_containerd-v2.2.1_init](./kubernetes/v1.35.1/containerd/v2.2.1/init) | kubeadm init, without CNI |
| [nvidia-container-toolkit-v1.20.2](./nvidia-container-toolkit/v1.20.2/) |
| [nvidia-container-toolkit-v1.20.2-docker-v29.1.0](./nvidia-container-toolkit/v1.20.2-docker-v29.1.0/) |
| [nvidia-container-toolkit-v1.20.1](./nvidia-container-toolkit/v1.20.1/) |
| [nvidia-container-toolkit-v1.19.0](./nvidia-container-toolkit/v1.19.0/) |
| [nvidia-container-toolkit-v1.17.8](./nvidia-container-toolkit/v1.17.8/) |
| [nvidia-container-toolkit-v1.17.7](./nvidia-container-toolkit/v1.17.7/) |
| [nvidia-container-toolkit-v1.17.6](./nvidia-container-toolkit/v1.17.6/) |
| [nvidia-container-toolkit-v1.17.6-debug](./nvidia-container-toolkit/v1.17.6-debug/) |
| [nvidia-container-toolkit-v1.17.6-docker-v27.5.1](./nvidia-container-toolkit/v1.17.6-docker-v27.5.1/) |
| [nvidia-container-toolkit-v1.17.6-docker-v28.0.0-rc.1](./nvidia-container-toolkit/v1.17.6-docker-v28.0.0-rc.1/) |
| [nvidia-container-toolkit-v1.17.6-podman-v5.5.1](./nvidia-container-toolkit/v1.17.6-podman-v5.5.1/) |
| [nvidia-container-toolkit-v1.17.6-runc-v1.3.0-rc.2](./nvidia-container-toolkit/v1.17.6-runc-v1.3.0-rc.2/) |
| [nvidia-container-toolkit-v1.17.5](./nvidia-container-toolkit/v1.17.5/) |
| [nvidia-container-toolkit-v1.17.4](./nvidia-container-toolkit/v1.17.4/) |
| [nvidia-container-toolkit-v1.17.3](./nvidia-container-toolkit/v1.17.3/) |
| [nvidia-container-toolkit-v1.17.2](./nvidia-container-toolkit/v1.17.2/) |
| [nvidia-container-toolkit-v1.17.1](./nvidia-container-toolkit/v1.17.1/) |
| [nvidia-container-toolkit-v1.17.0](./nvidia-container-toolkit/v1.17.0/) |
| [nvidia-container-toolkit-v1.17.0-rc.2](./nvidia-container-toolkit/v1.17.0-rc.2/) |
| [nvidia-container-toolkit-v1.17.0-rc.1](./nvidia-container-toolkit/v1.17.0-rc.1/) |
| [nvidia-container-toolkit-v1.16.2](./nvidia-container-toolkit/v1.16.2/) |
| [nvidia-container-toolkit-v1.16.1](./nvidia-container-toolkit/v1.16.1/) |
| [nvidia-container-toolkit-v1.16.0](./nvidia-container-toolkit/v1.16.0/) |
| [nvidia-container-toolkit-v1.14.0](./nvidia-container-toolkit/v1.14.0/) |
| [nvidia-container-toolkit-v1.13.0](./nvidia-container-toolkit/v1.13.0/) |
| [nvidia-container-toolkit-v1.12.0](./nvidia-container-toolkit/v1.12.0/) |
| [nvidia-container-toolkit-v1.10.0](./nvidia-container-toolkit/v1.10.0/) |

### nvidia-driver

| image | note |
|-----|-----|
| [nvidia-driver-580.105.08](./nvidia-driver/580.105.08/) | unmodified open kernel modules for kernel 6.8.0-101-generic |

### kernel

| image | note |
|-----|-----|
| [debian-12/6.1.0-50](./kernel/debian-12/6.1.0-50/) | Builder v2 pure kernel bundle (`+ -dbg`): Debian 12 `6.1.0-50-amd64` (`6.1.176-1`) |
| [ubuntu-24.04/6.8.0-146](./kernel/ubuntu-24.04/6.8.0-146/) | Builder v2 pure kernel bundle (`+ -dbg`): Ubuntu 24.04 `6.8.0-146-generic` (`6.8.0-146.146`, CVE-2026-52910 fix) |
| [ubuntu-24.04/6.8.0-142](./kernel/ubuntu-24.04/6.8.0-142/) | Builder v2 pure kernel bundle (`+ -dbg`): Ubuntu 24.04 `6.8.0-142-generic` (`6.8.0-142.142`, pre-CVE-2026-52910 fix) |
