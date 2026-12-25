# CLAUDE.md (`dqd`)

Repository for containerized Linux environments used in security research and debugging.

## Skills

This repository has three project skills. Load them when relevant:

- **dqd-dev** — Developing dqd itself: migrating environments from `docker_archive`, editing Makefile/CI, assigning SSH ports, updating README/ssh_config. Load for any repository changes.
- **dqd-use** — Operating existing environments with the `dqd` CLI. Load for `dqd up`/`dqd ssh`/`dqd list` workflows.
- **dqd-verify** — Filling in `<!-- VERIFY -->` placeholders in README files with live runtime output. Load when asked to "验证版本" or update README outputs.

Skills live in `.agents/skills/<name>/SKILL.md` (the single physical source, following the Agent Skills open standard). `.claude/skills`, `.codex/skills`, and `.opencode/skills` are symlinks for cross-tool compatibility.

## Build & Verification Commands

```bash
make help                          # list all targets
make env ENV=<env-path>            # preflight
make ctr ENV=<env-path>            # build container image
make vm ENV=<env-path>             # v1: vm.qcow2; v2 (BUILDER=v2): rootless .v2-bundle
make dqd ENV=<env-path>            # v1: package vm.qcow2; v2: deterministic multi-layer OCI
make all ENV=<env-path>            # full pipeline
make ci ENV=<env-path>             # CI entrypoint
make cli                           # build bin/dqd (refreshes embedded snapshot)
make generate-catalog              # refresh catalog.json + embedded CLI snapshot
make check-catalog                 # verify catalog.json + embedded CLI snapshot
make check-ssh-ports               # verify SSH port uniqueness & ssh_config consistency
```

Go unit tests (when modifying `builder/`, `runtime/`, or `cli/`):

```bash
(cd builder/spec && go test ./...) && (cd builder && go test ./...) && (cd runtime && go test ./...) && (cd cli && go test ./...)
```

## Key Conventions

- Every environment: `<ENV>/.env`, `Dockerfile`, `docker-compose.yml`, `docker-compose.kvm.yml`, `ssh`, `README.md`
- Set `BUILDER=v2` in `<ENV>/.env` for rootless Builder v2 environments (see `.agents/skills/dqd-dev/SKILL.md` for `V2_*` keys); omit for legacy `d2vm` (v1)
- Use `ENV=<env-path>`, not `DIR=<env-path>`, in docs and commands
- SSH ports must be globally unique across all environments
- Regenerate and commit `catalog.json` + `cli/internal/embedded/live/` via `make generate-catalog` whenever environment files change
- Keep `cli/go.mod` free of build toolchains or CGo dependencies (`dqd kernel` and `dqd builder` forward to `ghcr.io/ctrsploit/dqd-builder`)
- No `docker-compose.swr-mirror.yml` or `scp` files (docker_archive-specific)
- README runtime output uses `<!-- VERIFY -->` placeholders until CI builds the image
- Image registry: `ghcr.io/ctrsploit` (not `ssst0n3/docker_archive`)
- Base images reference dqd images, never docker_archive as base

See `AGENTS.md` for detailed conventions, port design rules, and CI workflow docs.
