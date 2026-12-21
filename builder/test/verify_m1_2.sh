#!/usr/bin/env bash
# End-to-end verification script for M1.2 (AC-1 through AC-3).
#
# Usage:
#   # Local registry:2 verification (default, no external credentials required):
#   bash builder/test/verify_m1_2.sh
#
#   # Real GHCR cross-repo verification (M1.2-AC-2):
#   DQD_M1_2_REGISTRY=ghcr.io/<owner> DQD_M1_2_TAG=v2-m1-2-test bash builder/test/verify_m1_2.sh
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
WORK_ROOT="${DQD_M1_2_WORKDIR:-/tmp/dqd-m1-2-verify}"
mkdir -p "${WORK_ROOT}"

SSH_KEY="${WORK_ROOT}/id_ed25519"
if [[ ! -f "${SSH_KEY}" ]]; then
    ssh-keygen -t ed25519 -N "" -f "${SSH_KEY}" -q
fi
SSH_PUBKEY="$(cat "${SSH_KEY}.pub")"

REGISTRY_NS="${DQD_M1_2_REGISTRY:-}"
TAG="${DQD_M1_2_TAG:-v2-m1-2-test}"
LOCAL_REG_CTR="dqd-m1-2-registry"
LOCAL_REG_PORT="${DQD_M1_2_REG_PORT:-5055}"
DOCKER_NET="dqd-m1-2-net"
USING_LOCAL_REG=0

cleanup() {
    docker rm -f dqd-m1-2-runc dqd-m1-2-docker >/dev/null 2>&1 || true
    docker network rm "${DOCKER_NET}" >/dev/null 2>&1 || true
    if [[ "${USING_LOCAL_REG}" -eq 1 ]]; then
        docker rm -f "${LOCAL_REG_CTR}" >/dev/null 2>&1 || true
    fi
}
trap cleanup EXIT

export_oci() {
    local docker_tag="$1"
    local dst_dir="$2"
    rm -rf "${dst_dir}"
    skopeo copy "docker-daemon:${docker_tag}" "oci:${dst_dir}:latest"
    chmod -R a+rX "${dst_dir}"
}

