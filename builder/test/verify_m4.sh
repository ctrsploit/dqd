#!/usr/bin/env bash
# End-to-end real-VM verification suite for M4 (M4-AC-1):
#   - Pre-populated (seeded) data disk streaming extraction (/var/lib/containerd
#     and /var/lib/containerd-fuse-overlayfs -> read-only ext4/qcow2 base disks)
#     with per-node sparse qcow2 writable overlays.
#   - Shared read-only OS/K8s base layer + shared Kernel Bundle + shared seeded
#     data base disks (identical SHA256 and packed OCI layer digests) across K8s
#     master and worker (kubernetes/v1.34.0/containerd/v2.1.4/cluster).
#   - Multi-node dual-NIC (QEMU_DUAL_NET + QEMU_SOCKET_LISTEN/CONNECT) and
#     cloud-localds seed.img coexistence with virtio-blk serial=dqd-* discovery.
#   - 100% air-gapped offline boot (QEMU restrict=on, zero image pulls) to
#     `kubectl get nodes` showing both master and worker Ready, real block ext4
#     mounts on /var/lib/containerd, and strict write isolation between nodes.
#
# Usage:
#   bash builder/test/verify_m4.sh
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
WORK_ROOT="${DQD_M4_WORKDIR:-/var/tmp/dqd-m4-verify}"
mkdir -p "${WORK_ROOT}"

SSH_KEY="${WORK_ROOT}/id_ed25519"
if [[ ! -f "${SSH_KEY}" ]]; then
    ssh-keygen -t ed25519 -N "" -f "${SSH_KEY}" -q
fi
SSH_PUB="$(cat "${SSH_KEY}.pub")"

M4_NET="dqd-m4-net"
MASTER_CTR="dqd-m4-master"
WORKER_CTR="dqd-m4-worker"

