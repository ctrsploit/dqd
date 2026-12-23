#!/usr/bin/env bash
# End-to-end real-VM verification suite for M2 (AC-1, AC-2, AC-3).
#
# Usage:
#   bash builder/test/verify_m2.sh
#
# Environment variables:
#   DQD_M2_CACHE   Cache directory for downloaded Ubuntu .deb/.ddeb packages
#                  (default: /tmp/dqd-m2-cache)
#   DQD_M2_WORKDIR Working directory for temporary bundles, OCI layouts, and
#                  isolated DQD_CACHE (default: /tmp/dqd-m2-verify)
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
CACHE_ROOT="${DQD_M2_CACHE:-/tmp/dqd-m2-cache}"
WORK_ROOT="${DQD_M2_WORKDIR:-/tmp/dqd-m2-verify}"
export DQD_CACHE="${WORK_ROOT}/dqd-cache"

DQD_BIN="${REPO_ROOT}/bin/dqd"
OOT_CTR="dqd-m2-oot-vm"
OOT_NET="dqd-m2-oot-net"
OOT_SSH_PORT="22241"
REG_CTR="dqd-m2-registry"
REG_PORT="${DQD_M2_REG_PORT:-5057}"
REG_ADDR="127.0.0.1:${REG_PORT}"

mkdir -p "${CACHE_ROOT}/debs" "${WORK_ROOT}" "${DQD_CACHE}"

SSH_KEY="${WORK_ROOT}/id_ed25519"
if [[ ! -f "${SSH_KEY}" ]]; then
    ssh-keygen -t ed25519 -N "" -f "${SSH_KEY}" -q
fi
SSH_PUBKEY="$(cat "${SSH_KEY}.pub")"

cleanup() {
    "${DQD_BIN}" --no-update down docker/v29.4.1 >/dev/null 2>&1 || true
    docker rm -f "${OOT_CTR}" "${REG_CTR}" >/dev/null 2>&1 || true
    docker network rm "${OOT_NET}" >/dev/null 2>&1 || true
    docker rmi -f \
        "${REG_ADDR}/dqd-m2/kernel:6.8.0-107-generic" \
        "${REG_ADDR}/dqd-m2/kernel:6.8.0-149-generic" \
        "${REG_ADDR}/dqd-m2/kernel:6.8.0-149-generic-dbg" >/dev/null 2>&1 || true
}
trap cleanup EXIT

download_cached() {
    local url="$1"
    local dst="$2"
    mkdir -p "$(dirname "${dst}")"
    if [[ -s "${dst}" ]]; then
        echo "    [cache hit] $(basename "${dst}")"
        return 0
    fi
    echo "    [download]  ${url}"
    curl -fSL --retry 3 --retry-delay 2 -o "${dst}.part" "${url}"
    mv "${dst}.part" "${dst}"
}

build_kernel_bundle_offline() {
    local deb_dir="$1"
    local out_dir="$2"
    local tmp_dir="${WORK_ROOT}/kb-tmp"
    rm -rf "${out_dir}" "${tmp_dir}"
    mkdir -p "${out_dir}" "${tmp_dir}"
    chmod 0777 "${out_dir}" "${tmp_dir}"

    docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
        -v "${deb_dir}:/debs:ro" \
        -v "${out_dir}:/out:rw" \
        -v "${tmp_dir}:/worktmp:rw" \
        dqd-builder:local kernel-bundle \
            --from-dir /debs \
            --out /out \
            --temp-dir /worktmp
}

wait_for_ssh_key() {
    local port="$1"
    local timeout_sec="$2"
    local elapsed=0
    while [[ "${elapsed}" -lt "${timeout_sec}" ]]; do
        if timeout 5 ssh -F /dev/null -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
            -o BatchMode=yes -o ConnectTimeout=2 -i "${SSH_KEY}" \
            -p "${port}" root@127.0.0.1 "true" >/dev/null 2>&1; then
            return 0
        fi
        sleep 1
        elapsed=$((elapsed + 1))
    done
    return 1
}

run_ssh_key() {
    local port="$1"
    shift
    ssh -F /dev/null -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
        -o BatchMode=yes -o ConnectTimeout=5 -i "${SSH_KEY}" \
        -p "${port}" root@127.0.0.1 "$@"
}

# Parse duration token like "3ms", "245ms", "1.2s", "1s" into integer milliseconds.
parse_duration_ms() {
    local raw="$1"
    awk -v s="${raw}" 'BEGIN {
        if (s ~ /ms$/) { sub(/ms$/, "", s); printf "%d\n", s + 0.5; exit }
        if (s ~ /µs$/ || s ~ /us$/) { printf "1\n"; exit }
        if (s ~ /s$/)  { sub(/s$/, "", s);  printf "%d\n", (s * 1000) + 0.5; exit }
        print 999999
    }'
}

