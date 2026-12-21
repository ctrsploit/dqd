#!/usr/bin/env bash
# End-to-end verification script for M1.1 (AC-1 through AC-5).
# Usage: bash builder/test/verify_m1_1.sh [fixture1,fixture2,...]
# Default fixtures: alpine,ubuntu-24.04,centos-stream9
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
FIXTURES_ARG="${1:-alpine,ubuntu-24.04,centos-stream9}"

WORK_ROOT="${DQD_M1_1_WORKDIR:-/tmp/dqd-m1-1-verify}"
mkdir -p "${WORK_ROOT}"

SSH_KEY="${WORK_ROOT}/id_ed25519"
if [[ ! -f "${SSH_KEY}" ]]; then
    ssh-keygen -t ed25519 -N "" -f "${SSH_KEY}" -q
fi
SSH_PUBKEY="$(cat "${SSH_KEY}.pub")"

echo "==> [1/4] Building rootless dqd-builder:dev and dual-track dqd-runtime-v2:dev"
docker build -f "${REPO_ROOT}/builder/Dockerfile.builder" -t dqd-builder:dev "${REPO_ROOT}"
docker build -f "${REPO_ROOT}/dqd/v2/Dockerfile" -t dqd-runtime-v2:dev "${REPO_ROOT}"

wait_for_ssh() {
    local port="$1"
    local timeout_sec="$2"
    local elapsed=0
    while [[ "${elapsed}" -lt "${timeout_sec}" ]]; do
        if ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
            -o BatchMode=yes -o ConnectTimeout=2 -i "${SSH_KEY}" \
            -p "${port}" root@127.0.0.1 "true" >/dev/null 2>&1; then
            return 0
        fi
        sleep 1
        elapsed=$((elapsed + 1))
    done
    return 1
}

run_ssh() {
    local port="$1"
    shift
    ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
        -o BatchMode=yes -o ConnectTimeout=5 -i "${SSH_KEY}" \
        -p "${port}" root@127.0.0.1 "$@"
}