cleanup() {
    docker rm -f "${MASTER_CTR}" "${WORKER_CTR}" >/dev/null 2>&1 || true
    docker network rm "${M4_NET}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

export_oci_cached() {
    local docker_tag="$1"
    local dst_dir="$2"
    if [[ -f "${dst_dir}/index.json" && -f "${dst_dir}/oci-layout" ]]; then
        echo "  -> reusing cached OCI layout ${dst_dir}"
        return 0
    fi
    rm -rf "${dst_dir}"
    skopeo copy "docker-daemon:${docker_tag}" "oci:${dst_dir}:latest" >/dev/null
    chmod -R a+rX "${dst_dir}"
}

wait_for_ssh() {
    local host="$1"
    local port="$2"
    local timeout_sec="$3"
    local elapsed=0
    while [[ "${elapsed}" -lt "${timeout_sec}" ]]; do
        if timeout 5 ssh -F /dev/null \
            -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
            -o BatchMode=yes -o ConnectTimeout=2 \
            -i "${SSH_KEY}" -p "${port}" "root@${host}" "true" >/dev/null 2>&1; then
            return 0
        fi
        sleep 1
        elapsed=$((elapsed + 1))
    done
    return 1
}

run_ssh() {
    local host="$1"
    local port="$2"
    local cmd="$3"
    ssh -F /dev/null \
        -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
        -o BatchMode=yes -o ConnectTimeout=5 \
        -i "${SSH_KEY}" -p "${port}" "root@${host}" "${cmd}"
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
        dqd-builder:m4 build \
            --oci-layout /in \
            --out /out \
            --temp-dir /worktmp \
            "${builder_args[@]}"
}

kvm_args=()
[[ -e /dev/kvm ]] && kvm_args+=(--device /dev/kvm:/dev/kvm)

echo "==> [1/6] Building dqd-builder:m4 and dqd-runtime-v2:m4"
docker build -q -f "${REPO_ROOT}/builder/Dockerfile.builder" -t dqd-builder:m4 "${REPO_ROOT}" >/dev/null
docker build -q -f "${REPO_ROOT}/dqd/v2/Dockerfile" -t dqd-runtime-v2:m4 "${REPO_ROOT}" >/dev/null

echo ""
echo "==> [2/6] Preparing Kernel Bundle (6.8.0-163-generic) and exporting K8s v1.34.0 OCI layouts"
KBUNDLE_DIR="${WORK_ROOT}/kernel-bundle"
if [[ ! -f "${KBUNDLE_DIR}/kernel-meta.json" ]]; then
    rm -rf "${KBUNDLE_DIR}" && mkdir -p "${KBUNDLE_DIR}"
    if ! docker image inspect ghcr.io/ctrsploit/ubuntu-24.04:v0.5.1 >/dev/null 2>&1; then
        docker pull -q ghcr.io/ctrsploit/ubuntu-24.04:v0.5.1 >/dev/null
    fi
    cid="$(docker create ghcr.io/ctrsploit/ubuntu-24.04:v0.5.1)"
    kdir_rel="$(docker cp "${cid}:/dqd/vm-manifest.json" - | tar -xOf - vm-manifest.json | jq -r '.kernel.dir')"
    docker cp "${cid}:/dqd/${kdir_rel}/." "${KBUNDLE_DIR}/"
    docker rm -f "${cid}" >/dev/null
    chmod -R a+rX "${KBUNDLE_DIR}"
fi
echo "  -> kernel bundle: $(jq -r '.version' "${KBUNDLE_DIR}/kernel-meta.json")"

for ref in \
    ghcr.io/ctrsploit/kubernetes-v1.34.0_containerd-v2.1.4_base:ctr_v0.1.0 \
    ghcr.io/ctrsploit/kubernetes-v1.34.0-master:ctr_v0.1.2 \
    ghcr.io/ctrsploit/kubernetes-v1.34.0-worker:ctr_v0.1.2; do
    if ! docker image inspect "${ref}" >/dev/null 2>&1; then
        docker pull -q "${ref}" >/dev/null
    fi
done

export_oci_cached ghcr.io/ctrsploit/kubernetes-v1.34.0_containerd-v2.1.4_base:ctr_v0.1.0 "${WORK_ROOT}/k8s-base-oci"
export_oci_cached ghcr.io/ctrsploit/kubernetes-v1.34.0-master:ctr_v0.1.2 "${WORK_ROOT}/k8s-master-oci"
export_oci_cached ghcr.io/ctrsploit/kubernetes-v1.34.0-worker:ctr_v0.1.2 "${WORK_ROOT}/k8s-worker-oci"

echo ""
echo "==> [3/6] Rootless offline build: shared 00-k8s-base -> master (auto seeded ext4/qcow2) -> worker (shared seeded base)"
build_bundle_offline "${WORK_ROOT}/k8s-base-oci" "${WORK_ROOT}/k8s-base-bundle" "${WORK_ROOT}/tmp-base" \
    -v "${KBUNDLE_DIR}:/kbundle:ro" \
    -- \
    --kernel-bundle /kbundle \
    --layer-id 00-k8s-base \
    --ssh-pubkey "${SSH_PUB}"

docker run --rm --network=none --cap-drop=ALL -v "${WORK_ROOT}/k8s-base-bundle:/b:ro" \
    dqd-builder:m4 validate --manifest /b/vm-manifest.json --verify-hashes

build_bundle_offline "${WORK_ROOT}/k8s-master-oci" "${WORK_ROOT}/k8s-master-bundle" "${WORK_ROOT}/tmp-master" \
    -v "${WORK_ROOT}/k8s-base-oci:/parent-oci:ro" \
    -v "${WORK_ROOT}/k8s-base-bundle:/parent-bundle:ro" \
    -- \
    --parent-oci-layout /parent-oci \
    --parent-bundle /parent-bundle \
    --layer-id 01-k8s-master

docker run --rm --network=none --cap-drop=ALL -v "${WORK_ROOT}/k8s-master-bundle:/b:ro" \
    dqd-builder:m4 validate --manifest /b/vm-manifest.json --verify-hashes

build_bundle_offline "${WORK_ROOT}/k8s-worker-oci" "${WORK_ROOT}/k8s-worker-bundle" "${WORK_ROOT}/tmp-worker" \
    -v "${WORK_ROOT}/k8s-base-oci:/parent-oci:ro" \
    -v "${WORK_ROOT}/k8s-base-bundle:/parent-bundle:ro" \
    -v "${WORK_ROOT}/k8s-master-bundle:/shared-data:ro" \
    -- \
    --parent-oci-layout /parent-oci \
    --parent-bundle /parent-bundle \
    --shared-data-bundle /shared-data \
    --layer-id 01-k8s-worker

docker run --rm --network=none --cap-drop=ALL -v "${WORK_ROOT}/k8s-worker-bundle:/b:ro" \
    dqd-builder:m4 validate --manifest /b/vm-manifest.json --verify-hashes

echo ""
echo "==> [4/6] Verifying shared read-only base layer & shared seeded data base disks (bundle + packed OCI digests)"
m_base_sha="$(jq -r '.rootfs_layers[0].sha256' "${WORK_ROOT}/k8s-master-bundle/vm-manifest.json")"
w_base_sha="$(jq -r '.rootfs_layers[0].sha256' "${WORK_ROOT}/k8s-worker-bundle/vm-manifest.json")"
test "${m_base_sha}" = "${w_base_sha}"

m_ctrd_sha="$(jq -r '.data_mounts[] | select(.mountpoint=="/var/lib/containerd") | .base_sha256' "${WORK_ROOT}/k8s-master-bundle/vm-manifest.json")"
w_ctrd_sha="$(jq -r '.data_mounts[] | select(.mountpoint=="/var/lib/containerd") | .base_sha256' "${WORK_ROOT}/k8s-worker-bundle/vm-manifest.json")"
test -n "${m_ctrd_sha}"
test "${m_ctrd_sha}" = "${w_ctrd_sha}"

m_fuse_sha="$(jq -r '.data_mounts[] | select(.mountpoint=="/var/lib/containerd-fuse-overlayfs") | .base_sha256' "${WORK_ROOT}/k8s-master-bundle/vm-manifest.json")"
w_fuse_sha="$(jq -r '.data_mounts[] | select(.mountpoint=="/var/lib/containerd-fuse-overlayfs") | .base_sha256' "${WORK_ROOT}/k8s-worker-bundle/vm-manifest.json")"
test -n "${m_fuse_sha}"
test "${m_fuse_sha}" = "${w_fuse_sha}"

echo "  -> shared 00-k8s-base SHA256:  ${m_base_sha}"
echo "  -> shared containerd SHA256:   ${m_ctrd_sha}"
echo "  -> shared fuse-ovl SHA256:     ${m_fuse_sha}"
echo "  -> master artifact sizes:"
ls -lh "${WORK_ROOT}/k8s-master-bundle/layers/" "${WORK_ROOT}/k8s-master-bundle/data/"
echo "  -> worker delta layer size:"
ls -lh "${WORK_ROOT}/k8s-worker-bundle/layers/"

# Verify deterministic OCI packing emits identical layer digests for shared layers & seeded data disks.
export_oci_cached dqd-runtime-v2:m4 "${WORK_ROOT}/rt-oci"
rm -rf "${WORK_ROOT}/pack-master" "${WORK_ROOT}/pack-worker"
mkdir -p "${WORK_ROOT}/pack-master" "${WORK_ROOT}/pack-worker"
chmod 0777 "${WORK_ROOT}/pack-master" "${WORK_ROOT}/pack-worker"

m_pack_out="$(docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${WORK_ROOT}/rt-oci:/rt:ro" \
    -v "${WORK_ROOT}/k8s-master-bundle:/b:ro" \
    -v "${WORK_ROOT}/pack-master:/out:rw" \
    dqd-builder:m4 pack --runtime-oci /rt --bundle /b --out-oci /out)"