echo "==> [1/5] Building dqd-builder:local, dqd-runtime-v2:m2, and bin/dqd"
docker build -f "${REPO_ROOT}/builder/Dockerfile.builder" -t dqd-builder:local "${REPO_ROOT}" >/dev/null
docker build -f "${REPO_ROOT}/dqd/v2/Dockerfile" -t dqd-runtime-v2:m2 "${REPO_ROOT}" >/dev/null
make -C "${REPO_ROOT}" cli >/dev/null
echo "    tools ready: dqd-builder:local, dqd-runtime-v2:m2, ${DQD_BIN}"

echo ""
echo "==> [2/5] M2-AC-1a: Independent 3-kernel swap on ONE identical docker/v29.4.1 Rootfs"
# Download 3 distinct Ubuntu kernel trios (linux-image + linux-modules + linux-modules-extra).
# 1) 5.15.0-173-generic (Jammy, tests EROFS 5.4-baseline + ^orphan_file compatibility)
K1_DIR="${CACHE_ROOT}/debs/5.15.0-173-generic"
download_cached "https://security.ubuntu.com/ubuntu/pool/main/l/linux-signed/linux-image-5.15.0-173-generic_5.15.0-173.183_amd64.deb" "${K1_DIR}/linux-image.deb"
download_cached "https://security.ubuntu.com/ubuntu/pool/main/l/linux/linux-modules-5.15.0-173-generic_5.15.0-173.183_amd64.deb" "${K1_DIR}/linux-modules.deb"
download_cached "https://security.ubuntu.com/ubuntu/pool/main/l/linux/linux-modules-extra-5.15.0-173-generic_5.15.0-173.183_amd64.deb" "${K1_DIR}/linux-modules-extra.deb"

# 2) 6.8.0-79-generic (Noble, CVE-2026-23111 vulnerable kernel)
K2_DIR="${CACHE_ROOT}/debs/6.8.0-79-generic"
download_cached "https://snapshot.ubuntu.com/ubuntu/20251001T000000Z/pool/main/l/linux-signed/linux-image-6.8.0-79-generic_6.8.0-79.79_amd64.deb" "${K2_DIR}/linux-image.deb"
download_cached "https://snapshot.ubuntu.com/ubuntu/20251001T000000Z/pool/main/l/linux/linux-modules-6.8.0-79-generic_6.8.0-79.79_amd64.deb" "${K2_DIR}/linux-modules.deb"
download_cached "https://snapshot.ubuntu.com/ubuntu/20251001T000000Z/pool/main/l/linux/linux-modules-extra-6.8.0-79-generic_6.8.0-79.79_amd64.deb" "${K2_DIR}/linux-modules-extra.deb"

# 3) 6.8.0-107-generic (Noble, CVE-2026-23111 fixed kernel)
K3_DIR="${CACHE_ROOT}/debs/6.8.0-107-generic"
download_cached "https://security.ubuntu.com/ubuntu/pool/main/l/linux-signed/linux-image-6.8.0-107-generic_6.8.0-107.107_amd64.deb" "${K3_DIR}/linux-image.deb"
download_cached "https://security.ubuntu.com/ubuntu/pool/main/l/linux/linux-modules-6.8.0-107-generic_6.8.0-107.107_amd64.deb" "${K3_DIR}/linux-modules.deb"
download_cached "https://security.ubuntu.com/ubuntu/pool/main/l/linux/linux-modules-extra-6.8.0-107-generic_6.8.0-107.107_amd64.deb" "${K3_DIR}/linux-modules-extra.deb"

BUNDLES_DIR="${WORK_ROOT}/bundles"
for kver in 5.15.0-173-generic 6.8.0-79-generic 6.8.0-107-generic; do
    echo "  -> Building offline Kernel Bundle: ${kver}"
    build_kernel_bundle_offline "${CACHE_ROOT}/debs/${kver}" "${BUNDLES_DIR}/${kver}"
done

# Verify 5.15 capability inference (EROFS 5.4-lz4hc + ext4 ^orphan_file).
jq -e '.capabilities.fs.erofs_profile == "5.4-lz4hc"' "${BUNDLES_DIR}/5.15.0-173-generic/kernel-meta.json" >/dev/null
jq -e '.capabilities.fs.ext4_disable_features | index("orphan_file") != null' "${BUNDLES_DIR}/5.15.0-173-generic/kernel-meta.json" >/dev/null
echo "  -> Verified 5.15.0-173-generic kernel-meta.json (erofs_profile=5.4-lz4hc, ext4_disable_features includes orphan_file)"

