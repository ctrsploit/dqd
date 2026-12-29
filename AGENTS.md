# AGENTS Guide (`dqd`)
This file defines repository-specific rules for autonomous coding agents.
## 1) Repository overview
- Build orchestration is centralized in `Makefile`.
- CI workflow is `.github/workflows/make.yml`.
- Repository-local skills live in `.agents/skills/` (the single physical source; `.claude/skills`, `.codex/skills`, and `.opencode/skills` are symlinks to it, and `CLAUDE.md` is a symlink to this file):
  - `.agents/skills/dqd-use/SKILL.md` for operating existing environments with the `dqd` CLI.
  - `.agents/skills/dqd-dev/SKILL.md` for developing dqd, migrating environments, authoring v2 environments, and changing ports/CI/build logic.
  - `.agents/skills/dqd-verify/SKILL.md` for filling `<!-- VERIFY -->` placeholders in README files with live runtime output.
- Go modules and Builder v2 components:
  - `builder/spec/`: Core v2.0 `vm-manifest.json` and `kernel-meta.json` contract (zero external dependencies).
  - `builder/`: rootless streaming Builder v2 engine (`dqd-builder`, `dqd-tar2ext4`, `internal/exporter` BIOS/UEFI whole-disk exporter, `Dockerfile.builder`, `test/verify_*.sh`).
  - `runtime/`: v2 QEMU launcher (`dqd-launch`), static `micro-initramfs` (`dqd-init`), and optional `virtio-serial` guest agent (`dqd-agent`).
  - `cli/`: standalone Go `dqd` CLI (Docker-style 3-tier commands + unprivileged container-forwarded `dqd kernel` and `dqd builder`; must stay free of build toolchains and CGo).
  - `dqd/v2/` (`ghcr.io/ctrsploit/dqd:ctr_v2.*`) and `dqd/v2-builder/` (`ghcr.io/ctrsploit/dqd-builder:ctr_v2.*`): multi-arch v2 runtime and unprivileged builder container definitions.
  - `script/v2_build.sh`: Makefile bridge for `BUILDER=v2` (`vm`, `dqd`, `push-dqd`).
- Versioned environment directories include:
  - `ubuntu/24.04` (`BUILDER=v2`)
  - `runc/v1.5.2` (`BUILDER=v2`), `runc/v1.2.5` (v1)
  - `docker/v29.4.1` (`BUILDER=v2`)
  - `containerd/v2.0.3`
  - `dqd/v0.4.0` (v1 runtime), `dqd/v2` (v2 runtime), `dqd/v2-builder` (v2 builder)
  - `kubernetes/v1.34.0/containerd/v2.1.4/{base,cluster}` (`BUILDER=v2`)
