#!/usr/bin/env bash
# End-to-end real-VM verification suite for M7 (M7-AC-1 & M7-AC-2):
#   - Simulates a standalone `go install` user (empty CWD, NO repo checkout,
#     isolated DQD_CACHE/DQD_CONFIG, Docker-only host).
#   - Verifies Docker-style 3-group CLI hierarchy, --json output, trailing-slash
#     normalization, `dqd ssh` interspersed flags + exact exit code propagation,
#     `dqd logs`, `dqd up -w/--wait`, `dqd info` running/stopped/override state,
#     `dqd kernel` (extract/import/list/inspect/pack/rm + short-name `--kernel`),
#     `dqd builder` (prebuild/vm + booting custom agent-enabled VM), and full
#     snapshot/reset/stop/start/ps -a/down lifecycle.
#
# Usage:
#   bash builder/test/verify_m7.sh
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
WORK_ROOT="${DQD_M7_WORKDIR:-/var/tmp/dqd-m7-verify}"
DQD_BIN="${WORK_ROOT}/bin/dqd"
BUILDER_TAG="${DQD_M7_BUILDER_IMAGE:-dqd-builder:m7}"

export DQD_CACHE="${WORK_ROOT}/cache"
export DQD_CONFIG="${WORK_ROOT}/config"
export DQD_BUILDER_IMAGE="${BUILDER_TAG}"

cleanup() {
    set +e
    if [[ -x "${DQD_BIN}" ]]; then
        (cd "${WORK_ROOT}/standalone" && "${DQD_BIN}" --no-update down ubuntu/24.04 >/dev/null 2>&1 || true)
        (cd "${WORK_ROOT}/standalone" && "${DQD_BIN}" --no-update down ./custom-vm >/dev/null 2>&1 || true)
    fi
    docker rm -f dqd-m7-custom-vm-1 >/dev/null 2>&1 || true
    docker rmi -f dqd-m7-k79:test dqd-m7-vm:test >/dev/null 2>&1 || true
}
trap cleanup EXIT

rm -rf "${WORK_ROOT}"
mkdir -p "${WORK_ROOT}/bin" "${WORK_ROOT}/standalone" "${DQD_CACHE}" "${DQD_CONFIG}"

echo "==> [1/6] Building standalone dqd binary and ${BUILDER_TAG} via dqd/v2-builder/build.sh"
if [[ -z "${DQD_M7_BUILDER_IMAGE:-}" ]]; then
    bash "${REPO_ROOT}/dqd/v2-builder/build.sh" "${BUILDER_TAG}" >/dev/null 2>&1
fi
(cd "${REPO_ROOT}/cli" && go build -o "${DQD_BIN}" ./cmd/dqd)

# Switch to an EMPTY directory with zero dqd repository files (pure go-install UX).
cd "${WORK_ROOT}/standalone"

echo "==> [2/6] M7-AC-2: Verifying 3-group help, trailing slashes, filters, --json, and v1 guards"
help_out=$("${DQD_BIN}" --help)
grep -q "Common Commands:" <<<"${help_out}"
grep -q "Management Commands:" <<<"${help_out}"
grep -q "Commands:" <<<"${help_out}"
if grep -q "Additional Commands:" <<<"${help_out}"; then
    echo "FAIL: unexpected Additional Commands block in --help"
    exit 1
fi
"${DQD_BIN}" --no-update list ubuntu/ | grep -q "ubuntu/24.04 (v2)"
"${DQD_BIN}" --no-update list --v2 --json | jq -e 'length >= 4 and all(.builder_version >= 2)' >/dev/null
"${DQD_BIN}" --no-update list --search cve-2026 | grep -q "vul/cve-2026-23111/kernel-6.8.0-79"
if "${DQD_BIN}" --no-update reset ubuntu/22.04 >/dev/null 2>&1; then
    echo "FAIL: expected reset on v1 env without v2 state to fail"
    exit 1
fi
echo "  CLI groups, trailing-slash list, --v2 --json, --search, and v1 reset guard OK"