# Start ephemeral local registry:2 for OCI Kernel Bundle distribution verification.
docker rm -f "${REG_CTR}" >/dev/null 2>&1 || true
docker run -d --rm --name "${REG_CTR}" -p "${REG_ADDR}:5000" registry:2 >/dev/null
sleep 1

# Pack 6.8.0-107-generic into a FROM-scratch OCI Kernel Bundle image and push to local registry.
K3_OCI="${WORK_ROOT}/kernel-oci-6.8.0-107"
rm -rf "${K3_OCI}" && mkdir -p "${K3_OCI}" && chmod 0777 "${K3_OCI}"
docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${BUNDLES_DIR}/6.8.0-107-generic:/kbundle:ro" \
    -v "${K3_OCI}:/out-oci:rw" \
    dqd-builder:local pack-kernel --kernel-dir /kbundle --out-oci /out-oci

K3_OCI_REF="${REG_ADDR}/dqd-m2/kernel:6.8.0-107-generic"
docker run --rm --network=host --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${K3_OCI}:/in-oci:ro" \
    dqd-builder:local push --oci-layout /in-oci --ref "${K3_OCI_REF}" --plain-http
docker rmi -f "${K3_OCI_REF}" >/dev/null 2>&1 || true

# Boot docker/v29.4.1 with all 3 Kernel Bundles WITHOUT rebuilding Rootfs:
#   - 5.15.0-173-generic & 6.8.0-79-generic via local directory (--kernel <path>)
#   - 6.8.0-107-generic via OCI image ref (--kernel <registry-ref>, auto pull + cache)
BASELINE_LAYER_SHA=""
for entry in \
    "5.15.0-173-generic|${BUNDLES_DIR}/5.15.0-173-generic|local-dir" \
    "6.8.0-79-generic|${BUNDLES_DIR}/6.8.0-79-generic|local-dir" \
    "6.8.0-107-generic|${K3_OCI_REF}|oci-image"; do
    IFS='|' read -r kver kspec kmode <<<"${entry}"
    echo "  -> Booting docker/v29.4.1 with --kernel ${kspec} (${kmode})"
    (cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update down docker/v29.4.1 >/dev/null 2>&1 || true)
    (cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update up --kernel "${kspec}" --reset docker/v29.4.1)
    (cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ready --timeout 120s --interval 2s docker/v29.4.1)

    layer_shas="$(docker exec docker-29-4-1-vm-1 sh -c 'sha256sum /dqd/layers/*' | sort)"
    if [[ -z "${BASELINE_LAYER_SHA}" ]]; then
        BASELINE_LAYER_SHA="${layer_shas}"
    elif [[ "${layer_shas}" != "${BASELINE_LAYER_SHA}" ]]; then
        echo "ERROR: Rootfs layer SHA256 changed across kernel swap!" >&2
        exit 1
    fi

    got_kver="$(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ssh docker/v29.4.1 "uname -r" | tr -d '\r\n')"
    echo "     guest uname -r: ${got_kver}"
    if [[ "${got_kver}" != "${kver}" ]]; then
        echo "ERROR: expected uname -r=${kver}, got ${got_kver}" >&2
        exit 1
    fi

    (cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ssh docker/v29.4.1 "
        set -eu
        modprobe nf_tables
        lsmod | grep -q '^nf_tables'
        grep -q 'lowerdir=/run/dqd/layers/01:/run/dqd/layers/00' /proc/mounts
        findmnt -n -o FSTYPE,SOURCE /var/lib/docker | grep -qE '^ext4[[:space:]]+/dev/vd'
    ")
    echo "     [PASS] ${kver} (${kmode}): uname -r, modprobe nf_tables, EROFS layers, and ext4 /var/lib/docker verified"
done
echo "  -> [M2-AC-1a PASS] All 3 kernels (2 local-dir + 1 OCI-image) booted on identical Rootfs layers:"
echo "${BASELINE_LAYER_SHA}" | sed 's/^/     /'
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update down docker/v29.4.1 >/dev/null 2>&1 || true)

echo ""
echo "==> [3/5] M2-AC-1b: Out-of-tree .ko + /lib/modules/<kver>/build overlay merge"
OOT_BUILD_DIR="${WORK_ROOT}/oot-ctx"
rm -rf "${OOT_BUILD_DIR}"
mkdir -p "${OOT_BUILD_DIR}"