- Standard environment layout: `<ENV>/.env`, `Dockerfile`, `docker-compose.yml`, `docker-compose.kvm.yml`, `ssh`, `README.md` (no `docker_archive`-specific `docker-compose.swr-mirror.yml` or `scp` files).
- Use `ENV=<env-path>` (not `DIR=<env-path>`) in docs and commands; use registry `ghcr.io/ctrsploit` and base on `dqd` images (never `docker_archive`).
- Leave `<!-- VERIFY -->` placeholders in environment `README.md` runtime outputs until CI builds the image (then fill via `dqd-verify`).
- Every environment loads config from `<ENV>/.env` (`BUILDER=v1` when omitted for legacy environments; **new environments default to `BUILDER=v2`** unless explicitly exempted with `# V1_LEGACY_OK: <reason>`).
- Governance, smoke, and README helpers: `script/v2_audit.py` (`stats`, `impact`, `check-new-v2`, `check-reuse`, `validate-bundle`; tests: `script/test_v2_audit.py`), `script/ci_smoke.sh` (pre-push KVM/offline smoke gate; tests: `script/test_ci_smoke.py`), and `script/readme_verify.py` (`<!-- VERIFY -->` capture helper; tests: `script/test_readme_verify.py`).
- Generated artifacts: `<ENV>/vm.qcow2` (v1, gitignored by `*.qcow2`) and `<ENV>/.v2-{bundle,oci,work}` (v2, gitignored).
- Run commands from repository root unless explicitly documented otherwise.
## 2) Canonical build/lint/test commands
### 2.1 Discovery and preflight
```bash
make help
make env ENV=<env-path>
```
Examples:
```bash
make env ENV=ubuntu/24.04
make env ENV=containerd/v2.0.3
make env ENV=kubernetes/v1.32.2/containerd/v2.0.3/base
```
### 2.2 Build targets
```bash
make ctr ENV=<env-path>
make vm ENV=<env-path>
make dqd ENV=<env-path>
make smoke ENV=<env-path>
make dbg ENV=<env-path>
make all ENV=<env-path>
```
Intent:
- `ctr`: build container image for selected env (`build.sh` if present; passes `REGISTRY`/`NAMESPACE` build-args for `BUILDER=v2`).
- `vm`: v1 converts image to `vm.qcow2` + sparsifies; v2 compiles rootless `.v2-bundle/` offline via `dqd-builder` (`--network=none --cap-drop=ALL`).
- `dqd`: v1 packages `vm.qcow2` onto `dqd/workspace`; v2 packs a deterministic multi-layer OCI layout (`.v2-oci/`) onto `DQD_V2_RUNTIME_IMAGE`.
- `smoke`: runs pre-push validation via `script/ci_smoke.sh` (static manifest/SHA256/OCI checks + KVM boot readiness when `/dev/kvm` is available, or graceful offline degradation without `/dev/kvm`; disable with `CI_SMOKE_ENABLE=0`).
- `dbg`: v1 debug flow with `nokaslr` kernel argument (v2 environments use runtime `dqd up --gdb --cmdline nokaslr` instead).
- `all`: run `env check-ssh-ports clean ctr vm dqd smoke push post-clean generate_ssh_config`.
### 2.3 Push and cleanup helpers
```bash
make push-ctr ENV=<env-path>
make push-dqd ENV=<env-path>
make push ENV=<env-path>
make clean ENV=<env-path>
make post-clean ENV=<env-path>
make generate_ssh_config
make check-ssh-ports
```
Notes:
- `push` depends on `push-ctr` and `push-dqd` (for `BUILDER=v2`, `push-dqd` uses `dqd-builder push` with cross-repo blob mount).
- `clean` removes `<ENV>/vm.qcow2` and `<ENV>/.v2-{bundle,oci,work}`.
- `post-clean` removes `<ENV>/1` after `clean`.
- `check-ssh-ports` verifies SSH host ports are unique across all environments.

### 2.3.1 CLI and catalog helpers
```bash
make cli               # build the Go dqd CLI into bin/dqd (embeds a config snapshot)
make generate-catalog  # regenerate catalog.json from the checkout
make check-catalog     # fail when committed catalog.json is stale
```
Notes:
- The Go CLI source is the `cli/` module (standalone operation; see `README.md` → "Standalone CLI (Go)"); it is installable via `go install github.com/ctrsploit/dqd/cli/cmd/dqd@latest`.
- `catalog.json` AND the embedded snapshot (`cli/internal/embedded/live/{index.json,tree.json}`, generated text) are committed like `ssh_config/config`; `make generate-catalog` regenerates both in the same change that touches environment files, `make check-catalog` verifies both.
- Release binaries are built from `cli-v*` tags via `.github/workflows/cli-release.yml`.
### 2.4 CI entrypoint
```bash
make ci ENV=<env-path>
```
Behavior:
- default: if `CI_MAKE_TARGETS` is unset, CI runs `all`.
- scoped: if `CI_MAKE_TARGETS` is set, CI runs only those targets.
Examples:
```bash
make ci ENV=containerd/v2.0.3
make ci ENV=containerd/v2.0.3 CI_MAKE_TARGETS="ctr"
make ci ENV=runc/v1.2.5 CI_MAKE_TARGETS="clean ctr"
```
### 2.5 Testing (Go modules and environment targets)
Go unit tests cover all four in-tree Go modules:
```bash
(cd builder/spec && go test ./...)
(cd builder && go test ./...)
(cd runtime && go test ./...)
(cd cli && go test ./...)
```
Optional E2E verification scripts for Builder v2 live under `builder/test/verify_*.sh` (for example `verify_m6.sh`, `verify_m7.sh`, `verify_m8.sh`).