w_pack_out="$(docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${WORK_ROOT}/rt-oci:/rt:ro" \
    -v "${WORK_ROOT}/k8s-worker-bundle:/b:ro" \
    -v "${WORK_ROOT}/pack-worker:/out:rw" \
    dqd-builder:m4 pack --runtime-oci /rt --bundle /b --out-oci /out)"

for role in "rootfs:00-k8s-base" "data:containerd" "data:containerd-fuse-overlayfs"; do
    md="$(echo "${m_pack_out}" | awk -v r="${role}" '$1==r {print $3}')"
    wd="$(echo "${w_pack_out}" | awk -v r="${role}" '$1==r {print $3}')"
    echo "  -> packed OCI ${role}: master=${md} worker=${wd}"
    test -n "${md}"
    test "${md}" = "${wd}"
done

echo ""
echo "==> [5/6] Booting air-gapped 2-node K8s v1.34.0 cluster (Docker --internal offline net, dual-NIC socket, seed.img)"
docker network rm "${M4_NET}" >/dev/null 2>&1 || true
docker network create --internal "${M4_NET}" >/dev/null

M_STATE="${WORK_ROOT}/state-master"
W_STATE="${WORK_ROOT}/state-worker"
rm -rf "${M_STATE}" "${W_STATE}" && mkdir -p "${M_STATE}" "${W_STATE}" && chmod 0777 "${M_STATE}" "${W_STATE}"