cat > "${OOT_BUILD_DIR}/dqd_oot_test.c" <<'EOF'
#include <linux/init.h>
#include <linux/kernel.h>
#include <linux/module.h>

MODULE_LICENSE("GPL");
MODULE_DESCRIPTION("dqd M2 out-of-tree module overlay merge test");

static int __init dqd_oot_init(void)
{
    pr_info("DQD_OOT_MODULE_LOADED\n");
    return 0;
}

static void __exit dqd_oot_exit(void)
{
    pr_info("DQD_OOT_MODULE_UNLOADED\n");
}

module_init(dqd_oot_init);
module_exit(dqd_oot_exit);
EOF

cat > "${OOT_BUILD_DIR}/Makefile" <<'EOF'
obj-m += dqd_oot_test.o
EOF

cat > "${OOT_BUILD_DIR}/Dockerfile" <<'EOF'
FROM ghcr.io/ctrsploit/ubuntu-24.04:ctr_v0.5.1
COPY dqd_oot_test.c Makefile /tmp/oot/
RUN set -eux; \
    KVER="$(ls /usr/lib/modules | head -n1)"; \
    apt-get update; \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        "linux-headers-${KVER}" gcc make; \
    make -C "/lib/modules/${KVER}/build" M=/tmp/oot modules; \
    install -D -m 0644 /tmp/oot/dqd_oot_test.ko "/usr/lib/modules/${KVER}/updates/dqd_oot_test.ko"; \
    rm -rf /tmp/oot /var/lib/apt/lists/*
EOF

docker build --platform linux/amd64 -t dqd-m2-oot-ctr:test "${OOT_BUILD_DIR}" >/dev/null

for d in runtime-oci parent-oci child-oci parent-bundle child-bundle child-pack oot-tmp; do
    rm -rf "${WORK_ROOT}/${d}"
    mkdir -p "${WORK_ROOT}/${d}"
    chmod 0777 "${WORK_ROOT}/${d}"
done

skopeo copy docker-daemon:dqd-runtime-v2:m2 "oci:${WORK_ROOT}/runtime-oci:latest" >/dev/null
skopeo copy docker-daemon:ghcr.io/ctrsploit/ubuntu-24.04:ctr_v0.5.1 "oci:${WORK_ROOT}/parent-oci:latest" >/dev/null
skopeo copy docker-daemon:dqd-m2-oot-ctr:test "oci:${WORK_ROOT}/child-oci:latest" >/dev/null
chmod -R a+rX "${WORK_ROOT}/runtime-oci" "${WORK_ROOT}/parent-oci" "${WORK_ROOT}/child-oci"

docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${WORK_ROOT}/parent-oci:/in:ro" \
    -v "${WORK_ROOT}/parent-bundle:/out:rw" \
    -v "${WORK_ROOT}/oot-tmp:/worktmp:rw" \
    dqd-builder:local build \
        --oci-layout /in --out /out --temp-dir /worktmp \
        --layer-id 00-ubuntu-24.04 --hostname oot-test --ssh-pubkey "${SSH_PUBKEY}" >/dev/null

docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${WORK_ROOT}/child-oci:/in:ro" \
    -v "${WORK_ROOT}/parent-oci:/parent-oci:ro" \
    -v "${WORK_ROOT}/parent-bundle:/parent-bundle:ro" \
    -v "${WORK_ROOT}/child-bundle:/out:rw" \
    -v "${WORK_ROOT}/oot-tmp:/worktmp:rw" \
    dqd-builder:local build \
        --oci-layout /in --parent-oci-layout /parent-oci --parent-bundle /parent-bundle \
        --out /out --temp-dir /worktmp --layer-id 01-oot-mod >/dev/null

docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${WORK_ROOT}/runtime-oci:/runtime:ro" \
    -v "${WORK_ROOT}/child-bundle:/bundle:ro" \
    -v "${WORK_ROOT}/child-pack:/out-oci:rw" \
    dqd-builder:local pack --runtime-oci /runtime --bundle /bundle --out-oci /out-oci >/dev/null

docker rmi -f dqd-m2-oot-vm:test >/dev/null 2>&1 || true
skopeo copy "oci:${WORK_ROOT}/child-pack:latest" docker-daemon:dqd-m2-oot-vm:test >/dev/null

docker network rm "${OOT_NET}" >/dev/null 2>&1 || true
docker network create "${OOT_NET}" >/dev/null
kvm_args=()
[[ -e /dev/kvm ]] && kvm_args+=(--device /dev/kvm:/dev/kvm)
docker rm -f "${OOT_CTR}" >/dev/null 2>&1 || true
docker run -d --rm --name "${OOT_CTR}" --network "${OOT_NET}" "${kvm_args[@]}" \
    -p "127.0.0.1:${OOT_SSH_PORT}:22" dqd-m2-oot-vm:test >/dev/null

if ! wait_for_ssh_key "${OOT_SSH_PORT}" 90; then
    echo "ERROR: OOT module VM SSH not ready. Logs:" >&2
    docker logs "${OOT_CTR}" >&2 || true
    exit 1
fi

run_ssh_key "${OOT_SSH_PORT}" "
    set -eu
    kver=\$(uname -r)
    test -f \"/lib/modules/\${kver}/build/Makefile\"
    test -f \"/lib/modules/\${kver}/updates/dqd_oot_test.ko\"
    modprobe nf_tables
    lsmod | grep -q '^nf_tables'
    depmod -a
    modprobe dqd_oot_test
    lsmod | grep -q '^dqd_oot_test'
    dmesg | grep -q 'DQD_OOT_MODULE_LOADED'
    touch \"/lib/modules/\${kver}/.rw-probe\"
    rm -f \"/lib/modules/\${kver}/.rw-probe\"
    echo \"[oot-guest] kver=\${kver}, build headers visible, nf_tables + dqd_oot_test loaded\"
"
docker rm -f "${OOT_CTR}" >/dev/null 2>&1 || true
docker network rm "${OOT_NET}" >/dev/null 2>&1 || true
echo "  -> [M2-AC-1b PASS] Third-party out-of-tree .ko and build headers merged cleanly"

echo ""
echo "==> [4/5] M2-AC-2: Kernel GDB debugging with real vmlinux, nokaslr, and breakpoint hit"
DBG_KVER="6.8.0-149-generic"
DBG_DEB_DIR="${CACHE_ROOT}/debs/${DBG_KVER}-dbg"
download_cached "https://security.ubuntu.com/ubuntu/pool/main/l/linux-signed/linux-image-6.8.0-149-generic_6.8.0-149.149_amd64.deb" "${DBG_DEB_DIR}/linux-image.deb"
download_cached "https://security.ubuntu.com/ubuntu/pool/main/l/linux/linux-modules-6.8.0-149-generic_6.8.0-149.149_amd64.deb" "${DBG_DEB_DIR}/linux-modules.deb"
download_cached "https://security.ubuntu.com/ubuntu/pool/main/l/linux/linux-modules-extra-6.8.0-149-generic_6.8.0-149.149_amd64.deb" "${DBG_DEB_DIR}/linux-modules-extra.deb"
download_cached "http://ddebs.ubuntu.com/pool/main/l/linux/linux-image-unsigned-6.8.0-149-generic-dbgsym_6.8.0-149.149_amd64.ddeb" "${DBG_DEB_DIR}/linux-image-dbgsym.ddeb"

DBG_BUNDLE="${BUNDLES_DIR}/${DBG_KVER}-dbg"
echo "  -> Building offline debug Kernel Bundle (extracting vmlinux from .ddeb)..."
t0="$(date +%s)"
build_kernel_bundle_offline "${DBG_DEB_DIR}" "${DBG_BUNDLE}"
t1="$(date +%s)"
echo "     debug Kernel Bundle built in $((t1 - t0))s"

jq -e '.debug.vmlinux == "debug/vmlinux"' "${DBG_BUNDLE}/kernel-meta.json" >/dev/null
VMLINUX_PATH="${DBG_BUNDLE}/debug/vmlinux"
WANT_SHA="$(jq -r '.debug.vmlinux_sha256' "${DBG_BUNDLE}/kernel-meta.json")"
GOT_SHA="sha256:$(sha256sum "${VMLINUX_PATH}" | awk '{print $1}')"
if [[ "${GOT_SHA}" != "${WANT_SHA}" ]]; then
    echo "ERROR: vmlinux sha256 mismatch: got ${GOT_SHA} want ${WANT_SHA}" >&2
    exit 1
fi
echo "     verified debug/vmlinux ($(du -h "${VMLINUX_PATH}" | awk '{print $1}'), ${GOT_SHA:0:23}...)"

# Also verify local self-compiled kernel import path (ImportLocal) using the extracted vmlinuz + vmlinux.
LOCAL_IMPORT_BUNDLE="${BUNDLES_DIR}/local-import-check"
rm -rf "${LOCAL_IMPORT_BUNDLE}"
mkdir -p "${LOCAL_IMPORT_BUNDLE}"
chmod 0777 "${LOCAL_IMPORT_BUNDLE}"
docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${DBG_BUNDLE}:/src:ro" \
    -v "${LOCAL_IMPORT_BUNDLE}:/out:rw" \
    dqd-builder:local kernel-bundle \
        --kernel-image /src/vmlinuz \
        --vmlinux /src/debug/vmlinux \
        --config /src/debug/config \
        --out /out >/dev/null
jq -e '.version == "6.8.0-149-generic" and .debug.vmlinux == "debug/vmlinux"' "${LOCAL_IMPORT_BUNDLE}/kernel-meta.json" >/dev/null
echo "     verified ImportLocal (--kernel-image + --vmlinux + bzImage auto version detection)"

# Pack 6.8.0-149-generic as both standard (no debug) and -dbg OCI images and verify Layer 0 sharing.
DBG_STD_OCI="${WORK_ROOT}/kernel-oci-6.8.0-149-std"
DBG_FULL_OCI="${WORK_ROOT}/kernel-oci-6.8.0-149-dbg"
rm -rf "${DBG_STD_OCI}" "${DBG_FULL_OCI}"
mkdir -p "${DBG_STD_OCI}" "${DBG_FULL_OCI}"
chmod 0777 "${DBG_STD_OCI}" "${DBG_FULL_OCI}"

docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${DBG_BUNDLE}:/kbundle:ro" \
    -v "${DBG_STD_OCI}:/out-oci:rw" \
    dqd-builder:local pack-kernel --kernel-dir /kbundle --out-oci /out-oci
docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${DBG_BUNDLE}:/kbundle:ro" \
    -v "${DBG_FULL_OCI}:/out-oci:rw" \
    dqd-builder:local pack-kernel --kernel-dir /kbundle --out-oci /out-oci --include-debug

get_oci_layer0() {
    local dir="$1"
    local mf_hex
    mf_hex="$(jq -r '.manifests[0].digest | sub("^sha256:"; "")' "${dir}/index.json")"
    jq -r '.layers[0].digest' "${dir}/blobs/sha256/${mf_hex}"
}
std_l0="$(get_oci_layer0 "${DBG_STD_OCI}")"
dbg_l0="$(get_oci_layer0 "${DBG_FULL_OCI}")"
if [[ "${std_l0}" != "${dbg_l0}" ]]; then
    echo "ERROR: standard and -dbg kernel OCI images do not share Layer 0 (${std_l0} != ${dbg_l0})" >&2
    exit 1
fi
echo "     verified standard & -dbg OCI kernel images share Layer 0: ${std_l0}"

DBG_STD_REF="${REG_ADDR}/dqd-m2/kernel:${DBG_KVER}"
DBG_OCI_REF="${REG_ADDR}/dqd-m2/kernel:${DBG_KVER}-dbg"
docker run --rm --network=host --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${DBG_STD_OCI}:/in-oci:ro" \
    dqd-builder:local push --oci-layout /in-oci --ref "${DBG_STD_REF}" --plain-http
docker run --rm --network=host --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${DBG_FULL_OCI}:/in-oci:ro" \
    dqd-builder:local push --oci-layout /in-oci --ref "${DBG_OCI_REF}" --plain-http
docker rmi -f "${DBG_STD_REF}" "${DBG_OCI_REF}" >/dev/null 2>&1 || true

# Pull standard image first so pulling -dbg during `dqd up --kernel` proves Layer 0 Already exists.
docker pull "${DBG_STD_REF}" >/dev/null

echo "  -> Booting docker/v29.4.1 with OCI debug kernel (${DBG_OCI_REF}), --cmdline nokaslr, --gdb (NO disk rebuild)"
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update down docker/v29.4.1 >/dev/null 2>&1 || true)
up_dbg_out="$(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update up --kernel "${DBG_OCI_REF}" --cmdline "nokaslr" --gdb --reset docker/v29.4.1 2>&1)"
echo "${up_dbg_out}"
if ! grep -q "Already exists" <<<"${up_dbg_out}"; then
    echo "ERROR: expected Layer 0 'Already exists' when pulling -dbg kernel image after standard tag" >&2
    exit 1
fi
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ready --timeout 120s --interval 2s docker/v29.4.1)

# Confirm Rootfs layer SHA256 STILL matches baseline (zero Rootfs rebuild).
dbg_layer_shas="$(docker exec docker-29-4-1-vm-1 sh -c 'sha256sum /dqd/layers/*' | sort)"
if [[ "${dbg_layer_shas}" != "${BASELINE_LAYER_SHA}" ]]; then
    echo "ERROR: Rootfs layer SHA256 changed during GDB boot!" >&2
    exit 1
fi

(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ssh docker/v29.4.1 "
    set -eu
    test \"\$(uname -r)\" = \"${DBG_KVER}\"
    grep -qw nokaslr /proc/cmdline
")

gdb_cmd_line="$(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update gdb --print-cmd docker/v29.4.1)"
echo "     dqd gdb --print-cmd: ${gdb_cmd_line}"
echo "${gdb_cmd_line}" | grep -q "${DQD_CACHE}/kernels/img-.*debug/vmlinux"
CACHED_VMLINUX_PATH="$(echo "${gdb_cmd_line}" | awk '{print $NF}')"
test -s "${CACHED_VMLINUX_PATH}"
gdb_port="$(echo "${gdb_cmd_line}" | sed -n 's/.*127\.0\.0\.1:\([0-9]*\).*/\1/p')"
if [[ -z "${gdb_port}" ]]; then
    echo "ERROR: could not parse ephemeral GDB port from '${gdb_cmd_line}'" >&2
    exit 1