wait_for_ssh() {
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

run_ssh() {
    local port="$1"
    shift
    ssh -F /dev/null -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
        -o BatchMode=yes -o ConnectTimeout=5 -i "${SSH_KEY}" \
        -p "${port}" root@127.0.0.1 "$@"
}

echo "==> [1/6] Building dqd-builder:dev, dqd-runtime-v2:dev, and fixture images"
docker build -f "${REPO_ROOT}/builder/Dockerfile.builder" -t dqd-builder:dev "${REPO_ROOT}"
docker build -f "${REPO_ROOT}/dqd/v2/Dockerfile" -t dqd-runtime-v2:dev "${REPO_ROOT}"

docker build --platform linux/amd64 \
    -f "${REPO_ROOT}/builder/test/fixtures/ubuntu-24.04/Dockerfile" \
    -t dqd-fixture-ubuntu-24.04:m1-1 \
    "${REPO_ROOT}/builder/test/fixtures/ubuntu-24.04"

docker build --platform linux/amd64 \
    --build-arg BASE_IMAGE=dqd-fixture-ubuntu-24.04:m1-1 \
    -f "${REPO_ROOT}/builder/test/fixtures/runc-v1.5.2/Dockerfile" \
    -t dqd-fixture-runc-v1.5.2:m1-2 \
    "${REPO_ROOT}/builder/test/fixtures/runc-v1.5.2"

docker build --platform linux/amd64 \
    --build-arg BASE_IMAGE=dqd-fixture-ubuntu-24.04:m1-1 \
    -f "${REPO_ROOT}/builder/test/fixtures/docker-v29.4.1/Dockerfile" \
    -t dqd-fixture-docker-v29.4.1:m1-2 \
    "${REPO_ROOT}/builder/test/fixtures/docker-v29.4.1"

echo "==> [2/6] Exporting runtime & fixture OCI Image Layouts"
export_oci dqd-runtime-v2:dev "${WORK_ROOT}/runtime-oci"
export_oci dqd-fixture-ubuntu-24.04:m1-1 "${WORK_ROOT}/ubuntu-oci"
export_oci dqd-fixture-runc-v1.5.2:m1-2 "${WORK_ROOT}/runc-oci"
export_oci dqd-fixture-docker-v29.4.1:m1-2 "${WORK_ROOT}/docker-oci"

echo "==> [3/6] Running rootless offline layered builds (M1.2-AC-1)"
for d in ubuntu-bundle runc-bundle docker-bundle ubuntu-pack runc-pack docker-pack worktmp; do
    rm -rf "${WORK_ROOT}/${d}"
    mkdir -p "${WORK_ROOT}/${d}"
    chmod 0777 "${WORK_ROOT}/${d}"
done

# 3a. Base OS layer: ubuntu-24.04
t0="$(date +%s)"
docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${WORK_ROOT}/ubuntu-oci:/in:ro" \
    -v "${WORK_ROOT}/ubuntu-bundle:/out:rw" \
    -v "${WORK_ROOT}/worktmp:/worktmp:rw" \
    dqd-builder:dev build \
        --oci-layout /in \
        --out /out \
        --temp-dir /worktmp \
        --layer-id 00-ubuntu-24.04 \
        --hostname ubuntu24-04 \
        --ssh-pubkey "${SSH_PUBKEY}"
t1="$(date +%s)"
echo "==> ubuntu-24.04 base built in $((t1 - t0))s"

# 3b. Incremental delta layer: runc/v1.5.2
t0="$(date +%s)"
docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${WORK_ROOT}/runc-oci:/in:ro" \
    -v "${WORK_ROOT}/ubuntu-oci:/parent-oci:ro" \
    -v "${WORK_ROOT}/ubuntu-bundle:/parent-bundle:ro" \
    -v "${WORK_ROOT}/runc-bundle:/out:rw" \
    -v "${WORK_ROOT}/worktmp:/worktmp:rw" \
    dqd-builder:dev build \
        --oci-layout /in \
        --parent-oci-layout /parent-oci \
        --parent-bundle /parent-bundle \
        --out /out \
        --temp-dir /worktmp \
        --layer-id 01-runc-v1.5.2 \
        --data-mount runc-data:/var/lib/runc-data
t1="$(date +%s)"
runc_delta_sec=$((t1 - t0))
runc_delta_bytes="$(jq -r '.rootfs_layers[1].size_bytes' "${WORK_ROOT}/runc-bundle/vm-manifest.json")"
runc_delta_mib="$(awk -v b="${runc_delta_bytes}" 'BEGIN { printf "%.2f", b / 1048576 }')"
echo "==> [M1.2-AC-1] runc/v1.5.2 delta: ${runc_delta_mib} MiB (${runc_delta_bytes} bytes) in ${runc_delta_sec}s"
if [[ "${runc_delta_bytes}" -gt $((30 * 1024 * 1024)) ]]; then
    echo "ERROR: M1.2-AC-1 failed: runc delta ${runc_delta_mib} MiB > 30 MiB" >&2
    exit 1
fi
if [[ "${runc_delta_sec}" -gt 15 ]]; then
    echo "ERROR: M1.2-AC-1 failed: runc delta build time ${runc_delta_sec}s > 15s" >&2
    exit 1
fi

# 3c. Incremental delta layer: docker/v29.4.1 (auto-detects empty /var/lib/docker & /var/lib/containerd)
t0="$(date +%s)"
docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${WORK_ROOT}/docker-oci:/in:ro" \
    -v "${WORK_ROOT}/ubuntu-oci:/parent-oci:ro" \
    -v "${WORK_ROOT}/ubuntu-bundle:/parent-bundle:ro" \
    -v "${WORK_ROOT}/docker-bundle:/out:rw" \
    -v "${WORK_ROOT}/worktmp:/worktmp:rw" \
    dqd-builder:dev build \
        --oci-layout /in \
        --parent-oci-layout /parent-oci \
        --parent-bundle /parent-bundle \
        --out /out \
        --temp-dir /worktmp \
        --layer-id 01-docker-v29.4.1
t1="$(date +%s)"
docker_delta_bytes="$(jq -r '.rootfs_layers[1].size_bytes' "${WORK_ROOT}/docker-bundle/vm-manifest.json")"
docker_delta_mib="$(awk -v b="${docker_delta_bytes}" 'BEGIN { printf "%.2f", b / 1048576 }')"
echo "==> docker/v29.4.1 delta: ${docker_delta_mib} MiB in $((t1 - t0))s"

echo "==> [4/6] Packing deterministic multi-layer OCI Image Layouts (offline)"
for env in ubuntu runc docker; do
    docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
        -v "${WORK_ROOT}/runtime-oci:/runtime:ro" \
        -v "${WORK_ROOT}/${env}-bundle:/bundle:ro" \
        -v "${WORK_ROOT}/${env}-pack:/out-oci:rw" \
        dqd-builder:dev pack \
            --runtime-oci /runtime \
            --bundle /bundle \
            --out-oci /out-oci
done

# Verify shared OS Base OCI layer blob digest matches across all 3 packed layouts.
get_manifest_layers() {
    local oci_dir="$1"
    local mf_hex
    mf_hex="$(jq -r '.manifests[0].digest | sub("^sha256:"; "")' "${oci_dir}/index.json")"
    jq -r '.layers[].digest' "${oci_dir}/blobs/sha256/${mf_hex}"
}
ubuntu_base_blob="$(get_manifest_layers "${WORK_ROOT}/ubuntu-pack" | grep -v -F -f <(get_manifest_layers "${WORK_ROOT}/runtime-oci") | head -n1)"
runc_base_blob="$(get_manifest_layers "${WORK_ROOT}/runc-pack" | grep -v -F -f <(get_manifest_layers "${WORK_ROOT}/runtime-oci") | head -n1)"
docker_base_blob="$(get_manifest_layers "${WORK_ROOT}/docker-pack" | grep -v -F -f <(get_manifest_layers "${WORK_ROOT}/runtime-oci") | head -n1)"
echo "==> Packed shared OS Base OCI layer digests:"
echo "    ubuntu: ${ubuntu_base_blob}"
echo "    runc:   ${runc_base_blob}"
echo "    docker: ${docker_base_blob}"
if [[ "${ubuntu_base_blob}" != "${runc_base_blob}" || "${ubuntu_base_blob}" != "${docker_base_blob}" ]]; then
    echo "ERROR: shared OS Base OCI layer digest mismatch!" >&2
    exit 1
fi

echo "==> [5/6] Pushing to independent repos & verifying cross-repo pull reuse (M1.2-AC-2)"
if [[ -z "${REGISTRY_NS}" ]]; then
    USING_LOCAL_REG=1
    docker rm -f "${LOCAL_REG_CTR}" >/dev/null 2>&1 || true
    docker run -d --rm --name "${LOCAL_REG_CTR}" -p "127.0.0.1:${LOCAL_REG_PORT}:5000" registry:2 >/dev/null
    sleep 1
    REGISTRY_NS="127.0.0.1:${LOCAL_REG_PORT}/dqd-m1-2"
fi

# Build host dqd-builder binary for push (reuses host ~/.docker/config.json / localhost).
DQD_BUILDER_BIN="${WORK_ROOT}/dqd-builder"
go build -C "${REPO_ROOT}/builder" -o "${DQD_BUILDER_BIN}" ./cmd/dqd-builder

REF_UBUNTU="${REGISTRY_NS}/ubuntu-24.04:${TAG}"
REF_RUNC="${REGISTRY_NS}/runc-v1.5.2:${TAG}"
REF_DOCKER="${REGISTRY_NS}/docker-v29.4.1:${TAG}"
UBUNTU_REPO="${REF_UBUNTU#*/}"
UBUNTU_REPO="${UBUNTU_REPO%:*}"

"${DQD_BUILDER_BIN}" push --oci-layout "${WORK_ROOT}/ubuntu-pack" --ref "${REF_UBUNTU}"
"${DQD_BUILDER_BIN}" push --oci-layout "${WORK_ROOT}/runc-pack" --ref "${REF_RUNC}" --mount-from "${UBUNTU_REPO}"
"${DQD_BUILDER_BIN}" push --oci-layout "${WORK_ROOT}/docker-pack" --ref "${REF_DOCKER}" --mount-from "${UBUNTU_REPO}"

# Clean local Docker images and sequentially pull all 3 to verify client-side 'Already exists'.
docker rmi -f "${REF_UBUNTU}" "${REF_RUNC}" "${REF_DOCKER}" >/dev/null 2>&1 || true
echo "--- docker pull ${REF_UBUNTU} ---"
docker pull "${REF_UBUNTU}"
echo "--- docker pull ${REF_RUNC} ---"
pull_runc_out="$(docker pull "${REF_RUNC}" 2>&1)"
echo "${pull_runc_out}"
if ! grep -q "Already exists" <<<"${pull_runc_out}"; then
    echo "ERROR: expected 'Already exists' for shared layers when pulling ${REF_RUNC}" >&2
    exit 1
fi
echo "--- docker pull ${REF_DOCKER} ---"
pull_docker_out="$(docker pull "${REF_DOCKER}" 2>&1)"
echo "${pull_docker_out}"
if ! grep -q "Already exists" <<<"${pull_docker_out}"; then
    echo "ERROR: expected 'Already exists' for shared layers when pulling ${REF_DOCKER}" >&2
    exit 1
fi

echo "==> [6/6] Booting pulled self-contained v2 images & verifying offline runtimes (M1.2-AC-3)"
kvm_args=()
[[ -e /dev/kvm ]] && kvm_args+=(--device /dev/kvm:/dev/kvm)
# Use a dedicated bridge network (like docker compose) so the container bridge
# gateway (172.18+) does not collide with the Guest VM's own docker0 (172.17.0.1).
docker network rm "${DOCKER_NET}" >/dev/null 2>&1 || true
docker network create "${DOCKER_NET}" >/dev/null

# 6a. Boot pulled docker-v29.4.1 self-contained image (NO volume mounts!)
docker rm -f dqd-m1-2-docker >/dev/null 2>&1 || true
docker run -d --rm --name dqd-m1-2-docker --network "${DOCKER_NET}" "${kvm_args[@]}" -p 127.0.0.1:22231:22 "${REF_DOCKER}" >/dev/null
if ! wait_for_ssh 22231 90; then
    echo "ERROR: docker-v29.4.1 VM SSH not ready. Logs:" >&2
    docker logs dqd-m1-2-docker >&2 || true
    exit 1
fi

run_ssh 22231 "
    set -eu
    echo \"[docker-guest] root=\$(grep ' / ' /proc/mounts | head -n1)\"
    grep -q 'lowerdir=/run/dqd/layers/01:/run/dqd/layers/00' /proc/mounts

    # Wait for dockerd to be active
    for _ in \$(seq 1 30); do
        if docker info >/dev/null 2>&1; then break; fi
        sleep 1
    done
    driver=\$(docker info --format '{{.Driver}}')
    echo \"[docker-guest] Storage Driver (default): \${driver}\"
    # Docker 29 defaults to containerd overlayfs snapshotter (backed by /var/lib/containerd)
    # or classic overlay2 (backed by /var/lib/docker); verify real overlay driver and ext4 backing.
    test \"\${driver}\" = \"overlay2\" -o \"\${driver}\" = \"overlayfs\"

    mnt_docker=\$(findmnt -n -o FSTYPE,SOURCE /var/lib/docker)
    echo \"[docker-guest] /var/lib/docker => \${mnt_docker}\"
    echo \"\${mnt_docker}\" | grep -qE '^ext4[[:space:]]+/dev/vd'

    mnt_ctr=\$(findmnt -n -o FSTYPE,SOURCE /var/lib/containerd)
    echo \"[docker-guest] /var/lib/containerd => \${mnt_ctr}\"
    echo \"\${mnt_ctr}\" | grep -qE '^ext4[[:space:]]+/dev/vd'

    # 100% offline local image load + docker run (zero Docker Hub access)
    tar -C / -c bin/busybox | docker import - offline-busybox:m1-2 >/dev/null
    docker run --rm offline-busybox:m1-2 /bin/busybox true

    # Also verify classic overlay2 graphdriver works cleanly on /var/lib/docker ext4.
    mkdir -p /etc/docker
    printf '{\"features\":{\"containerd-snapshotter\":false},\"storage-driver\":\"overlay2\"}\n' > /etc/docker/daemon.json
    systemctl restart docker
    for _ in \$(seq 1 30); do
        if docker info >/dev/null 2>&1; then break; fi
        sleep 1
    done
    driver2=\$(docker info --format '{{.Driver}}')
    echo \"[docker-guest] Storage Driver (overlay2): \${driver2}\"
    test \"\${driver2}\" = \"overlay2\"
    tar -C / -c bin/busybox | docker import - offline-busybox-ov2:m1-2 >/dev/null
    docker run --rm offline-busybox-ov2:m1-2 /bin/busybox true
    echo \"[docker-guest] OFFLINE DOCKER OVERLAYFS + OVERLAY2 RUN PASS\"
"
docker rm -f dqd-m1-2-docker >/dev/null

# 6b. Boot pulled runc-v1.5.2 self-contained image (NO volume mounts!)
docker rm -f dqd-m1-2-runc >/dev/null 2>&1 || true
docker run -d --rm --name dqd-m1-2-runc --network "${DOCKER_NET}" "${kvm_args[@]}" -p 127.0.0.1:22230:22 "${REF_RUNC}" >/dev/null
if ! wait_for_ssh 22230 90; then
    echo "ERROR: runc-v1.5.2 VM SSH not ready. Logs:" >&2
    docker logs dqd-m1-2-runc >&2 || true
    exit 1
fi

run_ssh 22230 "
    set -eu
    echo \"[runc-guest] \$(runc --version | head -n1)\"
    grep -q 'lowerdir=/run/dqd/layers/01:/run/dqd/layers/00' /proc/mounts
    mnt_runc=\$(findmnt -n -o FSTYPE,SOURCE /var/lib/runc-data)
    echo \"[runc-guest] /var/lib/runc-data => \${mnt_runc}\"
    echo \"\${mnt_runc}\" | grep -qE '^ext4[[:space:]]+/dev/vd'

    run_bundle() {
        local dir=\"\$1\"
        local cid=\"\$2\"
        rm -rf \"\${dir}\" && mkdir -p \"\${dir}/rootfs/bin\"
        cp /bin/busybox \"\${dir}/rootfs/bin/sh\"
        cp /bin/busybox \"\${dir}/rootfs/bin/true\"
        (
            cd \"\${dir}\"
            runc spec
            sed -i 's|\"terminal\": true|\"terminal\": false|' config.json
            sed -i 's|\"sh\"|\"/bin/true\"|' config.json
            runc run \"\${cid}\"
        )
        rm -rf \"\${dir}\"
    }

    run_bundle /tmp/runc-overlay-bundle test-overlay
    run_bundle /var/lib/runc-data/bundle test-ext4
    echo \"[runc-guest] OFFLINE RUNC OVERLAY + EXT4 RUN PASS\"
"
docker rm -f dqd-m1-2-runc >/dev/null

echo ""
echo "==> ALL M1.2 E2E CHECKS PASSED (registry=${REGISTRY_NS})"