docker run -d --rm --name "${MASTER_CTR}" --network "${M4_NET}" --network-alias master "${kvm_args[@]}" \
    -v "${WORK_ROOT}/k8s-master-bundle:/dqd-bundle:ro" \
    -v "${M_STATE}:/dqd-state:rw" \
    -e DQD_MANIFEST=/dqd-bundle/vm-manifest.json \
    -e DQD_WORKDIR=/dqd-state \
    -e QEMU_SMP=2 \
    -e QEMU_MEM=3072M \
    -e "QEMU_HOSTFWD=hostfwd=tcp::6443-:6443" \
    -e "QEMU_DUAL_NET=1" \
    -e "QEMU_SOCKET_LISTEN=:1234" \
    -e "QEMU_SOCKET_IP=10.0.2.16" \
    dqd-runtime-v2:m4 >/dev/null

# Wait until master QEMU is running and listening on :1234 (same health semantics as cluster/docker-compose.yml).
for _ in $(seq 1 60); do
    if docker exec "${MASTER_CTR}" pgrep qemu-system-x86_64 >/dev/null 2>&1; then
        sleep 2
        break
    fi
    sleep 1
done

docker run -d --rm --name "${WORKER_CTR}" --network "${M4_NET}" --network-alias worker "${kvm_args[@]}" \
    -v "${WORK_ROOT}/k8s-worker-bundle:/dqd-bundle:ro" \
    -v "${W_STATE}:/dqd-state:rw" \
    -e DQD_MANIFEST=/dqd-bundle/vm-manifest.json \
    -e DQD_WORKDIR=/dqd-state \
    -e QEMU_SMP=2 \
    -e QEMU_MEM=2048M \
    -e "QEMU_DUAL_NET=1" \
    -e "QEMU_SOCKET_CONNECT=master:1234" \
    -e "QEMU_SOCKET_IP=10.0.2.17" \
    dqd-runtime-v2:m4 >/dev/null

MASTER_IP="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "${MASTER_CTR}")"
WORKER_IP="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "${WORKER_CTR}")"
echo "  -> offline --internal container IPs: master=${MASTER_IP} worker=${WORKER_IP}"

if ! wait_for_ssh "${MASTER_IP}" 22 120; then
    echo "ERROR: K8s master SSH not ready. Logs:" >&2
    docker logs "${MASTER_CTR}" >&2 || true
    exit 1
fi
if ! wait_for_ssh "${WORKER_IP}" 22 120; then
    echo "ERROR: K8s worker SSH not ready. Logs:" >&2
    docker logs "${WORKER_CTR}" >&2 || true
    exit 1
fi
echo "  -> both master (${MASTER_IP}:22) and worker (${WORKER_IP}:22) SSH are ready"

echo ""
echo "==> [6/6] Verifying M4-AC-1: offline dual-node Ready, block ext4 /var/lib/containerd, dual-NIC, write isolation"
run_ssh "${MASTER_IP}" 22 '
    set -eu
    echo "[master] hostname=$(hostname) eth1=$(ip -4 -o addr show eth1 | awk "{print \$4}")"
    ip -4 -o addr show eth1 | grep -q "10.0.2.16/24"
    ctrd_mnt="$(findmnt -n -o FSTYPE,SOURCE /var/lib/containerd)"
    fuse_mnt="$(findmnt -n -o FSTYPE,SOURCE /var/lib/containerd-fuse-overlayfs)"
    echo "[master] /var/lib/containerd => ${ctrd_mnt}"
    echo "[master] /var/lib/containerd-fuse-overlayfs => ${fuse_mnt}"
    echo "${ctrd_mnt}" | grep -Eq "^ext4[[:space:]]+/dev/vd[a-z]+"
    echo "${fuse_mnt}" | grep -Eq "^ext4[[:space:]]+/dev/vd[a-z]+"

    # Confirm air-gapped offline mode (no external internet egress via --internal Docker network).
    if curl -fsS --connect-timeout 2 https://1.1.1.1 >/dev/null 2>&1; then
        echo "ERROR: master unexpectedly reached external internet!" >&2
        exit 1
    fi
    echo "[master] air-gapped offline check PASS (external egress blocked)"

    # Verify eth1 TCP connectivity to worker (iputils-ping is not installed in minimized image).
    timeout 3 bash -c "</dev/tcp/10.0.2.17/22"
    echo "[master] dual-NIC eth1 TCP 10.0.2.17:22 PASS"
'