echo "==> [3/6] M7-AC-1: Testing dqd kernel extract / import / list / inspect / pack (host-only Docker)"
"${DQD_BIN}" kernel extract --name k79 --from-image ghcr.io/ctrsploit/cve-2026-23111_6.8.0-79:ctr_v0.1.0
"${DQD_BIN}" kernel import --name k79-local --kernel-image "${DQD_CACHE}/kernels/k79/vmlinuz" --version 6.8.0-79-local
"${DQD_BIN}" kernel list --json | jq -e 'map(.name) | index("k79") != null and index("k79-local") != null' >/dev/null
"${DQD_BIN}" kernel inspect k79 --json | jq -e '.meta.version == "6.8.0-79-generic"' >/dev/null
"${DQD_BIN}" kernel pack k79 --tag dqd-m7-k79:test
docker image inspect dqd-m7-k79:test >/dev/null
echo "  kernel extract/import/list/inspect/pack OK"

echo "==> [4/6] M7-AC-1: Full lifecycle loop (up --kernel <name> --gdb -w -> ssh/logs/gdb/info/snapshot/reset/stop/ps -a/start/down)"
"${DQD_BIN}" --no-update up --kernel k79 --cmdline nokaslr --gdb -w ubuntu/24.04
kver=$("${DQD_BIN}" --no-update ssh ubuntu/24.04 uname -r)
echo "  booted kernel via short-name --kernel k79: ${kver}"
[[ "${kver}" == "6.8.0-79-generic" ]]
"${DQD_BIN}" --no-update ssh ubuntu/24.04 grep -qw nokaslr /proc/cmdline

# Verify exact exit code propagation over SSH with zero stderr noise from dqd wrapper.
set +e
err_file="${WORK_ROOT}/exit42.stderr"
"${DQD_BIN}" --no-update ssh ubuntu/24.04 'exit 42' 2>"${err_file}"
rc=$?
set -e
err_txt=$(cat "${err_file}")
echo "  remote exit code propagation (SSH): rc=${rc} stderr=${err_txt:-<empty>}"
[[ "${rc}" -eq 42 && -z "${err_txt}" ]]

# Verify logs (full + --tail), gdb --print-cmd, and info --json.
logs_full=$("${DQD_BIN}" --no-update logs ubuntu/24.04 2>&1)
grep -qiE "Linux|Ubuntu|dqd-launch|login:" <<<"${logs_full}"
tail_lines=$("${DQD_BIN}" --no-update logs --tail 5 ubuntu/24.04 2>&1 | wc -l)
[[ "${tail_lines}" -ge 1 && "${tail_lines}" -le 10 ]]
"${DQD_BIN}" --no-update gdb --print-cmd ubuntu/24.04 | grep -q "target remote 127.0.0.1:"
"${DQD_BIN}" --no-update info --json ubuntu/24.04 | jq -e '.state == "running" and .live_gdb_port != "" and .runtime.cmdline == "nokaslr"' >/dev/null

# Snapshot save -> mutate -> restore -> reset.
"${DQD_BIN}" --no-update snapshot save ubuntu/24.04 clean
"${DQD_BIN}" --no-update ready ubuntu/24.04 --timeout 60s >/dev/null
"${DQD_BIN}" --no-update ssh ubuntu/24.04 touch /root/m7-dirty
"${DQD_BIN}" --no-update snapshot restore ubuntu/24.04 clean
"${DQD_BIN}" --no-update ready ubuntu/24.04 --timeout 60s >/dev/null
if "${DQD_BIN}" --no-update ssh ubuntu/24.04 test -f /root/m7-dirty; then
    echo "FAIL: /root/m7-dirty survived snapshot restore"
    exit 1
fi
"${DQD_BIN}" --no-update reset ubuntu/24.04
"${DQD_BIN}" --no-update ready ubuntu/24.04 --timeout 60s >/dev/null

