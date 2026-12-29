---
name: dqd-use
description: "Use when operating existing dqd environments with the runtime CLI: listing environments, showing running/stopped environments, inspecting image/SSH/v2 override details, starting/stopping/removing environments, waiting for readiness, running commands or copying files, viewing serial logs, managing v2 snapshots, kernel bundles, GDB sessions, or exporting standalone BIOS/UEFI disks."
---

# dqd Use

Use this skill for operating dqd environments and user-facing v2 workflows (kernel bundles, snapshots, GDB, standalone image builds/exports) via the `dqd` CLI. Do not use it for modifying repository environments, migrating from `docker_archive`, assigning ports, or changing `Makefile`/CI config; use `dqd-dev` and `Makefile` for those tasks.

## CLI First

The `dqd` command is the Go CLI (`cli/`, built into `bin/dqd` by `make cli`). It works both inside a checkout and standalone (it embeds a config snapshot of all environments). The legacy bash CLI lives at `bin/dqd-sh` — deprecated, avoid it.

```bash
# Common Commands
dqd list [prefix] [--all] [--v2] [--search <q>] [--json]
dqd up <env-path> [-w|--wait] [--kvm=true|false] [--kernel <ref>] [--cmdline <args>] [--gdb] [--gdb-wait]
dqd ready <env-path> [--timeout 5m]
dqd ssh <env-path> [command...]
dqd scp [-r] <local> <env>:<remote> | <env>:<remote> <local>
dqd ps [prefix] [-a|--all] [--json]
dqd down <env-path>

# Management Commands (v2)
dqd snapshot save|restore|list|rm <env-path> [name]
dqd kernel import|extract|pack|list|inspect|rm ...
dqd builder prebuild|vm|export|validate ...

# Additional Runtime Commands
dqd info <env-path> [--json]
dqd start <env-path>
dqd stop <env-path>
dqd logs <env-path> [-f] [-n <lines>] [--service <name>]
dqd gdb <env-path> [--vmlinux <path>] [--print-cmd]
dqd update [--check]
dqd version
```

If `dqd` is not in `PATH`, install it (no checkout needed):

```bash
go install github.com/ctrsploit/dqd/cli/cmd/dqd@latest
rehash
```

From a checkout you can also build and run it directly:

```bash
make cli          # builds bin/dqd
./bin/dqd list
./bin/dqd info ubuntu/24.04
```

(`script/install_cli.sh` and `bin/dqd-sh` are deprecated.)

## Command Semantics