fi

echo "  -> Attaching host gdb to 127.0.0.1:${gdb_port} with cached vmlinux (${CACHED_VMLINUX_PATH}) and setting hbreak __x64_sys_newuname..."
GDB_LOG="${WORK_ROOT}/gdb-m2.log"
(
    sleep 3
    cd "${REPO_ROOT}" && DQD_CACHE="${DQD_CACHE}" "${DQD_BIN}" --no-update ssh docker/v29.4.1 "uname -a" >/dev/null 2>&1 || true
) &
trigger_pid=$!
timeout -k 5 45 gdb -batch -n \
    -ex "set pagination off" \
    -ex "set confirm off" \
    -ex "target remote 127.0.0.1:${gdb_port}" \
    -ex "hbreak __x64_sys_newuname" \
    -ex "continue" \
    -ex "bt 3" \
    -ex "delete" \
    -ex "detach" \
    -ex "quit" \
    "${CACHED_VMLINUX_PATH}" 2>&1 | tee "${GDB_LOG}"
wait "${trigger_pid}" || true

if ! grep -q "__x64_sys_newuname" "${GDB_LOG}" || ! grep -Eq "Breakpoint 1|hit Breakpoint 1|Hardware assisted breakpoint 1" "${GDB_LOG}"; then
    echo "ERROR: GDB did not hit __x64_sys_newuname breakpoint!" >&2
    exit 1