# Stop -> info (stopped) -> ps -a --json -> start (kernel preserved) -> down.
"${DQD_BIN}" --no-update stop ubuntu/24.04
"${DQD_BIN}" --no-update info --json ubuntu/24.04 | jq -e '.state == "stopped"' >/dev/null
"${DQD_BIN}" --no-update ps -a --json ubuntu/24.04 | jq -e 'length == 1 and .[0].containers[0].state == "exited"' >/dev/null
"${DQD_BIN}" --no-update start ubuntu/24.04
"${DQD_BIN}" --no-update ready ubuntu/24.04 --timeout 60s >/dev/null
kver2=$("${DQD_BIN}" --no-update ssh ubuntu/24.04 uname -r)
[[ "${kver2}" == "6.8.0-79-generic" ]]
"${DQD_BIN}" --no-update down ubuntu/24.04
"${DQD_BIN}" --no-update snapshot ls ubuntu/24.04 | grep -qx "clean"
echo "  full standalone lifecycle (up -w, ssh flags/exit, logs, gdb, info, snapshot, reset, stop/ps -a/start/down) OK"

echo "==> [5/6] M7-AC-1: Testing dqd builder prebuild + vm + validate (1-command custom v2 VM image with dqd-agent)"
"${DQD_BIN}" builder prebuild --list | grep -q "ubuntu"
"${DQD_BIN}" builder prebuild --profile ubuntu --out "${WORK_ROOT}/standalone/Dockerfile.pre"
grep -q "^ARG BASE_IMAGE=ubuntu:24.04" "${WORK_ROOT}/standalone/Dockerfile.pre"

"${DQD_BIN}" builder vm \
    --from ghcr.io/ctrsploit/ubuntu-24.04:ctr_v0.5.1 \
    --tag dqd-m7-vm:test \
    --hostname m7-custom-vm \
    --enable-agent

# Verify `dqd builder validate` on the bundle embedded inside dqd-m7-vm:test.
val_ctr=$(docker create dqd-m7-vm:test)
mkdir -p "${WORK_ROOT}/val-bundle"
docker cp "${val_ctr}:/dqd/." "${WORK_ROOT}/val-bundle/"
docker rm -f "${val_ctr}" >/dev/null
"${DQD_BIN}" builder validate "${WORK_ROOT}/val-bundle" | grep -q "^ok: "

mkdir -p "${WORK_ROOT}/standalone/custom-vm"
cat >"${WORK_ROOT}/standalone/custom-vm/.env" <<'EOF'
IMAGE=dqd-m7-vm
VERSION=test
COMPOSE_PROJECT_NAME=dqd-m7-custom
BUILDER=v2
EOF
cat >"${WORK_ROOT}/standalone/custom-vm/docker-compose.yml" <<'EOF'
services:
  vm:
    image: dqd-m7-vm:test
    ports:
      - "29722:22"
EOF
cat >"${WORK_ROOT}/standalone/custom-vm/docker-compose.kvm.yml" <<'EOF'
services:
  vm:
    devices:
      - "/dev/kvm:/dev/kvm"
EOF

up_out=$("${DQD_BIN}" --no-update up -w ./custom-vm)
echo "  custom VM up -w output: $(echo "${up_out}" | tr '\n' ' ')"
grep -q "via dqd-agent" <<<"${up_out}"
custom_host=$("${DQD_BIN}" --no-update ssh ./custom-vm hostname)
[[ "${custom_host}" == "m7-custom-vm" ]]
# Verify exact exit code propagation over dqd-agent with zero stderr noise.
set +e
agent_err_file="${WORK_ROOT}/agent-exit37.stderr"
"${DQD_BIN}" --no-update ssh ./custom-vm 'exit 37' 2>"${agent_err_file}"
agent_rc=$?
set -e
agent_err_txt=$(cat "${agent_err_file}")
echo "  remote exit code propagation (dqd-agent): rc=${agent_rc} stderr=${agent_err_txt:-<empty>}"
[[ "${agent_rc}" -eq 37 && -z "${agent_err_txt}" ]]
"${DQD_BIN}" --no-update down ./custom-vm

echo "==> [6/6] Cleaning up named kernel bundles via dqd kernel rm"
"${DQD_BIN}" kernel rm k79
"${DQD_BIN}" kernel rm k79-local
"${DQD_BIN}" kernel list --json | jq -e 'length == 0' >/dev/null

echo ""
echo "PASS: M7 standalone CLI E2E verification succeeded!"
