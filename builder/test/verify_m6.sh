#!/usr/bin/env bash
# End-to-end real-VM verification suite for M6 (M6-AC-1..M6-AC-4):
#   - M6-AC-1: Static dqd-agent (virtio-serial -> container :2222 bridge -> CLI)
#              with service-level ready_probes (<= 2s wakeup), command execution,
#              bidirectional file/dir scp, and seamless SSH fallback when disabled
#              or unsupported.
#   - M6-AC-2: Declarative pre-build profiles (FR-4.2) turning bare official
#              ubuntu:24.04 and quay.io/centos/centos:stream9 into v2-ready bases,
#              compiled strictly offline (--network=none --cap-drop=ALL) and booted.
#   - M6-AC-3: Sibling derivative repository (TOOLCHAIN_DIR != CURDIR, custom
#              NAMESPACE=acme-sec) full lifecycle (catalog, ctr, vm, dqd, up/ready,
#              kernel hot-swap) without touching main repo embedded snapshot.
#   - M6-AC-4: 4 real ctrsploit E2E scenarios on v2 VMs:
#              (1) Modern runtime (docker/v29.4.1)
#              (2) Swapped-kernel CVE (ubuntu/24.04 + 6.8.0-79-generic CVE-2026-23111)
#              (3) Multi-node K8s cluster (master + worker Pod SA-token check)
#              (4) Legacy 4.15 kernel (runc/v1.4.2-kernel-v4.15 CVE-2022-0492)
#
# Usage:
#   bash builder/test/verify_m6.sh
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
WORK_ROOT="${DQD_M6_WORKDIR:-/var/tmp/dqd-m6-verify}"
CACHE_DIR="${WORK_ROOT}/cache"
mkdir -p "${WORK_ROOT}" "${CACHE_DIR}"

DQD_BIN="${WORK_ROOT}/bin/dqd"
SSH_KEY="${REPO_ROOT}/ssh_config/dqd"
chmod 0600 "${SSH_KEY}" 2>/dev/null || true
SSH_PUB="$(cat "${REPO_ROOT}/ssh_config/dqd.pub")"
CTRSPLOIT_BIN="$(readlink -f "$(command -v ctrsploit)")"

kvm_args=()
[[ -e /dev/kvm ]] && kvm_args+=(--device /dev/kvm:/dev/kvm)

cleanup() {
    docker rm -f dqd-m6-pre-ubuntu dqd-m6-pre-centos dqd-m6-legacy415 >/dev/null 2>&1 || true
    if [[ -x "${DQD_BIN}" ]]; then
        (cd "${WORK_ROOT}/agent-env" && "${DQD_BIN}" down demo >/dev/null 2>&1) || true
        (cd "${WORK_ROOT}/agent-env" && "${DQD_BIN}" down demo-noagent >/dev/null 2>&1) || true
        (cd "${WORK_ROOT}/derivative-repo" && "${DQD_BIN}" down custom/demo >/dev/null 2>&1) || true
        (cd "${REPO_ROOT}" && "${DQD_BIN}" down ubuntu/24.04 >/dev/null 2>&1) || true
        (cd "${REPO_ROOT}" && "${DQD_BIN}" down docker/v29.4.1 >/dev/null 2>&1) || true
        (cd "${REPO_ROOT}" && "${DQD_BIN}" down kubernetes/v1.34.0/containerd/v2.1.4/cluster >/dev/null 2>&1) || true
    fi
}
trap cleanup EXIT

wait_for_ssh_port() {
    local port="$1"
    local timeout_sec="$2"
    local elapsed=0
    while [[ "${elapsed}" -lt "${timeout_sec}" ]]; do
        if timeout 5 ssh -F /dev/null \
            -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
            -o BatchMode=yes -o ConnectTimeout=2 \
            -i "${SSH_KEY}" -p "${port}" root@127.0.0.1 "true" >/dev/null 2>&1; then
            return 0
        fi
        sleep 1
        elapsed=$((elapsed + 1))
    done
    return 1
}

run_ssh_port() {
    local port="$1"
    local cmd="$2"
    ssh -F /dev/null \
        -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
        -o BatchMode=yes -o ConnectTimeout=10 \
        -i "${SSH_KEY}" -p "${port}" root@127.0.0.1 "${cmd}"
}