For individual environment changes, use `make ci` with one narrow target:
```bash
make ci ENV=<env-path> CI_MAKE_TARGETS="<single-target>"
```
Typical single checks:
- build-only: `CI_MAKE_TARGETS="ctr"`
- vm-only: `CI_MAKE_TARGETS="vm"` (requires built image)
- dqd-only: `CI_MAKE_TARGETS="dqd"` (requires `<ENV>/vm.qcow2` or `<ENV>/.v2-bundle`)
- cleanup-only: `CI_MAKE_TARGETS="clean"`
### 2.6 Lint/format status
Current repository state:
- no `make lint` target
- no `make fmt` target
- Go code uses standard `gofmt` / `go vet` / `go test`
Agent policy:
- do not invent non-existent `make` targets
- validate using the smallest real target plus relevant `go test` packages and `make check-catalog check-ssh-ports`
Optional syntax checks:
```bash
bash -n kubernetes/v1.32.2/containerd/v2.0.3/base/build.sh
bash -n kubernetes/v1.32.2/containerd/v2.0.3/base/pull.sh
sh -n dqd/v0.4.0/start.sh
```
## 3) Runtime commands (docker compose)
```bash
docker compose -f ubuntu/24.04/docker-compose.yml up -d
docker compose -f runc/v1.2.5/docker-compose.yml up -d
docker compose -f containerd/v2.0.3/docker-compose.yml up -d
docker compose -f containerd/v2.0.3/docker-compose.yml -f containerd/v2.0.3/docker-compose.kvm.yml up -d
```
Guideline:
- use `*.kvm.yml` only when `/dev/kvm` exists on host.
### 3.1 SSH port allocation
- The SSH host port source of truth is each `<ENV>/docker-compose.yml` mapping to container port 22.
- SSH host ports must be globally unique across all environments in this repository.
- Before adding or changing a port, run:
```bash
make check-ssh-ports
```
- When migrating from `docker_archive`, preserve the original port unless it conflicts with an existing dqd environment.
- If the candidate port is only occupied by a local host process, treat that as a runtime issue and do not change versioned repo config solely for the local process.
- If the candidate conflicts with another dqd environment, choose the nearest free port in the same family/range instead of crossing into another component's range.
- Keep `<ENV>/docker-compose.yml`, `<ENV>/ssh`, `ssh_config/config`, and README examples synchronized after a port change; `make generate_ssh_config` checks uniqueness before generating SSH config.

Port design conventions:
- Ubuntu: `YY040`, for example `16.04 -> 16040`, `22.04 -> 22040`; variants use nearby ports such as `+1`.
- Debian: `major000`, for example `11.0 -> 11000`, `12.0 -> 12000`.
- CentOS: `1<major>000`, for example `8 -> 18000`, `stream9 -> 19000`.
- containerd: encode major/minor/patch, for example `v2.0.3 -> 20300`, `v2.2.1 -> 22100`; variants use nearby ports.
- Docker: encode major/minor/patch compactly, for example `v20.10.12 -> 21012`, `v29.4.1 -> 29410`; preserve archive ports when uncertain.
- Kubernetes: encode the Kubernetes version/stack, then use role offsets such as `init`, `calico +2`, `debug +4`.
- CVE/vul: prefer the CVE numeric suffix, for example `CVE-2026-43284 -> 43284`; for four-digit suffixes use a year/category prefix such as `CVE-2022-0847 -> 20847`.
## 4) Code style and engineering conventions
### 4.1 Imports/includes/structure
- Shell: keep constants and setup near the top.
- Shell: define helper functions before script entrypoint.
- Dockerfile: group `ARG` blocks (config first, derived/internal next).
- Makefile: reuse shared `define` blocks (`require_env`, `load_env`).
- Keep one responsibility per target/function where practical.
### 4.2 Formatting
- Shell scripts: prefer 4-space indentation in function blocks.
- Makefile recipes: hard tabs only.
- Dockerfile: group related operations for readability.
- Avoid trailing whitespace and mixed indentation.
- Use line continuations for long pipelines/commands.
### 4.3 Types and data handling
- Treat shell env vars as untrusted input.
- Validate required variables before use.
- Use explicit defaults for optional vars (`${VAR:-}`).
- Quote expansions unless deliberate splitting/globbing is required.
- Prefer local variables inside shell functions.
### 4.4 Naming conventions
- Environment variables/constants: `UPPER_SNAKE_CASE`.
- Shell functions: `snake_case`.
- Make targets: short imperative names (`ctr`, `vm`, `dqd`, `clean`).
- Keep versioned path format `name/vX.Y.Z`.
### 4.5 Error handling and robustness
- Prefer strict mode in bash scripts: `set -euo pipefail`.
- Fail fast with clear error messages for missing files/inputs.
- Use `|| true` only for intentionally non-critical operations.
- Include variable/path context in error messages when possible.
### 4.6 Dockerfile rules
- Pin versions with `ARG` and explicit URLs.
- Keep external artifact URLs readable and traceable.
- Clean package manager caches in the same layer.
- Use meaningful stage names (for example `prerequisite`, `install_kube`).
- Minimize layers when it improves reproducibility/readability.
### 4.7 Makefile rules
- Keep `help` output aligned with real behavior.
- Ensure targets that need env use `ENV` validation.
- Keep dependencies explicit and deterministic.
- Do not silently change image tag naming conventions.
## 5) CI workflow conventions
- Workflow file: `.github/workflows/make.yml` (dependency resolver: `script/ci_dag.py`, unit tests: `script/test_ci_dag.py`).
- Triggers:
  - `push` to `main` when `**/.env` changes
  - `workflow_dispatch` with optional `base_sha` and `head_sha`