run_ssh "${WORKER_IP}" 22 '
    set -eu
    echo "[worker] hostname=$(hostname) eth1=$(ip -4 -o addr show eth1 | awk "{print \$4}")"
    ip -4 -o addr show eth1 | grep -q "10.0.2.17/24"
    ctrd_mnt="$(findmnt -n -o FSTYPE,SOURCE /var/lib/containerd)"
    fuse_mnt="$(findmnt -n -o FSTYPE,SOURCE /var/lib/containerd-fuse-overlayfs)"
    echo "[worker] /var/lib/containerd => ${ctrd_mnt}"
    echo "[worker] /var/lib/containerd-fuse-overlayfs => ${fuse_mnt}"
    echo "${ctrd_mnt}" | grep -Eq "^ext4[[:space:]]+/dev/vd[a-z]+"
    echo "${fuse_mnt}" | grep -Eq "^ext4[[:space:]]+/dev/vd[a-z]+"
    timeout 3 bash -c "</dev/tcp/10.0.2.16/22"
    echo "[worker] dual-NIC eth1 TCP 10.0.2.16:22 PASS"
'

# Wait for both nodes to report Ready with our live v2 kernel (proving live kubelet
# heartbeats, not stale etcd state) AND wait for Calico + CoreDNS pods Ready offline.
kver="$(jq -r '.version' "${KBUNDLE_DIR}/kernel-meta.json")"
echo "  -> waiting for kubectl get nodes to show both master and worker Ready on ${kver} (offline)..."
ready_ok=0
for i in $(seq 1 90); do
    nodes_out="$(run_ssh "${MASTER_IP}" 22 'KUBECONFIG=/etc/kubernetes/admin.conf kubectl get nodes -o wide --no-headers 2>/dev/null || true')"
    ready_cnt="$(echo "${nodes_out}" | awk -v kv="${kver}" '$2=="Ready" && index($0, kv)>0 {c++} END{print c+0}')"
    if [[ "${ready_cnt}" -ge 2 ]]; then
        ready_ok=1
        break
    fi
    sleep 3
done
if [[ "${ready_ok}" -ne 1 ]]; then
    echo "ERROR: timed out waiting for 2 Ready nodes. Diagnostics:" >&2
    run_ssh "${MASTER_IP}" 22 'KUBECONFIG=/etc/kubernetes/admin.conf kubectl get nodes -o wide; KUBECONFIG=/etc/kubernetes/admin.conf kubectl get pods -A -o wide; journalctl -u kubelet -u containerd --no-pager | tail -n 30' >&2 || true
    run_ssh "${WORKER_IP}" 22 'systemctl status kubelet containerd containerd-fuse-overlayfs --no-pager | tail -n 40; journalctl -u kubelet -u containerd --no-pager | tail -n 30' >&2 || true
    exit 1
fi

echo "  -> waiting for Calico node pods & CoreDNS Ready (offline, zero image pulls)..."
run_ssh "${MASTER_IP}" 22 '
    set -eu
    export KUBECONFIG=/etc/kubernetes/admin.conf
    kubectl -n calico-system wait --for=condition=Ready pod -l k8s-app=calico-node --timeout=120s
    kubectl -n kube-system wait --for=condition=Ready pod -l k8s-app=kube-dns --timeout=120s
    echo "[cluster] kubectl get nodes -o wide:"
    kubectl get nodes -o wide
    echo "[cluster] kubectl get pods -A -o wide:"
    kubectl get pods -A -o wide
'

# Strict write isolation check across rootfs AND shared seeded data disk.
run_ssh "${MASTER_IP}" 22 'echo "MASTER-ONLY" > /root/m4-master-isolation.txt && echo "MASTER-DATA" > /var/lib/containerd/.m4-master-data.txt && sync'
run_ssh "${WORKER_IP}" 22 '
    set -eu
    test ! -e /root/m4-master-isolation.txt
    test ! -e /var/lib/containerd/.m4-master-data.txt
    echo "WORKER-ONLY" > /root/m4-worker-isolation.txt && sync
'
run_ssh "${MASTER_IP}" 22 'test ! -e /root/m4-worker-isolation.txt'
echo "  -> strict rootfs + seeded data disk write isolation PASS"

echo "  -> per-node sparse writable overlay sizes on host:"
du -sh "${M_STATE}"/*.qcow2 "${W_STATE}"/*.qcow2

echo ""
echo "================================================================"
echo "ALL M4 E2E ACCEPTANCE CHECKS PASSED (M4-AC-1)"
echo "================================================================"