verify_fixture() {
    local name="$1"
    local port="$2"
    local df="${REPO_ROOT}/builder/test/fixtures/${name}/Dockerfile"
    local oci_tar="${WORK_ROOT}/${name}.oci.tar"
    local oci_dir="${WORK_ROOT}/${name}-oci"
    local out_dir="${WORK_ROOT}/${name}-bundle"
    local tmp_dir="${WORK_ROOT}/${name}-tmp"
    local peak_file="${WORK_ROOT}/${name}-tmp.peak"

    echo ""
    echo "==> [Fixture: ${name}] Building fixture image and exporting OCI Image Layout"
    rm -rf "${oci_tar}" "${oci_dir}" "${out_dir}" "${tmp_dir}" "${peak_file}"
    mkdir -p "${out_dir}" "${tmp_dir}"
    # Make bind-mounted output/tmp dirs writable by non-root UID 1000 inside builder container.
    chmod 0777 "${out_dir}" "${tmp_dir}"

    local fixture_tag="dqd-fixture-${name}:m1-1"
    docker build \
        --platform linux/amd64 \
        --file "${df}" \
        --tag "${fixture_tag}" \
        "${REPO_ROOT}/builder/test/fixtures/${name}"

    if command -v skopeo >/dev/null 2>&1; then
        skopeo copy "docker-daemon:${fixture_tag}" "oci:${oci_dir}:latest"
    else
        mkdir -p "${oci_dir}"
        docker save "${fixture_tag}" -o "${oci_tar}"
        tar -xf "${oci_tar}" -C "${oci_dir}"
    fi
    chmod -R a+rX "${oci_dir}"

    echo "==> [Fixture: ${name}] Running rootless offline dqd-builder (--network=none --cap-drop=ALL)"
    (
        peak=0
        printf '0\n' > "${peak_file}"
        while true; do
            cur="$(du -s -B1 "${tmp_dir}" 2>/dev/null | awk '{print $1}' || echo 0)"
            if [[ "${cur}" -gt "${peak}" ]]; then
                peak="${cur}"
                printf '%s\n' "${peak}" > "${peak_file}"
            fi
            sleep 0.2
        done
    ) &
    local sampler_pid=$!

    local t0 t1
    t0="$(date +%s)"
    docker run --rm \
        --network=none \
        --cap-drop=ALL \
        --security-opt=no-new-privileges \
        -v "${oci_dir}:/in:ro" \
        -v "${out_dir}:/out:rw" \
        -v "${tmp_dir}:/worktmp:rw" \
        dqd-builder:dev build \
            --oci-layout /in \
            --out /out \
            --temp-dir /worktmp \
            --hostname "dqd-${name}" \
            --ssh-pubkey "${SSH_PUBKEY}"
    t1="$(date +%s)"

    kill "${sampler_pid}" 2>/dev/null || true
    wait "${sampler_pid}" 2>/dev/null || true

    local peak_bytes peak_mb
    peak_bytes="$(cat "${peak_file}" 2>/dev/null || echo 0)"
    peak_mb="$(awk -v b="${peak_bytes}" 'BEGIN { printf "%.1f", b / 1048576 }')"
    echo "==> [Fixture: ${name}] Built in $((t1 - t0))s | temp peak: ${peak_mb} MiB"

    echo "==> [Fixture: ${name}] Validating vm-manifest.json & artifact SHA256s"
    docker run --rm \
        --network=none \
        --cap-drop=ALL \
        -v "${out_dir}:/out:ro" \
        dqd-builder:dev validate --manifest /out/vm-manifest.json

    local want_kver layer_fmt
    want_kver="$(jq -r '.kernel.version' "${out_dir}/vm-manifest.json")"
    layer_fmt="$(jq -r '.rootfs_layers[0].format' "${out_dir}/vm-manifest.json")"
    echo "==> [Fixture: ${name}] Manifest kernel=${want_kver} format=${layer_fmt}"

    echo "==> [Fixture: ${name}] Booting via Direct Kernel Boot (dqd-runtime-v2:dev)"
    local ctr_name="dqd-m1-1-${name//[^a-zA-Z0-9-]/-}"
    docker rm -f "${ctr_name}" >/dev/null 2>&1 || true

    local kvm_args=()
    if [[ -e /dev/kvm ]]; then
        kvm_args+=(--device /dev/kvm:/dev/kvm)
    fi

    docker run -d --rm \
        --name "${ctr_name}" \
        "${kvm_args[@]}" \
        -p "127.0.0.1:${port}:22" \
        -v "${out_dir}:/dqd-bundle:ro" \
        -e DQD_MANIFEST=/dqd-bundle/vm-manifest.json \
        dqd-runtime-v2:dev >/dev/null

    local boot_t0 boot_t1
    boot_t0="$(date +%s)"
    if ! wait_for_ssh "${port}" 90; then
        echo "ERROR: [${name}] SSH did not become ready within 90s. Container logs:" >&2
        docker logs "${ctr_name}" >&2 || true
        docker rm -f "${ctr_name}" >/dev/null 2>&1 || true
        return 1
    fi
    boot_t1="$(date +%s)"
    echo "==> [Fixture: ${name}] SSH ready in $((boot_t1 - boot_t0))s"

    local guest_kver
    guest_kver="$(run_ssh "${port}" "uname -r")"
    if [[ "${guest_kver}" != "${want_kver}" ]]; then
        echo "ERROR: [${name}] uname -r=${guest_kver} != expected ${want_kver}" >&2
        docker rm -f "${ctr_name}" >/dev/null 2>&1 || true
        return 1
    fi

    run_ssh "${port}" "
        set -eu
        echo \"[guest] uname=\$(uname -a)\"
        echo \"[guest] root mount=\$(grep ' / ' /proc/mounts | head -n1)\"
        modprobe overlay || grep -q 'overlay\.ko' /lib/modules/\$(uname -r)/modules.builtin
        modprobe nf_tables || grep -q 'nf_tables\.ko' /lib/modules/\$(uname -r)/modules.builtin
        test -f /lib/modules/\$(uname -r)/modules.dep
        test -f /lib/modules/\$(uname -r)/dqd-fixture-marker
        touch /lib/modules/\$(uname -r)/dqd-rw-test
        test -f /lib/modules/\$(uname -r)/dqd-rw-test
        echo \"[guest] ALL M1.1-AC-3 CHECKS PASSED\"
    "

    docker rm -f "${ctr_name}" >/dev/null 2>&1 || true
    echo "==> [Fixture: ${name}] PASS"
}