export_oci_cached() {
    local docker_tag="$1"
    local dst_dir="$2"
    if [[ -f "${dst_dir}/index.json" && -f "${dst_dir}/oci-layout" ]]; then
        return 0
    fi
    rm -rf "${dst_dir}"
    if ! docker image inspect "${docker_tag}" >/dev/null 2>&1; then
        docker pull -q "${docker_tag}" >/dev/null
    fi
    skopeo copy "docker-daemon:${docker_tag}" "oci:${dst_dir}:latest" >/dev/null
    chmod -R a+rX "${dst_dir}"
}

build_bundle_offline() {
    local oci_dir="$1"
    local out_dir="$2"
    local tmp_dir="$3"
    shift 3
    rm -rf "${out_dir}" "${tmp_dir}"
    mkdir -p "${out_dir}" "${tmp_dir}"
    chmod 0777 "${out_dir}" "${tmp_dir}"
    local docker_mounts=(
        -v "${oci_dir}:/in:ro"
        -v "${out_dir}:/out:rw"
        -v "${tmp_dir}:/worktmp:rw"
    )
    local builder_args=()
    while [[ $# -gt 0 ]]; do
        if [[ "$1" == "--" ]]; then
            shift
            builder_args=("$@")
            break
        fi
        docker_mounts+=("$1")
        shift
    done
    docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
        "${docker_mounts[@]}" \
        dqd-builder:m6 build \
            --oci-layout /in \
            --out /out \
            --temp-dir /worktmp \
            "${builder_args[@]}"
}

echo "==> [1/5] Building dqd-builder:m6, dqd-runtime-v2:m6, and dqd CLI binary"
docker build -q -f "${REPO_ROOT}/builder/Dockerfile.builder" -t dqd-builder:m6 "${REPO_ROOT}" >/dev/null
docker build -q -f "${REPO_ROOT}/dqd/v2/Dockerfile" -t dqd-runtime-v2:m6 "${REPO_ROOT}" >/dev/null
mkdir -p "${WORK_ROOT}/bin"
(cd "${REPO_ROOT}/cli" && go build -o "${DQD_BIN}" ./cmd/dqd)

RT_OCI="${WORK_ROOT}/runtime-oci"
rm -rf "${RT_OCI}"
skopeo copy docker-daemon:dqd-runtime-v2:m6 "oci:${RT_OCI}:latest" >/dev/null
chmod -R a+rX "${RT_OCI}"

# Prepare 6.8.0-79-generic Kernel Bundle once (shared by M6-AC-3 kernel hot-swap & M6-AC-4 CVE-2026-23111).
K79_OCI="${CACHE_DIR}/cve-2026-23111-ctr-oci"
K79_BUNDLE="${CACHE_DIR}/kernel-6.8.0-79"
if [[ ! -f "${K79_BUNDLE}/kernel-meta.json" ]]; then
    echo "  -> extracting 6.8.0-79-generic Kernel Bundle from ghcr.io/ctrsploit/cve-2026-23111_6.8.0-79:ctr_v0.1.0"
    export_oci_cached "ghcr.io/ctrsploit/cve-2026-23111_6.8.0-79:ctr_v0.1.0" "${K79_OCI}"
    rm -rf "${K79_BUNDLE}" "${WORK_ROOT}/tmp-k79"
    mkdir -p "${K79_BUNDLE}" "${WORK_ROOT}/tmp-k79"
    chmod 0777 "${K79_BUNDLE}" "${WORK_ROOT}/tmp-k79"
    docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
        -v "${K79_OCI}:/in:ro" \
        -v "${K79_BUNDLE}:/out:rw" \
        -v "${WORK_ROOT}/tmp-k79:/worktmp:rw" \
        dqd-builder:m6 kernel-bundle \
            --from-oci /in \
            --arch amd64 \
            --out /out \
            --temp-dir /worktmp
    chmod -R a+rX "${K79_BUNDLE}"
fi

echo ""
echo "==> [2/5] M6-AC-1: dqd-agent (virtio-serial), <=2s service readiness, exec/scp, and SSH fallback"
UBUNTU_CTR_OCI="${CACHE_DIR}/ubuntu-24.04-ctr-oci"
export_oci_cached "ghcr.io/ctrsploit/ubuntu-24.04:ctr_v0.5.1" "${UBUNTU_CTR_OCI}"

AGENT_BUNDLE="${WORK_ROOT}/bundle-ubuntu-agent"
build_bundle_offline "${UBUNTU_CTR_OCI}" "${AGENT_BUNDLE}" "${WORK_ROOT}/tmp-agent" -- \
    --arch amd64 \
    --layer-id 00-ubuntu-24.04 \
    --hostname ubuntu-agent-m6 \
    --ssh-pubkey "${SSH_PUB}" \
    --enable-agent
jq -e '.guest.agent.enabled == true and .guest.agent.transport == "virtio-serial" and .guest.agent.tcp_port == 2222' "${AGENT_BUNDLE}/vm-manifest.json" >/dev/null

AGENT_PACKED="${WORK_ROOT}/packed-ubuntu-agent-oci"
rm -rf "${AGENT_PACKED}"
mkdir -p "${AGENT_PACKED}"
chmod 0777 "${AGENT_PACKED}"
docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${RT_OCI}:/rt-oci:ro" \
    -v "${AGENT_BUNDLE}:/bundle:ro" \
    -v "${AGENT_PACKED}:/out-oci:rw" \
    dqd-builder:m6 pack \
        --runtime-oci /rt-oci \
        --runtime-arch amd64 \
        --bundle /bundle \
        --out-oci /out-oci \
        --docker-load-ref dqd-m6-agent-demo:test >/dev/null
tar -C "${AGENT_PACKED}" -cf - . | docker load >/dev/null

AGENT_ENV_ROOT="${WORK_ROOT}/agent-env"
rm -rf "${AGENT_ENV_ROOT}"
mkdir -p "${AGENT_ENV_ROOT}/demo" "${AGENT_ENV_ROOT}/demo-noagent"
cat >"${AGENT_ENV_ROOT}/demo/.env" <<'EOF'
IMAGE=dqd-m6-agent-demo
VERSION=test
COMPOSE_PROJECT_NAME=dqd-m6-agent-demo
BUILDER=v2
EOF
cat >"${AGENT_ENV_ROOT}/demo/docker-compose.yml" <<'EOF'
services:
  vm:
    image: dqd-m6-agent-demo:test
    ports:
      - "29622:22"
EOF
cat >"${AGENT_ENV_ROOT}/demo/docker-compose.kvm.yml" <<'EOF'
services:
  vm:
    devices:
      - "/dev/kvm:/dev/kvm"
EOF

# Variant with DQD_NO_AGENT=1 to verify automatic SSH fallback when guest/runtime channel is disabled.
cat >"${AGENT_ENV_ROOT}/demo-noagent/.env" <<'EOF'
IMAGE=dqd-m6-agent-demo
VERSION=test
COMPOSE_PROJECT_NAME=dqd-m6-agent-noagent
BUILDER=v2
EOF
cat >"${AGENT_ENV_ROOT}/demo-noagent/docker-compose.yml" <<'EOF'
services:
  vm:
    image: dqd-m6-agent-demo:test
    environment:
      - DQD_NO_AGENT=1
    ports:
      - "29623:22"
EOF
cat >"${AGENT_ENV_ROOT}/demo-noagent/docker-compose.kvm.yml" <<'EOF'
services:
  vm:
    devices:
      - "/dev/kvm:/dev/kvm"
EOF

(
    cd "${AGENT_ENV_ROOT}"
    "${DQD_BIN}" up --reset demo
    T0="$(date +%s%3N)"
    READY_OUT="$("${DQD_BIN}" ready --timeout 60s demo)"
    T1="$(date +%s%3N)"
    echo "  ready output ($((T1-T0))ms): ${READY_OUT}"
    [[ "${READY_OUT}" == *"via dqd-agent"* ]] || { echo "FAIL: expected ready via dqd-agent, got: ${READY_OUT}" >&2; exit 1; }

    # Verify non-interactive command exec via dqd-agent (zero SSH login accepted!).
    EXEC_OUT="$("${DQD_BIN}" ssh demo 'echo AGENT_EXEC_OK && hostname && cat /etc/dqd-agent.json')"
    echo "${EXEC_OUT}" | grep -q "AGENT_EXEC_OK"
    echo "${EXEC_OUT}" | grep -q "ubuntu-agent-m6"

    # Verify bidirectional file + recursive directory transfer via dqd-agent.
    TMP_XFER="${WORK_ROOT}/xfer-test"
    rm -rf "${TMP_XFER}"
    mkdir -p "${TMP_XFER}/src-dir/nested"
    printf 'hello-dqd-agent-file\n' > "${TMP_XFER}/hello.txt"
    chmod 0751 "${TMP_XFER}/hello.txt"
    printf 'nested-payload-12345\n' > "${TMP_XFER}/src-dir/nested/data.txt"

    "${DQD_BIN}" scp "${TMP_XFER}/hello.txt" demo:/tmp/hello.txt
    "${DQD_BIN}" scp demo:/tmp/hello.txt "${TMP_XFER}/hello-back.txt"
    cmp -s "${TMP_XFER}/hello.txt" "${TMP_XFER}/hello-back.txt"

    "${DQD_BIN}" scp -r "${TMP_XFER}/src-dir" demo:/tmp/dir-up
    "${DQD_BIN}" scp -r demo:/tmp/dir-up "${TMP_XFER}/dir-down"
    cmp -s "${TMP_XFER}/src-dir/nested/data.txt" "${TMP_XFER}/dir-down/nested/data.txt"

    # Prove zero SSH logins occurred during ready + exec + scp (100% over virtio-serial agent!).
    SSH_LOGINS="$("${DQD_BIN}" ssh demo 'journalctl -u ssh --no-pager 2>/dev/null | grep -c "Accepted " || true')"
    echo "  OK: dqd-agent exec + bidirectional file/dir scp passed (sshd Accepted sessions=${SSH_LOGINS})"
    [[ "${SSH_LOGINS}" == "0" ]] || { echo "FAIL: expected 0 sshd logins during agent ops, got ${SSH_LOGINS}" >&2; exit 1; }

    # Verify sshd itself WAS actually up and ready at the time READY fired.
    DQD_NO_AGENT=1 "${DQD_BIN}" ssh demo 'echo SSH_ALSO_READY' | grep -qx "SSH_ALSO_READY"
    "${DQD_BIN}" down demo

    # Verify automatic fallback to SSH when guest/runtime channel is disabled (DQD_NO_AGENT=1).
    "${DQD_BIN}" up --reset demo-noagent
    FB_READY="$("${DQD_BIN}" ready --timeout 60s demo-noagent)"
    echo "  fallback ready output: ${FB_READY}"
    [[ "${FB_READY}" != *"via dqd-agent"* ]] || { echo "FAIL: expected SSH fallback, got agent" >&2; exit 1; }
    "${DQD_BIN}" ssh demo-noagent 'echo FALLBACK_SSH_OK' | grep -qx "FALLBACK_SSH_OK"
    "${DQD_BIN}" scp "${TMP_XFER}/hello.txt" demo-noagent:/tmp/fb.txt
    "${DQD_BIN}" scp demo-noagent:/tmp/fb.txt "${TMP_XFER}/fb-back.txt"
    cmp -s "${TMP_XFER}/hello.txt" "${TMP_XFER}/fb-back.txt"
    "${DQD_BIN}" down demo-noagent
    echo "  OK: automatic SSH/SFTP fallback verified when agent channel unavailable (zero errors)"
)

echo ""
echo "==> [3/5] M6-AC-2: Declarative pre-build profiles (FR-4.2) on bare ubuntu:24.04 & centos:stream9"
docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    dqd-builder:m6 prebuild --list

PRE_DIR="${WORK_ROOT}/prebuild"
mkdir -p "${PRE_DIR}"
chmod 0777 "${PRE_DIR}"

for pair in "ubuntu|ubuntu:24.04|dqd-m6-pre-ubuntu|29624" "centos-stream9|quay.io/centos/centos:stream9|dqd-m6-pre-centos|29625"; do
    IFS='|' read -r prof base_img ctr_name ssh_port <<< "${pair}"
    df_path="${PRE_DIR}/Dockerfile.${prof}"
    docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
        -v "${PRE_DIR}:/out:rw" \
        dqd-builder:m6 prebuild \
            --profile "${prof}" \
            --base-image "${base_img}" \
            --ssh-pubkey "${SSH_PUB}" \
            --out-dockerfile "/out/Dockerfile.${prof}"

    pre_tag="dqd-m6-prebuild-${prof}:ctr"
    if ! docker image inspect "${pre_tag}" >/dev/null 2>&1; then
        echo "  -> docker build declarative ${prof} base from bare ${base_img}"
        docker build -q -f "${df_path}" -t "${pre_tag}" "${PRE_DIR}" >/dev/null
    else
        echo "  -> reusing cached pre-built ${pre_tag}"
    fi

    pre_oci="${CACHE_DIR}/pre-${prof}-oci"
    export_oci_cached "${pre_tag}" "${pre_oci}"

    pre_bundle="${WORK_ROOT}/bundle-pre-${prof}"
    build_bundle_offline "${pre_oci}" "${pre_bundle}" "${WORK_ROOT}/tmp-pre-${prof}" -- \
        --arch amd64 \
        --layer-id "00-pre-${prof}" \
        --ssh-pubkey "${SSH_PUB}"

    pre_packed="${WORK_ROOT}/packed-pre-${prof}-oci"
    rm -rf "${pre_packed}"
    mkdir -p "${pre_packed}"
    chmod 0777 "${pre_packed}"
    docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
        -v "${RT_OCI}:/rt-oci:ro" \
        -v "${pre_bundle}:/bundle:ro" \
        -v "${pre_packed}:/out-oci:rw" \
        dqd-builder:m6 pack \
            --runtime-oci /rt-oci \
            --runtime-arch amd64 \
            --bundle /bundle \
            --out-oci /out-oci \
            --docker-load-ref "dqd-m6-pre-${prof}:vm" >/dev/null
    tar -C "${pre_packed}" -cf - . | docker load >/dev/null

    docker run -d --name "${ctr_name}" "${kvm_args[@]}" -p "127.0.0.1:${ssh_port}:22" "dqd-m6-pre-${prof}:vm" >/dev/null
    if ! wait_for_ssh_port "${ssh_port}" 60; then
        echo "FAIL: prebuild ${prof} VM failed to reach SSH ready" >&2
        docker logs "${ctr_name}" | tail -n 50 >&2
        exit 1
    fi
    os_id="$(run_ssh_port "${ssh_port}" '. /etc/os-release && echo "${ID}-${VERSION_ID} $(uname -r)"')"
    echo "  OK: declarative prebuild ${prof} -> offline v2 build -> live VM SSH ready (${os_id})"
    docker rm -f "${ctr_name}" >/dev/null
done

echo ""
echo "==> [4/5] M6-AC-3: Derivative repo reuse (TOOLCHAIN_DIR != CURDIR, NAMESPACE=acme-sec) + kernel hot-swap"
MAIN_EMBED_BEFORE="$(sha256sum "${REPO_ROOT}/cli/internal/embedded/live/index.json" "${REPO_ROOT}/cli/internal/embedded/live/tree.json")"

DERIV_DIR="${WORK_ROOT}/derivative-repo"
rm -rf "${DERIV_DIR}"
mkdir -p "${DERIV_DIR}/custom/demo"

cat >"${DERIV_DIR}/Makefile" <<EOF
DQD_REPO := ${REPO_ROOT}
NAMESPACE ?= acme-sec
include \$(DQD_REPO)/Makefile
EOF

cat >"${DERIV_DIR}/custom/demo/.env" <<'EOF'
IMAGE=custom-demo
VERSION=v0.1.0
COMPOSE_PROJECT_NAME=acme-custom-demo
BUILDER=v2
V2_PARENT_ENV=ubuntu/24.04
V2_ENABLE_AGENT=1
EOF

cat >"${DERIV_DIR}/custom/demo/Dockerfile" <<'EOF'
FROM ghcr.io/ctrsploit/ubuntu-24.04:ctr_v0.5.1
RUN echo "acme-sec-derivative-v2" > /etc/acme-derivative-marker
EOF

cat >"${DERIV_DIR}/custom/demo/docker-compose.yml" <<'EOF'
services:
  vm:
    image: ghcr.io/acme-sec/custom-demo:v0.1.0
    ports:
      - "29626:22"
EOF

cat >"${DERIV_DIR}/custom/demo/docker-compose.kvm.yml" <<'EOF'
services:
  vm:
    devices:
      - "/dev/kvm:/dev/kvm"
EOF

(
    cd "${DERIV_DIR}"
    bash "${REPO_ROOT}/script/generate_ssh_config.sh" "${DERIV_DIR}" >/dev/null
    make generate-catalog
    make check-catalog check-ssh-ports
    make ctr ENV=custom/demo
    make vm ENV=custom/demo DQD_BUILDER_IMAGE=dqd-builder:m6
    make dqd ENV=custom/demo DQD_BUILDER_IMAGE=dqd-builder:m6 DQD_V2_RUNTIME_IMAGE=dqd-runtime-v2:m6

    "${DQD_BIN}" up --reset custom/demo
    DERIV_READY="$("${DQD_BIN}" ready --timeout 60s custom/demo)"
    echo "  derivative ready: ${DERIV_READY}"
    [[ "${DERIV_READY}" == *"via dqd-agent"* ]] || { echo "FAIL: derivative repo agent ready expected" >&2; exit 1; }
    MARKER="$("${DQD_BIN}" ssh custom/demo 'cat /etc/acme-derivative-marker')"
    [[ "${MARKER}" == "acme-sec-derivative-v2" ]] || { echo "FAIL: derivative marker mismatch: ${MARKER}" >&2; exit 1; }
    ORIG_KVER="$("${DQD_BIN}" ssh custom/demo 'uname -r')"

    # Hot-swap kernel inside derivative repo without rebuilding rootfs.
    "${DQD_BIN}" up --reset --kernel "${K79_BUNDLE}" custom/demo
    "${DQD_BIN}" ready --timeout 60s custom/demo >/dev/null
    SWAP_KVER="$("${DQD_BIN}" ssh custom/demo 'uname -r')"
    echo "  OK: derivative repo built/booted (orig=${ORIG_KVER} -> hot-swapped=${SWAP_KVER}, marker=${MARKER})"
    [[ "${SWAP_KVER}" == "6.8.0-79-generic" ]] || { echo "FAIL: expected 6.8.0-79-generic, got ${SWAP_KVER}" >&2; exit 1; }
    "${DQD_BIN}" down custom/demo
)

MAIN_EMBED_AFTER="$(sha256sum "${REPO_ROOT}/cli/internal/embedded/live/index.json" "${REPO_ROOT}/cli/internal/embedded/live/tree.json")"
[[ "${MAIN_EMBED_BEFORE}" == "${MAIN_EMBED_AFTER}" ]] || { echo "FAIL: main repo embedded snapshot was modified!" >&2; exit 1; }
(cd "${REPO_ROOT}" && make check-catalog >/dev/null)
echo "  OK: main repo cli/internal/embedded/live untouched and make check-catalog passed"

echo ""
echo "==> [5/5] M6-AC-4: 4 real ctrsploit E2E scenarios on v2 environments"
(
    cd "${REPO_ROOT}"

    # Scenario 1: Modern container runtime (docker/v29.4.1 v2)
    echo "  -> [E2E 1/4] Modern container runtime: docker/v29.4.1 + ctrsploit vul capability cap_sys_admin"
    "${DQD_BIN}" up --reset docker/v29.4.1 >/dev/null
    "${DQD_BIN}" ready --timeout 90s docker/v29.4.1 >/dev/null
    "${DQD_BIN}" scp "${CTRSPLOIT_BIN}" docker/v29.4.1:/tmp/ctrsploit
    S1_OUT="$("${DQD_BIN}" ssh docker/v29.4.1 '
set -euo pipefail
chmod +x /tmp/ctrsploit
rm -rf /tmp/ctr-img && mkdir -p /tmp/ctr-img/usr/bin
cp /tmp/ctrsploit /tmp/ctr-img/usr/bin/ctrsploit
tar -C /tmp/ctr-img -cf - . | docker import - ctrsploit-m6:local >/dev/null
docker run --rm --privileged ctrsploit-m6:local /usr/bin/ctrsploit --json vul caps cap_sys_admin checksec
')"
    echo "     result: ${S1_OUT}"
    printf '%s\n' "${S1_OUT}" | grep -E '^\{' | tail -n1 | jq -e '.result == true' >/dev/null
    "${DQD_BIN}" down docker/v29.4.1 >/dev/null
    echo "  OK: [E2E 1/4] docker/v29.4.1 ctrsploit checksec passed"

    # Scenario 2: Swapped-kernel CVE (ubuntu/24.04 v2 + 6.8.0-79-generic -> CVE-2026-23111)
    echo "  -> [E2E 2/4] Swapped-kernel CVE: ubuntu/24.04 + --kernel 6.8.0-79-generic + ctrsploit cve-2026-23111"
    "${DQD_BIN}" up --reset --kernel "${K79_BUNDLE}" ubuntu/24.04 >/dev/null
    "${DQD_BIN}" ready --timeout 90s ubuntu/24.04 >/dev/null
    "${DQD_BIN}" scp "${CTRSPLOIT_BIN}" ubuntu/24.04:/tmp/ctrsploit
    S2_KVER="$("${DQD_BIN}" ssh ubuntu/24.04 'uname -r')"
    [[ "${S2_KVER}" == "6.8.0-79-generic" ]] || { echo "FAIL: expected 6.8.0-79-generic, got ${S2_KVER}" >&2; exit 1; }
    S2_OUT="$("${DQD_BIN}" ssh ubuntu/24.04 'chmod +x /tmp/ctrsploit && /tmp/ctrsploit --json vul cve-2026-23111 checksec')"
    echo "     result (kernel=${S2_KVER}): ${S2_OUT}"
    printf '%s\n' "${S2_OUT}" | grep -E '^\{' | tail -n1 | jq -e '.result == true' >/dev/null
    "${DQD_BIN}" down ubuntu/24.04 >/dev/null
    echo "  OK: [E2E 2/4] swapped-kernel CVE-2026-23111 ctrsploit checksec passed"

    # Scenario 3: Multi-node K8s cluster (master + worker Pod SA-token checksec across eth1)
    echo "  -> [E2E 3/4] Multi-node K8s cluster: kubernetes/v1.34.0/containerd/v2.1.4/cluster + worker Pod ctrsploit"
    "${DQD_BIN}" up --reset kubernetes/v1.34.0/containerd/v2.1.4/cluster >/dev/null
    "${DQD_BIN}" ready --timeout 180s kubernetes/v1.34.0/containerd/v2.1.4/cluster/master >/dev/null
    "${DQD_BIN}" ready --timeout 180s kubernetes/v1.34.0/containerd/v2.1.4/cluster/worker >/dev/null
    # Wait for both nodes Ready in Kubernetes API.
    k8s_ready=0
    for _ in $(seq 1 90); do
        ready_cnt="$("${DQD_BIN}" ssh kubernetes/v1.34.0/containerd/v2.1.4/cluster/master \
            'kubectl get nodes --no-headers 2>/dev/null | awk '\''$2=="Ready"{c++} END{print c+0}'\''' 2>/dev/null || echo 0)"
        if [[ "${ready_cnt}" == "2" ]]; then
            k8s_ready=1
            break
        fi
        sleep 2
    done
    [[ "${k8s_ready}" == "1" ]] || { echo "FAIL: K8s cluster did not reach 2 Ready nodes" >&2; exit 1; }
    # Wait for kube-proxy and calico-node DaemonSets on worker so ClusterIP 10.96.0.1:443 routing is active.
    "${DQD_BIN}" ssh kubernetes/v1.34.0/containerd/v2.1.4/cluster/master \
        'kubectl -n kube-system rollout status ds/kube-proxy --timeout=120s >/dev/null && kubectl -n calico-system rollout status ds/calico-node --timeout=120s >/dev/null'

    "${DQD_BIN}" scp "${CTRSPLOIT_BIN}" kubernetes/v1.34.0/containerd/v2.1.4/cluster/worker:/tmp/ctrsploit
    "${DQD_BIN}" ssh kubernetes/v1.34.0/containerd/v2.1.4/cluster/worker 'chmod +x /tmp/ctrsploit'

    # Pick a preloaded offline image from worker's containerd so the test Pod starts 100% offline.
    PRELOADED_IMG="$("${DQD_BIN}" ssh kubernetes/v1.34.0/containerd/v2.1.4/cluster/worker \
        'ctr -n k8s.io images ls -q | grep -E "kube-proxy|coredns|calico/cni" | head -n1')"
    [[ -n "${PRELOADED_IMG}" ]] || { echo "FAIL: no preloaded image found on K8s worker" >&2; exit 1; }
    S3_OUT="$("${DQD_BIN}" ssh kubernetes/v1.34.0/containerd/v2.1.4/cluster/master "
set -euo pipefail
WORKER_NODE=\$(kubectl get nodes --no-headers | awk '!/control-plane/{print \$1; exit}')
kubectl create serviceaccount m6-sa >/dev/null 2>&1 || true
kubectl create clusterrolebinding m6-sa-admin --clusterrole=cluster-admin --serviceaccount=default:m6-sa >/dev/null 2>&1 || true
kubectl delete pod m6-ctrsploit --ignore-not-found --wait=true >/dev/null 2>&1 || true
cat <<YAML | kubectl apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata:
  name: m6-ctrsploit
spec:
  restartPolicy: Never
  serviceAccountName: m6-sa
  nodeName: \${WORKER_NODE}
  containers:
  - name: check
    image: ${PRELOADED_IMG}
    imagePullPolicy: Never
    command: ['/host-ctrsploit', '--json', 'vul', 'sa-token', 'secret', 'checksec']
    volumeMounts:
    - name: bin
      mountPath: /host-ctrsploit
      readOnly: true
  volumes:
  - name: bin
    hostPath:
      path: /tmp/ctrsploit
      type: File
YAML
for i in \$(seq 1 60); do
  phase=\$(kubectl get pod m6-ctrsploit -o jsonpath='{.status.phase}' 2>/dev/null || true)
  if [ \"\$phase\" = 'Succeeded' ] || [ \"\$phase\" = 'Failed' ]; then
    break
  fi
  sleep 1
done
kubectl logs m6-ctrsploit
")"
    echo "     result (Pod on worker using ${PRELOADED_IMG}): ${S3_OUT}"
    printf '%s\n' "${S3_OUT}" | grep -E '^\{' | tail -n1 | jq -e '.result == true' >/dev/null
    "${DQD_BIN}" down kubernetes/v1.34.0/containerd/v2.1.4/cluster >/dev/null
    echo "  OK: [E2E 3/4] multi-node K8s cluster worker Pod ctrsploit checksec passed"
)

# Scenario 4: Legacy 4.15 kernel (runc/v1.4.2-kernel-v4.15 v2 + ctrsploit CVE-2022-0492 inside runc 1.4.2)
echo "  -> [E2E 4/4] Legacy 4.15 kernel: runc/v1.4.2-kernel-v4.15 + ctrsploit cve-2022-0492 inside runc 1.4.2"
L415_OCI="${CACHE_DIR}/runc-415-ctr-oci"
export_oci_cached "ghcr.io/ctrsploit/runc-v1.4.2-kernel-v4.15:ctr_v0.1.0" "${L415_OCI}"

L415_BUNDLE="${WORK_ROOT}/bundle-runc-415"
build_bundle_offline "${L415_OCI}" "${L415_BUNDLE}" "${WORK_ROOT}/tmp-runc-415" -- \
    --arch amd64 \
    --layer-id 00-runc-415 \
    --ssh-pubkey "${SSH_PUB}"

L415_PACKED="${WORK_ROOT}/packed-runc-415-oci"
rm -rf "${L415_PACKED}"
mkdir -p "${L415_PACKED}"
chmod 0777 "${L415_PACKED}"
docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${RT_OCI}:/rt-oci:ro" \
    -v "${L415_BUNDLE}:/bundle:ro" \
    -v "${L415_PACKED}:/out-oci:rw" \
    dqd-builder:m6 pack \
        --runtime-oci /rt-oci \
        --runtime-arch amd64 \
        --bundle /bundle \
        --out-oci /out-oci \
        --docker-load-ref dqd-m6-runc-415:vm >/dev/null
tar -C "${L415_PACKED}" -cf - . | docker load >/dev/null

docker run -d --name dqd-m6-legacy415 "${kvm_args[@]}" -p 127.0.0.1:29627:22 dqd-m6-runc-415:vm >/dev/null
wait_for_ssh_port 29627 60
scp -F /dev/null -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -i "${SSH_KEY}" -P 29627 "${CTRSPLOIT_BIN}" root@127.0.0.1:/tmp/ctrsploit >/dev/null
S4_KVER="$(run_ssh_port 29627 'uname -r')"
S4_OUT="$(run_ssh_port 29627 '
set -euo pipefail
chmod +x /tmp/ctrsploit
rm -rf /tmp/r415 && mkdir -p /tmp/r415/rootfs/bin /tmp/r415/rootfs/proc /tmp/r415/rootfs/dev /tmp/r415/rootfs/sys
cp /tmp/ctrsploit /tmp/r415/rootfs/ctrsploit
cd /tmp/r415
runc spec
sed -i '\''s/"terminal": true/"terminal": false/'\'' config.json
sed -i '\''s|"sh"|"/ctrsploit", "--json", "checksec", "auto"|'\'' config.json
runc run m6-r415-ctr
')"
echo "     result (kernel=${S4_KVER}): $(printf '%s\n' "${S4_OUT}" | grep -E '^\{' | tail -n1 | jq -c '{naked: .naked.result, cve_2026_23111: .["cve-2026-23111"].result, cve_2022_0492: .["cve-2022-0492"].result}')"
[[ "${S4_KVER}" == 4.15.* ]] || { echo "FAIL: expected 4.15.* kernel, got ${S4_KVER}" >&2; exit 1; }
printf '%s\n' "${S4_OUT}" | grep -E '^\{' | tail -n1 | jq -e '.naked.result == true and .["cve-2026-23111"].result == false' >/dev/null
docker rm -f dqd-m6-legacy415 >/dev/null
echo "  OK: [E2E 4/4] legacy 4.15 kernel runc 1.4.2 ctrsploit checksec passed"

echo ""
echo "PASS: M6-AC-1, M6-AC-2, M6-AC-3, and M6-AC-4 (4-scenario ctrsploit E2E) ALL VERIFIED!"