- CI detects `VERSION=` changes in `.env` files, derives intra-PR dependencies from `.env` (`V2_PARENT_ENV`, `V2_KERNEL_ENV`, `V2_SHARED_DATA_ENV`, `CI_DQD_BUILDER`), `Dockerfile` (`FROM` / `COPY --from`), and `dqd/v2`, and executes topological waves (`wave-0`..`wave-7`) so dependent image chains can merge and build in one PR while independent targets in the same wave run in parallel.
- Preserve selective-build and DAG-wave behavior when editing workflow logic; validate resolver, governance, smoke, and README helper changes with:
  ```bash
  python3 -m unittest -v script/test_ci_dag.py script/test_v2_audit.py script/test_ci_smoke.py script/test_readme_verify.py
  ```
- **PR batching rule**: Keep unrelated environments in separate PRs. A tightly-coupled dependency chain (such as `kernel/` + `vul/` or Kubernetes `base` → `init` → `calico`) may merge in a single PR when it fits within the 8-wave DAG limit (`python3 script/ci_dag.py ...`); keep single-PR batches small and focused so CI failures stay isolated.
- **New-environment v2 default & runtime baseline**: All newly added environments default to `BUILDER=v2` (with `V2_ENABLE_AGENT=true` on bootable VMs) and align on the repository `DQD_V2_RUNTIME_IMAGE` baseline in `Makefile`. Historical exceptions that must remain on v1 require an explicit `# V1_LEGACY_OK: <reason>` comment in `<ENV>/.env`. Validate with `python3 script/v2_audit.py check-new-v2` and `python3 script/v2_audit.py check-reuse --env <env-path>`.
## 6) Cursor/Copilot rule integration
Checked locations:
- `.cursorrules`
- `.cursor/rules/`
- `.github/copilot-instructions.md`
Current status:
- no Cursor rules detected
- no Copilot instructions detected
If these files are added later:
- merge their constraints into this guide
- treat repository-local rule files as higher priority than generic defaults
## 7) Agent checklist
- Read `Makefile` and target `<ENV>/.env` before changing build logic.
- Run `make env ENV=<env-path>` as env-specific preflight.
- Run the narrowest validating command for changed scope.
- Run `make check-ssh-ports` after adding or changing an SSH port mapping.
- Run `make generate-catalog` and `make check-catalog` whenever environment files change.
- Keep docs/examples synchronized with actual behavior.
- Never commit generated artifacts (for example `*.qcow2` or `.v2-{bundle,oci,work}`).
- Preserve existing image/tag naming unless explicitly requested.
- If you add or change targets, update `make help` text accordingly.