fi

# Verify guest remains responsive after GDB detach.
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ssh docker/v29.4.1 "uname -r") >/dev/null
echo "  -> [M2-AC-2 PASS] Host gdb attached to 127.0.0.1:${gdb_port}, hit __x64_sys_newuname, and detached cleanly"
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update down docker/v29.4.1 >/dev/null 2>&1 || true)

echo ""
echo "==> [5/5] M2-AC-3: Sub-3s writable disk reset & snapshot save/restore"
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update up --reset docker/v29.4.1)
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ready --timeout 120s --interval 2s docker/v29.4.1)

clean_layer_shas="$(docker exec docker-29-4-1-vm-1 sh -c 'sha256sum /dqd/layers/*' | sort)"
if [[ "${clean_layer_shas}" != "${BASELINE_LAYER_SHA}" ]]; then
    echo "ERROR: baseline EROFS layer SHA256 mismatch!" >&2
    exit 1
fi

# Save clean snapshot.
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update snapshot save docker/v29.4.1 clean)
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ready --timeout 120s --interval 2s docker/v29.4.1)

# Mutate guest: write test file AND create an offline Docker container.
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ssh docker/v29.4.1 "
    set -eu
    for _ in \$(seq 1 30); do
        if docker info >/dev/null 2>&1; then break; fi
        sleep 1
    done
    echo 'DIRTY_M2_PAYLOAD' > /root/m2-dirty.txt
    tar -C / -c usr/bin/true | docker import - offline-m2:test >/dev/null
    docker create --name m2-test-ctr offline-m2:test /usr/bin/true >/dev/null
    test -f /root/m2-dirty.txt
    docker ps -a --format '{{.Names}}' | grep -qx 'm2-test-ctr'
    sync
