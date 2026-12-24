#!/usr/bin/env bash
# End-to-end real-VM verification suite for M8 (M8-AC-1 / FR-1.4):
#   - Pure-userspace BIOS/UEFI whole-disk exporter (`dqd builder export`),
#     running strictly unprivileged & offline (--network=none --cap-drop=ALL).
#   - Exports a multi-layer v2 VM image (`ghcr.io/ctrsploit/runc-v1.5.2:v0.2.1`)
#     into a single hybrid BIOS+UEFI GPT qcow2 image, then boots that exact disk
#     in bare QEMU with `-drive` alone (NO `-kernel`, NO `-initrd`) under:
#       1) Legacy BIOS (SeaBIOS + GRUB i386-pc on GPT BIOS Boot Partition)
#       2) UEFI (OVMF 4M + GRUB x86_64-efi BOOTX64.EFI on FAT32 ESP)
#       3) Non-virtio IDE + e1000 controller (proving GPT PARTNAME discovery)
#   - Also verifies explicit `--firmware bios`, `--firmware uefi`, `--format raw`,
#     and local bundle-directory `--from` input.
#
# Usage:
#   bash builder/test/verify_m8.sh
#   DQD_M8_BUILDER_IMAGE=ghcr.io/ctrsploit/dqd-builder:ctr_v2.1.0 bash builder/test/verify_m8.sh
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
WORK_ROOT="${DQD_M8_WORKDIR:-/var/tmp/dqd-m8-verify}"
DQD_BIN="${WORK_ROOT}/bin/dqd"
BUILDER_TAG="${DQD_M8_BUILDER_IMAGE:-dqd-builder:m8}"
SOURCE_IMAGE="${DQD_M8_SOURCE_IMAGE:-ghcr.io/ctrsploit/runc-v1.5.2:v0.2.1}"
SSH_KEY="${REPO_ROOT}/ssh_config/dqd"

OVMF_CODE="${DQD_M8_OVMF_CODE:-/usr/share/OVMF/OVMF_CODE_4M.fd}"
OVMF_VARS_SRC="${DQD_M8_OVMF_VARS:-/usr/share/OVMF/OVMF_VARS_4M.fd}"

BIOS_PORT=29822
UEFI_PORT=29823
IDE_PORT=29824

export DQD_CACHE="${WORK_ROOT}/cache"
export DQD_CONFIG="${WORK_ROOT}/config"
export DQD_BUILDER_IMAGE="${BUILDER_TAG}"

QEMU_PIDS=()

stop_qemu() {
    local pid="$1"
    if [[ -n "${pid}" ]] && kill -0 "${pid}" 2>/dev/null; then
        kill -TERM "${pid}" 2>/dev/null || true
        for _ in $(seq 1 20); do
            if ! kill -0 "${pid}" 2>/dev/null; then
                break
            fi
            sleep 0.2
        done
        kill -KILL "${pid}" 2>/dev/null || true
        wait "${pid}" 2>/dev/null || true
    fi
}

cleanup() {
    set +e
    for pid in "${QEMU_PIDS[@]}"; do
        stop_qemu "${pid}"
    done
    if [[ -z "${DQD_M8_BUILDER_IMAGE:-}" ]]; then
        docker rmi -f "${BUILDER_TAG}" >/dev/null 2>&1 || true
    fi
    if [[ "${DQD_M8_KEEP_WORKDIR:-0}" != "1" ]]; then
        rm -rf "${WORK_ROOT}"
    fi
}
trap cleanup EXIT

for bin in qemu-system-x86_64 qemu-img ssh; do
    if ! command -v "${bin}" >/dev/null 2>&1; then
        echo "FAIL: required host tool ${bin} not found"
        exit 1
    fi
done
if [[ ! -f "${OVMF_CODE}" || ! -f "${OVMF_VARS_SRC}" ]]; then
    echo "FAIL: OVMF firmware files not found (${OVMF_CODE}, ${OVMF_VARS_SRC})"
    exit 1
fi

rm -rf "${WORK_ROOT}"
mkdir -p "${WORK_ROOT}/bin" "${WORK_ROOT}/standalone" "${DQD_CACHE}" "${DQD_CONFIG}"

KVM_ARGS=(-cpu max)
if [[ -r /dev/kvm && -w /dev/kvm ]]; then
    KVM_ARGS=(-enable-kvm -cpu host)
fi

ssh_run() {
    local port="$1"
    shift
    ssh -i "${SSH_KEY}" \
        -o StrictHostKeyChecking=no \
        -o UserKnownHostsFile=/dev/null \
        -o BatchMode=yes \
        -o ConnectTimeout=3 \
        -o LogLevel=ERROR \
        -p "${port}" \
        root@127.0.0.1 "$@"
}