echo "==> [2/4] Running distro fixture E2E builds & Direct Kernel Boot checks"
IFS=',' read -r -a FIXTURES <<< "${FIXTURES_ARG}"
next_port=22210
for fx in "${FIXTURES[@]}"; do
    verify_fixture "${fx}" "${next_port}"
    next_port=$((next_port + 1))
done

echo ""
echo "==> [3/4] Checking M1.1-AC-4 dual-track v1 fallback in dqd-runtime-v2:dev"
mock_start="${WORK_ROOT}/mock-start.sh"
cat > "${mock_start}" <<'EOF'
#!/bin/sh
echo "LEGACY_START_OK QEMU_HOSTFWD=${QEMU_HOSTFWD:-} QEMU_DUAL_NET=${QEMU_DUAL_NET:-} QEMU_SOCKET_IP=${QEMU_SOCKET_IP:-} ARGS=$*"
EOF
chmod +x "${mock_start}"

fallback_out="$(docker run --rm --network=none \
    -v "${mock_start}:/start.sh:ro" \
    -e QEMU_HOSTFWD=hostfwd=tcp::8080-:80 \
    -e QEMU_DUAL_NET=1 \
    -e QEMU_SOCKET_IP=10.0.2.15 \
    dqd-runtime-v2:dev -m 4096M)"
echo "${fallback_out}"
if [[ "${fallback_out}" != "LEGACY_START_OK QEMU_HOSTFWD=hostfwd=tcp::8080-:80 QEMU_DUAL_NET=1 QEMU_SOCKET_IP=10.0.2.15 ARGS=-m 4096M" ]]; then
    echo "ERROR: v1 fallback did not preserve env/args" >&2
    exit 1
fi
echo "==> [3/4] v1 fallback env/arg passthrough PASS"

if docker image inspect ghcr.io/ctrsploit/ubuntu-24.04:v0.4.0 >/dev/null 2>&1 && command -v sshpass >/dev/null 2>&1 && command -v qemu-img >/dev/null 2>&1; then
    echo "==> [3b/4] Booting real v1 ubuntu-24.04:v0.4.0 via dqd-runtime-v2:dev (basic + complex args)"
    v1_dir="${WORK_ROOT}/v1-dual-track"
    rm -rf "${v1_dir}" && mkdir -p "${v1_dir}"
    cid="$(docker create ghcr.io/ctrsploit/ubuntu-24.04:v0.4.0)"
    docker cp "${cid}:/vm.qcow2" "${v1_dir}/base.qcow2"
    docker rm "${cid}" >/dev/null

    kvm_v1=()
    [[ -e /dev/kvm ]] && kvm_v1+=(--device /dev/kvm:/dev/kvm)

    qemu-img create -f qcow2 -b "${v1_dir}/base.qcow2" -F qcow2 "${v1_dir}/complex.qcow2" >/dev/null
    docker rm -f dqd-m1-1-v1-complex >/dev/null 2>&1 || true
    docker run -d --rm --name dqd-m1-1-v1-complex "${kvm_v1[@]}" \
        -p 127.0.0.1:22221:22 \
        -e QEMU_HOSTFWD=hostfwd=tcp::8080-:80 \
        -e QEMU_DUAL_NET=1 \
        -e QEMU_SOCKET_LISTEN=:12345 \
        -e QEMU_SOCKET_IP=10.0.2.15 \
        -v "${v1_dir}/base.qcow2:${v1_dir}/base.qcow2:ro" \
        -v "${v1_dir}/complex.qcow2:/vm.qcow2:rw" \
        dqd-runtime-v2:dev -m 1536M >/dev/null

    for _ in $(seq 1 60); do
        if sshpass -p root ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=2 -p 22221 root@127.0.0.1 "true" >/dev/null 2>&1; then
            break
        fi
        sleep 1
    done
    sshpass -p root ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -p 22221 root@127.0.0.1 "
        set -eu
        test \"\$(ls -d /sys/class/net/e* | wc -l)\" -ge 2
        test \"\$(ls -d /sys/block/vd* | wc -l)\" -ge 1
    "
    docker rm -f dqd-m1-1-v1-complex >/dev/null
    rm -rf "${v1_dir}"
    echo "==> [3b/4] Real v1 dual-track boot PASS"
fi
echo "==> [4/4] ALL M1.1 CHECKS COMPLETED SUCCESSFULLY"