")
echo "  -> Created /root/m2-dirty.txt and Docker container m2-test-ctr inside Guest"

# Save dirty snapshot, then add an extra marker.
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update snapshot save docker/v29.4.1 dirty)
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ready --timeout 120s --interval 2s docker/v29.4.1)
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ssh docker/v29.4.1 "echo 'EXTRA' > /root/m2-extra.txt && sync")

# Snapshot restore -> clean (assert restore operation <= 3000ms).
restore_out="$(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update snapshot restore docker/v29.4.1 clean)"
echo "  -> ${restore_out}"
restore_tok="$(echo "${restore_out}" | sed -n 's/.* in \([^ ]*\) (.*/\1/p')"
restore_ms="$(parse_duration_ms "${restore_tok}")"
if [[ "${restore_ms}" -gt 3000 ]]; then
    echo "ERROR: snapshot restore took ${restore_tok} (${restore_ms}ms) > 3000ms" >&2
    exit 1
fi
boot_t0="$(date +%s%3N)"
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ready --timeout 120s --interval 1s docker/v29.4.1)
boot_t1="$(date +%s%3N)"
restore_boot_ms=$((boot_t1 - boot_t0))

(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ssh docker/v29.4.1 "
    set -eu
    for _ in \$(seq 1 30); do
        if docker info >/dev/null 2>&1; then break; fi
        sleep 1
    done
    test ! -e /root/m2-dirty.txt
    test ! -e /root/m2-extra.txt
    ! docker ps -a --format '{{.Names}}' | grep -qx 'm2-test-ctr'
")
after_restore_shas="$(docker exec docker-29-4-1-vm-1 sh -c 'sha256sum /dqd/layers/*' | sort)"
if [[ "${after_restore_shas}" != "${BASELINE_LAYER_SHA}" ]]; then
    echo "ERROR: read-only EROFS layer SHA256 changed after snapshot restore!" >&2
    exit 1
fi
echo "  -> [PASS] snapshot restore clean: op=${restore_tok}, cold-boot-to-SSH=${restore_boot_ms}ms, dirty file & container gone, EROFS SHA256 unchanged"

# Snapshot restore -> dirty (verify dirty file & container return, extra marker stays gone).
restore2_out="$(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update snapshot restore docker/v29.4.1 dirty)"
echo "  -> ${restore2_out}"
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ready --timeout 120s --interval 1s docker/v29.4.1)
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ssh docker/v29.4.1 "
    set -eu
    for _ in \$(seq 1 30); do
        if docker info >/dev/null 2>&1; then break; fi
        sleep 1
    done
    test -f /root/m2-dirty.txt
    test ! -e /root/m2-extra.txt
    docker ps -a --format '{{.Names}}' | grep -qx 'm2-test-ctr'