wait_for_ssh() {
    local label="$1"
    local port="$2"
    local pid="$3"
    local log_file="$4"
    local timeout_s="${5:-90}"
    local start_ts
    start_ts=$(date +%s)

    while true; do
        if ! kill -0 "${pid}" 2>/dev/null; then
            echo "FAIL: ${label} QEMU exited prematurely. Last 40 lines of ${log_file}:"
            tail -n 40 "${log_file}" || true
            return 1
        fi
        if ssh_run "${port}" true >/dev/null 2>&1; then
            local elapsed=$(( $(date +%s) - start_ts ))
            echo "  [${label}] SSH ready on 127.0.0.1:${port} in ${elapsed}s"
            return 0
        fi
        if (( $(date +%s) - start_ts >= timeout_s )); then
            echo "FAIL: ${label} timed out waiting for SSH after ${timeout_s}s. Last 40 lines of ${log_file}:"
            tail -n 40 "${log_file}" || true
            return 1
        fi
        sleep 1
    done
}

echo "==> [1/6] Building standalone dqd CLI and ${BUILDER_TAG}"
if [[ -z "${DQD_M8_BUILDER_IMAGE:-}" ]]; then
    bash "${REPO_ROOT}/dqd/v2-builder/build.sh" "${BUILDER_TAG}" >/dev/null 2>&1
    echo "  built ${BUILDER_TAG} ($(docker image inspect -f '{{.Size}}' "${BUILDER_TAG}" | awk '{printf "%.1f MiB", $1/1048576}'))"
fi
(cd "${REPO_ROOT}/cli" && go build -o "${DQD_BIN}" ./cmd/dqd)

# Run from an empty standalone directory (same UX as go-installed dqd).
cd "${WORK_ROOT}/standalone"

echo "==> [2/6] Exporting ${SOURCE_IMAGE} to standalone hybrid BIOS+UEFI qcow2 (offline, --cap-drop=ALL)"
HYBRID_QCOW2="${WORK_ROOT}/standalone/runc-hybrid.qcow2"
"${DQD_BIN}" builder export \
    --from "${SOURCE_IMAGE}" \
    --cmdline "dqd_m8_test=1" \
    -o "${HYBRID_QCOW2}"

qemu-img info "${HYBRID_QCOW2}" | grep -q "file format: qcow2"
hybrid_size=$(stat -c %s "${HYBRID_QCOW2}")
echo "  exported ${HYBRID_QCOW2} ($(awk -v s="${hybrid_size}" 'BEGIN{printf "%.1f MiB", s/1048576}'))"

echo "==> [3/6] M8-AC-1 (BIOS): Booting runc-hybrid.qcow2 via SeaBIOS + GRUB i386-pc (NO -kernel, NO -initrd)"
BIOS_OVL="${WORK_ROOT}/bios-run.qcow2"
BIOS_LOG="${WORK_ROOT}/bios.log"
qemu-img create -f qcow2 -b "${HYBRID_QCOW2}" -F qcow2 "${BIOS_OVL}" >/dev/null
qemu-system-x86_64 \
    "${KVM_ARGS[@]}" \
    -m 2048 -smp 2 \
    -nographic -serial "file:${BIOS_LOG}" -monitor none \
    -drive "file=${BIOS_OVL},format=qcow2,if=virtio" \
    -netdev "user,id=n0,hostfwd=tcp:127.0.0.1:${BIOS_PORT}-:22" \
    -device "virtio-net-pci,netdev=n0" \
    </dev/null >/dev/null 2>&1 &
BIOS_PID=$!
QEMU_PIDS+=("${BIOS_PID}")

wait_for_ssh "BIOS" "${BIOS_PORT}" "${BIOS_PID}" "${BIOS_LOG}" 90
bios_check=$(ssh_run "${BIOS_PORT}" 'set -e; test ! -d /sys/firmware/efi; grep -qw dqd_m8_test=1 /proc/cmdline; modprobe overlay; echo "ok|$(uname -r)|$(runc --version | head -n1)"')
echo "  [BIOS] guest verified: ${bios_check}"
[[ "${bios_check}" == ok\|6.8.0-163-generic\|runc* ]]
ssh_run "${BIOS_PORT}" 'echo m8-rw-ok > /root/m8-bios.txt && grep -qx m8-rw-ok /root/m8-bios.txt'
stop_qemu "${BIOS_PID}"