- `dqd list` (`ls`): per-component summary (component, env count). `dqd list <component-or-prefix>` (trailing `/` tolerated) expands to grouped paths (`(v2)` marks Builder v2 envs, `(build-only)` marks envs without a compose file). Supports `--all`, `--v2`, `--search <substring>`, `--remote`, and `--json`. Resolves the catalog from local checkout `./catalog.json` (when inside a matching checkout) → TTL-cached remote catalog (auto-refreshed via ETag every `1h`, override with `DQD_CATALOG_TTL`) → embedded snapshot fallback, printing a stderr notice whenever remote checks are skipped or unreachable.
- **Checking environment existence (no false negatives)**: Before concluding an environment does **not** exist (e.g., "no dedicated `vul/cve-...` environment"), always verify against upstream via `dqd list --remote --search <keyword>` (or run `dqd update` first) — **never** pass `--no-update` for negative existence checks. If offline, qualify the conclusion with the snapshot commit shown by `dqd version` / stderr.
- `dqd up <env>`: create and start containers (`docker compose up -d`). Auto-enables `docker-compose.kvm.yml` when `/dev/kvm` exists; override with `--kvm=true|false`. Pass `-w`/`--wait` (`--wait-timeout`) to block until ready (supports multi-node clusters). For v2 envs, supports runtime kernel swap (`--kernel <cached-name|host-dir|oci-ref>`), extra kernel parameters (`--cmdline`), and QEMU GDB stub (`--gdb`, `--gdb-wait`).
- `dqd ready <env>`: wait until the environment (or every node in a multi-node cluster) is ready via `dqd-agent` (when enabled) or SSH fallback.
- `dqd ssh <env> [command...]`: interactive shell or non-interactive command execution; flags after `<env>` are passed verbatim to the remote command and remote exit codes are propagated without wrapper stderr noise. Uses `dqd-agent` automatically when enabled (set `DQD_NO_AGENT=1` to force SSH).
- `dqd scp [-r] <src> <dst>`: copy files or directories to/from a running environment (`<env>:<path>` marks the VM side). Uses `dqd-agent` when enabled and falls back to SFTP over SSH.
- `dqd ps [prefix]`: show running dqd environments; pass `-a`/`--all` to include stopped containers, `--json` for structured output.
- `dqd stop <env>` / `dqd start <env>`: stop containers while preserving container and writable disk state, then start them again without recreating containers.
- `dqd down <env>`: stop, remove containers, and clear active writable disk state (saved `dqd snapshot` images remain intact).
- `dqd logs <env>`: show QEMU serial console and runtime logs (`-f`/`--follow`, `-n`/`--tail`, `--service` for clusters).
- `dqd info <env>`: show image, builder version, ssh alias, compose project, ports, active v2 kernel/cmdline/GDB overrides, saved snapshots, and live running/stopped status (`--json` supported).
- `dqd gdb <env>`: resolve `vmlinux` (from active `--kernel` override or `--vmlinux`) and attach host `gdb` to the running VM's QEMU GDB stub (`--print-cmd` prints the command without launching).
- `dqd snapshot save|restore|list|rm`: save/restore/list/remove named snapshots of a v2 environment's writable disk (`save` supports `--no-start`, `list` supports `--json`, `ls`/`remove` aliases exist).
- `dqd kernel import|extract|pack|list|inspect|rm`: manage local v2 Kernel Bundles cached under `$DQD_CACHE/kernels/` using the unprivileged `dqd-builder` container (`list`/`inspect` support `--json`). Cached names can be passed directly to `dqd up --kernel <name>`.
- `dqd builder prebuild|vm|export|validate`: render declarative base Dockerfiles (`prebuild`), compile a container image into a v2 VM image (`vm`), export a v2 VM image/bundle to a standalone BIOS/UEFI bootable `qcow2`/`raw` disk (`export`), or validate a v2 bundle (`validate`) — all unprivileged and offline (`--network=none --cap-drop=ALL`) via `dqd-builder`.
- `dqd update`: fetch the remote catalog, update the local catalog cache (`catalog-remote.json`, consumed by `list`, `ps`, and completions), and re-fetch remote-cached environments; `--check` only reports differences from the embedded snapshot.

Environment arguments resolve in order: local directory (repo/dev mode) → remote cache → embedded snapshot → remote fetch.

## Direct Fallback

Use direct compose commands only when debugging the CLI or when explicitly requested:

```bash
docker compose -f <env-path>/docker-compose.yml config
docker compose -f <env-path>/docker-compose.yml up -d
docker compose -f <env-path>/docker-compose.yml -f <env-path>/docker-compose.kvm.yml up -d
```

Only use `docker-compose.kvm.yml` directly when `/dev/kvm` exists.

## Runtime Notes

- `dqd kernel` and `dqd builder` run inside the unprivileged `ghcr.io/ctrsploit/dqd-builder` container (override with `--builder-image` or `DQD_BUILDER_IMAGE`); repository-wide environment builds and CI orchestration still live in `Makefile`.
- The source of truth for SSH ports is `<env>/docker-compose.yml`.
- A local process occupying a configured SSH port is a runtime issue; do not change repository port config solely for that.
- Remote-update prompts never block non-interactive runs; `--no-update` disables remote checks for offline use (emitting a stderr staleness notice on `dqd list`), so do not pass `--no-update` when verifying whether an environment exists upstream.
- When environment files change, regenerate and commit `catalog.json` + `cli/internal/embedded/live/` via `make generate-catalog` (CI gate: `make check-catalog`).