")
echo "  -> [PASS] snapshot restore dirty: dirty file & container restored, extra marker absent"

# Disk reset (assert reset operation <= 3000ms).
reset_out="$(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update reset docker/v29.4.1)"
echo "  -> ${reset_out}"
reset_tok="$(echo "${reset_out}" | sed -n 's/.* in \([^ ]*\) (.*/\1/p')"
reset_ms="$(parse_duration_ms "${reset_tok}")"
if [[ "${reset_ms}" -gt 3000 ]]; then
    echo "ERROR: dqd reset took ${reset_tok} (${reset_ms}ms) > 3000ms" >&2
    exit 1
fi
boot_t0="$(date +%s%3N)"
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ready --timeout 120s --interval 1s docker/v29.4.1)
boot_t1="$(date +%s%3N)"
reset_boot_ms=$((boot_t1 - boot_t0))

(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update ssh docker/v29.4.1 "
    set -eu
    for _ in \$(seq 1 30); do
        if docker info >/dev/null 2>&1; then break; fi
        sleep 1
    done
    test ! -e /root/m2-dirty.txt
    ! docker ps -a --format '{{.Names}}' | grep -qx 'm2-test-ctr'
")
after_reset_shas="$(docker exec docker-29-4-1-vm-1 sh -c 'sha256sum /dqd/layers/*' | sort)"
if [[ "${after_reset_shas}" != "${BASELINE_LAYER_SHA}" ]]; then
    echo "ERROR: read-only EROFS layer SHA256 changed after dqd reset!" >&2
    exit 1
fi

# Verify snapshot list and rm.
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update snapshot list docker/v29.4.1 | grep -qx "clean")
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update snapshot rm docker/v29.4.1 dirty >/dev/null)
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update snapshot rm docker/v29.4.1 clean >/dev/null)
(cd "${REPO_ROOT}" && "${DQD_BIN}" --no-update down docker/v29.4.1 >/dev/null 2>&1 || true)

echo "  -> [M2-AC-3 PASS] dqd reset: op=${reset_tok}, cold-boot-to-SSH=${reset_boot_ms}ms, dirty file & container gone, EROFS SHA256 unchanged"
echo ""
echo "================================================================"
echo "ALL M2 E2E ACCEPTANCE CHECKS PASSED (M2-AC-1, M2-AC-2, M2-AC-3)"
echo "================================================================"