echo "==> [4/6] M8-AC-1 (UEFI): Booting THE SAME runc-hybrid.qcow2 via OVMF + BOOTX64.EFI (NO -kernel, NO -initrd)"
UEFI_OVL="${WORK_ROOT}/uefi-run.qcow2"
UEFI_LOG="${WORK_ROOT}/uefi.log"
UEFI_VARS="${WORK_ROOT}/OVMF_VARS.fd"
cp "${OVMF_VARS_SRC}" "${UEFI_VARS}"
qemu-img create -f qcow2 -b "${HYBRID_QCOW2}" -F qcow2 "${UEFI_OVL}" >/dev/null
qemu-system-x86_64 \
    "${KVM_ARGS[@]}" \
    -m 2048 -smp 2 \
    -nographic -serial "file:${UEFI_LOG}" -monitor none \
    -drive "if=pflash,format=raw,readonly=on,file=${OVMF_CODE}" \
    -drive "if=pflash,format=raw,file=${UEFI_VARS}" \
    -drive "file=${UEFI_OVL},format=qcow2,if=virtio" \
    -netdev "user,id=n0,hostfwd=tcp:127.0.0.1:${UEFI_PORT}-:22" \
    -device "virtio-net-pci,netdev=n0" \
    </dev/null >/dev/null 2>&1 &
UEFI_PID=$!
QEMU_PIDS+=("${UEFI_PID}")

wait_for_ssh "UEFI" "${UEFI_PORT}" "${UEFI_PID}" "${UEFI_LOG}" 90
uefi_check=$(ssh_run "${UEFI_PORT}" 'set -e; test -d /sys/firmware/efi; grep -qw dqd_m8_test=1 /proc/cmdline; modprobe overlay; echo "ok|efi|$(uname -r)|$(runc --version | head -n1)"')
echo "  [UEFI] guest verified: ${uefi_check}"
[[ "${uefi_check}" == ok\|efi\|6.8.0-163-generic\|runc* ]]
stop_qemu "${UEFI_PID}"

echo "==> [5/6] Non-virtio IDE+e1000 boot: Proving GPT PARTNAME discovery without virtio-blk"
IDE_OVL="${WORK_ROOT}/ide-run.qcow2"
IDE_LOG="${WORK_ROOT}/ide.log"
qemu-img create -f qcow2 -b "${HYBRID_QCOW2}" -F qcow2 "${IDE_OVL}" >/dev/null
qemu-system-x86_64 \
    "${KVM_ARGS[@]}" \
    -m 2048 -smp 2 \
    -nographic -serial "file:${IDE_LOG}" -monitor none \
    -drive "file=${IDE_OVL},format=qcow2,if=ide" \
    -netdev "user,id=n0,hostfwd=tcp:127.0.0.1:${IDE_PORT}-:22" \
    -device "e1000,netdev=n0" \
    </dev/null >/dev/null 2>&1 &
IDE_PID=$!
QEMU_PIDS+=("${IDE_PID}")

wait_for_ssh "IDE" "${IDE_PORT}" "${IDE_PID}" "${IDE_LOG}" 90
ide_check=$(ssh_run "${IDE_PORT}" 'set -e; ls /dev/sda* >/dev/null; echo "ok|sda|$(runc --version | head -n1)"')
echo "  [IDE]  guest verified: ${ide_check}"
[[ "${ide_check}" == ok\|sda\|runc* ]]
stop_qemu "${IDE_PID}"

echo "==> [6/6] Verifying local bundle-dir input, --firmware bios (--format raw), and --firmware uefi"
LOCAL_BUNDLE="${WORK_ROOT}/local-bundle"
mkdir -p "${LOCAL_BUNDLE}"
ctr_id=$(docker create "${SOURCE_IMAGE}")
docker cp "${ctr_id}:/dqd/." "${LOCAL_BUNDLE}/"
docker rm -f "${ctr_id}" >/dev/null

bios_raw_out=$("${DQD_BIN}" builder export \
    --from "${LOCAL_BUNDLE}" \
    --firmware bios \
    --format raw \
    --rw-size-mb 256 \
    -o "${WORK_ROOT}/standalone/bios-only.raw" 2>&1)
echo "${bios_raw_out}"
grep -q "firmware=bios" <<<"${bios_raw_out}"
grep -q "dqd-bios" <<<"${bios_raw_out}"
grep -q "partitions=6" <<<"${bios_raw_out}"
qemu-img info "${WORK_ROOT}/standalone/bios-only.raw" | grep -q "file format: raw"

uefi_out=$("${DQD_BIN}" builder export \
    --from "${LOCAL_BUNDLE}" \
    --firmware uefi \
    --no-compress \
    --rw-size-mb 256 \
    -o "${WORK_ROOT}/standalone/uefi-only.qcow2" 2>&1)
echo "${uefi_out}"
grep -q "firmware=uefi" <<<"${uefi_out}"
grep -q "partitions=5" <<<"${uefi_out}"
if grep -q "dqd-bios" <<<"${uefi_out}"; then
    echo "FAIL: --firmware uefi unexpectedly created dqd-bios partition"
    exit 1
fi
qemu-img info "${WORK_ROOT}/standalone/uefi-only.qcow2" | grep -q "file format: qcow2"
echo "  local bundle-dir + --firmware bios (raw) + --firmware uefi (qcow2) OK"

echo ""
echo "PASS: M8 pure-userspace BIOS/UEFI whole-disk exporter E2E verification succeeded!"
